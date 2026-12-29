package worker

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/tsic404/rffmpeg/pkg/protocol"
)

// probeGuardServer captures the terminal job update for any request path, so
// a malicious job.ID containing path separators still lands in the assertion
// instead of being normalised out of a path-prefixed mux pattern.
func probeGuardServer(t *testing.T) (*httptest.Server, func() (protocol.JobUpdateRequest, bool)) {
	t.Helper()
	var mu sync.Mutex
	var terminal protocol.JobUpdateRequest
	seen := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPatch {
			var update protocol.JobUpdateRequest
			if err := json.NewDecoder(r.Body).Decode(&update); err == nil && protocol.IsTerminalStatus(update.Status) {
				mu.Lock()
				terminal = update
				seen = true
				mu.Unlock()
			}
		}
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"message":"ok"}`))
	}))
	return srv, func() (protocol.JobUpdateRequest, bool) {
		mu.Lock()
		defer mu.Unlock()
		return terminal, seen
	}
}

// TestProcessProbeJob_RejectsInvalidJobIDBeforeCreatingJobDir locks the
// workspace boundary for probe jobs: a job.ID that is empty, contains a ".."
// component, or collapses jobDir onto tempDir must be refused before any
// directory is created or the deferred cleanupJobDir RemoveAll runs. Without
// the guard, "../escaped" creates and then deletes a directory outside tempDir.
func TestProcessProbeJob_RejectsInvalidJobIDBeforeCreatingJobDir(t *testing.T) {
	cases := []struct {
		name  string
		jobID string
	}{
		{name: "empty ID", jobID: ""},
		{name: "dot ID", jobID: "."},
		{name: "parent traversal", jobID: ".."},
		{name: "traversal segment", jobID: "../escaped"},
		{name: "nested traversal", jobID: "sub/../../escaped"},
		{name: "backslash traversal", jobID: `..\escaped`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			parent := t.TempDir()
			tempDir := filepath.Join(parent, "worker-temp")
			if err := os.MkdirAll(tempDir, 0o755); err != nil {
				t.Fatalf("mkdir tempDir: %v", err)
			}
			// A sibling outside tempDir that a missing guard would remove on
			// cleanup. Its survival proves no cleanup ran outside the workspace.
			siblingDir := filepath.Join(parent, "escaped")
			if err := os.MkdirAll(siblingDir, 0o755); err != nil {
				t.Fatalf("mkdir siblingDir: %v", err)
			}
			sentinel := filepath.Join(siblingDir, "keep")
			if err := os.WriteFile(sentinel, []byte("keep"), 0o644); err != nil {
				t.Fatalf("write sentinel: %v", err)
			}

			srv, terminal := probeGuardServer(t)
			defer srv.Close()

			w := &Worker{
				client:  NewClient(srv.URL, "worker-1", ""),
				tempDir: tempDir,
			}
			job := protocol.JobInfo{
				ID:         tc.jobID,
				InputFiles: []string{"deadbeef"},
				Args:       []string{"__rffmpeg_probe__"},
			}

			w.processProbeJob(context.Background(), job)

			update, seen := terminal()
			if !seen {
				t.Fatal("expected a terminal failed PATCH, got none")
			}
			if update.Status != protocol.JobStatusFailed {
				t.Errorf("Status = %q, want %q", update.Status, protocol.JobStatusFailed)
			}
			if update.FailureType != string(protocol.FailureInfra) {
				t.Errorf("FailureType = %q, want %q", update.FailureType, protocol.FailureInfra)
			}
			if !strings.Contains(update.Error, "invalid job ID") {
				t.Errorf("Error = %q, want it to name the invalid job ID guard", update.Error)
			}
			if _, err := os.Stat(tempDir); err != nil {
				t.Errorf("tempDir was removed: %v", err)
			}
			if _, err := os.Stat(sentinel); err != nil {
				t.Errorf("path outside tempDir was touched: %v", err)
			}
		})
	}
}

// TestProcessProbeJob_ValidJobIDStillCreatesJobDir is the positive control:
// an ordinary server-generated job.ID passes the guard and reaches the normal
// probe flow instead of being rejected as invalid.
func TestProcessProbeJob_ValidJobIDStillCreatesJobDir(t *testing.T) {
	tempDir := filepath.Join(t.TempDir(), "worker-temp")
	if err := os.MkdirAll(tempDir, 0o755); err != nil {
		t.Fatalf("mkdir tempDir: %v", err)
	}

	srv, terminal := probeGuardServer(t)
	defer srv.Close()

	w := &Worker{
		client:  NewClient(srv.URL, "worker-1", ""),
		tempDir: tempDir,
	}
	job := protocol.JobInfo{
		ID:   "probe-valid-001",
		Args: []string{"__rffmpeg_probe__"},
	}

	w.processProbeJob(context.Background(), job)

	update, seen := terminal()
	if !seen {
		t.Fatal("expected a terminal failed PATCH, got none")
	}
	if strings.Contains(update.Error, "invalid job ID") {
		t.Errorf("Error = %q, want the valid job ID to pass the guard", update.Error)
	}
	if !strings.Contains(update.Error, "no input files for probe job") {
		t.Errorf("Error = %q, want the probe flow to continue past the guard", update.Error)
	}
}
