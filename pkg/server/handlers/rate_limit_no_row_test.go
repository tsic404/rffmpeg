package handlers_test

import (
	"net/http"
	"testing"
)

// TestRateLimitedSubmit__createsNoJobRow pins AC-29's side effect: the request
// over the limit is rejected before a job row exists, so a throttled
// submission can never sit in the queue.
func TestRateLimitedSubmit__createsNoJobRow(t *testing.T) {
	h, router, cleanup := setupTestWithRateLimit(t, 1)
	defer cleanup()
	registerWorkerWithAuth(t, router, "worker-1", []string{"libx264"})
	fileID := uploadTestFile(t, router)

	if w := submitJobWithAuth(t, router, fileID); w.Code != http.StatusOK {
		t.Fatalf("first submit status = %d, want 200; body %s", w.Code, w.Body.String())
	}
	before := jobCount(t, h)
	if w := submitJobWithAuth(t, router, fileID); w.Code != http.StatusTooManyRequests {
		t.Fatalf("second submit status = %d, want 429; body %s", w.Code, w.Body.String())
	}
	if after := jobCount(t, h); after != before {
		t.Errorf("rate-limited submit created a job row: %d -> %d", before, after)
	}
}
