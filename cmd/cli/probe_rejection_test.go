package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"

	"github.com/tsic404/rffmpeg/pkg/cli/config"
	"github.com/tsic404/rffmpeg/pkg/protocol"
)

// TestRunProbeRejection__workerUnavailablePrintsOneVerbatimLine pins AC-39 at
// the CLI boundary: a legal remote input against a workerless server gets the
// submission rejection shape (503 worker_unavailable) as exactly one stderr
// line, exits non-zero, and submits no job. The server-side job-row proof uses
// the same rejection in handlers:TestProbeNoLiveWorker__returns503WithoutJobRow.
func TestRunProbeRejection__workerUnavailablePrintsOneVerbatimLine(t *testing.T) {
	isolateRunEnvironment(t)
	var probeCalls, jobCalls int32
	const message = "No workers available. Please ensure at least one worker is registered and online."
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/health":
			w.WriteHeader(http.StatusOK)
		case "/api/v1/probe":
			atomic.AddInt32(&probeCalls, 1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(protocol.ErrorResponse{
				Code:    protocol.ErrCodeWorkerUnavailable,
				Message: message,
			})
		case "/api/v1/jobs":
			atomic.AddInt32(&jobCalls, 1)
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	t.Setenv(config.EnvQuiet, "1")
	t.Setenv(config.EnvServerURL, srv.URL)

	orig := os.Args
	defer func() { os.Args = orig }()
	// A legal remote input: the rejection must come from worker availability,
	// not from input validation.
	os.Args = []string{"rffmpeg", "probe", "https://example.test/in.mp4"}

	code := ExitSuccess
	stderr := captureStderr(func() { code = run() })

	if code != ExitError {
		t.Errorf("run() rejected probe = %d, want %d", code, ExitError)
	}
	const want = "Error probing file: probe failed [worker_unavailable]: " + message + "\n"
	if stderr != want {
		t.Errorf("stderr = %q, want exactly %q", stderr, want)
	}
	if got := atomic.LoadInt32(&probeCalls); got != 1 {
		t.Errorf("probe requests = %d, want 1", got)
	}
	if got := atomic.LoadInt32(&jobCalls); got != 0 {
		t.Errorf("job submissions = %d, want 0", got)
	}
}
