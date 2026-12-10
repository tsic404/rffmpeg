package handlers

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/tsic404/rffmpeg/pkg/protocol"
	"github.com/tsic404/rffmpeg/pkg/server/storage"
)

// addSessionRoutes wires the progress/cancel/resume routes onto the chunk test
// server's router; newChunkTestServer only registers the chunk and complete
// routes.
func addSessionRoutes(srv *chunkTestServer) {
	srv.router.Get("/api/v1/upload/progress/{uploadId}", srv.handler.GetUploadProgress)
	srv.router.Post("/api/v1/upload/cancel/{uploadId}", srv.handler.CancelChunkUpload)
	srv.router.Get("/api/v1/upload/resume/{uploadId}", srv.handler.ResumeChunkUpload)
}

func serveSessionRoute(t *testing.T, srv *chunkTestServer, method, target string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, nil)
	req.Header.Set("Authorization", "Bearer test-token")
	rec := httptest.NewRecorder()
	srv.router.ServeHTTP(rec, req)
	return rec
}

func TestGetUploadProgressUnknownSession__ReturnsNotFoundEnvelope(t *testing.T) {
	srv := newChunkTestServer(t)
	addSessionRoutes(srv)

	rec := serveSessionRoute(t, srv, "GET", "/api/v1/upload/progress/does-not-exist")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 (body %q)", rec.Code, rec.Body.String())
	}
	var resp protocol.ErrorResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode error response %q: %v", rec.Body.String(), err)
	}
	if resp.Code != protocol.ErrCodeNotFound {
		t.Errorf("code = %q, want %q", resp.Code, protocol.ErrCodeNotFound)
	}
	if resp.Message != "Upload session not found" {
		t.Errorf("message = %q, want %q", resp.Message, "Upload session not found")
	}
}

func TestGetUploadProgress__ReportsCompletedChunkBytesFromSession(t *testing.T) {
	srv := newChunkTestServer(t)
	addSessionRoutes(srv)

	// 10 bytes in two 5-byte chunks; only chunk 0 has arrived.
	session, err := srv.db.CreateUploadSession("video.mp4", 10, 5, 2, nil)
	if err != nil {
		t.Fatalf("CreateUploadSession: %v", err)
	}
	if err := srv.db.UpdateUploadSessionChunks(session.ID, 0); err != nil {
		t.Fatalf("UpdateUploadSessionChunks: %v", err)
	}

	rec := serveSessionRoute(t, srv, "GET", "/api/v1/upload/progress/"+session.ID)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	var resp protocol.UploadProgressResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response %q: %v", rec.Body.String(), err)
	}
	if resp.UploadID != session.ID {
		t.Errorf("upload_id = %q, want %q", resp.UploadID, session.ID)
	}
	if resp.Filename != "video.mp4" {
		t.Errorf("filename = %q, want %q", resp.Filename, "video.mp4")
	}
	if resp.FileSize != 10 {
		t.Errorf("file_size = %d, want 10", resp.FileSize)
	}
	if resp.ChunkSize != 5 {
		t.Errorf("chunk_size = %d, want 5", resp.ChunkSize)
	}
	if resp.TotalChunks != 2 {
		t.Errorf("total_chunks = %d, want 2", resp.TotalChunks)
	}
	if resp.UploadedChunks != 1 {
		t.Errorf("uploaded_chunks = %d, want 1", resp.UploadedChunks)
	}
	if resp.UploadedSize != 5 {
		t.Errorf("uploaded_size = %d, want 5", resp.UploadedSize)
	}
	if len(resp.CompletedChunks) != 1 || resp.CompletedChunks[0] != 0 {
		t.Errorf("completed_chunks = %v, want [0]", resp.CompletedChunks)
	}
	if resp.Status != string(protocol.UploadSessionStatusInProgress) {
		t.Errorf("status = %q, want %q", resp.Status, protocol.UploadSessionStatusInProgress)
	}
}

func TestGetUploadProgressWithLastChunk__CountsTrailingRemainder(t *testing.T) {
	srv := newChunkTestServer(t)
	addSessionRoutes(srv)

	// 17 bytes in four 5-byte chunks (last chunk = 2 bytes). Chunks 0 and 3
	// arrived, so the byte count must be 5 + 2, not two full chunks.
	session, err := srv.db.CreateUploadSession("clip.mkv", 17, 5, 4, nil)
	if err != nil {
		t.Fatalf("CreateUploadSession: %v", err)
	}
	for _, index := range []int{0, 3} {
		if err := srv.db.UpdateUploadSessionChunks(session.ID, index); err != nil {
			t.Fatalf("UpdateUploadSessionChunks(%d): %v", index, err)
		}
	}

	rec := serveSessionRoute(t, srv, "GET", "/api/v1/upload/progress/"+session.ID)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	var resp protocol.UploadProgressResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response %q: %v", rec.Body.String(), err)
	}
	if resp.UploadedChunks != 2 {
		t.Errorf("uploaded_chunks = %d, want 2", resp.UploadedChunks)
	}
	if resp.UploadedSize != 7 {
		t.Errorf("uploaded_size = %d, want 7 (5-byte chunk + 2-byte tail)", resp.UploadedSize)
	}
}

