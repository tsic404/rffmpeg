package client_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/tsic404/rffmpeg/pkg/cli/client"
)

// TestCancelJob__sendsDeleteToJobEndpointAndReturnsNil pins the success
// contract: cancelling a job issues DELETE /api/v1/jobs/<id> and reports no
// error.
func TestCancelJob__sendsDeleteToJobEndpointAndReturnsNil(t *testing.T) {
	var (
		gotMethod string
		gotPath   string
		calls     atomic.Int32
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		gotMethod = r.Method
		gotPath = r.URL.Path
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	c := client.New(srv.URL, "")
	if err := c.CancelJob("job-42"); err != nil {
		t.Fatalf("CancelJob: %v", err)
	}
	if calls.Load() != 1 {
		t.Errorf("server calls = %d, want 1", calls.Load())
	}
	if gotMethod != http.MethodDelete {
		t.Errorf("method = %q, want DELETE", gotMethod)
	}
	if want := "/api/v1/jobs/job-42"; gotPath != want {
		t.Errorf("path = %q, want %q", gotPath, want)
	}
}

// TestCancelJob__maps404ToJobNotFound pins the documented not-found error.
func TestCancelJob__maps404ToJobNotFound(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	c := client.New(srv.URL, "")
	err := c.CancelJob("job-42")
	if err == nil {
		t.Fatal("expected an error for a 404 cancel, got nil")
	}
	const want = "job not found: job-42"
	if err.Error() != want {
		t.Errorf("error = %q, want %q", err, want)
	}
}

// TestCancelJob__maps409ToCancelFailedWithStatus pins the conflict path: a job
// the server refuses to cancel (already finished, 409) is reported as a failed
// cancel with the status.
func TestCancelJob__maps409ToCancelFailedWithStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
	}))
	defer srv.Close()

	c := client.New(srv.URL, "")
	err := c.CancelJob("job-42")
	if err == nil {
		t.Fatal("expected an error for a 409 cancel, got nil")
	}
	const want = "cancel failed with status 409"
	if err.Error() != want {
		t.Errorf("error = %q, want %q", err, want)
	}
}

// wsIsConnectedServer accepts a job log WebSocket and holds it open until the
// client closes it, so IsConnected can be observed on a live connection.
func wsIsConnectedServer(t *testing.T) *httptest.Server {
	t.Helper()
	upgrader := &websocket.Upgrader{}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/jobs/job-1/log", func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// TestIsConnected__trueOnlyAfterConnectAndFalseAfterClose pins the lifecycle:
// a fresh client is disconnected, a successful connect reports connected, and
// Close returns it to disconnected.
func TestIsConnected__trueOnlyAfterConnectAndFalseAfterClose(t *testing.T) {
	srv := wsIsConnectedServer(t)
	c := client.NewWSClient(srv.URL, "job-1", "")

	if c.IsConnected() {
		t.Fatal("IsConnected = true before Connect, want false")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := c.Connect(ctx); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if !c.IsConnected() {
		t.Error("IsConnected = false after a successful Connect, want true")
	}

	if err := c.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if c.IsConnected() {
		t.Error("IsConnected = true after Close, want false")
	}
}

// TestCancelJob__mapsTransportFailureToCancelRequestFailed pins the transport
// path: a lost connection is reported as a failed cancel request.
func TestCancelJob__mapsTransportFailureToCancelRequestFailed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	url := srv.URL
	srv.Close()

	c := client.New(url, "")
	err := c.CancelJob("job-42")
	if err == nil {
		t.Fatal("expected a transport error, got nil")
	}
	if want := "cancel request failed: "; len(err.Error()) <= len(want) || err.Error()[:len(want)] != want {
		t.Errorf("error = %q, want prefix %q", err, want)
	}
}

// streamLogsServer upgrades the job log endpoint and writes the given raw
// messages. When hold is true it keeps the connection open instead, so a
// caller can observe cancellation.
func streamLogsServer(t *testing.T, msgs []string, hold bool) *httptest.Server {
	t.Helper()
	upgrader := &websocket.Upgrader{}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/jobs/job-1/log", func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		if hold {
			for {
				if _, _, err := conn.ReadMessage(); err != nil {
					return
				}
			}
		}
		for _, m := range msgs {
			if err := conn.WriteMessage(websocket.TextMessage, []byte(m)); err != nil {
				return
			}
		}
		time.Sleep(100 * time.Millisecond)
		conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
		_ = conn.WriteMessage(websocket.CloseMessage,
			websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""))
		time.Sleep(20 * time.Millisecond)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// captureClientStderr runs f and returns what it wrote to os.Stderr. The
// write end is closed before the reader is awaited, so the reader always sees
// EOF and terminates; os.Stderr and both pipe ends are restored on every exit
// path.
func captureClientStderr(t *testing.T, f func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("create stderr pipe: %v", err)
	}

	old := os.Stderr
	os.Stderr = w
	t.Cleanup(func() {
		os.Stderr = old
		_ = w.Close()
		_ = r.Close()
	})

	var buf []byte
	done := make(chan struct{})
	go func() {
		defer close(done)
		buf, _ = io.ReadAll(r)
		_ = r.Close()
	}()

	f()

	os.Stderr = old
	if err := w.Close(); err != nil {
		t.Fatalf("close stderr pipe writer: %v", err)
	}
	<-done
	return string(buf)
}

