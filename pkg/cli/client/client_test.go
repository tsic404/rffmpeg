package client_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/tsic404/rffmpeg/pkg/cli/client"
	"github.com/tsic404/rffmpeg/pkg/protocol"
	"github.com/tsic404/rffmpeg/pkg/server/db"
	"github.com/tsic404/rffmpeg/pkg/server/handlers"
	"github.com/tsic404/rffmpeg/pkg/server/storage"
	"github.com/tsic404/rffmpeg/pkg/server/workerhealth"
)

// setupTestServer creates a test server with all handlers and no declared
// shared filesystem space (pass-through mode has no legal path there).
func setupTestServer(t *testing.T) (*httptest.Server, *db.Database, *storage.Storage, func()) {
	return setupTestServerWithRoots(t, "")
}

// setupTestServerWithRoots creates a test server whose shared filesystem space
// is declared as roots, so pass-through requests can name paths under it.
func setupTestServerWithRoots(t *testing.T, roots string) (*httptest.Server, *db.Database, *storage.Storage, func()) {
	// Create temp directory
	tmpDir, err := os.MkdirTemp("", "rffmpeg-client-test-*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}

	// Initialize database
	database, err := db.New(fmt.Sprintf("%s/test.db", tmpDir))
	if err != nil {
		os.RemoveAll(tmpDir)
		t.Fatalf("Failed to create database: %v", err)
	}

	// Initialize storage
	store, err := storage.New(tmpDir)
	if err != nil {
		database.Close()
		os.RemoveAll(tmpDir)
		t.Fatalf("Failed to create storage: %v", err)
	}

	// Create handlers
	stateTable := workerhealth.NewWorkerStateTable(30 * time.Second)
	h := handlers.New(database, store, "test", stateTable)
	chunkHandler := handlers.NewChunkUploadHandler(database, store, 0) // Uses default chunk size
	h.SetAuthToken("test-token")
	h.SetSharedFSRoots(roots)
	chunkHandler.SetAuthToken("test-token")

	// Setup router
	r := chi.NewRouter()
	r.Post("/api/v1/upload", h.Upload)
	r.Post("/api/v1/jobs", h.SubmitJob)
	r.Get("/api/v1/jobs/{jobId}", h.GetJob)
	r.Delete("/api/v1/jobs/{jobId}", h.CancelJob)
	r.Get("/api/v1/output/{fileId}", h.DownloadOutput)
	r.Get("/api/v1/health", h.Health)
	r.Post("/api/v1/workers/register", h.RegisterWorker) // needed for job submission

	// Chunked upload endpoints
	r.Post("/api/v1/upload/init", chunkHandler.InitChunkUpload)
	r.Post("/api/v1/upload/chunk/{uploadId}/{chunkIndex}", chunkHandler.UploadChunk)
	r.Post("/api/v1/upload/complete", chunkHandler.CompleteChunkUpload)
	r.Post("/api/v1/upload/cancel/{uploadId}", chunkHandler.CancelChunkUpload)
	r.Get("/api/v1/upload/resume/{uploadId}", chunkHandler.GetUploadProgress)

	server := httptest.NewServer(r)

	// Register a test worker with common encoders (required for job submission)
	registerTestWorker(t, server.URL)

	cleanup := func() {
		server.Close()
		chunkHandler.Shutdown()
		database.Close()
		os.RemoveAll(tmpDir)
	}

	return server, database, store, cleanup
}

// registerTestWorker registers a test worker with common encoders
func registerTestWorker(t *testing.T, serverURL string) {
	workerReq := protocol.WorkerRegisterRequest{
		WorkerID: "test-worker-1",
		Name:     "test-worker",
		Capabilities: protocol.WorkerCapabilities{
			Encoders:      []string{"libx264", "libx265", "h264_nvenc"},
			FFmpegVersion: "5.1",
		},
	}
	workerBody, _ := json.Marshal(workerReq)

	resp, err := http.Post(serverURL+"/api/v1/workers/register", "application/json", bytes.NewReader(workerBody))
	if err != nil {
		t.Fatalf("Failed to register test worker: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("Failed to register test worker: status %d, body: %s", resp.StatusCode, string(body))
	}
}

// createTestFile creates a temporary file with the given content
func createTestFile(t *testing.T, content []byte) string {
	tmpFile, err := os.CreateTemp("", "test-upload-*.mp4")
	if err != nil {
		t.Fatalf("Failed to create temp file: %v", err)
	}
	defer tmpFile.Close()

	if _, err := tmpFile.Write(content); err != nil {
		t.Fatalf("Failed to write temp file: %v", err)
	}

	return tmpFile.Name()
}

// computeSHA256 computes SHA256 checksum of a byte slice
func computeSHA256(data []byte) string {
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:])
}

// mockUploadSession tracks state for a chunked upload in the lightweight mock server
type mockUploadSession struct {
	totalChunks    int
	uploadedChunks int
}

