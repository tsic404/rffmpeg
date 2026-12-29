package handlers_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tsic404/rffmpeg/pkg/protocol"
)

/*
 * A failing writer simulates the client dropping the download after the
 * response headers have been committed, when the handler can only log the
 * stream error.
 */
type failingResponseWriter struct {
	header http.Header
}

func (w *failingResponseWriter) Header() http.Header {
	if w.header == nil {
		w.header = make(http.Header)
	}
	return w.header
}

func (w *failingResponseWriter) Write([]byte) (int, error) {
	return 0, errors.New("broken pipe")
}

func (w *failingResponseWriter) WriteHeader(int) {}

func TestDownloadOutputLogsStreamError(t *testing.T) {
	_, router, cleanup := setupTest(t)
	defer cleanup()

	jobID := submitTestJob(t, router)
	claimTestJob(t, router)
	if rec := uploadOutputPayload(t, router, jobID, 1); rec.Code != http.StatusOK {
		t.Fatalf("upload output = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/jobs/"+jobID, nil)
	req.Header.Set("Authorization", "Bearer test-token")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	var status protocol.JobStatusResponse
	if err := json.NewDecoder(rec.Body).Decode(&status); err != nil {
		t.Fatalf("decode job: %v", err)
	}
	if len(status.Job.OutputFiles) == 0 {
		t.Fatal("job has no output files")
	}
	fileID := status.Job.OutputFiles[0]

	var logBuf bytes.Buffer
	oldWriter := log.Writer()
	log.SetOutput(&logBuf)
	defer log.SetOutput(oldWriter)

	downloadReq := httptest.NewRequest(http.MethodGet, "/api/v1/output/"+fileID, nil)
	downloadReq.Header.Set("Authorization", "Bearer test-token")
	router.ServeHTTP(&failingResponseWriter{}, downloadReq)

	if output := logBuf.String(); !strings.Contains(output, "Failed to stream output file "+fileID) || !strings.Contains(output, "broken pipe") {
		t.Fatalf("log = %q, want output stream error for %s", output, fileID)
	}
}

func TestDownloadFileLogsStreamError(t *testing.T) {
	h, router, cleanup := setupTest(t)
	defer cleanup()
	router.Get("/api/v1/files/{fileId}", h.DownloadFile)

	fileID := uploadTestFile(t, router)

	var logBuf bytes.Buffer
	oldWriter := log.Writer()
	log.SetOutput(&logBuf)
	defer log.SetOutput(oldWriter)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/files/"+fileID, nil)
	req.Header.Set("Authorization", "Bearer test-token")
	router.ServeHTTP(&failingResponseWriter{}, req)

	if output := logBuf.String(); !strings.Contains(output, "Failed to stream input file "+fileID) || !strings.Contains(output, "broken pipe") {
		t.Fatalf("log = %q, want input stream error for %s", output, fileID)
	}
}
