package handlers_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tsic404/rffmpeg/pkg/protocol"
	"github.com/tsic404/rffmpeg/pkg/server/db"
	"github.com/tsic404/rffmpeg/pkg/server/handlers"
	"github.com/tsic404/rffmpeg/pkg/server/storage"
	"github.com/tsic404/rffmpeg/pkg/server/workerhealth"
)

func TestProbeInputFileRefreshesTTL(t *testing.T) {
	dir := t.TempDir()
	store, err := storage.New(dir)
	if err != nil {
		t.Fatalf("storage.New: %v", err)
	}
	database, err := db.New(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("db.New: %v", err)
	}
	defer database.Close()
	h := handlers.New(database, store, "test", workerhealth.NewWorkerStateTable(30*time.Second))

	_, _, fileID, err := store.SaveFileByContent(strings.NewReader("probe input"))
	if err != nil {
		t.Fatalf("SaveFileByContent: %v", err)
	}
	stale := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(store.GetFilePath(fileID), stale, stale); err != nil {
		t.Fatalf("backdate input: %v", err)
	}

	body, _ := json.Marshal(protocol.ProbeRequest{Input: fileID})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/probe", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	h.Probe(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("probe with no workers = %d, want 503; body=%s", rec.Code, rec.Body.String())
	}

	removed, err := store.CleanupExpiredInputFiles(time.Now().Add(-24*time.Hour), nil)
	if err != nil {
		t.Fatalf("CleanupExpiredInputFiles: %v", err)
	}
	if removed != 0 || !store.FileExists(fileID) {
		t.Fatalf("cleanup removed %d file(s); input %s must survive because probe refreshed its TTL", removed, fileID)
	}
}

func TestProbeMissingInputFileReturnsNotFound(t *testing.T) {
	dir := t.TempDir()
	store, err := storage.New(dir)
	if err != nil {
		t.Fatalf("storage.New: %v", err)
	}
	database, err := db.New(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("db.New: %v", err)
	}
	defer database.Close()
	h := handlers.New(database, store, "test", workerhealth.NewWorkerStateTable(30*time.Second))

	missing := strings.Repeat("a", 64)
	body, _ := json.Marshal(protocol.ProbeRequest{Input: missing})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/probe", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	h.Probe(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("probe missing input = %d, want 400; body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), string(protocol.ErrCodeNotFound)) {
		t.Fatalf("probe missing input body = %s, want %q", rec.Body.String(), protocol.ErrCodeNotFound)
	}
}