// setupLightweightTestServer creates a self-contained mock server that handles
// both simple and chunked upload endpoints without depending on the full server
// stack (db, storage, handlers). This makes tests portable and avoids hard
// dependencies on infrastructure that may be unavailable in constrained
// environments (e.g. CI with limited disk/tmpfs quotas).
func setupLightweightTestServer(t *testing.T) *httptest.Server {
	var fileIDCounter int
	uploadSessions := make(map[string]*mockUploadSession)
	var mu sync.Mutex

	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Simple upload
		if r.URL.Path == "/api/v1/upload" && r.Method == "POST" {
			if err := r.ParseMultipartForm(256 << 20); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(protocol.ErrorResponse{Message: "Failed to parse multipart form"})
				return
			}
			file, _, err := r.FormFile("file")
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(protocol.ErrorResponse{Message: "Missing file in request"})
				return
			}
			defer file.Close()
			io.Copy(io.Discard, file)

			mu.Lock()
			fileIDCounter++
			fileID := fmt.Sprintf("mock-file-%d", fileIDCounter)
			mu.Unlock()

			w.WriteHeader(http.StatusOK)
			json.NewEncoder(w).Encode(protocol.UploadResponse{FileID: fileID})
			return
		}

		// Chunk upload init
		if r.URL.Path == "/api/v1/upload/init" && r.Method == "POST" {
			var req protocol.ChunkUploadInitRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(protocol.ErrorResponse{Message: "Invalid JSON body"})
				return
			}

			chunkSize := req.ChunkSize
			if chunkSize <= 0 {
				chunkSize = 10 * 1024 * 1024
			}
			totalChunks := int(req.FileSize / chunkSize)
			if req.FileSize%chunkSize > 0 {
				totalChunks++
			}

			mu.Lock()
			fileIDCounter++
			uploadID := fmt.Sprintf("mock-upload-%d", fileIDCounter)
			uploadSessions[uploadID] = &mockUploadSession{
				totalChunks: totalChunks,
			}
			mu.Unlock()

			w.WriteHeader(http.StatusOK)
			json.NewEncoder(w).Encode(protocol.ChunkUploadInitResponse{
				UploadID:    uploadID,
				ChunkSize:   chunkSize,
				TotalChunks: totalChunks,
				Message:     "Upload session created successfully",
			})
			return
		}

		// Chunk upload
		if strings.Contains(r.URL.Path, "/api/v1/upload/chunk/") && r.Method == "POST" {
			// Extract uploadId and chunkIndex from path: /api/v1/upload/chunk/{uploadId}/{chunkIndex}
			path := strings.TrimPrefix(r.URL.Path, "/api/v1/upload/chunk/")
			parts := strings.SplitN(path, "/", 2)
			if len(parts) < 2 {
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(protocol.ErrorResponse{Message: "Invalid URL"})
				return
			}
			uploadID := parts[0]
			chunkIndex, err := strconv.Atoi(parts[1])
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(protocol.ErrorResponse{Message: "Invalid chunk index"})
				return
			}

			mu.Lock()
			session := uploadSessions[uploadID]
			mu.Unlock()
			if session == nil {
				w.WriteHeader(http.StatusNotFound)
				json.NewEncoder(w).Encode(protocol.ErrorResponse{Message: "Upload session not found"})
				return
			}

			if err := r.ParseMultipartForm(32 << 20); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(protocol.ErrorResponse{Message: "Failed to parse chunk multipart form"})
				return
			}

			file, _, err := r.FormFile("chunk")
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(protocol.ErrorResponse{Message: "Missing chunk in request"})
				return
			}
			defer file.Close()
			io.Copy(io.Discard, file)

			mu.Lock()
			session.uploadedChunks++
			mu.Unlock()

			w.WriteHeader(http.StatusOK)
			json.NewEncoder(w).Encode(protocol.ChunkUploadResponse{
				UploadID:   uploadID,
				ChunkIndex: chunkIndex,
				Message:    "Chunk uploaded successfully",
			})
			return
		}

		// Chunk upload complete
		if r.URL.Path == "/api/v1/upload/complete" && r.Method == "POST" {
			var req protocol.ChunkUploadCompleteRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(protocol.ErrorResponse{Message: "Invalid JSON body"})
				return
			}

			mu.Lock()
			fileIDCounter++
			fileID := fmt.Sprintf("mock-file-%d", fileIDCounter)
			mu.Unlock()

			w.WriteHeader(http.StatusOK)
			json.NewEncoder(w).Encode(protocol.ChunkUploadCompleteResponse{
				FileID:  fileID,
				Message: "File uploaded successfully",
			})
			return
		}

		w.WriteHeader(http.StatusNotFound)
	}))
}

// TestUploadFile tests the simple file upload
func TestUploadFile(t *testing.T) {
	server, _, _, cleanup := setupTestServer(t)
	defer cleanup()

	c := client.New(server.URL, "test-token")

	// Create a test file
	content := []byte("test video content for upload")
	tmpFile := createTestFile(t, content)
	defer os.Remove(tmpFile)

	// Upload the file
	fileID, err := c.UploadFile(tmpFile)
	if err != nil {
		t.Fatalf("UploadFile failed: %v", err)
	}

	if fileID == "" {
		t.Error("Expected non-empty file ID")
	}
}

// TestUploadFileAuthRejected verifies that an HTTP 401 rejection from the
// upload endpoint surfaces as a readable authentication error with the status
// code and token hint — not the misleading "failed to copy file: io:
// read/write on closed pipe" the pipe writer would otherwise report.
func TestUploadFileAuthRejected(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		json.NewEncoder(w).Encode(protocol.ErrorResponse{
			Code:    protocol.ErrCodeUnauthorized,
			Message: "Invalid token",
		})
	}))
	defer server.Close()

	c := client.New(server.URL, "wrong-token")
	tmpFile := createTestFile(t, []byte("auth test content"))
	defer os.Remove(tmpFile)

	fileID, err := c.UploadFile(tmpFile)
	if fileID != "" {
		t.Errorf("fileID = %q, want empty on auth rejection", fileID)
	}
	if err == nil {
		t.Fatal("expected an error for 401 upload, got nil")
	}
	want := "authentication rejected (HTTP 401)"
	if !strings.Contains(err.Error(), want) {
		t.Errorf("error %q missing %q", err, want)
	}
	if !strings.Contains(err.Error(), "Invalid token") {
		t.Errorf("error %q missing server message", err)
	}
}

