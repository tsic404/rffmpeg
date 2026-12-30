package handlers

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/tsic404/rffmpeg/pkg/protocol"
	"github.com/tsic404/rffmpeg/pkg/server/storage"
)

// gatedSaveStorage pauses the first SaveChunk inside the handler so the test
// can start a completion while a chunk upload is still in flight.
type gatedSaveStorage struct {
	*storage.Storage
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (g *gatedSaveStorage) SaveChunk(uploadID string, chunkIndex int, reader io.Reader) (string, int64, string, error) {
	g.once.Do(func() {
		close(g.entered)
		<-g.release
	})
	return g.Storage.SaveChunk(uploadID, chunkIndex, reader)
}

func buildChunkUploadRequest(t *testing.T, uploadID string, chunkIndex int, data []byte) *http.Request {
	t.Helper()

	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, err := writer.CreateFormFile("chunk", "chunk")
	if err != nil {
		t.Fatalf("CreateFormFile: %v", err)
	}
	if _, err := part.Write(data); err != nil {
		t.Fatalf("write chunk: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close multipart writer: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/upload/chunk/"+uploadID+"/"+strconv.Itoa(chunkIndex), &body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set("Authorization", "Bearer test-token")
	return req
}

func buildCompleteChunkRequest(t *testing.T, uploadID string) *http.Request {
	t.Helper()

	body, err := json.Marshal(protocol.ChunkUploadCompleteRequest{UploadID: uploadID})
	if err != nil {
		t.Fatalf("marshal complete request: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/upload/complete", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer test-token")
	return req
}

// Completion must not interleave with a chunk upload of the same session: if
// it assembled and cleaned up while the chunk was still in flight, the chunk
// would be written afterwards as an orphan (C-40, C-41).
func TestUploadChunkSerializesWithComplete(t *testing.T) {
	srv := newChunkTestServer(t)

	content := []byte("in-flight chunk payload")
	checksum := sha256Hex(content)

	session, err := srv.db.CreateUploadSession("video.mp4", int64(len(content)), int64(len(content)), 1, &checksum)
	if err != nil {
		t.Fatalf("CreateUploadSession: %v", err)
	}

	gate := &gatedSaveStorage{
		Storage: srv.store,
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}
	srv.handler.storage = gate

	uploadReq := buildChunkUploadRequest(t, session.ID, 0, content)
	uploadDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		srv.router.ServeHTTP(rec, uploadReq)
		uploadDone <- rec
	}()

	select {
	case <-gate.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("chunk upload never reached SaveChunk")
	}

	completeReq := buildCompleteChunkRequest(t, session.ID)
	completeDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		srv.router.ServeHTTP(rec, completeReq)
		completeDone <- rec
	}()

	select {
	case rec := <-completeDone:
		t.Fatalf("completion ran while the chunk was still in flight: status %d, body %s", rec.Code, rec.Body.String())
	case <-time.After(200 * time.Millisecond):
	}

	close(gate.release)

	if rec := <-uploadDone; rec.Code != http.StatusOK {
		t.Fatalf("upload status = %d, want 200 (body: %s)", rec.Code, rec.Body.String())
	}
	rec := <-completeDone
	if rec.Code != http.StatusOK {
		t.Fatalf("complete status = %d, want 200 (body: %s)", rec.Code, rec.Body.String())
	}

	var resp protocol.ChunkUploadCompleteResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal complete response: %v", err)
	}
	if resp.FileID != checksum {
		t.Errorf("file id = %q, want %q", resp.FileID, checksum)
	}

	stored, err := os.ReadFile(filepath.Join(srv.baseDir, "files", checksum))
	if err != nil {
		t.Fatalf("read assembled file: %v", err)
	}
	if !bytes.Equal(stored, content) {
		t.Errorf("assembled content = %q, want %q", stored, content)
	}
}