// TestStreamJobLogs__successStreamsOutputAndReturnsNil pins the success
// contract: stderr chunks and progress land on stderr, and a zero exit code
// produces a nil error.
func TestStreamJobLogs__successStreamsOutputAndReturnsNil(t *testing.T) {
	msgs := []string{
		`{"type":"stderr","job_id":"job-1","payload":"line one\n","seq":1}`,
		`{"type":"status","job_id":"job-1","data":{"status":"running"},"seq":2}`,
		`{"type":"progress","job_id":"job-1","data":{"percent":50},"seq":3}`,
		`{"type":"complete","job_id":"job-1","data":{"exit_code":0},"seq":4}`,
	}
	srv := streamLogsServer(t, msgs, false)

	var err error
	stderr := captureClientStderr(t, func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		err = client.StreamJobLogs(ctx, srv.URL, "job-1", "", false)
	})
	if err != nil {
		t.Fatalf("StreamJobLogs: %v", err)
	}
	const want = "line one\nProgress: 50.0% | ETA: n/a\n"
	if stderr != want {
		t.Errorf("stderr = %q, want %q", stderr, want)
	}
}

// TestStreamJobLogs__nonzeroExitReturnsJobExitedError pins the failed-job
// contract: a non-zero complete code is an error naming that code.
func TestStreamJobLogs__nonzeroExitReturnsJobExitedError(t *testing.T) {
	msgs := []string{
		`{"type":"complete","job_id":"job-1","data":{"exit_code":3},"seq":1}`,
	}
	srv := streamLogsServer(t, msgs, false)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	err := client.StreamJobLogs(ctx, srv.URL, "job-1", "", false)
	if err == nil {
		t.Fatal("expected an error for a non-zero exit code, got nil")
	}
	const want = "job exited with code 3"
	if err.Error() != want {
		t.Errorf("error = %q, want %q", err, want)
	}
}

// TestStreamJobLogs__serverErrorReturnsJobError pins the error-message path:
// a WS error message is surfaced as "job error: <message>".
func TestStreamJobLogs__serverErrorReturnsJobError(t *testing.T) {
	msgs := []string{
		`{"type":"error","job_id":"job-1","payload":"encoder unavailable","seq":1}`,
	}
	srv := streamLogsServer(t, msgs, false)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	err := client.StreamJobLogs(ctx, srv.URL, "job-1", "", false)
	if err == nil {
		t.Fatal("expected an error for a WS error message, got nil")
	}
	const want = "job error: encoder unavailable"
	if err.Error() != want {
		t.Errorf("error = %q, want %q", err, want)
	}
}

// TestStreamJobLogs__quietKeepsOnlyRffmpegNotices pins the quiet contract:
// ffmpeg's own stderr lines are dropped, [rffmpeg] notices are kept.
func TestStreamJobLogs__quietKeepsOnlyRffmpegNotices(t *testing.T) {
	msgs := []string{
		`{"type":"stderr","job_id":"job-1","payload":"[rffmpeg] cache hit\nffmpeg noise\n","seq":1}`,
		`{"type":"progress","job_id":"job-1","data":{"percent":50},"seq":2}`,
		`{"type":"complete","job_id":"job-1","data":{"exit_code":0},"seq":3}`,
	}
	srv := streamLogsServer(t, msgs, false)

	var err error
	stderr := captureClientStderr(t, func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		err = client.StreamJobLogs(ctx, srv.URL, "job-1", "", true)
	})
	if err != nil {
		t.Fatalf("StreamJobLogs: %v", err)
	}
	const want = "[rffmpeg] cache hit\n"
	if stderr != want {
		t.Errorf("stderr = %q, want %q", stderr, want)
	}
}

// TestStreamJobLogs__gapDowngradesSuccessToError pins the integrity contract:
// a sequence hole makes an otherwise successful stream an error.
func TestStreamJobLogs__gapDowngradesSuccessToError(t *testing.T) {
	msgs := []string{
		`{"type":"stderr","job_id":"job-1","payload":"one\n","seq":1}`,
		`{"type":"stderr","job_id":"job-1","payload":"three\n","seq":3}`,
		`{"type":"complete","job_id":"job-1","data":{"exit_code":0},"seq":4}`,
	}
	srv := streamLogsServer(t, msgs, false)

	var err error
	captureClientStderr(t, func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		err = client.StreamJobLogs(ctx, srv.URL, "job-1", "", false)
	})
	if err == nil {
		t.Fatal("expected an error after a sequence gap, got nil")
	}
	const want = "streaming output incomplete: sequence gap detected (data lost during reconnect)"
	if err.Error() != want {
		t.Errorf("error = %q, want %q", err, want)
	}
}

// TestStreamJobLogs__contextCancellationReturnsContextError pins the
// cancellation path: a cancelled stream returns the context error instead of
// hanging on the open connection.
func TestStreamJobLogs__contextCancellationReturnsContextError(t *testing.T) {
	srv := streamLogsServer(t, nil, true)

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := client.StreamJobLogs(ctx, srv.URL, "job-1", "", false)
	if err == nil {
		t.Fatal("expected the context error, got nil")
	}
	if err != context.DeadlineExceeded {
		t.Errorf("error = %v, want %v", err, context.DeadlineExceeded)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("cancellation took %v, want prompt return", elapsed)
	}
}

// TestStreamJobLogs__unreachableServerReturnsConnectError pins the handshake
// failure: a server that cannot be reached fails the stream with a connect
// error.
func TestStreamJobLogs__unreachableServerReturnsConnectError(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := client.StreamJobLogs(ctx, "http://127.0.0.1:1", "job-1", "", true)
	if err == nil {
		t.Fatal("expected a connect error, got nil")
	}
	const want = "failed to connect to WebSocket: "
	if len(err.Error()) <= len(want) || err.Error()[:len(want)] != want {
		t.Errorf("error = %q, want prefix %q", err, want)
	}
}