func TestGetUploadProgressCompletedSession__ReportsFullSize(t *testing.T) {
	srv := newChunkTestServer(t)
	addSessionRoutes(srv)

	content := []byte("data")
	session, err := srv.db.CreateUploadSession("one.mp4", int64(len(content)), 4, 1, nil)
	if err != nil {
		t.Fatalf("CreateUploadSession: %v", err)
	}
	if rec := srv.uploadChunk(t, session.ID, 0, content); rec.Code != http.StatusOK {
		t.Fatalf("upload chunk: status %d (body %q)", rec.Code, rec.Body.String())
	}
	if rec := srv.complete(t, session.ID, ""); rec.Code != http.StatusOK {
		t.Fatalf("complete: status %d (body %q)", rec.Code, rec.Body.String())
	}

	rec := serveSessionRoute(t, srv, "GET", "/api/v1/upload/progress/"+session.ID)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	var resp protocol.UploadProgressResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response %q: %v", rec.Body.String(), err)
	}
	if resp.Status != string(protocol.UploadSessionStatusCompleted) {
		t.Errorf("status = %q, want %q", resp.Status, protocol.UploadSessionStatusCompleted)
	}
	if resp.UploadedSize != int64(len(content)) {
		t.Errorf("uploaded_size = %d, want %d", resp.UploadedSize, len(content))
	}
}

func TestCancelChunkUploadLiveSession__MarksSessionCancelled(t *testing.T) {
	srv := newChunkTestServer(t)
	addSessionRoutes(srv)

	session, err := srv.db.CreateUploadSession("cancel.mp4", 1024, 1024, 1, nil)
	if err != nil {
		t.Fatalf("CreateUploadSession: %v", err)
	}

	rec := serveSessionRoute(t, srv, "POST", "/api/v1/upload/cancel/"+session.ID)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	var resp map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response %q: %v", rec.Body.String(), err)
	}
	if resp["message"] != "Upload session cancelled" {
		t.Errorf("message = %q, want %q", resp["message"], "Upload session cancelled")
	}
	if got := srv.sessionStatus(t, session.ID); got != protocol.UploadSessionStatusCancelled {
		t.Errorf("session status = %q, want %q", got, protocol.UploadSessionStatusCancelled)
	}
}

func TestGetUploadProgressAfterCancel__ReportsCancelledStatus(t *testing.T) {
	srv := newChunkTestServer(t)
	addSessionRoutes(srv)

	session, err := srv.db.CreateUploadSession("cancel.mp4", 1024, 1024, 1, nil)
	if err != nil {
		t.Fatalf("CreateUploadSession: %v", err)
	}
	if rec := serveSessionRoute(t, srv, "POST", "/api/v1/upload/cancel/"+session.ID); rec.Code != http.StatusOK {
		t.Fatalf("cancel: status %d (body %q)", rec.Code, rec.Body.String())
	}

	rec := serveSessionRoute(t, srv, "GET", "/api/v1/upload/progress/"+session.ID)
	if rec.Code != http.StatusOK {
		t.Fatalf("progress after cancel: status = %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	var resp protocol.UploadProgressResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response %q: %v", rec.Body.String(), err)
	}
	if resp.Status != string(protocol.UploadSessionStatusCancelled) {
		t.Errorf("status = %q, want %q", resp.Status, protocol.UploadSessionStatusCancelled)
	}
}

func TestCancelChunkUploadCancelledSession__ReturnsInvalidRequestEnvelope(t *testing.T) {
	srv := newChunkTestServer(t)
	addSessionRoutes(srv)

	session, err := srv.db.CreateUploadSession("cancel.mp4", 1024, 1024, 1, nil)
	if err != nil {
		t.Fatalf("CreateUploadSession: %v", err)
	}
	if rec := serveSessionRoute(t, srv, "POST", "/api/v1/upload/cancel/"+session.ID); rec.Code != http.StatusOK {
		t.Fatalf("first cancel: status %d (body %q)", rec.Code, rec.Body.String())
	}

	rec := serveSessionRoute(t, srv, "POST", "/api/v1/upload/cancel/"+session.ID)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("second cancel: status = %d, want 400 (body %q)", rec.Code, rec.Body.String())
	}
	var resp protocol.ErrorResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode error response %q: %v", rec.Body.String(), err)
	}
	if resp.Code != protocol.ErrCodeInvalidRequest {
		t.Errorf("code = %q, want %q", resp.Code, protocol.ErrCodeInvalidRequest)
	}
	if resp.Message != "Upload session is not in progress" {
		t.Errorf("message = %q, want %q", resp.Message, "Upload session is not in progress")
	}
}

