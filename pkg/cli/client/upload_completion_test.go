package client

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tsic404/rffmpeg/pkg/protocol"
)

// swapUploadHTTPClient replaces the upload client factory for one test and
// returns the restore function.
func swapUploadHTTPClient(fn func(time.Duration) *http.Client) func() {
	previous := uploadHTTPClient
	uploadHTTPClient = fn
	return func() { uploadHTTPClient = previous }
}

// completeRecorder captures each completion request the fixture receives.
type completeRecorder struct {
	mu     sync.Mutex
	bodies []string
}

func (r *completeRecorder) record(body []byte) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.bodies = append(r.bodies, string(body))
	return len(r.bodies)
}

func (r *completeRecorder) calls() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.bodies)
}

func (r *completeRecorder) body(i int) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.bodies[i]
}

// hijackTruncatedComplete answers 200 with a Content-Length longer than the
// body it writes, then closes the connection: the client sees the response
// headers and loses the JSON mid-body.
func hijackTruncatedComplete(w http.ResponseWriter, r *http.Request) {
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		panic("test fixture: response writer does not support hijacking")
	}
	conn, buf, err := hijacker.Hijack()
	if err != nil {
		panic(fmt.Sprintf("test fixture: hijack: %v", err))
	}
	defer conn.Close()
	io.WriteString(buf, "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 512\r\n\r\n{\"file_id\":\"")
	_ = buf.Flush()
}

// hijackBareEOF closes the connection before any response headers are sent,
// which the client reports as a bare EOF.
func hijackBareEOF(w http.ResponseWriter, r *http.Request) {
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		panic("test fixture: response writer does not support hijacking")
	}
	conn, _, err := hijacker.Hijack()
	if err != nil {
		panic(fmt.Sprintf("test fixture: hijack: %v", err))
	}
	conn.Close()
}

// TestUploadFileChunkedCompletionBudgetCoversWholeFile drives the real chunked
// upload against an HTTP fixture and asserts the completion request is issued
// with the whole-file transfer budget. Reverting the completion call to the
// shared control-plane client builds no completion client at all; sizing it by
// the chunk value records the chunk budget instead of the whole-file one. Both
// fail here without needing a slow disk.
func TestUploadFileChunkedCompletionBudgetCoversWholeFile(t *testing.T) {
	const fileSize = LargeFileThreshold + 1
	path := filepath.Join(t.TempDir(), "large.bin")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatalf("create upload input: %v", err)
	}
	if err := file.Truncate(fileSize); err != nil {
		t.Fatalf("truncate upload input: %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("close upload input: %v", err)
	}

	var budgets []time.Duration
	restore := swapUploadHTTPClient(func(timeout time.Duration) *http.Client {
		budgets = append(budgets, timeout)
		return &http.Client{Timeout: timeout}
	})
	defer restore()

	recorder := &completeRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/upload/init":
			var init protocol.ChunkUploadInitRequest
			if err := json.NewDecoder(r.Body).Decode(&init); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			total := int((init.FileSize + init.ChunkSize - 1) / init.ChunkSize)
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(protocol.ChunkUploadInitResponse{
				UploadID:    "upload-budget",
				ChunkSize:   init.ChunkSize,
				TotalChunks: total,
			})
		case strings.HasPrefix(r.URL.Path, "/api/v1/upload/chunk/"):
			if err := r.ParseMultipartForm(DefaultChunkSize + 1<<20); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"message":"Chunk uploaded successfully"}`)
		case r.URL.Path == "/api/v1/upload/complete":
			body, _ := io.ReadAll(r.Body)
			recorder.record(body)
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"file_id":"file-from-server"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client := New(server.URL, "test-token")
	fileID, err := client.UploadFileChunked(path, DefaultChunkSize)
	if err != nil {
		t.Fatalf("UploadFileChunked: %v", err)
	}
	if fileID != "file-from-server" {
		t.Fatalf("file id = %q, want file-from-server", fileID)
	}
	if got := recorder.calls(); got != 1 {
		t.Fatalf("completion requests = %d, want 1 (a clean response must not be resent)", got)
	}

	want := calculateTransferTimeout(fileSize)
	if want <= DefaultTimeout {
		t.Fatalf("fixture too small: whole-file budget %v does not exceed DefaultTimeout %v", want, DefaultTimeout)
	}
	if len(budgets) == 0 {
		t.Fatal("no upload client was built for the completion request")
	}
	if last := budgets[len(budgets)-1]; last != want {
		t.Fatalf("completion budget = %v, want the whole-file budget %v (chunk budget is %v, DefaultTimeout is %v)",
			last, want, calculateTransferTimeout(DefaultChunkSize), DefaultTimeout)
	}
}

// TestCompleteChunkedUploadResendsAfterTruncatedResponse proves a completion
// whose response body is lost mid-JSON is resent exactly once with the same
// upload id and checksum, and that the server's stored file id is returned.
func TestCompleteChunkedUploadResendsAfterTruncatedResponse(t *testing.T) {
	recorder := &completeRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if recorder.record(body) == 1 {
			hijackTruncatedComplete(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"file_id":"file-after-retry"}`)
	}))
	defer server.Close()

	var budgets []time.Duration
	restore := swapUploadHTTPClient(func(timeout time.Duration) *http.Client {
		budgets = append(budgets, timeout)
		return &http.Client{Timeout: timeout}
	})
	defer restore()

	client := New(server.URL, "test-token")
	fileID, err := client.completeChunkedUpload("upload-1", "checksum-1", LargeFileThreshold+1)
	if err != nil {
		t.Fatalf("completeChunkedUpload: %v", err)
	}
	if fileID != "file-after-retry" {
		t.Fatalf("file id = %q, want file-after-retry", fileID)
	}
	if got := recorder.calls(); got != 2 {
		t.Fatalf("completion requests = %d, want exactly 2 (one lost response plus one resend)", got)
	}
	if recorder.body(0) != recorder.body(1) {
		t.Fatalf("resend body differs: first %s, second %s", recorder.body(0), recorder.body(1))
	}
	var sent protocol.ChunkUploadCompleteRequest
	if err := json.Unmarshal([]byte(recorder.body(0)), &sent); err != nil {
		t.Fatalf("decode recorded completion request: %v", err)
	}
	if sent.UploadID != "upload-1" || sent.Checksum != "checksum-1" {
		t.Fatalf("resend used upload_id=%q checksum=%q, want the same session upload-1/checksum-1", sent.UploadID, sent.Checksum)
	}
	want := calculateTransferTimeout(LargeFileThreshold + 1)
	if len(budgets) == 0 || budgets[len(budgets)-1] != want {
		t.Fatalf("completion budgets = %v, want the whole-file budget %v", budgets, want)
	}
}