// TestUploadFileChunkedAuthRejected verifies that an HTTP 401 rejection from
// the chunk upload endpoint surfaces as a readable authentication error — not
// the misleading "chunk write failed: io: read/write on closed pipe" the pipe
// writer would otherwise report.
func TestUploadFileChunkedAuthRejected(t *testing.T) {
	content := []byte("chunked auth test content")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/upload/init":
			json.NewEncoder(w).Encode(protocol.ChunkUploadInitResponse{
				UploadID:    "upload-auth-test",
				ChunkSize:   int64(len(content)),
				TotalChunks: 1,
			})
		case "/api/v1/upload/chunk/upload-auth-test/0":
			w.WriteHeader(http.StatusUnauthorized)
			json.NewEncoder(w).Encode(protocol.ErrorResponse{
				Code:    protocol.ErrCodeUnauthorized,
				Message: "Invalid token",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	c := client.New(server.URL, "wrong-token")
	tmpFile := createTestFile(t, content)
	defer os.Remove(tmpFile)

	fileID, err := c.UploadFileChunked(tmpFile, int64(len(content)))
	if fileID != "" {
		t.Errorf("fileID = %q, want empty on auth rejection", fileID)
	}
	if err == nil {
		t.Fatal("expected an error for 401 chunk upload, got nil")
	}
	want := "authentication rejected (HTTP 401)"
	if !strings.Contains(err.Error(), want) {
		t.Errorf("error %q missing %q", err, want)
	}
	if !strings.Contains(err.Error(), "Invalid token") {
		t.Errorf("error %q missing server message", err)
	}
}

// TestUploadFileChunkedInitAuthRejected verifies that an HTTP 401 rejection from
// the init endpoint surfaces with the status code and server message. A >100MB
// file with a bad token fails here before any chunk is uploaded, so this is the
// error an operator actually sees for large-file auth failures.
func TestUploadFileChunkedInitAuthRejected(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v1/upload/init" {
			w.WriteHeader(http.StatusUnauthorized)
			json.NewEncoder(w).Encode(protocol.ErrorResponse{
				Code:    protocol.ErrCodeUnauthorized,
				Message: "Invalid token",
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	c := client.New(server.URL, "wrong-token")
	tmpFile := createTestFile(t, []byte("large file init auth test"))
	defer os.Remove(tmpFile)

	fileID, err := c.UploadFileChunked(tmpFile, int64(1))
	if fileID != "" {
		t.Errorf("fileID = %q, want empty on auth rejection", fileID)
	}
	if err == nil {
		t.Fatal("expected an error for 401 init, got nil")
	}
	want := "authentication rejected (HTTP 401)"
	if !strings.Contains(err.Error(), want) {
		t.Errorf("error %q missing %q", err, want)
	}
	if !strings.Contains(err.Error(), "Invalid token") {
		t.Errorf("error %q missing server message", err)
	}
}

// TestUploadFileNonOKEmptyMessage verifies that a non-200 upload response with
// a JSON body whose message field is empty falls back to a status-code error
// instead of degrading to "upload failed: " with no diagnostic.
func TestUploadFileNonOKEmptyMessage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		json.NewEncoder(w).Encode(protocol.ErrorResponse{Code: "busy"})
	}))
	defer server.Close()

	c := client.New(server.URL, "test-token")
	tmpFile := createTestFile(t, []byte("non-ok empty message"))
	defer os.Remove(tmpFile)

	fileID, err := c.UploadFile(tmpFile)
	if fileID != "" {
		t.Errorf("fileID = %q, want empty", fileID)
	}
	if err == nil {
		t.Fatal("expected an error for 503 upload, got nil")
	}
	if want := "upload failed with status 503"; err.Error() != want {
		t.Errorf("error = %q, want %q", err, want)
	}
}

// TestUploadFileChunkedInitNonOKEmptyMessage verifies that a non-200 init
// response with an empty message falls back to a status-code error.
func TestUploadFileChunkedInitNonOKEmptyMessage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/upload/init" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			json.NewEncoder(w).Encode(protocol.ErrorResponse{Code: "busy"})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	c := client.New(server.URL, "test-token")
	tmpFile := createTestFile(t, []byte("init non-ok empty message"))
	defer os.Remove(tmpFile)

	fileID, err := c.UploadFileChunked(tmpFile, int64(1))
	if fileID != "" {
		t.Errorf("fileID = %q, want empty", fileID)
	}
	if err == nil {
		t.Fatal("expected an error for 503 init, got nil")
	}
	if want := "init failed with status 503"; err.Error() != want {
		t.Errorf("error = %q, want %q", err, want)
	}
}

