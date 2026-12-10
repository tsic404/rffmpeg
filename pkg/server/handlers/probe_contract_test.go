package handlers_test

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/tsic404/rffmpeg/pkg/protocol"
	"github.com/tsic404/rffmpeg/pkg/server/db"
	"github.com/tsic404/rffmpeg/pkg/server/handlers"
)

// waitForProbeJob returns the probe job the handler created, waiting until the
// row is visible. The handler blocks until the job reaches a terminal state, so
// the test must complete the job from the side.
func waitForProbeJob(t *testing.T, h *handlers.Handler) *db.Job {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		jobs, err := h.GetDB().GetJobsByStatus(protocol.JobStatusPending, 10)
		if err != nil {
			t.Fatalf("list pending jobs: %v", err)
		}
		if len(jobs) > 0 {
			return jobs[0]
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("probe handler did not create a pending job")
	return nil
}

// uploadProbeResult stores the ffprobe output the worker would report for a
// probe job.
func uploadProbeResult(t *testing.T, router *chi.Mux, jobID, workerID, result string) {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	part, err := mw.CreateFormFile("file", "probe_result.json")
	if err != nil {
		t.Fatalf("create form file: %v", err)
	}
	if _, err := part.Write([]byte(result)); err != nil {
		t.Fatalf("write probe result: %v", err)
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("close multipart writer: %v", err)
	}

	req := httptest.NewRequest("POST", "/api/v1/jobs/"+jobID+"/output?worker_id="+workerID, &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Authorization", "Bearer test-token")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("upload probe output: status %d, body %s", w.Code, w.Body.String())
	}
}

// reportJobTerminal reports the terminal status the worker would send.
func reportJobTerminal(t *testing.T, router *chi.Mux, jobID, workerID string, status protocol.JobStatus, exitCode int, errMsg string) {
	t.Helper()
	body, err := json.Marshal(protocol.JobUpdateRequest{
		WorkerID: workerID,
		Status:   status,
		ExitCode: exitCode,
		Error:    errMsg,
	})
	if err != nil {
		t.Fatalf("marshal terminal update: %v", err)
	}
	req := httptest.NewRequest("PATCH", "/api/v1/jobs/"+jobID, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer test-token")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("terminal update: status %d, body %s", w.Code, w.Body.String())
	}
}

// TestProbeResponse__injectsRffmpegMetadataAndKeepsStreams pins AC-38: a probe
// that completes synchronously returns the worker's ffprobe result untouched
// plus the _rffmpeg block (shared encoder list, suggestion, live workers), and
// the HTTP answer is only written after the job reached its terminal state.
func TestProbeResponse__injectsRffmpegMetadataAndKeepsStreams(t *testing.T) {
	h, router, cleanup := setupTest(t)
	defer cleanup()
	h.SetHeartbeatTimeout(90 * time.Second)
	registerTestWorker(t, router, []string{"libx264", "h264_nvenc"})
	fileID := uploadTestFile(t, router)

	probeBody, _ := json.Marshal(protocol.ProbeRequest{Input: fileID})
	req := httptest.NewRequest("POST", "/api/v1/probe", bytes.NewReader(probeBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer test-token")
	w := httptest.NewRecorder()

	done := make(chan struct{})
	go func() {
		router.ServeHTTP(w, req)
		close(done)
	}()

	job := waitForProbeJob(t, h)
	if err := h.GetDB().AssignJobToWorker(job.ID, "test-worker-1"); err != nil {
		t.Fatalf("assign probe job: %v", err)
	}

	const probeResult = `{"format":{"format_name":"mov,mp4,m4a,3gp,3g2,mj2","duration":"12.500000"},"streams":[{"codec_type":"video","codec_name":"h264","width":1920,"height":1080}]}`
	uploadProbeResult(t, router, job.ID, "test-worker-1", probeResult)

	// The output is complete but the job is not terminal yet: the handler must
	// not have written its answer.
	select {
	case <-done:
		t.Fatal("probe handler returned before the job reached a terminal state")
	case <-time.After(150 * time.Millisecond):
	}

	reportJobTerminal(t, router, job.ID, "test-worker-1", protocol.JobStatusCompleted, 0, "")

	// A notifier-driven wait returns well inside the old one-poll interval;
	// the guard only prevents a hung test.
	select {
	case <-done:
	case <-time.After(1 * time.Second):
		t.Fatal("probe handler did not return after the job reached a terminal state")
	}

	if w.Code != http.StatusOK {
		t.Fatalf("probe status = %d, want 200; body %s", w.Code, w.Body.String())
	}

	var resp struct {
		Format  map[string]any   `json:"format"`
		Streams []map[string]any `json:"streams"`
	}
	raw := struct {
		Rffmpeg *protocol.RffmpegMeta `json:"_rffmpeg"`
	}{}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode probe response: %v; body %s", err, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode _rffmpeg block: %v", err)
	}

	var want struct {
		Format  map[string]any   `json:"format"`
		Streams []map[string]any `json:"streams"`
	}
	if err := json.Unmarshal([]byte(probeResult), &want); err != nil {
		t.Fatalf("decode fixture: %v", err)
	}
	if !reflect.DeepEqual(resp.Format, want.Format) {
		t.Errorf("format = %v, want the worker's complete object %v", resp.Format, want.Format)
	}
	if !reflect.DeepEqual(resp.Streams, want.Streams) {
		t.Errorf("streams = %v, want the worker's complete array %v", resp.Streams, want.Streams)
	}

	meta := raw.Rffmpeg
	if meta == nil {
		t.Fatalf("response has no _rffmpeg block: %s", w.Body.String())
	}
	if len(meta.WorkerEncoders) != 2 || meta.WorkerEncoders[0] != "libx264" || meta.WorkerEncoders[1] != "h264_nvenc" {
		t.Errorf("worker_encoders = %v, want [libx264 h264_nvenc]", meta.WorkerEncoders)
	}
	if len(meta.WorkerEncoderOverrides) != 0 {
		t.Errorf("worker_encoder_overrides = %v, want none for a single worker", meta.WorkerEncoderOverrides)
	}
	if meta.Suggestion == nil {
		t.Fatalf("_rffmpeg.suggestion is missing")
	}
	if meta.Suggestion.RecommendedEncoder != "h264_nvenc" {
		t.Errorf("suggestion.recommended_encoder = %q, want h264_nvenc", meta.Suggestion.RecommendedEncoder)
	}
	if meta.Suggestion.Reason == "" {
		t.Error("suggestion.reason is empty")
	}
	if len(meta.Workers) != 1 || meta.Workers[0].ID != "test-worker-1" {
		t.Fatalf("workers = %+v, want the live worker", meta.Workers)
	}
	if meta.Workers[0].Name != "test-worker" {
		t.Errorf("workers[0].name = %q, want test-worker", meta.Workers[0].Name)
	}
}

// TestProbeFailure__reportsProbeFailedAndKeepsOneFailedRow pins the failure
// branch of AC-39 / AC-50: a probe whose worker-side input cannot be read is
// answered with 500 probe_failed carrying the worker's message, and the job
// list keeps exactly the one failed probe row instead of hiding it.
func TestProbeFailure__reportsProbeFailedAndKeepsOneFailedRow(t *testing.T) {
	h, router, cleanup := setupTest(t)
	defer cleanup()
	h.SetHeartbeatTimeout(90 * time.Second)
	registerTestWorker(t, router, []string{"libx264"})

	root := t.TempDir()
	h.SetSharedFSRoots(root)
	missing := filepath.Join(root, "missing.mp4")

	probeBody, _ := json.Marshal(protocol.ProbeRequest{Input: missing})
	req := httptest.NewRequest("POST", "/api/v1/probe", bytes.NewReader(probeBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer test-token")
	w := httptest.NewRecorder()

	done := make(chan struct{})
	go func() {
		router.ServeHTTP(w, req)
		close(done)
	}()

	job := waitForProbeJob(t, h)
	if err := h.GetDB().AssignJobToWorker(job.ID, "test-worker-1"); err != nil {
		t.Fatalf("assign probe job: %v", err)
	}
	const workerErr = "No such file or directory"
	reportJobTerminal(t, router, job.ID, "test-worker-1", protocol.JobStatusFailed, 1, workerErr)

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("probe handler did not return after the job failed")
	}

	if w.Code != http.StatusInternalServerError {
		t.Fatalf("probe status = %d, want 500; body %s", w.Code, w.Body.String())
	}
	var probeResp protocol.ProbeResponse
	if err := json.Unmarshal(w.Body.Bytes(), &probeResp); err != nil {
		t.Fatalf("decode probe body: %v", err)
	}
	if probeResp.Error != "probe_failed" {
		t.Errorf("probe error = %q, want probe_failed", probeResp.Error)
	}
	if !bytes.Contains([]byte(probeResp.Message), []byte(workerErr)) {
		t.Errorf("error message = %q, want the worker's failure text", probeResp.Message)
	}

	jobs, err := h.GetDB().ListJobs(10, 0)
	if err != nil {
		t.Fatalf("list jobs: %v", err)
	}
	if len(jobs) != 1 || jobs[0].ID != job.ID {
		t.Fatalf("jobs = %d, want the one probe job %s", len(jobs), job.ID)
	}
	if jobs[0].Status != protocol.JobStatusFailed {
		t.Errorf("probe job status = %s, want failed", jobs[0].Status)
	}
}

// TestProbeInvalidInput__returns400WithoutCreatingJobRow pins the submission
// side of AC-50: every input shape outside the closed taxonomy is refused as
// invalid_request before a job row exists.
func TestProbeInvalidInput__returns400WithoutCreatingJobRow(t *testing.T) {
	h, router, cleanup := setupTest(t)
	defer cleanup()
	root := t.TempDir()
	h.SetSharedFSRoots(root)

	for _, input := range []string{
		"media/in.mp4",
		"/data/media/in.mp4",
		"rtmp://example.test/live",
		"file:///etc/passwd",
		"http:///etc/passwd",
		root + "/sub/../media.mp4",
	} {
		before, err := h.GetDB().ListJobs(100, 0)
		if err != nil {
			t.Fatalf("list jobs before %q: %v", input, err)
		}

		body, _ := json.Marshal(protocol.ProbeRequest{Input: input})
		req := httptest.NewRequest("POST", "/api/v1/probe", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer test-token")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		if w.Code != http.StatusBadRequest {
			t.Errorf("probe %q status = %d, want 400; body %s", input, w.Code, w.Body.String())
			continue
		}
		var errResp protocol.ErrorResponse
		if err := json.Unmarshal(w.Body.Bytes(), &errResp); err != nil {
			t.Errorf("probe %q error body: %v", input, err)
			continue
		}
		if errResp.Code != protocol.ErrCodeInvalidRequest {
			t.Errorf("probe %q code = %q, want invalid_request", input, errResp.Code)
		}

		after, err := h.GetDB().ListJobs(100, 0)
		if err != nil {
			t.Fatalf("list jobs after %q: %v", input, err)
		}
		if len(after) != len(before) {
			t.Errorf("probe %q created a job row: %d -> %d", input, len(before), len(after))
		}
	}
}

// TestProbeNoLiveWorker__returns503WithoutJobRow pins the server side of
// AC-39: a valid probe against a workerless cluster is answered with 503
// worker_unavailable and the probe endpoint itself creates no job row.
func TestProbeNoLiveWorker__returns503WithoutJobRow(t *testing.T) {
	h, router, cleanup := setupTest(t)
	defer cleanup()
	fileID := uploadTestFile(t, router)

	body, _ := json.Marshal(protocol.ProbeRequest{Input: fileID})
	req := httptest.NewRequest("POST", "/api/v1/probe", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer test-token")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("probe status = %d, want 503; body %s", w.Code, w.Body.String())
	}
	var errResp protocol.ErrorResponse
	if err := json.Unmarshal(w.Body.Bytes(), &errResp); err != nil {
		t.Fatalf("decode error body: %v", err)
	}
	if errResp.Code != protocol.ErrCodeWorkerUnavailable {
		t.Errorf("code = %q, want worker_unavailable", errResp.Code)
	}
	jobs, err := h.GetDB().ListJobs(100, 0)
	if err != nil {
		t.Fatalf("list jobs: %v", err)
	}
	if len(jobs) != 0 {
		t.Errorf("probe created %d job row(s) on the workerless rejection", len(jobs))
	}
}