func TestCancelChunkUploadUnknownSession__ReturnsNotFoundEnvelope(t *testing.T) {
	srv := newChunkTestServer(t)
	addSessionRoutes(srv)

	rec := serveSessionRoute(t, srv, "POST", "/api/v1/upload/cancel/missing-session")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 (body %q)", rec.Code, rec.Body.String())
	}
	var resp protocol.ErrorResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode error response %q: %v", rec.Body.String(), err)
	}
	if resp.Code != protocol.ErrCodeNotFound {
		t.Errorf("code = %q, want %q", resp.Code, protocol.ErrCodeNotFound)
	}
}

type resumeResponse struct {
	UploadID        string `json:"upload_id"`
	Filename        string `json:"filename"`
	ChunkSize       int64  `json:"chunk_size"`
	TotalChunks     int    `json:"total_chunks"`
	CompletedChunks []int  `json:"completed_chunks"`
	MissingChunks   []int  `json:"missing_chunks"`
	Status          string `json:"status"`
}

func TestResumeChunkUpload__ReturnsMissingChunkOffsets(t *testing.T) {
	srv := newChunkTestServer(t)
	addSessionRoutes(srv)

	// 15 bytes in three 5-byte chunks; chunk 1 is already stored.
	session, err := srv.db.CreateUploadSession("resume.mp4", 15, 5, 3, nil)
	if err != nil {
		t.Fatalf("CreateUploadSession: %v", err)
	}
	if err := srv.db.UpdateUploadSessionChunks(session.ID, 1); err != nil {
		t.Fatalf("UpdateUploadSessionChunks: %v", err)
	}

	rec := serveSessionRoute(t, srv, "GET", "/api/v1/upload/resume/"+session.ID)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	var resp resumeResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response %q: %v", rec.Body.String(), err)
	}
	if resp.UploadID != session.ID {
		t.Errorf("upload_id = %q, want %q", resp.UploadID, session.ID)
	}
	if resp.Filename != "resume.mp4" {
		t.Errorf("filename = %q, want %q", resp.Filename, "resume.mp4")
	}
	if resp.ChunkSize != 5 || resp.TotalChunks != 3 {
		t.Errorf("chunking = (%d, %d), want (5, 3)", resp.ChunkSize, resp.TotalChunks)
	}
	if len(resp.CompletedChunks) != 1 || resp.CompletedChunks[0] != 1 {
		t.Errorf("completed_chunks = %v, want [1]", resp.CompletedChunks)
	}
	if len(resp.MissingChunks) != 2 || resp.MissingChunks[0] != 0 || resp.MissingChunks[1] != 2 {
		t.Errorf("missing_chunks = %v, want [0 2]", resp.MissingChunks)
	}
	if resp.Status != string(protocol.UploadSessionStatusInProgress) {
		t.Errorf("status = %q, want %q", resp.Status, protocol.UploadSessionStatusInProgress)
	}
}

func TestResumeChunkUploadCompletedSession__ReportsCompletedStatusAndNoMissingChunks(t *testing.T) {
	srv := newChunkTestServer(t)
	addSessionRoutes(srv)

	content := []byte("done")
	session, err := srv.db.CreateUploadSession("done.mp4", int64(len(content)), 4, 1, nil)
	if err != nil {
		t.Fatalf("CreateUploadSession: %v", err)
	}
	if rec := srv.uploadChunk(t, session.ID, 0, content); rec.Code != http.StatusOK {
		t.Fatalf("upload chunk: status %d (body %q)", rec.Code, rec.Body.String())
	}
	if rec := srv.complete(t, session.ID, ""); rec.Code != http.StatusOK {
		t.Fatalf("complete: status %d (body %q)", rec.Code, rec.Body.String())
	}

	rec := serveSessionRoute(t, srv, "GET", "/api/v1/upload/resume/"+session.ID)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	var resp resumeResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response %q: %v", rec.Body.String(), err)
	}
	if resp.Status != string(protocol.UploadSessionStatusCompleted) {
		t.Errorf("status = %q, want %q", resp.Status, protocol.UploadSessionStatusCompleted)
	}
	if len(resp.MissingChunks) != 0 {
		t.Errorf("missing_chunks = %v, want none", resp.MissingChunks)
	}
	if len(resp.CompletedChunks) != 1 || resp.CompletedChunks[0] != 0 {
		t.Errorf("completed_chunks = %v, want [0]", resp.CompletedChunks)
	}
}

