package worker

// Regression coverage for the encoder-fallback retry on a push job: the retry
// re-executes ffmpeg against the same judged address, so it must reach a live
// relay rather than the loopback endpoint the first pass already released.

import (
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tsic404/rffmpeg/pkg/protocol"
)

// writeFailingThenConnectingFFmpeg writes a stand-in that fails its first
// invocation with a retryable error before writing any media, and delivers on
// the next one. Both invocations dial the target they are handed, so the
// receiver sees exactly which relay endpoints ffmpeg could reach, and the
// retry is allowed because the first execution delivered nothing (C-137).
func writeFailingThenConnectingFFmpeg(t *testing.T, dir string) string {
	t.Helper()
	counter := filepath.Join(dir, "invocations")
	trace := filepath.Join(dir, "trace")
	script := `target=""
for arg in "$@"; do target="$arg"; done
rest="${target#*://}"
hostport="${rest%%/*}"
host="${hostport%%:*}"
port="${hostport##*:}"
printf 'target=%s host=%s port=%s\n' "$target" "$host" "$port" >> ` + shellSingleQuote(trace) + `
n=0
if [ -f ` + shellSingleQuote(counter) + ` ]; then
  n=$(cat ` + shellSingleQuote(counter) + `)
fi
n=$((n+1))
printf '%s' "$n" > ` + shellSingleQuote(counter) + `
if ! exec 3<>"/dev/tcp/${host}/${port}"; then
  printf 'connect-failed n=%s\n' "$n" >> ` + shellSingleQuote(trace) + `
  exit 1
fi
if [ "$n" -eq 1 ]; then
  # Connected, then failed before writing any media: no delivery, so a retry
  # is allowed (C-137).
  exec 3>&-
  echo "Unknown encoder 'h264_vaapi'" >&2
  exit 1
fi
printf 'rffmpeg-push-payload' >&3
sleep 0.2
exec 3>&-
exit 0
`
	path := writeFixture(t, dir, "ffmpeg-retry", script)
	t.Cleanup(func() {
		if traceBytes, err := os.ReadFile(trace); err == nil {
			t.Logf("fixture trace:\n%s", traceBytes)
		}
	})
	return path
}

func TestPushRetryReachesJudgedAddressAfterFirstAttemptReleased(t *testing.T) {
	addr := privateIPv4(t)
	listener, err := net.Listen("tcp", net.JoinHostPort(addr.String(), "0"))
	if err != nil {
		t.Fatalf("listen on judged address: %v", err)
	}
	defer listener.Close()
	port := listener.Addr().(*net.TCPAddr).Port
	target := "rtmp://" + net.JoinHostPort(addr.String(), strconv.Itoa(port)) + "/live/stream"

	var accepted atomic.Int64
	go func() {
		for {
			conn, acceptErr := listener.Accept()
			if acceptErr != nil {
				return
			}
			accepted.Add(1)
			_, _ = conn.Read(make([]byte, 64))
			conn.Close()
		}
	}()

	stack := newPushE2EStack(t)
	w := newFailureMatrixWorker(t, writeFailingThenConnectingFFmpeg(t, t.TempDir()), stack.server.URL, t.TempDir())
	// The fixture needs one encoding retry; the default helper disables it.
	w.retryExecutor.config.MaxRetries = 2
	job := testPushJob(t, stack, "push-retry", target, testUploadID("push-retry"))
	// A confirmed-unavailable encoder is the C-146 case that retries; the
	// fixture's own encoder is irrelevant to what this test proves (the retry
	// must reach a live relay after the first pass released its endpoint).
	job.Args = []string{"-i", "<INPUT_FILE>", "-c:v", "h264_vaapi", "-f", "flv"}

	runJob(t, w, job)

	if got := accepted.Load(); got != 2 {
		t.Fatalf("judged receiver accepted %d connections, want 2 (initial attempt plus retry)", got)
	}
	info := stack.getJob(t, job.ID)
	if info.Status != protocol.JobStatusCompleted {
		t.Fatalf("status = %s, want completed", info.Status)
	}
	// C-134: every ffmpeg execution of the job contributes its own control
	// session. The initial execution failed and the retry succeeded, so the
	// list must carry both, not just the first one.
	if len(info.PushConnections) != 2 {
		t.Fatalf("push_connections = %+v, want one element per execution (2)", info.PushConnections)
	}
	for _, element := range info.PushConnections {
		if element.Family != "rtmp" || element.Purpose != "session" {
			t.Fatalf("push_connections element = %+v, want an rtmp session", element)
		}
		if element.Target != net.JoinHostPort(addr.String(), strconv.Itoa(port)) {
			t.Fatalf("element target = %q, want the judged address", element.Target)
		}
		if element.Result != "connected" {
			t.Fatalf("element result = %q, want connected", element.Result)
		}
	}
}