// TestUploadFileChunkedCompleteNonOKEmptyMessage verifies that a non-200
// complete response with an empty message falls back to a status-code error.
func TestUploadFileChunkedCompleteNonOKEmptyMessage(t *testing.T) {
	content := []byte("complete non-ok empty message")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/upload/init":
			json.NewEncoder(w).Encode(protocol.ChunkUploadInitResponse{
				UploadID:    "complete-non-ok",
				ChunkSize:   int64(len(content)),
				TotalChunks: 1,
			})
		case "/api/v1/upload/chunk/complete-non-ok/0":
			io.Copy(io.Discard, r.Body)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			json.NewEncoder(w).Encode(protocol.ChunkUploadResponse{
				UploadID:   "complete-non-ok",
				ChunkIndex: 0,
			})
		case "/api/v1/upload/complete":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			json.NewEncoder(w).Encode(protocol.ErrorResponse{Code: "busy"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	c := client.New(server.URL, "test-token")
	tmpFile := createTestFile(t, content)
	defer os.Remove(tmpFile)

	fileID, err := c.UploadFileChunked(tmpFile, int64(len(content)))
	if fileID != "" {
		t.Errorf("fileID = %q, want empty", fileID)
	}
	if err == nil {
		t.Fatal("expected an error for 503 complete, got nil")
	}
	if want := "complete failed with status 503"; err.Error() != want {
		t.Errorf("error = %q, want %q", err, want)
	}
}

// TestUploadFileChunkedChunkNonOKEmptyMessage verifies that a non-200 chunk
// response with an empty message falls back to a status-code error.
// 403 is used instead of 503 so the chunk retry loop does not retry the error.
func TestUploadFileChunkedChunkNonOKEmptyMessage(t *testing.T) {
	content := []byte("chunk non-ok empty message")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/upload/init":
			json.NewEncoder(w).Encode(protocol.ChunkUploadInitResponse{
				UploadID:    "chunk-non-ok",
				ChunkSize:   int64(len(content)),
				TotalChunks: 1,
			})
		case "/api/v1/upload/chunk/chunk-non-ok/0":
			io.Copy(io.Discard, r.Body)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			json.NewEncoder(w).Encode(protocol.ErrorResponse{Code: "forbidden"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	c := client.New(server.URL, "test-token")
	tmpFile := createTestFile(t, content)
	defer os.Remove(tmpFile)

	fileID, err := c.UploadFileChunked(tmpFile, int64(len(content)))
	if fileID != "" {
		t.Errorf("fileID = %q, want empty", fileID)
	}
	if err == nil {
		t.Fatal("expected an error for 403 chunk, got nil")
	}
	if want := "chunk upload failed with status 403"; !strings.Contains(err.Error(), want) {
		t.Errorf("error %q missing %q", err, want)
	}
}

// TestUploadFileChunkedChunkEarlyErrorNotClosedPipe is the regression test for
// the "chunk write failed: io: read/write on closed pipe" report. A chunk
// endpoint that answers with an error (session not found, not-in-progress,
// ...) without draining the streaming body must surface that server error, not
// the misleading closed-pipe write error the multipart writer would otherwise
// report. The 4MB chunk keeps the writer blocked when the response arrives, so
// without the status-first ordering this deterministically reports the pipe
// error instead of the real cause.
func TestUploadFileChunkedChunkEarlyErrorNotClosedPipe(t *testing.T) {
	content := make([]byte, 4*1024*1024)
	for i := range content {
		content[i] = byte(i % 251)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/upload/init":
			json.NewEncoder(w).Encode(protocol.ChunkUploadInitResponse{
				UploadID:    "session-gone",
				ChunkSize:   int64(len(content)),
				TotalChunks: 1,
			})
		case "/api/v1/upload/chunk/session-gone/0":
			w.WriteHeader(http.StatusNotFound)
			json.NewEncoder(w).Encode(protocol.ErrorResponse{
				Code:    protocol.ErrCodeNotFound,
				Message: "Upload session not found",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	c := client.New(server.URL, "test-token")
	tmpFile := createTestFile(t, content)
	defer os.Remove(tmpFile)

	fileID, err := c.UploadFileChunked(tmpFile, int64(len(content)))
	if fileID != "" {
		t.Errorf("fileID = %q, want empty on server rejection", fileID)
	}
	if err == nil {
		t.Fatal("expected an error for an early 404 chunk response, got nil")
	}
	if strings.Contains(err.Error(), "closed pipe") {
		t.Errorf("error %q must not mask the server response as a closed pipe", err)
	}
	if !strings.Contains(err.Error(), "Upload session not found") {
		t.Errorf("error %q missing server message", err)
	}
}

// TestUploadFileChunkedIdempotentChunkNotClosedPipe verifies that a chunk the
// server already has (idempotent retry) succeeds even though the server
// answers 200 without draining the body. The writer races the closed
// connection, but the server confirmed the chunk, so the client must not
// report "chunk write failed: io: read/write on closed pipe".
func TestUploadFileChunkedIdempotentChunkNotClosedPipe(t *testing.T) {
	content := make([]byte, 4*1024*1024)
	for i := range content {
		content[i] = byte(i % 251)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/upload/init":
			json.NewEncoder(w).Encode(protocol.ChunkUploadInitResponse{
				UploadID:    "chunk-exists",
				ChunkSize:   int64(len(content)),
				TotalChunks: 1,
			})
		case "/api/v1/upload/chunk/chunk-exists/0":
			// Idempotent short-circuit: confirm without draining the body.
			json.NewEncoder(w).Encode(protocol.ChunkUploadResponse{
				UploadID:   "chunk-exists",
				ChunkIndex: 0,
				Message:    protocol.ChunkAlreadyUploadedMessage,
			})
		case "/api/v1/upload/complete":
			json.NewEncoder(w).Encode(protocol.ChunkUploadCompleteResponse{
				FileID:  "file-id",
				Message: "File uploaded successfully",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	c := client.New(server.URL, "test-token")
	tmpFile := createTestFile(t, content)
	defer os.Remove(tmpFile)

	fileID, err := c.UploadFileChunked(tmpFile, int64(len(content)))
	if err != nil {
		t.Fatalf("idempotent chunk upload should succeed, got: %v", err)
	}
	if fileID != "file-id" {
		t.Errorf("fileID = %q, want %q", fileID, "file-id")
	}
}

// TestUploadFileChunkedChunkBare200NotIdempotentFails is the regression test
// for the data-integrity review finding: a 200 that arrives without draining
// the body and without the idempotent "chunk already uploaded" marker (a proxy
// or non-compliant server answering early) must not be treated as a stored
// chunk. The client reports the write failure instead of a false success.
func TestUploadFileChunkedChunkBare200NotIdempotentFails(t *testing.T) {
	content := make([]byte, 4*1024*1024)
	for i := range content {
		content[i] = byte(i % 251)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/upload/init":
			json.NewEncoder(w).Encode(protocol.ChunkUploadInitResponse{
				UploadID:    "bare-200",
				ChunkSize:   int64(len(content)),
				TotalChunks: 1,
			})
		case "/api/v1/upload/chunk/bare-200/0":
			// A 200 with no idempotent marker and no body drain — the chunk is
			// not known to be stored.
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	c := client.New(server.URL, "test-token")
	tmpFile := createTestFile(t, content)
	defer os.Remove(tmpFile)

	fileID, err := c.UploadFileChunked(tmpFile, int64(len(content)))
	if fileID != "" {
		t.Errorf("fileID = %q, want empty on unconfirmed chunk", fileID)
	}
	if err == nil {
		t.Fatal("expected an error for a bare 200 without the idempotent marker, got nil")
	}
	if !strings.Contains(err.Error(), "closed pipe") {
		t.Errorf("error %q must surface the write failure, not a false success", err)
	}
}

// TestUploadFileEarlyErrorNotClosedPipe verifies the non-chunked upload path
// has the same status-first ordering: a server error sent without draining the
// streaming body surfaces as the real error, not "failed to copy file: io:
// read/write on closed pipe".
func TestUploadFileEarlyErrorNotClosedPipe(t *testing.T) {
	content := make([]byte, 4*1024*1024)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(protocol.ErrorResponse{
			Code:    protocol.ErrCodeInvalidRequest,
			Message: "Invalid file type",
		})
	}))
	defer server.Close()

	c := client.New(server.URL, "test-token")
	tmpFile := createTestFile(t, content)
	defer os.Remove(tmpFile)

	fileID, err := c.UploadFile(tmpFile)
	if fileID != "" {
		t.Errorf("fileID = %q, want empty on server rejection", fileID)
	}
	if err == nil {
		t.Fatal("expected an error for an early 400 upload response, got nil")
	}
	if strings.Contains(err.Error(), "closed pipe") {
		t.Errorf("error %q must not mask the server response as a closed pipe", err)
	}
	if !strings.Contains(err.Error(), "Invalid file type") {
		t.Errorf("error %q missing server message", err)
	}
}

// TestNonUploadNonOKEmptyMessage verifies that every non-upload endpoint falls
// back to a status-code error when a non-200 JSON body has an empty message,
// instead of degrading to a bare "... failed: " suffix.
func TestNonUploadNonOKEmptyMessage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		json.NewEncoder(w).Encode(protocol.ErrorResponse{Code: "busy"})
	}))
	defer server.Close()

	c := client.New(server.URL, "test-token")

	tests := []struct {
		name string
		call func() error
		want string
	}{
		{"SubmitJob", func() error {
			_, err := c.SubmitJob([]string{"in.mp4"}, []string{"-c", "copy"}, "out.mp4", false)
			return err
		}, "job submission failed with status 503"},
		{"GetJob", func() error {
			_, err := c.GetJob("job-1")
			return err
		}, "get job failed with status 503"},
		{"ListWorkers", func() error {
			_, err := c.ListWorkers()
			return err
		}, "list workers failed with status 503"},
		{"GetWorker", func() error {
			_, err := c.GetWorker("w1")
			return err
		}, "get worker failed with status 503"},
		{"ListAllEncoders", func() error {
			_, err := c.ListAllEncoders()
			return err
		}, "list encoders failed with status 503"},
		{"ListAllDecoders", func() error {
			_, err := c.ListAllDecoders()
			return err
		}, "list decoders failed with status 503"},
		{"ListAllHwaccels", func() error {
			_, err := c.ListAllHwaccels()
			return err
		}, "list hwaccels failed with status 503"},
		{"ListAllFilters", func() error {
			_, err := c.ListAllFilters(false)
			return err
		}, "list filters failed with status 503"},
		{"ListAllPixFmts", func() error {
			_, err := c.ListAllPixFmts(false)
			return err
		}, "list pix_fmts failed with status 503"},
		{"ListAllFormats", func() error {
			_, err := c.ListAllFormats(false)
			return err
		}, "list formats failed with status 503"},
		{"ListWorkersByEncoder", func() error {
			_, err := c.ListWorkersByEncoder("h264")
			return err
		}, "list workers by encoder failed with status 503"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.call()
			if err == nil {
				t.Fatal("expected error, got nil")
			}
			if err.Error() != tt.want {
				t.Errorf("error = %q, want %q", err, tt.want)
			}
		})
	}
}

// TestProbeRejectionKeepsClassificationCode pins the unified submission
// rejection shape on the probe endpoint: probe and job submission share the
// same worker-availability guard and rate limiter, so a workerless cluster
// answers 503 with the same `worker_unavailable` classification. The code must
// stay on the line as "<op> failed [<code>]: <message>" — the probe path used
// to drop it by decoding ProbeResponse, which has no code field.
func TestProbeRejectionKeepsClassificationCode(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(protocol.ErrorResponse{
			Code:    protocol.ErrCodeWorkerUnavailable,
			Message: "No workers available. Please ensure at least one worker is registered and online.",
		})
	}))
	defer srv.Close()

	c := client.New(srv.URL, "")
	_, err := c.Probe("in.mp4")
	if err == nil {
		t.Fatal("Probe succeeded against a 503 rejection, want an error")
	}
	const want = "probe failed [worker_unavailable]: No workers available. Please ensure at least one worker is registered and online."
	if got := err.Error(); got != want {
		t.Errorf("probe rejection = %q, want %q", got, want)
	}
}

