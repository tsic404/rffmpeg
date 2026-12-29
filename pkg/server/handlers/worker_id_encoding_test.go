package handlers_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/tsic404/rffmpeg/pkg/worker"
)

// TestWorkerRoutesDecodeEscapedWorkerID drives the real chi route shape with
// IDs that need escaping. A worker ID is arbitrary text, so the client must
// escape it; chi routes the raw escaped path and hands back the encoded
// segment, which the handler has to decode before the database lookup.
func TestWorkerRoutesDecodeEscapedWorkerID(t *testing.T) {
	h, setupRouter, cleanup := setupTest(t)
	defer cleanup()

	routed := chi.NewRouter()
	routed.Route("/api/v1", func(r chi.Router) {
		r.Post("/workers/register", h.RegisterWorker)
		r.Get("/workers/{workerId}/jobs", h.PullWorkerJobs)
		r.Get("/workers/{workerId}", h.GetWorker)
	})

	ids := []string{"worker;east", "a/b c?d%e", "worker%41"}
	for _, id := range ids {
		t.Run(id, func(t *testing.T) {
			registerTestWorkerWithID(t, setupRouter, id, "worker-"+id, []string{"libx264"})

			srv := httptest.NewServer(routed)
			defer srv.Close()

			client := worker.NewClient(srv.URL, id, "test-token")
			jobs, err := client.PullJobs()
			if err != nil {
				t.Fatalf("PullJobs for registered ID %q: %v", id, err)
			}
			if jobs == nil {
				t.Fatalf("PullJobs returned nil list, want empty slice")
			}

			resp, err := http.Get(srv.URL + "/api/v1/workers/" + url.PathEscape(id))
			if err != nil {
				t.Fatalf("GetWorker request: %v", err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("GetWorker status = %d, want 200", resp.StatusCode)
			}
			var got struct {
				Worker struct {
					ID string `json:"id"`
				} `json:"worker"`
			}
			if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
				t.Fatalf("decode GetWorker response: %v", err)
			}
			if got.Worker.ID != id {
				t.Fatalf("GetWorker returned ID %q, want %q", got.Worker.ID, id)
			}
		})
	}
}
