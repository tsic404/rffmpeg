package handlers_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/tsic404/rffmpeg/pkg/protocol"
)

// TestWorkerHealth__emitsEveryFixedKeyAndTopLevelLastHeartbeat pins AC-41: the
// heartbeat panel contract has a fixed key set (a legitimate zero is emitted,
// not omitted), only active_jobs may be absent, and last_heartbeat sits on the
// worker object itself.
func TestWorkerHealth__emitsEveryFixedKeyAndTopLevelLastHeartbeat(t *testing.T) {
	_, router, cleanup := setupTest(t)
	defer cleanup()
	registerTestWorker(t, router, []string{"libx264"})

	listed := listWorkersRaw(t, router)
	if len(listed) != 1 {
		t.Fatalf("workers = %d, want 1", len(listed))
	}
	worker := listed[0]

	if _, ok := worker["last_heartbeat"]; !ok {
		t.Errorf("worker object has no last_heartbeat key: %v", rawKeys(worker))
	}

	var health map[string]json.RawMessage
	if err := json.Unmarshal(worker["health"], &health); err != nil {
		t.Fatalf("decode health: %v", err)
	}
	want := []string{
		"completed_jobs",
		"ewma_jobs_per_sec",
		"gpu_mem_used_mb",
		"gpu_metrics_valid",
		"gpu_util_percent",
		"jobs_per_sec",
		"last_seen",
		"status",
	}
	if got := rawKeys(health); !slices.Equal(got, want) {
		t.Fatalf("health keys = %v, want %v (only active_jobs may be absent)", got, want)
	}
	for _, key := range []string{"gpu_util_percent", "jobs_per_sec", "ewma_jobs_per_sec", "completed_jobs"} {
		if string(health[key]) != "0" {
			t.Errorf("health[%s] = %s, want the zero value emitted", key, health[key])
		}
	}

	// An active-job list is the one optional key: present once a heartbeat
	// reports jobs, carrying the reported job ids.
	hb, _ := json.Marshal(protocol.WorkerHeartbeatRequest{
		WorkerID:   "test-worker-1",
		Status:     protocol.WorkerStatusBusy,
		ActiveJobs: []string{"job-1"},
	})
	req := httptest.NewRequest("POST", "/api/v1/workers/heartbeat", bytes.NewReader(hb))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer test-token")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("heartbeat status = %d, body %s", rec.Code, rec.Body.String())
	}

	worker = listWorkersRaw(t, router)[0]
	if _, ok := worker["last_heartbeat"]; !ok {
		t.Errorf("active worker object has no last_heartbeat key: %v", rawKeys(worker))
	}
	// Decode into a fresh map: reusing the previous one would let keys that
	// are missing from this response survive from the earlier state.
	var activeHealth map[string]json.RawMessage
	if err := json.Unmarshal(worker["health"], &activeHealth); err != nil {
		t.Fatalf("decode health after heartbeat: %v", err)
	}
	var active []string
	if err := json.Unmarshal(activeHealth["active_jobs"], &active); err != nil {
		t.Fatalf("active_jobs = %s, want the reported list", activeHealth["active_jobs"])
	}
	if !slices.Equal(active, []string{"job-1"}) {
		t.Errorf("active_jobs = %v, want [job-1]", active)
	}
	wantActive := append(append([]string{}, want...), "active_jobs")
	slices.Sort(wantActive)
	if got := rawKeys(activeHealth); !slices.Equal(got, wantActive) {
		t.Errorf("active health keys = %v, want %v", got, wantActive)
	}
}

// listWorkersRaw returns every worker object as raw JSON so key presence can be
// judged without the response struct hiding an absent key.
func listWorkersRaw(t *testing.T, router http.Handler) []map[string]json.RawMessage {
	t.Helper()
	req := httptest.NewRequest("GET", "/api/v1/workers", nil)
	req.Header.Set("Authorization", "Bearer test-token")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("list workers status = %d, body %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Workers []map[string]json.RawMessage `json:"workers"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode workers: %v", err)
	}
	return resp.Workers
}

func rawKeys(m map[string]json.RawMessage) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}
