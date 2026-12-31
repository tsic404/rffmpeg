package worker

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/tsic404/rffmpeg/pkg/protocol"
)

// TestPushHTTPSessionRecordedConnectedWhenBudgetExpires pins the decision
// point for a plaintext HTTP push: the receiver took the request, the budget
// ended before the response, and the ledger records a connected session while
// the job ends TIMEOUT (C-142, AC-64).
func TestPushHTTPSessionRecordedConnectedWhenBudgetExpires(t *testing.T) {
	addr := privateIPv4(t)
	receiver, err := net.Listen("tcp", net.JoinHostPort(addr.String(), "0"))
	if err != nil {
		t.Fatalf("listen receiver: %v", err)
	}
	defer receiver.Close()

	requestSeen := make(chan struct{}, 1)
	release := make(chan struct{})
	go func() {
		conn, err := receiver.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
		request, err := http.ReadRequest(bufio.NewReader(conn))
		if err != nil {
			return
		}
		_, _ = io.Copy(io.Discard, request.Body)
		_ = request.Body.Close()
		requestSeen <- struct{}{}
		// The receiver holds the connection without answering, so the budget
		// expires while the response is pending.
		<-release
	}()
	defer close(release)

	port := strconv.Itoa(receiver.Addr().(*net.TCPAddr).Port)
	target := "http://" + net.JoinHostPort(addr.String(), port) + "/live"

	stack := newPushE2EStack(t)
	job := testPushJob(t, stack, "push-http-budget", target, testUploadID("push-http-budget"))
	job.Args = []string{"-i", "<INPUT_FILE>", "-c:v", "mpeg4", "-f", "mpegts"}
	timeout := 500 * time.Millisecond
	job.Timeout = &timeout

	// Plays ffmpeg's HTTP output through the worker's judged proxy: the
	// protected environment names the proxy, so the request goes there with
	// the target as its absolute URI, and the response is never read back.
	w := newFailureMatrixWorker(t, writeFixture(t, t.TempDir(), "ffmpeg-http-halted", fixtureTarget+`proxy="${http_proxy#*://}"
proxy="${proxy%%/*}"
proxy="${proxy#*@}"
proxy_host="${proxy%%:*}"
proxy_port="${proxy##*:}"
exec 3<>"/dev/tcp/${proxy_host}/${proxy_port}" || exit 1
printf 'PUT http://%s:%s/live HTTP/1.1\r\nHost: %s:%s\r\nContent-Length: 7\r\n\r\npayload' "$host" "$port" "$host" "$port" >&3
while IFS= read -r line <&3; do
  :
done
exec 3>&-
exit 0
`), stack.server.URL, t.TempDir())

	runJob(t, w, job)

	select {
	case <-requestSeen:
	case <-time.After(5 * time.Second):
		t.Fatal("the judged receiver got no HTTP request")
	}

	info := stack.getJob(t, job.ID)
	if info.Status != protocol.JobStatusTimeout {
		t.Fatalf("status = %s (error=%q), want timeout; list=%+v", info.Status, info.Error, info.PushConnections)
	}
	if len(info.PushConnections) != 1 {
		t.Fatalf("push_connections = %+v, want one http session element", info.PushConnections)
	}
	got := info.PushConnections[0]
	want := protocol.PushConnection{
		Family:  "http",
		Purpose: "session",
		Target:  net.JoinHostPort(addr.String(), port),
		Origin:  "request",
		Result:  "connected",
	}
	if got != want {
		t.Fatalf("push_connections[0] = %+v, want %+v", got, want)
	}
}