// TestCompleteChunkedUploadResendsAfterBareEOF covers a connection that dies
// before the response headers: the client sees EOF, not a timeout, and must
// still use the idempotent resend instead of failing the upload.
func TestCompleteChunkedUploadResendsAfterBareEOF(t *testing.T) {
	recorder := &completeRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if recorder.record(body) == 1 {
			hijackBareEOF(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"file_id":"file-after-eof"}`)
	}))
	defer server.Close()

	client := New(server.URL, "test-token")
	fileID, err := client.completeChunkedUpload("upload-eof", "checksum-eof", 1024)
	if err != nil {
		t.Fatalf("completeChunkedUpload: %v", err)
	}
	if fileID != "file-after-eof" {
		t.Fatalf("file id = %q, want file-after-eof", fileID)
	}
	if got := recorder.calls(); got != 2 {
		t.Fatalf("completion requests = %d, want exactly 2 for one bare EOF plus one resend", got)
	}
	if recorder.body(0) != recorder.body(1) {
		t.Fatalf("resend body differs: first %s, second %s", recorder.body(0), recorder.body(1))
	}
}

// TestCompleteChunkedUploadDoesNotResendRejection pins that a server-authored
// rejection is final: no resend, and the server's message reaches the caller.
func TestCompleteChunkedUploadDoesNotResendRejection(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusInsufficientStorage} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var calls int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				atomic.AddInt32(&calls, 1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(status)
				io.WriteString(w, `{"code":"invalid_request","message":"Failed to assemble file: chunk 3 missing"}`)
			}))
			defer server.Close()

			client := New(server.URL, "test-token")
			_, err := client.completeChunkedUpload("upload-rejected", "checksum", 1024)
			if err == nil || !strings.Contains(err.Error(), "chunk 3 missing") {
				t.Fatalf("error = %v, want the server's rejection message", err)
			}
			if got := atomic.LoadInt32(&calls); got != 1 {
				t.Fatalf("completion requests = %d, want 1 (business rejections are not retried)", got)
			}
		})
	}
}
