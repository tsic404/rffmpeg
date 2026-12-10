package handlers_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestMigrationTargets__unresolvedTargetOmitsOnlyTheTargetKeys pins AC-44's
// per-job target contract: each target always carries job_id and retry_count,
// and the target_worker_* keys exist only when the reassignment was resolved.
// Consumers judge by key presence, so an unresolved target must not carry an
// empty target_worker_id that reads as a worker named "".
func TestMigrationTargets__unresolvedTargetOmitsOnlyTheTargetKeys(t *testing.T) {
	h, router, cleanup := setupTest(t)
	defer cleanup()
	router.Get("/api/v1/migrations/{eventId}", h.GetMigrationEvent)

	hdb := h.GetDB()
	eventID := insertMigrationEventForTest(t, hdb, "worker-1", "w1", "heartbeat_timeout", 0, []string{"job-1", "job-2"})
	insertRedistributionsForTest(t, hdb, eventID, map[string]int{"job-1": 1, "job-2": 2})
	if err := hdb.RecordMigrationTarget("job-1", "worker-A", "gpu-A"); err != nil {
		t.Fatalf("record target job-1: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/migrations/"+eventID, nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}

	var resp struct {
		Event struct {
			Targets []map[string]json.RawMessage `json:"targets"`
		} `json:"event"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(resp.Event.Targets) != 2 {
		t.Fatalf("targets = %d, want 2", len(resp.Event.Targets))
	}

	byJob := make(map[string]map[string]json.RawMessage, len(resp.Event.Targets))
	for _, target := range resp.Event.Targets {
		var jobID string
		if err := json.Unmarshal(target["job_id"], &jobID); err != nil {
			t.Fatalf("target has no job_id: %v", err)
		}
		byJob[jobID] = target
	}

	resolved := byJob["job-1"]
	if resolved == nil {
		t.Fatal("job-1 target missing")
	}
	for _, key := range []string{"job_id", "retry_count", "target_worker_id", "target_worker_name"} {
		if _, ok := resolved[key]; !ok {
			t.Errorf("resolved target has no %s key: %v", key, resolved)
		}
	}
	var targetWorkerID string
	if err := json.Unmarshal(resolved["target_worker_id"], &targetWorkerID); err != nil || targetWorkerID != "worker-A" {
		t.Errorf("job-1 target_worker_id = %s, want worker-A", resolved["target_worker_id"])
	}

	unresolved := byJob["job-2"]
	if unresolved == nil {
		t.Fatal("job-2 target missing")
	}
	for _, key := range []string{"job_id", "retry_count"} {
		if _, ok := unresolved[key]; !ok {
			t.Errorf("unresolved target has no %s key: %v", key, unresolved)
		}
	}
	for _, key := range []string{"target_worker_id", "target_worker_name"} {
		if _, ok := unresolved[key]; ok {
			t.Errorf("unresolved target carries %s; the key must be absent: %v", key, unresolved)
		}
	}
	var retryCount int
	if err := json.Unmarshal(unresolved["retry_count"], &retryCount); err != nil || retryCount != 2 {
		t.Errorf("job-2 retry_count = %s, want the per-job count 2", unresolved["retry_count"])
	}
}