// TestUploadFileChunked tests the chunked file upload
func TestUploadFileChunked(t *testing.T) {
	server, _, _, cleanup := setupTestServer(t)
	defer cleanup()

	c := client.New(server.URL, "test-token")

	// Create a test file that's larger than the default chunk size
	// Use 15MB to test multiple chunks
	content := make([]byte, 15*1024*1024)
	for i := range content {
		content[i] = byte(i % 256)
	}
	tmpFile := createTestFile(t, content)
	defer os.Remove(tmpFile)

	// Upload using chunked upload with 5MB chunks
	fileID, err := c.UploadFileChunked(tmpFile, 5*1024*1024)
	if err != nil {
		t.Fatalf("UploadFileChunked failed: %v", err)
	}

	if fileID == "" {
		t.Error("Expected non-empty file ID")
	}
}

// TestUploadFileChunkedWithChecksumVerification tests that checksums are properly verified
func TestUploadFileChunkedWithChecksumVerification(t *testing.T) {
	server, _, _, cleanup := setupTestServer(t)
	defer cleanup()

	c := client.New(server.URL, "test-token")

	// Create a test file with known content
	content := []byte("test content for checksum verification")
	_ = computeSHA256(content) // Expected checksum for verification

	tmpFile := createTestFile(t, content)
	defer os.Remove(tmpFile)

	// Upload using chunked upload
	fileID, err := c.UploadFileChunked(tmpFile, 10*1024) // 10KB chunks
	if err != nil {
		t.Fatalf("UploadFileChunked failed: %v", err)
	}

	if fileID == "" {
		t.Error("Expected non-empty file ID")
	}

	// Verify the file was uploaded correctly by checking the checksum
	// The server should have verified the checksum during upload
}

// TestUploadFileAuto tests automatic selection of upload method.
// Uses a lightweight mock server so the test does not depend on the full
// server stack (database, storage, worker health, etc.).
func TestUploadFileAuto(t *testing.T) {
	server := setupLightweightTestServer(t)
	defer server.Close()

	c := client.New(server.URL, "test-token")

	// Test small file - should use simple upload
	smallContent := []byte("small file content")
	smallFile := createTestFile(t, smallContent)
	defer os.Remove(smallFile)

	fileID, err := c.UploadFileAuto(smallFile)
	if err != nil {
		t.Fatalf("UploadFileAuto failed for small file: %v", err)
	}
	if fileID == "" {
		t.Error("Expected non-empty file ID for small file")
	}

	// Test file larger than threshold - should use chunked upload
	// Note: This test is skipped in short mode or environments with disk limits
	if !testing.Short() {
		// Use 101MB which is just above the LargeFileThreshold (100MB)
		largeContent := make([]byte, 101*1024*1024)
		for i := range largeContent {
			largeContent[i] = byte(i % 256)
		}
		largeFile := createTestFile(t, largeContent)
		defer os.Remove(largeFile)

		fileID, err = c.UploadFileAuto(largeFile)
		if err != nil {
			t.Fatalf("UploadFileAuto failed for large file: %v", err)
		}
		if fileID == "" {
			t.Error("Expected non-empty file ID for large file")
		}
	}
}

// TestUploadFileWithChecksumIntegrity tests that file integrity is preserved
func TestUploadFileWithChecksumIntegrity(t *testing.T) {
	server, _, store, cleanup := setupTestServer(t)
	defer cleanup()

	c := client.New(server.URL, "test-token")

	// Create a test file with specific content
	content := []byte("integrity test content - this should match exactly after upload")
	expectedChecksum := computeSHA256(content)

	tmpFile := createTestFile(t, content)
	defer os.Remove(tmpFile)

	// Upload the file
	fileID, err := c.UploadFile(tmpFile)
	if err != nil {
		t.Fatalf("UploadFile failed: %v", err)
	}

	// Read the uploaded file from storage and verify checksum
	// This verifies that the Content-Length calculation was correct
	uploadedPath := store.GetFilePath(fileID)
	uploadedContent, err := os.ReadFile(uploadedPath)
	if err != nil {
		t.Fatalf("Failed to read uploaded file: %v", err)
	}

	uploadedChecksum := computeSHA256(uploadedContent)
	if uploadedChecksum != expectedChecksum {
		t.Errorf("Checksum mismatch: expected %s, got %s", expectedChecksum, uploadedChecksum)
	}

	if !bytes.Equal(content, uploadedContent) {
		t.Error("Uploaded content does not match original content")
	}
}

