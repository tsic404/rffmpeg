package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tsic404/rffmpeg/pkg/cli/config"
	"github.com/tsic404/rffmpeg/pkg/protocol"
)

// TestRunSingleOutput__downloadsToSelectedTarget pins AC-51's success branch
// at the CLI boundary: `-i` with one positional output submits that exact
// target and the completed job's bytes are written there.
func TestRunSingleOutput__downloadsToSelectedTarget(t *testing.T) {
	isolateRunEnvironment(t)
	const payload = "selected-target-bytes"
	const target = "out.mp4"

	var uploads int32
	var submitted protocol.JobSubmitRequest

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/health":
			w.WriteHeader(http.StatusOK)
		case r.URL.Path == "/api/v1/upload":
			atomic.AddInt32(&uploads, 1)
			if err := r.ParseMultipartForm(1 << 20); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			f, _, err := r.FormFile("file")
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			defer f.Close()
			_, _ = io.Copy(io.Discard, f)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(protocol.UploadResponse{FileID: "file-in"})
		case r.URL.Path == "/api/v1/jobs" && r.Method == http.MethodPost:
			if err := json.NewDecoder(r.Body).Decode(&submitted); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(protocol.JobSubmitResponse{JobID: "job-1"})
		case r.URL.Path == "/api/v1/jobs/job-1/log":
			// Force the HTTP poll fallback without a retry sleep.
			http.Error(w, "log stream unavailable", http.StatusBadRequest)
		case r.URL.Path == "/api/v1/jobs/job-1":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(protocol.JobStatusResponse{Job: protocol.JobInfo{
				ID:             "job-1",
				Status:         protocol.JobStatusCompleted,
				OutputFilename: target,
				OutputFiles:    []string{"file-out"},
			}})
		case r.URL.Path == "/api/v1/output/file-out":
			_, _ = w.Write([]byte(payload))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	t.Setenv(config.EnvServerURL, srv.URL)
	input := filepath.Join(t.TempDir(), "in.mp4")
	if err := os.WriteFile(input, []byte("input"), 0o644); err != nil {
		t.Fatal(err)
	}
	orig := os.Args
	defer func() { os.Args = orig }()
	os.Args = []string{"rffmpeg", "-i", input, "-c:v", "libx264", target}

	code := ExitSuccess
	stderr := captureStderr(func() { code = run() })

	if code != ExitSuccess {
		t.Fatalf("run() = %d, want %d; stderr: %s", code, ExitSuccess, stderr)
	}
	if got := atomic.LoadInt32(&uploads); got != 1 {
		t.Errorf("uploads = %d, want 1", got)
	}
	if submitted.OutputFilename != target {
		t.Errorf("submitted output_filename = %q, want the selected target %q", submitted.OutputFilename, target)
	}
	if len(submitted.InputFiles) != 1 || submitted.InputFiles[0] != "file-in" {
		t.Errorf("submitted input_files = %v, want [file-in]", submitted.InputFiles)
	}
	if got := strings.Join(submitted.Args, " "); got != "-i <INPUT_FILE> -c:v libx264" {
		t.Errorf("submitted args = %q, want the ffmpeg vector", got)
	}
	b, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("selected target not written: %v", err)
	}
	if string(b) != payload {
		t.Errorf("selected target content = %q, want %q", b, payload)
	}
	if !strings.Contains(stderr, "Output saved: "+target) {
		t.Errorf("stderr = %q, want the saved-target line", stderr)
	}
}