// writeDeliveringThenFailingFFmpeg writes a stand-in that delivers a payload on
// its first invocation and then fails with a retryable error. A second
// invocation writes a marker, so a redelivery is observable instead of being
// assumed absent.
func writeDeliveringThenFailingFFmpeg(t *testing.T, dir string) (string, string) {
	t.Helper()
	marker := filepath.Join(dir, "second-execution")
	script := `target=""
for arg in "$@"; do target="$arg"; done
if [ -f ` + shellSingleQuote(marker) + ` ]; then
	printf 'second-execution\n' >> ` + shellSingleQuote(marker) + `
fi
rest="${target#*://}"
hostport="${rest%%/*}"
host="${hostport%%:*}"
port="${hostport##*:}"
if ! exec 3<>"/dev/tcp/${host}/${port}"; then
	exit 1
fi
printf 'rffmpeg-first-delivery' >&3
exec 3>&-
echo "Invalid argument" >&2
exit 1
`
	path := writeFixture(t, dir, "ffmpeg-deliver-then-fail", script)
	return path, marker
}

// TestPushFailureAfterDeliveryIsNotRetried pins C-137's delivery boundary on
// the real retry path: once media left the host, a retryable failure must not
// start another execution, because it would deliver the same product twice.
// The job fails as FFMPEG_ERROR and the receiver sees exactly one delivery.
func TestPushFailureAfterDeliveryIsNotRetried(t *testing.T) {
	addr := privateIPv4(t)
	listener, err := net.Listen("tcp", net.JoinHostPort(addr.String(), "0"))
	if err != nil {
		t.Fatalf("listen on judged address: %v", err)
	}
	defer listener.Close()
	port := listener.Addr().(*net.TCPAddr).Port
	target := "rtmp://" + net.JoinHostPort(addr.String(), strconv.Itoa(port)) + "/live/stream"

	var accepted atomic.Int64
	payloads := make(chan string, 8)
	go func() {
		for {
			conn, acceptErr := listener.Accept()
			if acceptErr != nil {
				return
			}
			accepted.Add(1)
			buf := make([]byte, 64)
			n, _ := conn.Read(buf)
			payloads <- string(buf[:n])
			conn.Close()
		}
	}()

	stack := newPushE2EStack(t)
	ffmpegPath, marker := writeDeliveringThenFailingFFmpeg(t, t.TempDir())
	w := newFailureMatrixWorker(t, ffmpegPath, stack.server.URL, t.TempDir())
	job := testPushJob(t, stack, "push-delivered-then-failed", target, testUploadID("push-delivered-then-failed"))

	runJob(t, w, job)

	info := stack.getJob(t, job.ID)
	if info.Status != protocol.JobStatusFailed || info.FailureType != string(protocol.FailureFFmpegError) {
		t.Fatalf("status = %s (%s: %s), want failed/FFMPEG_ERROR", info.Status, info.FailureType, info.Error)
	}
	if got := accepted.Load(); got != 1 {
		t.Fatalf("judged receiver accepted %d connections, want exactly one delivery", got)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("a second ffmpeg execution ran after media had been delivered")
	}
	sessions := 0
	for _, element := range info.PushConnections {
		if element.Family == "rtmp" && element.Purpose == "session" {
			sessions++
			if element.Result != pushResultConnected {
				t.Fatalf("session element = %+v, want connected: the receiver did get the media", element)
			}
		}
	}
	if sessions != 1 {
		t.Fatalf("push_connections = %+v, want one rtmp session from the only execution", info.PushConnections)
	}
}