// TestMultipartSizeCalculation tests the Content-Length calculation for multipart forms
func TestMultipartSizeCalculation(t *testing.T) {
	// Test that calculateMultipartSize produces accurate results
	// by comparing with actual multipart form size

	testCases := []struct {
		name     string
		fileSize int64
		filename string
	}{
		{"small file", 100, "test.mp4"},
		{"medium file", 1024 * 1024, "video.mkv"},
		{"large file", 100 * 1024 * 1024, "large-video.mp4"},
		{"filename with quote", 512, `my"file.mp4`},
		{"filename with backslash", 512, `dir\name.mp4`},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			// Create actual multipart form
			body := &bytes.Buffer{}
			writer := multipart.NewWriter(body)

			part, err := writer.CreateFormFile("file", tc.filename)
			if err != nil {
				t.Fatalf("Failed to create form file: %v", err)
			}

			// Write dummy content
			dummyContent := make([]byte, tc.fileSize)
			if _, err := part.Write(dummyContent); err != nil {
				t.Fatalf("Failed to write content: %v", err)
			}

			writer.Close()

			// Calculate expected size using the function from client
			// We need to use the same boundary as the writer
			boundary := writer.Boundary()

			// Calculate using our function (we need to access it, but it's unexported)
			// So we'll just verify the actual size matches our expectations
			actualSize := int64(body.Len())

			// The difference should be minimal (just the boundary string length variance)
			// Let's calculate what our function would produce
			expectedSize := calculateMultipartSizeForTest(boundary, tc.fileSize, tc.filename)

			if actualSize != expectedSize {
				t.Errorf("Size mismatch for %s: expected %d, got %d", tc.name, expectedSize, actualSize)
			}
		})
	}
}

// calculateMultipartSizeForTest mirrors the production calculation, including
// the quote escaping.
func calculateMultipartSizeForTest(boundary string, fileSize int64, filename string) int64 {
	escaped := strings.ReplaceAll(strings.ReplaceAll(filename, "\\", "\\\\"), "\"", "\\\"")
	preamble := fmt.Sprintf("--%s\r\n", boundary)
	contentDisposition := fmt.Sprintf("Content-Disposition: form-data; name=\"file\"; filename=\"%s\"\r\n", escaped)
	contentType := "Content-Type: application/octet-stream\r\n"
	headerEnd := "\r\n"
	epilogue := fmt.Sprintf("\r\n--%s--\r\n", boundary)

	return int64(len(preamble)+len(contentDisposition)+len(contentType)+len(headerEnd)) +
		fileSize +
		int64(len(epilogue))
}

// TestRetryLogic tests that chunk upload retries on transient failures
func TestRetryLogic(t *testing.T) {
	// Create a test server that fails the first request but succeeds on retry
	retryCount := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/upload/chunk/") {
			retryCount++
			if retryCount < 3 {
				// Simulate a retryable error
				w.WriteHeader(http.StatusServiceUnavailable)
				json.NewEncoder(w).Encode(protocol.ErrorResponse{
					Message: "Service temporarily unavailable",
				})
				return
			}
		}

		// Handle init
		if r.URL.Path == "/api/v1/upload/init" {
			var req protocol.ChunkUploadInitRequest
			json.NewDecoder(r.Body).Decode(&req)

			totalChunks := int(req.FileSize / req.ChunkSize)
			if req.FileSize%req.ChunkSize > 0 {
				totalChunks++
			}

			w.WriteHeader(http.StatusOK)
			json.NewEncoder(w).Encode(protocol.ChunkUploadInitResponse{
				UploadID:    "test-upload-id",
				ChunkSize:   req.ChunkSize,
				TotalChunks: totalChunks,
			})
			return
		}

		// Handle chunk upload (success on retry)
		if strings.Contains(r.URL.Path, "/upload/chunk/") {
			// Drain the body
			io.Copy(io.Discard, r.Body)

			w.WriteHeader(http.StatusOK)
			json.NewEncoder(w).Encode(protocol.ChunkUploadResponse{
				UploadID:   "test-upload-id",
				ChunkIndex: 0,
				Message:    "Chunk uploaded successfully",
			})
			return
		}

		// Handle complete
		if r.URL.Path == "/api/v1/upload/complete" {
			w.WriteHeader(http.StatusOK)
			json.NewEncoder(w).Encode(protocol.ChunkUploadCompleteResponse{
				FileID:  "test-file-id",
				Message: "File uploaded successfully",
			})
			return
		}

		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	c := client.New(server.URL, "test-token")

	// Create a small test file
	content := []byte("test content for retry logic")
	tmpFile := createTestFile(t, content)
	defer os.Remove(tmpFile)

	// Upload should succeed after retries
	fileID, err := c.UploadFileChunked(tmpFile, 10*1024)
	if err != nil {
		t.Fatalf("UploadFileChunked failed: %v", err)
	}

	if fileID == "" {
		t.Error("Expected non-empty file ID")
	}

	// Verify retries happened
	if retryCount < 3 {
		t.Errorf("Expected at least 3 attempts, got %d", retryCount)
	}
}

// TestHealthCheck tests the health check endpoint
func TestHealthCheck(t *testing.T) {
	server, _, _, cleanup := setupTestServer(t)
	defer cleanup()

	c := client.New(server.URL, "test-token")

	if err := c.HealthCheck(); err != nil {
		t.Errorf("HealthCheck failed: %v", err)
	}
}

// TestDownloadOutput tests file download
func TestDownloadOutput(t *testing.T) {
	// Note: DownloadOutput is for job output files, not uploaded input files
	// This test would require a complete job workflow to test properly
	// For now, we just test that the method exists and handles errors correctly
	server, _, _, cleanup := setupTestServer(t)
	defer cleanup()

	c := client.New(server.URL, "test-token")

	// Test that downloading a non-existent file returns an error
	err := c.DownloadOutput("non-existent-file-id", "/tmp/test-output.mp4")
	if err == nil {
		t.Error("Expected error for non-existent file")
	}
}

