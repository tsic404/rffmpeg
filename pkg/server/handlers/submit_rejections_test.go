package handlers_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/tsic404/rffmpeg/pkg/protocol"
	"github.com/tsic404/rffmpeg/pkg/server/handlers"
)

// TestSubmitRejections__return400WithoutCreatingJobRowOrWriting pins AC-55 /
// AC-56 / AC-57 / AC-58 at the submit boundary. Each case is refused as
// invalid_request, adds no job row, and leaves the declared space (sentinel
// content and directory entries) untouched. Positive controls prove each
// fixture is otherwise acceptable, so a case cannot pass through an unrelated
// validation.
func TestSubmitRejections__return400WithoutCreatingJobRowOrWriting(t *testing.T) {
	h, router, cleanup := setupTest(t)
	defer cleanup()
	registerTestWorker(t, router, []string{"libx264"})
	root := t.TempDir()
	h.SetSharedFSRoots(root)
	fileID := uploadTestFile(t, router)
	sentinel := filepath.Join(root, "sentinel.txt")
	if err := os.WriteFile(sentinel, []byte("sentinel"), 0o644); err != nil {
		t.Fatalf("write sentinel: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatalf("mkdir sub: %v", err)
	}

	placeholder := "<INPUT_FILE>"
	validInputs := func() protocol.JobSubmitRequest {
		return protocol.JobSubmitRequest{
			InputFiles:     []string{fileID},
			Args:           []string{"-i", placeholder, "-c:v", "libx264", "out.mp4"},
			OutputFilename: "out.mp4",
		}
	}
	validDirect := func() protocol.JobSubmitRequest {
		return protocol.JobSubmitRequest{
			InputFiles:     []string{filepath.Join(root, "in.mp4")},
			DirectPath:     []string{filepath.Join(root, "out.mp4")},
			Args:           []string{"-i", placeholder, "out.mp4"},
			OutputFilename: filepath.Join(root, "out.mp4"),
		}
	}

	// Controls: the same shapes with the judged field left valid are accepted.
	if w := submitRequest(t, router, validInputs()); w.Code != http.StatusOK {
		t.Fatalf("normal control status = %d, want 200; body %s", w.Code, w.Body.String())
	}
	if w := submitRequest(t, router, validDirect()); w.Code != http.StatusOK {
		t.Fatalf("direct control status = %d, want 200; body %s", w.Code, w.Body.String())
	}

	cases := []struct {
		name string
		req  protocol.JobSubmitRequest
	}{
		{
			name: "AC-55 absolute input outside the declared space",
			req: protocol.JobSubmitRequest{
				InputFiles:     []string{"/etc/passwd"},
				Args:           []string{"-i", placeholder, "out.mp4"},
				OutputFilename: "out.mp4",
			},
		},
		{
			name: "AC-55 relative input",
			req: protocol.JobSubmitRequest{
				InputFiles:     []string{"media/in.mp4"},
				Args:           []string{"-i", placeholder, "out.mp4"},
				OutputFilename: "out.mp4",
			},
		},
		{
			// The manifest holds two inputs so the second -i value keeps the
			// placeholder count legal: only the non-placeholder input rule can
			// refuse this request.
			name: "AC-58 extra input outside the manifest",
			req: protocol.JobSubmitRequest{
				InputFiles:     []string{fileID, filepath.Join(root, "in.mp4")},
				Args:           []string{"-i", placeholder, "-i", "/etc/passwd"},
				OutputFilename: "out.mp4",
			},
		},
		{
			name: "AC-56 pass-through target empty",
			req: func() protocol.JobSubmitRequest {
				req := validDirect()
				req.DirectPath = []string{""}
				return req
			}(),
		},
		{
			name: "AC-56 pass-through target relative",
			req: func() protocol.JobSubmitRequest {
				req := validDirect()
				req.DirectPath = []string{"out.mp4"}
				return req
			}(),
		},
		{
			name: "AC-56 pass-through target climbing out of the space",
			req: func() protocol.JobSubmitRequest {
				req := validDirect()
				req.DirectPath = []string{root + "/sub/../out.mp4"}
				return req
			}(),
		},
		{
			name: "AC-56 output name empty",
			req: func() protocol.JobSubmitRequest {
				req := validDirect()
				req.OutputFilename = ""
				return req
			}(),
		},
		{
			name: "AC-56 output name relative",
			req: func() protocol.JobSubmitRequest {
				req := validDirect()
				req.OutputFilename = "out.mp4"
				return req
			}(),
		},
		{
			name: "AC-56 output name outside the space",
			req: func() protocol.JobSubmitRequest {
				req := validDirect()
				req.OutputFilename = "/etc/passwd"
				return req
			}(),
		},
		{
			name: "AC-56 output name carrying a parent segment",
			req: func() protocol.JobSubmitRequest {
				req := validDirect()
				req.OutputFilename = root + "/sub/../out.mp4"
				return req
			}(),
		},
		{
			name: "AC-57 input carrying a parent segment",
			req: protocol.JobSubmitRequest{
				InputFiles:     []string{root + "/sub/../in.mp4"},
				DirectPath:     []string{filepath.Join(root, "out.mp4")},
				Args:           []string{"-i", placeholder, "out.mp4"},
				OutputFilename: filepath.Join(root, "out.mp4"),
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			beforeJobs := jobCount(t, h)
			beforeNames, beforeSentinel := snapshotSpace(t, root, sentinel)

			w := submitRequest(t, router, tc.req)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400; body %s", w.Code, w.Body.String())
			}
			var errResp protocol.ErrorResponse
			if err := json.Unmarshal(w.Body.Bytes(), &errResp); err != nil {
				t.Fatalf("decode error body: %v", err)
			}
			if errResp.Code != protocol.ErrCodeInvalidRequest {
				t.Errorf("code = %q, want invalid_request", errResp.Code)
			}
			if afterJobs := jobCount(t, h); afterJobs != beforeJobs {
				t.Errorf("job rows changed on rejection: %d -> %d", beforeJobs, afterJobs)
			}
			afterNames, afterSentinel := snapshotSpace(t, root, sentinel)
			if !slices.Equal(afterNames, beforeNames) {
				t.Errorf("directory entries changed on rejection: %v -> %v", beforeNames, afterNames)
			}
			if afterSentinel != beforeSentinel {
				t.Errorf("sentinel changed on rejection: %q -> %q", beforeSentinel, afterSentinel)
			}
		})
	}
}