// writeHardwareThenSoftwareFFmpeg writes a stand-in that fails the first
// invocation for a hardware encoder with a retryable error and delivers only
// when it is finally handed the software encoder. Both executions connect, so
// the connection list has to carry two sessions.
func writeHardwareThenSoftwareFFmpeg(t *testing.T, dir string) string {
	t.Helper()
	encoderLog := filepath.Join(dir, "encoders")
	script := `target=""
encoder=""
prev=""
for arg in "$@"; do
  if [ "$prev" = "-c:v" ]; then encoder="$arg"; fi
  prev="$arg"
  target="$arg"
done
printf '%s\n' "$encoder" >> ` + shellSingleQuote(encoderLog) + `
rest="${target#*://}"
hostport="${rest%%/*}"
host="${hostport%%:*}"
port="${hostport##*:}"
if ! exec 3<>"/dev/tcp/${host}/${port}"; then
  exit 1
fi
if [ "$encoder" != "libx264" ]; then
  exec 3>&-
  echo "Unknown encoder '$encoder'" >&2
  exit 1
fi
printf 'rffmpeg-software-fallback-payload' >&3
sleep 0.2
exec 3>&-
exit 0
`
	return writeFixture(t, dir, "ffmpeg-hw-then-sw", script)
}

// TestPushEncoderFallbackRecordsEveryExecution drives an encoder fallback
// through the real retry executor: hardware executions connect and fail before
// writing, the software execution delivers, and C-134 requires one control
// session per execution in the list.
func TestPushEncoderFallbackRecordsEveryExecution(t *testing.T) {
	addr := privateIPv4(t)
	listener, err := net.Listen("tcp", net.JoinHostPort(addr.String(), "0"))
	if err != nil {
		t.Fatalf("listen on judged address: %v", err)
	}
	defer listener.Close()
	port := listener.Addr().(*net.TCPAddr).Port
	target := "rtmp://" + net.JoinHostPort(addr.String(), strconv.Itoa(port)) + "/live/stream"

	var accepted atomic.Int64
	payloads := make(chan string, 8)
	go func() {
		for {
			conn, acceptErr := listener.Accept()
			if acceptErr != nil {
				return
			}
			accepted.Add(1)
			buf := make([]byte, 64)
			n, _ := conn.Read(buf)
			payloads <- string(buf[:n])
			conn.Close()
		}
	}()

	stack := newPushE2EStack(t)
	w := newFailureMatrixWorker(t, writeHardwareThenSoftwareFFmpeg(t, t.TempDir()), stack.server.URL, t.TempDir())
	// A real fallback runs only after the retry budget is spent, so give the
	// executor more than one stage.
	w.retryExecutor.config.MaxRetries = 2
	w.retryExecutor.config.InitialInterval = 10 * time.Millisecond
	job := testPushJob(t, stack, "push-encoder-fallback", target, testUploadID("push-encoder-fallback"))
	job.Args = []string{"-i", "<INPUT_FILE>", "-c:v", "h264_nvenc", "-f", "flv"}

	runJob(t, w, job)

	info := stack.getJob(t, job.ID)
	if info.Status != protocol.JobStatusCompleted {
		t.Fatalf("status = %s (%s: %s), want completed after the software fallback", info.Status, info.FailureType, info.Error)
	}
	sessions := 0
	for _, element := range info.PushConnections {
		if element.Family == "rtmp" && element.Purpose == "session" {
			sessions++
			if element.Result != pushResultConnected {
				t.Fatalf("session element = %+v, want connected", element)
			}
		}
	}
	if got := int(accepted.Load()); sessions != got {
		t.Fatalf("push_connections has %d sessions, receiver accepted %d: every execution must be recorded (C-134)",
			sessions, got)
	}
	if sessions < 2 {
		t.Fatalf("push_connections = %+v, want the failed hardware execution and the delivering software one",
			info.PushConnections)
	}
}
