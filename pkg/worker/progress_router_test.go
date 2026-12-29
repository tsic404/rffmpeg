package worker

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tsic404/rffmpeg/pkg/protocol"
)

// TestProgressRouterConcurrentHandlersShareLastSend exercises the throttle
// bookkeeping from several goroutines at once. progressRouter.Handler is
// called from the ffmpeg stderr reader and from the processJob goroutine
// (attempt records and retry notifications), so lastSend must be serialized;
// with sendDelay set to an hour only the first caller may win the slot, and
// every other caller must be throttled without touching the parser.
func TestProgressRouterConcurrentHandlersShareLastSend(t *testing.T) {
	var pushes atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPatch {
			pushes.Add(1)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	client := NewClient(srv.URL, "worker-1", "")
	router := NewProgressRouter(context.Background(), client, "job-1", nil)
	router.SetDuration(60_000_000)
	router.sendDelay = time.Hour

	h := router.Handler()
	line := buildProgressLine(30_000_000, 1.0) + "\n"

	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			h(line)
		}()
	}
	close(start)
	wg.Wait()

	if got := pushes.Load(); got != 1 {
		t.Fatalf("progress pushes = %d, want 1: the throttle slot must be claimed exactly once", got)
	}
}

// TestProgressRouterResetConcurrentWithThrottledHandlers covers the Reset side
// of lastSend: a reset racing throttled handlers must not corrupt the
// timestamp, and a reset must free the throttle slot for the next push. The
// pre-seeded lastSend keeps every concurrent handler on the throttle read, so
// the phase exercises exactly the shared field and never the parser; the race
// detector is the assertion for the locking.
func TestProgressRouterResetConcurrentWithThrottledHandlers(t *testing.T) {
	var mu sync.Mutex
	var percents []float64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPatch {
			w.WriteHeader(http.StatusOK)
			return
		}
		var req protocol.JobUpdateRequest
		body, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(body, &req); err == nil {
			mu.Lock()
			percents = append(percents, req.Progress)
			mu.Unlock()
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	client := NewClient(srv.URL, "worker-1", "")
	router := NewProgressRouter(context.Background(), client, "job-1", nil)
	router.SetDuration(60_000_000)
	router.sendDelay = time.Hour

	h := router.Handler()
	line := buildProgressLine(30_000_000, 1.0) + "\n"

	// Keep every concurrent handler throttled on the read so the phase never
	// touches the parser — the race detector is the assertion here.
	router.lastSend = time.Now()

	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		router.Reset()
	}()
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			h(line)
		}()
	}
	close(start)
	wg.Wait()

	mu.Lock()
	before := len(percents)
	mu.Unlock()

	// After the concurrent churn a reset must still free the slot for the next
	// progress line, whatever the interleaving inside the phase was.
	router.Reset()
	h("  Duration: 00:01:00.00, start: 0.000000\n") // Reset drops the seeded duration too
	h(line)

	mu.Lock()
	defer mu.Unlock()
	if len(percents) != before+1 {
		t.Fatalf("progress pushes after reset = %d, want %d: the reset must free the throttle slot", len(percents), before+1)
	}
}

// TestSendProgressCancelAbortsPromptly pins the cancellation behavior of
// SendProgress: the PATCH is bounded by the caller's context, so cancelling a
// job must abort a stalled progress request right away instead of waiting for
// the HTTP client's control-plane timeout.
func TestSendProgressCancelAbortsPromptly(t *testing.T) {
	requestSeen := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(requestSeen)
		_, _ = io.Copy(io.Discard, r.Body) // drain so the server notices the aborted connection
		<-r.Context().Done()
	}))
	defer srv.Close()

	client := NewClient(srv.URL, "worker-1", "")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	errCh := make(chan error, 1)
	go func() {
		errCh <- client.SendProgress(ctx, "job-1", 50, 10, 1_000_000, 2_000_000, 1.5)
	}()

	select {
	case <-requestSeen:
	case <-time.After(5 * time.Second):
		t.Fatal("progress PATCH never reached the server")
	}

	cancel()
	select {
	case err := <-errCh:
		if err == nil {
			t.Fatal("SendProgress returned nil after the context was cancelled")
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("SendProgress error = %v, want context.Canceled wrapped", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("SendProgress did not return promptly after cancellation")
	}
}

// TestProgressRouterHandlerCancelAbortsPush pins that the router threads the
// job context into its progress pushes: a cancelled job's handler returns as
// soon as the in-flight PATCH is aborted instead of blocking on the server.
func TestProgressRouterHandlerCancelAbortsPush(t *testing.T) {
	requestSeen := make(chan struct{})
	serverAborted := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(requestSeen)
		_, _ = io.Copy(io.Discard, r.Body) // drain so the server notices the aborted connection
		<-r.Context().Done()
		close(serverAborted)
	}))
	defer srv.Close()

	client := NewClient(srv.URL, "worker-1", "")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	router := NewProgressRouter(ctx, client, "job-1", nil)
	router.SetDuration(60_000_000)
	router.sendDelay = 0

	h := router.Handler()
	done := make(chan struct{})
	go func() {
		h(buildProgressLine(30_000_000, 1.0) + "\n")
		close(done)
	}()

	select {
	case <-requestSeen:
	case <-time.After(5 * time.Second):
		t.Fatal("progress PATCH never reached the server")
	}

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Handler blocked after the job context was cancelled")
	}
	select {
	case <-serverAborted:
	case <-time.After(2 * time.Second):
		t.Fatal("server never observed the aborted progress PATCH")
	}
}