// TestSubmitDirectRequest__undeclaredSpaceReturns400WithoutRow pins the
// no-root deployment: a pass-through request has no legal target and is
// refused before a job exists.
func TestSubmitDirectRequest__undeclaredSpaceReturns400WithoutRow(t *testing.T) {
	h, router, cleanup := setupTest(t)
	defer cleanup()
	registerTestWorker(t, router, []string{"libx264"})

	req := protocol.JobSubmitRequest{
		InputFiles:     []string{"/data/media/in.mp4"},
		DirectPath:     []string{"/data/media/out.mp4"},
		Args:           []string{"-i", "<INPUT_FILE>", "out.mp4"},
		OutputFilename: "/data/media/out.mp4",
	}
	w := submitRequest(t, router, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body %s", w.Code, w.Body.String())
	}
	var errResp protocol.ErrorResponse
	if err := json.Unmarshal(w.Body.Bytes(), &errResp); err != nil {
		t.Fatalf("decode error body: %v", err)
	}
	if errResp.Code != protocol.ErrCodeInvalidRequest {
		t.Errorf("code = %q, want invalid_request", errResp.Code)
	}
	if got := jobCount(t, h); got != 0 {
		t.Errorf("job rows = %d, want 0", got)
	}
}

func submitRequest(t *testing.T, router *chi.Mux, req protocol.JobSubmitRequest) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("marshal submit request: %v", err)
	}
	httpReq := httptest.NewRequest("POST", "/api/v1/jobs", bytes.NewReader(body))
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer test-token")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httpReq)
	return w
}

func jobCount(t *testing.T, h *handlers.Handler) int {
	t.Helper()
	jobs, err := h.GetDB().ListJobs(1000, 0)
	if err != nil {
		t.Fatalf("list jobs: %v", err)
	}
	return len(jobs)
}

// snapshotSpace captures the declared space's entry names and the sentinel
// content so a rejection can be compared against it afterwards.
func snapshotSpace(t *testing.T, root, sentinel string) ([]string, string) {
	t.Helper()
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatalf("read space %s: %v", root, err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	slices.Sort(names)
	content, err := os.ReadFile(sentinel)
	if err != nil {
		t.Fatalf("read sentinel: %v", err)
	}
	return names, string(content)
}