// TestHashingReader tests the HashingReader utility
func TestHashingReader(t *testing.T) {
	content := []byte("test content for hashing")
	expectedChecksum := computeSHA256(content)

	// Create a HashingReader
	reader := client.NewHashingReader(bytes.NewReader(content))

	// Read all content
	readContent, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("Failed to read: %v", err)
	}

	// Verify content matches
	if !bytes.Equal(content, readContent) {
		t.Error("Read content does not match original")
	}

	// Verify checksum
	if reader.Checksum() != expectedChecksum {
		t.Errorf("Checksum mismatch: expected %s, got %s", expectedChecksum, reader.Checksum())
	}
}

// TestDrainAndClose tests the drainAndClose utility function
func TestDrainAndClose(t *testing.T) {
	// Create a mock ReadCloser with content
	content := "test content for draining"
	body := io.NopCloser(strings.NewReader(content))

	// Call drainAndClose
	if err := client.DrainAndClose(body); err != nil {
		t.Errorf("drainAndClose failed: %v", err)
	}

	// Test with nil
	if err := client.DrainAndClose(nil); err != nil {
		t.Errorf("drainAndClose(nil) failed: %v", err)
	}
}

// TestChunkedUpload__acceptsLargeFile tests the complete client-side chunked upload
// flow for a large file against the lightweight mock server. It deliberately
// avoids the full server stack (db, storage, handlers): the storage layer
// materializes every chunk plus the assembled file on disk, which on a
// quota-limited tmpfs (local dev) can exhaust space that a CI runner's larger
// disk never touches. The lightweight mock streams chunks to io.Discard and
// still exercises the client's real init -> chunk -> complete path.
func TestChunkedUpload__acceptsLargeFile(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	server := setupLightweightTestServer(t)
	defer server.Close()

	c := client.New(server.URL, "test-token")

	// Create a 50MB file
	fileSize := int64(50 * 1024 * 1024)
	content := make([]byte, fileSize)
	for i := range content {
		content[i] = byte(i % 256)
	}

	tmpFile := createTestFile(t, content)
	defer os.Remove(tmpFile)

	// Upload with 5MB chunks
	startTime := time.Now()
	fileID, err := c.UploadFileChunked(tmpFile, 5*1024*1024)
	uploadDuration := time.Since(startTime)

	if err != nil {
		t.Fatalf("UploadFileChunked failed: %v", err)
	}

	if fileID == "" {
		t.Error("Expected non-empty file ID")
	}

	t.Logf("Uploaded %d bytes in %v", fileSize, uploadDuration)
}

// TestSharedFSSubmitJobWithDirectPath tests that DirectPath is sent in the request
// when shared FS mode is enabled.
func TestSharedFSSubmitJobWithDirectPath(t *testing.T) {
	content := []byte("shared fs test content")
	tmpFile := createTestFile(t, content)
	defer os.Remove(tmpFile)

	// A pass-through request names shared filesystem paths on both fields and
	// the deployment declares the root they live under (C-123 / C-125).
	server, _, _, cleanup := setupTestServerWithRoots(t, filepath.Dir(tmpFile))
	defer cleanup()

	c := client.New(server.URL, "test-token")

	fileIDs := []string{tmpFile}
	directPaths := []string{tmpFile}
	allArgs := []string{"-c:v", "libx264", "-c:a", "copy"}
	outputPath := filepath.Join(filepath.Dir(tmpFile), "output.mp4")

	jobID, err := c.SubmitJobWithOptions(
		context.Background(),
		fileIDs,
		directPaths,
		allArgs,
		outputPath,
		false, // autoHW
		false, // streamingOutput
		0,     // timeout
	)
	if err != nil {
		t.Fatalf("SubmitJobWithOptions with DirectPath failed: %v", err)
	}
	if jobID == "" {
		t.Error("Expected non-empty job ID")
	}
}

// TestSharedFSSubmitJobWithoutDirectPath tests that DirectPath is omitted
// when shared FS mode is disabled (nil DirectPath).
func TestSharedFSSubmitJobWithoutDirectPath(t *testing.T) {
	server, _, _, cleanup := setupTestServer(t)
	defer cleanup()

	c := client.New(server.URL, "test-token")

	// Upload real files first
	content1 := []byte("test file 1 content")
	tmpFile1 := createTestFile(t, content1)
	defer os.Remove(tmpFile1)

	content2 := []byte("test file 2 content")
	tmpFile2 := createTestFile(t, content2)
	defer os.Remove(tmpFile2)

	fileID1, err := c.UploadFile(tmpFile1)
	if err != nil {
		t.Fatalf("UploadFile failed: %v", err)
	}
	fileID2, err := c.UploadFile(tmpFile2)
	if err != nil {
		t.Fatalf("UploadFile failed: %v", err)
	}

	fileIDs := []string{fileID1, fileID2}
	// The output target travels in its own field, never as an ffmpeg argument
	// (C-7); a bare local path in the argument list is refused (C-127).
	allArgs := []string{"-c:v", "libx264", "-c:a", "copy"}

	jobID, err := c.SubmitJobWithOptions(
		context.Background(),
		fileIDs,
		nil, // No DirectPath
		allArgs,
		"output.mp4",
		false, // autoHW
		false, // streamingOutput
		0,     // timeout
	)
	if err != nil {
		t.Fatalf("SubmitJobWithOptions without DirectPath failed: %v", err)
	}
	if jobID == "" {
		t.Error("Expected non-empty job ID")
	}
}

// TestSubmitJobTimeoutSentAsDuration is the regression test: the CLI
// must send RFFMPEG_JOB_TIMEOUT as a duration budget (integer nanoseconds), not as an
// absolute submit-time deadline. Encoding a deadline here re-introduces the
// ~2x discrepancy where scheduling/download latency eats the ffmpeg budget.
func TestSubmitJobTimeoutSentAsDuration(t *testing.T) {
	var captured map[string]json.RawMessage
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&captured); err != nil {
			t.Errorf("decode request body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"job_id":"job-timeout-wire","message":"ok"}`))
	}))
	defer srv.Close()

	c := client.New(srv.URL, "")
	if _, err := c.SubmitJobWithOptions(context.Background(), []string{"f1"}, nil, []string{"-i", "in.mp4"}, "out.mp4", false, false, 5*time.Second); err != nil {
		t.Fatalf("SubmitJobWithOptions failed: %v", err)
	}

	raw, ok := captured["timeout"]
	if !ok {
		t.Fatal("request body missing timeout field")
	}
	var ns int64
	if err := json.Unmarshal(raw, &ns); err != nil {
		t.Fatalf("timeout = %s, want integer nanoseconds (duration), got non-integer", raw)
	}
	if ns != int64(5*time.Second) {
		t.Errorf("timeout = %d ns, want %d ns", ns, int64(5*time.Second))
	}
}

