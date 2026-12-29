package handlers

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/tsic404/rffmpeg/pkg/protocol"
	"github.com/tsic404/rffmpeg/pkg/server/storage"
)

// blockingDeleteStorage delegates to a real *storage.Storage except
// DeleteChunkDirectory, which signals entry and blocks until released so a
// test can observe whether Shutdown waits for cleanup work.
type blockingDeleteStorage struct {
	*storage.Storage
	entered chan string
	release chan struct{}
}

func (b *blockingDeleteStorage) DeleteChunkDirectory(uploadID string) error {
	b.entered <- uploadID
	<-b.release
	return b.Storage.DeleteChunkDirectory(uploadID)
}

// blockingAssembleStorage pauses completion inside AssembleChunks, before the
// handler registers its cleanup goroutine, and records any cleanup attempt.
type blockingAssembleStorage struct {
	*storage.Storage
	entered      chan struct{}
	release      chan struct{}
	deleteCalled chan string
}

func (b *blockingAssembleStorage) AssembleChunks(uploadID string, totalChunks int, chunkSize, fileSize int64) (string, int64, string, error) {
	b.entered <- struct{}{}
	<-b.release
	return b.Storage.AssembleChunks(uploadID, totalChunks, chunkSize, fileSize)
}

func (b *blockingAssembleStorage) DeleteChunkDirectory(uploadID string) error {
	b.deleteCalled <- uploadID
	return b.Storage.DeleteChunkDirectory(uploadID)
}

func assertShutdownWaitsForCleanup(t *testing.T, handler *ChunkUploadHandler, blocking *blockingDeleteStorage) {
	t.Helper()

	select {
	case <-blocking.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("cleanup goroutine did not reach DeleteChunkDirectory")
	}

	released := false
	defer func() {
		if !released {
			close(blocking.release)
		}
	}()

	shutdownDone := make(chan struct{})
	go func() {
		handler.Shutdown()
		close(shutdownDone)
	}()

	select {
	case <-shutdownDone:
		t.Fatal("Shutdown returned while cleanup was still blocked")
	case <-time.After(100 * time.Millisecond):
	}

	close(blocking.release)
	released = true

	select {
	case <-shutdownDone:
	case <-time.After(2 * time.Second):
		t.Fatal("Shutdown did not return after cleanup was released")
	}
}

func assertChunkResiduePresent(t *testing.T, srv *chunkTestServer, uploadID string) {
	t.Helper()

	if _, err := os.Stat(filepath.Join(srv.baseDir, "chunks", uploadID)); err != nil {
		t.Fatalf("expected chunk directory to remain before sweep: %v", err)
	}
	chunks, err := srv.db.GetUploadChunks(uploadID)
	if err != nil {
		t.Fatalf("GetUploadChunks: %v", err)
	}
	if len(chunks) == 0 {
		t.Fatal("expected chunk records to remain before sweep")
	}
}

func assertPeriodicSweepReclaimsChunks(t *testing.T, srv *chunkTestServer, uploadID string) {
	t.Helper()

	restarted := NewChunkUploadHandler(srv.db, srv.store, DefaultChunkSize)
	restarted.cleanupExpiredSessionsOnce()
	restarted.Shutdown()

	if _, err := os.Stat(filepath.Join(srv.baseDir, "chunks", uploadID)); !os.IsNotExist(err) {
		t.Errorf("chunk directory still exists after periodic sweep (err=%v)", err)
	}
	chunks, err := srv.db.GetUploadChunks(uploadID)
	if err != nil {
		t.Fatalf("GetUploadChunks: %v", err)
	}
	if len(chunks) != 0 {
		t.Errorf("chunk records still exist after periodic sweep: %d rows", len(chunks))
	}
}

func TestShutdownWaitsForCancelCleanup(t *testing.T) {
	srv := newChunkTestServer(t)
	addSessionRoutes(srv)

	blocking := &blockingDeleteStorage{
		Storage: srv.store,
		entered: make(chan string, 1),
		release: make(chan struct{}),
	}
	srv.handler.storage = blocking

	session, err := srv.db.CreateUploadSession("cancel.mp4", 1024, 1024, 1, nil)
	if err != nil {
		t.Fatalf("CreateUploadSession: %v", err)
	}
	if rec := serveSessionRoute(t, srv, "POST", "/api/v1/upload/cancel/"+session.ID); rec.Code != http.StatusOK {
		t.Fatalf("cancel: status %d (body %q)", rec.Code, rec.Body.String())
	}

	assertShutdownWaitsForCleanup(t, srv.handler, blocking)
}

func TestShutdownWaitsForAssemblyCleanup(t *testing.T) {
	srv := newChunkTestServer(t)

	blocking := &blockingDeleteStorage{
		Storage: srv.store,
		entered: make(chan string, 1),
		release: make(chan struct{}),
	}
	srv.handler.storage = blocking

	content := []byte("hello")
	if _, err := srv.handler.UploadFileFromReader("video.mp4", int64(len(content)), bytes.NewReader(content)); err != nil {
		t.Fatalf("UploadFileFromReader: %v", err)
	}

	assertShutdownWaitsForCleanup(t, srv.handler, blocking)
}