func TestUploadFileFromReader__PublishesContentAddressedFileAndCompletesSession(t *testing.T) {
	srv := newChunkTestServer(t)
	// Force multi-chunk chunking: the harness defaults to 10MB chunks.
	srv.handler.chunkSize = 5

	content := []byte("hello world!")
	checksum, err := srv.handler.UploadFileFromReader("video.mp4", int64(len(content)), bytes.NewReader(content))
	if err != nil {
		t.Fatalf("UploadFileFromReader: %v", err)
	}
	if want := sha256Hex(content); checksum != want {
		t.Errorf("checksum = %q, want %q", checksum, want)
	}

	stored, err := os.ReadFile(srv.store.GetFilePath(checksum))
	if err != nil {
		t.Fatalf("read published file: %v", err)
	}
	if !bytes.Equal(stored, content) {
		t.Errorf("published bytes = %q, want %q", stored, content)
	}

	var filename string
	var size int64
	if err := srv.db.GetDB().QueryRow(
		`SELECT filename, size FROM files WHERE checksum = ?`, checksum,
	).Scan(&filename, &size); err != nil {
		t.Fatalf("query files row: %v", err)
	}
	if filename != "video.mp4" || size != int64(len(content)) {
		t.Errorf("files row = (%q, %d), want (video.mp4, %d)", filename, size, len(content))
	}

	var status protocol.UploadSessionStatus
	var fileID string
	if err := srv.db.GetDB().QueryRow(
		`SELECT status, file_id FROM upload_sessions WHERE filename = ?`, "video.mp4",
	).Scan(&status, &fileID); err != nil {
		t.Fatalf("query upload session: %v", err)
	}
	if status != protocol.UploadSessionStatusCompleted {
		t.Errorf("session status = %q, want %q", status, protocol.UploadSessionStatusCompleted)
	}
	if fileID != checksum {
		t.Errorf("session file_id = %q, want %q", fileID, checksum)
	}
}

// failingReader always fails, so the helper hits the chunk-read error path.
type failingReader struct{ err error }

func (f failingReader) Read([]byte) (int, error) { return 0, f.err }

func TestUploadFileFromReaderReadError__ReturnsReaderErrorAndPublishesNothing(t *testing.T) {
	srv := newChunkTestServer(t)
	srv.handler.chunkSize = 5

	readErr := errors.New("connection reset by peer")
	checksum, err := srv.handler.UploadFileFromReader("broken.mp4", 5, failingReader{err: readErr})
	if err == nil {
		t.Fatalf("UploadFileFromReader succeeded with checksum %q, want read error", checksum)
	}
	if !errors.Is(err, readErr) {
		t.Errorf("error = %v, want it to wrap %v", err, readErr)
	}
	if checksum != "" {
		t.Errorf("checksum = %q, want empty", checksum)
	}
	if got := srv.filesDirEntries(t); len(got) != 0 {
		t.Errorf("files dir has %d entries after read failure, want none", len(got))
	}
	if got := srv.fileRecordCount(t); got != 0 {
		t.Errorf("files table has %d rows after read failure, want 0", got)
	}
}

func TestUploadFileFromReaderShortData__ReturnsChunkSizeMismatchAndPublishesNothing(t *testing.T) {
	srv := newChunkTestServer(t)
	srv.handler.chunkSize = 5

	// 10 declared bytes in two chunks, but only 3 bytes are supplied: the
	// first chunk is short of its 5-byte promise, so assembly must refuse.
	checksum, err := srv.handler.UploadFileFromReader("short.mp4", 10, strings.NewReader("abc"))
	if err == nil {
		t.Fatalf("UploadFileFromReader succeeded with checksum %q, want size mismatch", checksum)
	}
	if !errors.Is(err, storage.ErrChunkSizeMismatch) {
		t.Errorf("error = %v, want it to wrap storage.ErrChunkSizeMismatch", err)
	}
	if checksum != "" {
		t.Errorf("checksum = %q, want empty", checksum)
	}
	if got := srv.filesDirEntries(t); len(got) != 0 {
		t.Errorf("files dir has %d entries after short upload, want none", len(got))
	}
	if got := srv.fileRecordCount(t); got != 0 {
		t.Errorf("files table has %d rows after short upload, want 0", got)
	}
}
