package client_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/tsic404/rffmpeg/pkg/cli/client"
)

func TestCapabilitiesEscapePathSegments(t *testing.T) {
	var gotURIs []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotURIs = append(gotURIs, r.RequestURI)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/workers/w/1 x?y":
			_, _ = w.Write([]byte(`{"worker":{"id":"w/1 x?y","status":"online"}}`))
		case "/api/v1/encoders/enc/1 x/workers":
			_, _ = w.Write([]byte(`{"workers":[{"id":"worker-1"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := client.New(srv.URL, "token")

	worker, err := c.GetWorker("w/1 x?y")
	if err != nil {
		t.Fatalf("GetWorker: %v", err)
	}
	if worker.ID != "w/1 x?y" {
		t.Fatalf("GetWorker id = %q, want %q", worker.ID, "w/1 x?y")
	}
	workers, err := c.ListWorkersByEncoder("enc/1 x")
	if err != nil {
		t.Fatalf("ListWorkersByEncoder: %v", err)
	}
	if len(workers) != 1 || workers[0].ID != "worker-1" {
		t.Fatalf("ListWorkersByEncoder = %+v, want one worker-1", workers)
	}
	if len(gotURIs) != 2 {
		t.Fatalf("server received %d requests, want 2: %v", len(gotURIs), gotURIs)
	}
	if gotURIs[0] != "/api/v1/workers/w%2F1%20x%3Fy" {
		t.Errorf("GetWorker request URI = %q, want escaped worker ID", gotURIs[0])
	}
	if gotURIs[1] != "/api/v1/encoders/enc%2F1%20x/workers" {
		t.Errorf("ListWorkersByEncoder request URI = %q, want escaped encoder name", gotURIs[1])
	}
}
