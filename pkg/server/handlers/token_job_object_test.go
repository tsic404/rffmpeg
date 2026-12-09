package handlers_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tsic404/rffmpeg/pkg/protocol"
)

// TestSubmitJob__persistedJobObjectCarriesNoToken pins AC-28's job-object side:
// with the token required for submission, neither the persisted job row nor the
// API representation of that job carries the credential.
func TestSubmitJob__persistedJobObjectCarriesNoToken(t *testing.T) {
	const token = "test-token"
	h, router, cleanup := setupTest(t)
	defer cleanup()
	registerTestWorker(t, router, []string{"libx264"})
	fileID := uploadTestFile(t, router)

	body, _ := json.Marshal(protocol.JobSubmitRequest{
		InputFiles:     []string{fileID},
		Args:           []string{"-i", "<INPUT_FILE>", "-c:v", "libx264", "out.mp4"},
		OutputFilename: "out.mp4",
	})
	req := httptest.NewRequest("POST", "/api/v1/jobs", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("submit status = %d, want 200; body %s", w.Code, w.Body.String())
	}
	var submitResp protocol.JobSubmitResponse
	if err := json.Unmarshal(w.Body.Bytes(), &submitResp); err != nil {
		t.Fatalf("decode submit response: %v", err)
	}
	if submitResp.JobID == "" {
		t.Fatal("submit response carries no job id")
	}

	job, err := h.GetDB().GetJob(submitResp.JobID)
	if err != nil {
		t.Fatalf("get job: %v", err)
	}
	if rendered := strings.Join([]string{
		job.InputFiles, job.Args, job.OutputFilename, job.OutputFiles,
		job.DirectPaths, job.FailureType, job.FailureDetails, job.Error.String,
	}, "\x00"); strings.Contains(rendered, token) {
		t.Errorf("persisted job row carries the token: %q", rendered)
	}

	get := httptest.NewRequest("GET", "/api/v1/jobs/"+submitResp.JobID, nil)
	get.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, get)
	if rec.Code != http.StatusOK {
		t.Fatalf("get job status = %d, body %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), token) {
		t.Errorf("job API body carries the token: %s", rec.Body.String())
	}
}
