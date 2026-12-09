package handlers_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/tsic404/rffmpeg/pkg/protocol"
)

// TestTenConcurrentSubmissions__eachAcceptedJobReachesCompleted pins AC-19:
// every accepted submission is traceable to its own job row and terminal
// result. Counting 200 responses is not enough — a lost job would still leave
// the status codes intact.
func TestTenConcurrentSubmissions__eachAcceptedJobReachesCompleted(t *testing.T) {
	h, router, cleanup := setupTestWithRateLimit(t, 10)
	defer cleanup()
	registerWorkerWithAuth(t, router, "worker-1", []string{"libx264"})
	fileID := uploadTestFile(t, router)

	const total = 10
	type result struct {
		code  int
		jobID string
		err   string
	}
	results := make(chan result, total)
	var wg sync.WaitGroup
	for range total {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w := submitJobWithAuth(t, router, fileID)
			var resp protocol.JobSubmitResponse
			_ = json.Unmarshal(w.Body.Bytes(), &resp)
			results <- result{code: w.Code, jobID: resp.JobID, err: w.Body.String()}
		}()
	}
	wg.Wait()
	close(results)

	seen := make(map[string]bool, total)
	for res := range results {
		if res.code != http.StatusOK {
			t.Fatalf("submission status = %d, want 200; body %s", res.code, res.err)
		}
		if res.jobID == "" {
			t.Fatalf("accepted submission returned no job id: %s", res.err)
		}
		if seen[res.jobID] {
			t.Fatalf("job id %s was returned by two submissions", res.jobID)
		}
		seen[res.jobID] = true
	}
	if len(seen) != total {
		t.Fatalf("distinct job ids = %d, want %d", len(seen), total)
	}

	// Each accepted request must own a job row, and each row must be able to
	// reach the terminal state with its own result.
	for jobID := range seen {
		job, err := h.GetDB().GetJob(jobID)
		if err != nil {
			t.Fatalf("job %s missing after acceptance: %v", jobID, err)
		}
		if job.Status != protocol.JobStatusPending {
			t.Errorf("job %s status = %s, want pending", jobID, job.Status)
		}
	}
	for jobID := range seen {
		if err := h.GetDB().AssignJobToWorker(jobID, "worker-1"); err != nil {
			t.Fatalf("assign %s: %v", jobID, err)
		}
		body, _ := json.Marshal(protocol.JobUpdateRequest{
			WorkerID: "worker-1",
			Status:   protocol.JobStatusCompleted,
			ExitCode: 0,
		})
		req := httptest.NewRequest("PATCH", "/api/v1/jobs/"+jobID, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer test-token")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("complete %s: status %d, body %s", jobID, w.Code, w.Body.String())
		}

		get := httptest.NewRequest("GET", "/api/v1/jobs/"+jobID, nil)
		get.Header.Set("Authorization", "Bearer test-token")
		getRec := httptest.NewRecorder()
		router.ServeHTTP(getRec, get)
		if getRec.Code != http.StatusOK {
			t.Fatalf("get %s: status %d, body %s", jobID, getRec.Code, getRec.Body.String())
		}
		var resp protocol.JobStatusResponse
		if err := json.Unmarshal(getRec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode job %s: %v", jobID, err)
		}
		if resp.Job.Status != protocol.JobStatusCompleted {
			t.Errorf("job %s status = %s, want completed", jobID, resp.Job.Status)
		}
	}
}
