package worker

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/tsic404/rffmpeg/pkg/protocol"
)

// specialID exercises every path position that used to embed an identifier
// raw: "/" would split the path into extra segments, "?" would start a query
// and "%" would poison the next escape. url.PathEscape must keep the request
// routed to the single identifier.
const specialID = "a/b c?d%e"

func escapedJobPath(id string) string {
	return "/api/v1/jobs/" + url.PathEscape(id)
}

// TestDownloadInputEscapesFileID verifies the file ID in the download URL is
// percent-encoded; an unescaped "/" or "?" would fetch the wrong resource or
// drop the query.
func TestDownloadInputEscapesFileID(t *testing.T) {
	var mu sync.Mutex
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotPath = r.URL.EscapedPath()
		mu.Unlock()
		_, _ = w.Write([]byte("payload"))
	}))
	defer srv.Close()

	client := NewClient(srv.URL, "test-worker", "")
	dest := filepath.Join(t.TempDir(), "in.bin")
	if err := client.DownloadInput(context.Background(), specialID, dest); err != nil {
		t.Fatalf("DownloadInput: %v", err)
	}
	body, err := os.ReadFile(dest)
	if err != nil {
		t.Fatalf("read downloaded file: %v", err)
	}
	if string(body) != "payload" {
		t.Fatalf("downloaded body = %q, want %q", string(body), "payload")
	}

	mu.Lock()
	defer mu.Unlock()
	want := "/api/v1/files/" + url.PathEscape(specialID)
	if gotPath != want {
		t.Fatalf("request path = %q, want %q", gotPath, want)
	}
}

// TestUpdateJobWithFailureEscapesJobID verifies the terminal-report PATCH
// encodes the job ID; an unescaped ID containing "/" would target a
// non-existent resource and the terminal status would never land.
func TestUpdateJobWithFailureEscapesJobID(t *testing.T) {
	var mu sync.Mutex
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotPath = r.URL.EscapedPath()
		mu.Unlock()
		_, _ = w.Write([]byte(`{"message":"ok"}`))
	}))
	defer srv.Close()

	client := NewClient(srv.URL, "test-worker", "")
	if err := client.UpdateJobWithFailure(specialID, protocol.JobStatusFailed, 1, "boom", false, "FFMPEG_ERROR", ""); err != nil {
		t.Fatalf("UpdateJobWithFailure: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if gotPath != escapedJobPath(specialID) {
		t.Fatalf("request path = %q, want %q", gotPath, escapedJobPath(specialID))
	}
}

// TestSendStderrChunkEscapesJobID verifies real-time stderr streaming encodes
// the job ID.
func TestSendStderrChunkEscapesJobID(t *testing.T) {
	var mu sync.Mutex
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotPath = r.URL.EscapedPath()
		mu.Unlock()
		_, _ = w.Write([]byte(`{"message":"ok"}`))
	}))
	defer srv.Close()

	client := NewClient(srv.URL, "test-worker", "")
	if err := client.SendStderrChunk(specialID, "stderr line"); err != nil {
		t.Fatalf("SendStderrChunk: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if gotPath != escapedJobPath(specialID) {
		t.Fatalf("request path = %q, want %q", gotPath, escapedJobPath(specialID))
	}
}

// TestSendStdoutChunkEscapesJobID verifies real-time stdout streaming encodes
// the job ID.
func TestSendStdoutChunkEscapesJobID(t *testing.T) {
	var mu sync.Mutex
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotPath = r.URL.EscapedPath()
		mu.Unlock()
		_, _ = w.Write([]byte(`{"message":"ok"}`))
	}))
	defer srv.Close()

	client := NewClient(srv.URL, "test-worker", "")
	if err := client.SendStdoutChunk(specialID, []byte("chunk")); err != nil {
		t.Fatalf("SendStdoutChunk: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if gotPath != escapedJobPath(specialID) {
		t.Fatalf("request path = %q, want %q", gotPath, escapedJobPath(specialID))
	}
}

// TestUploadOutputEscapesJobIDAndWorkerID verifies the multipart upload URL
// percent-encodes both the job ID in the path and the worker ID in the query.
func TestUploadOutputEscapesJobIDAndWorkerID(t *testing.T) {
	var mu sync.Mutex
	var gotPath, gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotPath = r.URL.EscapedPath()
		gotQuery = r.URL.RawQuery
		mu.Unlock()
		_, _ = w.Write([]byte(`{"message":"ok"}`))
	}))
	defer srv.Close()

	src := filepath.Join(t.TempDir(), "out.mp4")
	if err := os.WriteFile(src, []byte("data"), 0o644); err != nil {
		t.Fatalf("write upload source: %v", err)
	}

	client := NewClient(srv.URL, specialID, "")
	if err := client.UploadOutput(specialID, src); err != nil {
		t.Fatalf("UploadOutput: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	wantPath := "/api/v1/jobs/" + url.PathEscape(specialID) + "/output"
	if gotPath != wantPath {
		t.Fatalf("request path = %q, want %q", gotPath, wantPath)
	}
	wantQuery := "worker_id=" + url.QueryEscape(specialID)
	if gotQuery != wantQuery {
		t.Fatalf("request query = %q, want %q", gotQuery, wantQuery)
	}
}

// TestSendProgressEscapesJobID verifies the progress PATCH encodes the job ID.
func TestSendProgressEscapesJobID(t *testing.T) {
	var mu sync.Mutex
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotPath = r.URL.EscapedPath()
		mu.Unlock()
		_, _ = w.Write([]byte(`{"message":"ok"}`))
	}))
	defer srv.Close()

	client := NewClient(srv.URL, "test-worker", "")
	if err := client.SendProgress(context.Background(), specialID, 50, 10, 1, 2, 1.5); err != nil {
		t.Fatalf("SendProgress: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if gotPath != escapedJobPath(specialID) {
		t.Fatalf("request path = %q, want %q", gotPath, escapedJobPath(specialID))
	}
}

// TestGetJobEscapesJobID verifies the status poll encodes the job ID.
func TestGetJobEscapesJobID(t *testing.T) {
	var mu sync.Mutex
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotPath = r.URL.EscapedPath()
		mu.Unlock()
		_, _ = w.Write([]byte(`{"job":{"id":"a/b c?d%e","status":"running"}}`))
	}))
	defer srv.Close()

	client := NewClient(srv.URL, "test-worker", "")
	if _, err := client.GetJob(context.Background(), specialID); err != nil {
		t.Fatalf("GetJob: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if gotPath != escapedJobPath(specialID) {
		t.Fatalf("request path = %q, want %q", gotPath, escapedJobPath(specialID))
	}
}

// TestPullJobsEscapesWorkerID verifies the job pull encodes the worker ID.
func TestPullJobsEscapesWorkerID(t *testing.T) {
	var mu sync.Mutex
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotPath = r.URL.EscapedPath()
		mu.Unlock()
		_, _ = w.Write([]byte(`{"jobs":[]}`))
	}))
	defer srv.Close()

	client := NewClient(srv.URL, specialID, "")
	if _, err := client.PullJobs(); err != nil {
		t.Fatalf("PullJobs: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	want := "/api/v1/workers/" + url.PathEscape(specialID) + "/jobs"
	if gotPath != want {
		t.Fatalf("request path = %q, want %q", gotPath, want)
	}
}