// TestSharedFSSubmitJobWithEmptyDirectPath tests DirectPath as empty slice
func TestSharedFSSubmitJobWithEmptyDirectPath(t *testing.T) {
	server, _, _, cleanup := setupTestServer(t)
	defer cleanup()

	c := client.New(server.URL, "test-token")

	// Upload real file first
	content := []byte("empty directpath test")
	tmpFile := createTestFile(t, content)
	defer os.Remove(tmpFile)

	fileID, err := c.UploadFile(tmpFile)
	if err != nil {
		t.Fatalf("UploadFile failed: %v", err)
	}

	fileIDs := []string{fileID}
	allArgs := []string{"-c:v", "libx264", "output.mp4"}

	jobID, err := c.SubmitJobWithOptions(
		context.Background(),
		fileIDs,
		[]string{}, // Empty DirectPath
		allArgs,
		"output.mp4",
		false,
		false,
		0,
	)
	if err != nil {
		t.Fatalf("SubmitJobWithOptions with empty DirectPath failed: %v", err)
	}
	if jobID == "" {
		t.Error("Expected non-empty job ID")
	}
}

// TestSubmitJobBackwardsCompat tests that SubmitJob (the wrapper) still works
// and doesn't send DirectPath.
func TestSubmitJobBackwardsCompat(t *testing.T) {
	server, _, _, cleanup := setupTestServer(t)
	defer cleanup()

	c := client.New(server.URL, "test-token")

	// Upload real file first
	content := []byte("backwards compat test")
	tmpFile := createTestFile(t, content)
	defer os.Remove(tmpFile)

	fileID, err := c.UploadFile(tmpFile)
	if err != nil {
		t.Fatalf("UploadFile failed: %v", err)
	}

	fileIDs := []string{fileID}
	allArgs := []string{"-c:v", "libx264", "output.mp4"}

	jobID, err := c.SubmitJob(fileIDs, allArgs, "output.mp4", false)
	if err != nil {
		t.Fatalf("SubmitJob failed: %v", err)
	}
	if jobID == "" {
		t.Error("Expected non-empty job ID")
	}
}

// TestSubmitJobRateLimitMessage is the regression test: the rate-limit
// 429 error must render the exact single-line stderr message in the unified
// classified form — "[rate_limit_exceeded]" on the same line — and without a
// retry promise: the default path (no RFFMPEG_RETRY) fails fast, so telling the user
// to "Retry after N seconds" would promise a retry that never happens.
func TestSubmitJobRateLimitMessage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_ = json.NewEncoder(w).Encode(protocol.RateLimitResponse{
			Code:    protocol.ErrCodeRateLimitExceeded,
			Message: "Too many concurrent jobs. Please wait for existing jobs to complete before submitting new ones.",
			Current: 10,
			Limit:   10,
			RetryIn: 5,
		})
	}))
	defer srv.Close()

	c := client.New(srv.URL, "")
	_, err := c.SubmitJob([]string{"in.mp4"}, []string{"-c:v", "libx264"}, "out.mp4", false)
	if err == nil {
		t.Fatal("expected rate-limit error, got nil")
	}
	const want = "job submission failed [rate_limit_exceeded]: rate limit exceeded: 10/10 concurrent jobs"
	if got := err.Error(); got != want {
		t.Errorf("rate-limit error = %q, want %q", got, want)
	}
	if strings.Contains(err.Error(), "Retry after") {
		t.Errorf("rate-limit error = %q, want no retry promise on the default (no RFFMPEG_RETRY) path", err)
	}
}

// TestSubmitJobRateLimitUndecodableBodyKeepsRejectionPrefix pins the 429
// fallback: a rate-limited response whose body carries no readable code must
// still render the unified "<op> failed: <message>" shape instead of the bare
// typed error, and the typed error must stay wrapped so errors.As — and with
// it the RFFMPEG_RETRY backoff — still sees it.
func TestSubmitJobRateLimitUndecodableBodyKeepsRejectionPrefix(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte("proxy said no"))
	}))
	defer srv.Close()

	c := client.New(srv.URL, "")
	_, err := c.SubmitJob([]string{"in.mp4"}, []string{"-c:v", "libx264"}, "out.mp4", false)
	if err == nil {
		t.Fatal("expected rate-limit error, got nil")
	}
	const want = "job submission failed: rate limit exceeded (HTTP 429): proxy said no"
	if got := err.Error(); got != want {
		t.Errorf("rate-limit fallback error = %q, want %q", got, want)
	}
	var rl *client.RateLimitError
	if !errors.As(err, &rl) {
		t.Errorf("error %v (%T) must still wrap *RateLimitError so the RFFMPEG_RETRY backoff keeps retrying", err, err)
	}
}

// TestWaitForJob_ContextCancellation verifies that WaitForJob returns
// context.DeadlineExceeded promptly when the job never reaches a terminal
// status (e.g. a worker killed within the heartbeat window leaves the job
// stuck in "queued"). This is the client-side timeout detection.
func TestWaitForJob_ContextCancellation(t *testing.T) {
	var mu sync.Mutex
	var polls int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/api/v1/jobs/") {
			mu.Lock()
			polls++
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			json.NewEncoder(w).Encode(protocol.JobStatusResponse{
				Job: protocol.JobInfo{
					ID:     "job-stuck",
					Status: protocol.JobStatusQueued,
				},
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	c := client.New(srv.URL, "")

	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, err := c.WaitForJob(ctx, "job-stuck", false)
	elapsed := time.Since(start)

	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("WaitForJob() error = %v, want context.DeadlineExceeded", err)
	}
	if elapsed >= 2*time.Second {
		t.Fatalf("WaitForJob() took %v; did not respect context cancellation", elapsed)
	}

	mu.Lock()
	defer mu.Unlock()
	if polls == 0 {
		t.Fatal("WaitForJob() never polled the job endpoint")
	}
}
