package handlers

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/tsic404/rffmpeg/pkg/protocol"
	"github.com/tsic404/rffmpeg/pkg/server/db"
	"github.com/tsic404/rffmpeg/pkg/server/storage"
	"github.com/tsic404/rffmpeg/pkg/server/workerhealth"
)

func newUploadTestServer(t *testing.T) (*Handler, *chi.Mux, *db.Database) {
	t.Helper()

	database, err := db.New(":memory:")
	if err != nil {
		t.Fatalf("db.New: %v", err)
	}
	t.Cleanup(func() { database.Close() })

	store, err := storage.New(t.TempDir())
	if err != nil {
		t.Fatalf("storage.New: %v", err)
	}

	h := New(database, store, "test", workerhealth.NewWorkerStateTable(time.Second))
	h.SetAuthToken("test-token")

	r := chi.NewRouter()
	r.Post("/api/v1/upload", h.Upload)
	return h, r, database
}

func newUploadRequest(t *testing.T, filename string, content []byte, checksum string) *http.Request {
	t.Helper()

	body := &bytes.Buffer{}
	writer := multipart.NewWriter(body)
	part, err := writer.CreateFormFile("file", filename)
	if err != nil {
		t.Fatalf("CreateFormFile: %v", err)
	}
	if _, err := part.Write(content); err != nil {
		t.Fatalf("write file part: %v", err)
	}
	if checksum != "" {
		if err := writer.WriteField("checksum", checksum); err != nil {
			t.Fatalf("write checksum field: %v", err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close multipart writer: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/upload", body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set("Authorization", "Bearer test-token")
	return req
}

// A client-supplied whole-file checksum that disagrees with the stored bytes
// must be rejected before any file record exists; the returned id is the
// content hash and would otherwise name a file the caller did not verify.
func TestUploadRejectsMismatchedChecksum(t *testing.T) {
	_, router, database := newUploadTestServer(t)

	content := []byte("video bytes for checksum test")
	sum := sha256.Sum256(content)
	actual := hex.EncodeToString(sum[:])
	wrong := strings.Repeat("0", len(actual))
	if wrong == actual {
		t.Fatal("test fixture checksum must differ from the content hash")
	}

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, newUploadRequest(t, "clip.mp4", content, wrong))

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (body: %s)", rec.Code, rec.Body.String())
	}
	var resp protocol.ErrorResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if resp.Code != protocol.ErrCodeInvalidRequest {
		t.Errorf("code = %q, want %q", resp.Code, protocol.ErrCodeInvalidRequest)
	}

	var count int
	if err := database.GetDB().QueryRow(`SELECT COUNT(*) FROM files`).Scan(&count); err != nil {
		t.Fatalf("count files: %v", err)
	}
	if count != 0 {
		t.Errorf("file records created for a rejected upload: %d", count)
	}
}

func TestUploadAcceptsMatchingChecksum(t *testing.T) {
	_, router, database := newUploadTestServer(t)

	content := []byte("video bytes for checksum test")
	sum := sha256.Sum256(content)
	actual := hex.EncodeToString(sum[:])

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, newUploadRequest(t, "clip.mp4", content, strings.ToUpper(actual)))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body: %s)", rec.Code, rec.Body.String())
	}
	var resp protocol.UploadResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if resp.FileID != actual {
		t.Errorf("file id = %q, want %q", resp.FileID, actual)
	}

	var count int
	if err := database.GetDB().QueryRow(`SELECT COUNT(*) FROM files`).Scan(&count); err != nil {
		t.Fatalf("count files: %v", err)
	}
	if count != 1 {
		t.Errorf("file records = %d, want 1", count)
	}
}