// TestShutdownRejectsCleanupRegisteredByActiveCompleteRequest models the HTTP
// drain timeout path: a request is still active after Shutdown returns. Its
// cleanup must not be registered after the wait group has been drained,
// otherwise it can touch the database after main's deferred Close.
func TestShutdownRejectsCleanupRegisteredByActiveCompleteRequest(t *testing.T) {
	srv := newChunkTestServer(t)

	content := []byte("hello")
	session, err := srv.db.CreateUploadSession("late.mp4", int64(len(content)), int64(len(content)), 1, nil)
	if err != nil {
		t.Fatalf("CreateUploadSession: %v", err)
	}
	if rec := srv.uploadChunk(t, session.ID, 0, content); rec.Code != http.StatusOK {
		t.Fatalf("upload chunk: status %d (body %q)", rec.Code, rec.Body.String())
	}

	blocking := &blockingAssembleStorage{
		Storage:      srv.store,
		entered:      make(chan struct{}, 1),
		release:      make(chan struct{}),
		deleteCalled: make(chan string, 1),
	}
	srv.handler.storage = blocking

	body, err := json.Marshal(protocol.ChunkUploadCompleteRequest{
		UploadID: session.ID,
		Checksum: sha256Hex(content),
	})
	if err != nil {
		t.Fatalf("marshal complete request: %v", err)
	}
	response := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		req := httptest.NewRequest("POST", "/api/v1/upload/complete", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer test-token")
		rec := httptest.NewRecorder()
		srv.router.ServeHTTP(rec, req)
		response <- rec
	}()

	select {
	case <-blocking.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("complete request did not reach chunk assembly")
	}

	srv.handler.Shutdown()
	close(blocking.release)

	var fileID string
	select {
	case rec := <-response:
		if rec.Code != http.StatusOK {
			t.Fatalf("complete request: status %d (body %q)", rec.Code, rec.Body.String())
		}
		var completeResp protocol.ChunkUploadCompleteResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &completeResp); err != nil {
			t.Fatalf("decode complete response %q: %v", rec.Body.String(), err)
		}
		if completeResp.FileID == "" {
			t.Fatal("complete response did not include a file id")
		}
		fileID = completeResp.FileID
	case <-time.After(2 * time.Second):
		t.Fatal("complete request did not return after assembly was released")
	}

	select {
	case uploadID := <-blocking.deleteCalled:
		t.Fatalf("cleanup registered after Shutdown returned: DeleteChunkDirectory(%q) ran", uploadID)
	case <-time.After(200 * time.Millisecond):
	}

	assertChunkResiduePresent(t, srv, session.ID)
	assertPeriodicSweepReclaimsChunks(t, srv, session.ID)

	saved, err := srv.db.GetUploadSession(session.ID)
	if err != nil {
		t.Fatalf("GetUploadSession: %v", err)
	}
	if saved.Status != protocol.UploadSessionStatusCompleted {
		t.Errorf("session status = %q, want %q", saved.Status, protocol.UploadSessionStatusCompleted)
	}
	if !saved.FileID.Valid || saved.FileID.String != fileID {
		t.Errorf("session file_id = %v, want %q", saved.FileID, fileID)
	}

	retry := srv.complete(t, session.ID, "")
	if retry.Code != http.StatusOK {
		t.Fatalf("repeat complete: status %d (body %q)", retry.Code, retry.Body.String())
	}
	var retryResp protocol.ChunkUploadCompleteResponse
	if err := json.Unmarshal(retry.Body.Bytes(), &retryResp); err != nil {
		t.Fatalf("decode repeat complete response %q: %v", retry.Body.String(), err)
	}
	if retryResp.FileID != fileID {
		t.Errorf("repeat complete returned %q, want original %q", retryResp.FileID, fileID)
	}
}

func TestShutdownRejectsCleanupFromLateCancelRequest(t *testing.T) {
	srv := newChunkTestServer(t)
	addSessionRoutes(srv)

	blocking := &blockingDeleteStorage{
		Storage: srv.store,
		entered: make(chan string, 1),
		release: make(chan struct{}),
	}
	t.Cleanup(func() { close(blocking.release) })
	srv.handler.storage = blocking

	content := []byte("partial chunk")
	session, err := srv.db.CreateUploadSession("late-cancel.mp4", int64(len(content)), int64(len(content)), 1, nil)
	if err != nil {
		t.Fatalf("CreateUploadSession: %v", err)
	}
	if rec := srv.uploadChunk(t, session.ID, 0, content); rec.Code != http.StatusOK {
		t.Fatalf("upload chunk: status %d (body %q)", rec.Code, rec.Body.String())
	}

	srv.handler.Shutdown()

	if rec := serveSessionRoute(t, srv, "POST", "/api/v1/upload/cancel/"+session.ID); rec.Code != http.StatusOK {
		t.Fatalf("cancel: status %d (body %q)", rec.Code, rec.Body.String())
	}

	select {
	case uploadID := <-blocking.entered:
		t.Fatalf("cleanup registered after Shutdown returned: DeleteChunkDirectory(%q) ran", uploadID)
	case <-time.After(200 * time.Millisecond):
	}

	assertChunkResiduePresent(t, srv, session.ID)
	assertPeriodicSweepReclaimsChunks(t, srv, session.ID)
	if status := srv.sessionStatus(t, session.ID); status != protocol.UploadSessionStatusCancelled {
		t.Errorf("session status = %q, want %q", status, protocol.UploadSessionStatusCancelled)
	}
}
