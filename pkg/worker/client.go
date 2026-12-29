package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/tsic404/rffmpeg/pkg/addrpolicy"
	"github.com/tsic404/rffmpeg/pkg/pathutil"
	"github.com/tsic404/rffmpeg/pkg/protocol"
	"github.com/tsic404/rffmpeg/pkg/worker/gpu"
)

// apiSuffix is the canonical API path appended to a normalized root URL.
const apiSuffix = "/api/v1"

// ErrJobConflict is returned when the server rejects a terminal status update
// with HTTP 409 Conflict: the job has already reached a terminal state (or the
// reporting worker no longer owns it). A late worker report racing a CLI
// cancel or a concurrent completion is a benign lost race — the job's final
// state is already correct, so callers should log at info level, not error.
var ErrJobConflict = errors.New("job already in terminal state or not owned by this worker")

// IsConflict reports whether err is a 409 Conflict from a terminal-status
// update. Callers use it to suppress benign log noise from lost races.
func IsConflict(err error) bool { return errors.Is(err, ErrJobConflict) }

// ErrPullConflict is returned when the server rejects a job pull with HTTP 409
// Conflict: the worker is offline (its jobs were already migrated) or evicted
// from scheduling (slow-node detection). Both are transient, recoverable
// conditions.
var ErrPullConflict = errors.New("worker offline or evicted from scheduling")

// IsPullConflict reports whether err is a 409 Conflict from a job pull.
func IsPullConflict(err error) bool { return errors.Is(err, ErrPullConflict) }

// ErrWorkerEvicted marks the evicted (slow-node) case reported by the server
// via the pull or heartbeat endpoints. An evicted worker must not re-register
// (C-79): the mark is released by throughput recovery or an operator's manual
// clear, never by the worker itself.
var ErrWorkerEvicted = errors.New("worker evicted from scheduling")

// IsWorkerEvicted reports whether err indicates slow-node eviction (as opposed
// to offline). Pull and heartbeat errors both surface this via the server's
// worker_evicted code.
func IsWorkerEvicted(err error) bool { return errors.Is(err, ErrWorkerEvicted) }

// MaxRemoteInputBytes caps the size of files downloaded from remote URLs via
// DownloadInput. Server-side file downloads are already bounded by the
// server's own upload limits; remote URLs have no such bound.
const MaxRemoteInputBytes int64 = 20 * 1024 * 1024 * 1024 // 20GB

// transportError marks a transport-layer failure from dataClient.Do during a
// remote-URL download: the request never received a response (DNS lookup,
// connection refused/reset, TLS handshake, timeout). DownloadInput wraps only
// dataClient.Do errors in this type so callers can distinguish "input URL
// genuinely unreachable" from size-limit, HTTP-status, and local disk errors
// via errors.As, without string matching.
type transportError struct {
	err error
}

func (e *transportError) Error() string {
	return fmt.Sprintf("failed to download file: %v", e.err)
}

func (e *transportError) Unwrap() error { return e.err }

// Client is the HTTP client for communicating with the server
type Client struct {
	baseURL    string
	httpClient *http.Client // control plane: register/heartbeat/pull/status — short timeout
	dataClient *http.Client // data plane: file download/upload — long timeout
	// remoteClient fetches user-provided remote input URLs only. Its transport
	// judges every resolved target address and pins the connection to a judged
	// one (C-128), which the shared data client must not do: it also talks to
	// the operator-configured server, which may legitimately live on a
	// loopback or private address.
	remoteClient *http.Client
	workerID     string
	workerMu     sync.RWMutex
	token        string
	// inputAuthHeader is the raw Authorization value for user-provided remote
	// input URLs. Kept apart from token so the API-channel PSK can never leak
	// to an external server.
	inputAuthHeader string
}

// NewClient creates a new client for server communication.
// The baseURL should be the server address (e.g., "http://localhost:8080");
// a user-supplied trailing /api/v1 (with or without trailing slashes) is
// stripped so each request builder can re-append it as the canonical prefix.
func NewClient(baseURL, workerID, token string) *Client {
	normalizedURL := normalizeBaseURL(baseURL)

	return &Client{
		baseURL:  normalizedURL,
		workerID: workerID,
		token:    token,
		httpClient: &http.Client{
			Timeout: 15 * time.Second, // control-plane requests must fail fast; a hung heartbeat gets the worker marked offline
		},
		dataClient: &http.Client{
			Timeout: 30 * time.Minute, // large media transfers need a generous ceiling
		},
		remoteClient: addrpolicy.NewRemoteInputClient(30 * time.Minute),
	}
}

// normalizeBaseURL strips a trailing /api/v1 (with or without trailing
// slashes) from a server root URL. Each request builder appends its own
// /api/v1-relative path, so a user-supplied "http://host/api/v1" would
// otherwise produce "http://host/api/v1/api/v1/..." and fail with 404.
// This mirrors the CLI's normalizeServerURL so both sides accept the same
// URLs.
func normalizeBaseURL(baseURL string) string {
	baseURL = strings.TrimSuffix(baseURL, "/")
	baseURL = strings.TrimSuffix(baseURL, apiSuffix)
	return strings.TrimSuffix(baseURL, "/")
}

// setAuthHeader sets the Authorization header if a token is configured
func (c *Client) setAuthHeader(req *http.Request) {
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
}

// SetInputAuthHeader sets the raw Authorization value injected when
// DownloadInput fetches a user-provided remote URL. The value is sent verbatim
// (no format validation), so operators can supply any scheme ("Bearer ...",
// "Basic ...", ...). It never falls back to the API token: that PSK protects
// the rffmpeg API channel only and must not reach an external server.
func (c *Client) SetInputAuthHeader(header string) {
	c.inputAuthHeader = header
}

// SetWorkerID updates the worker identity used in API paths and payloads.
// It exists because re-registration (after a server restart) swaps the
// worker ID while other goroutines may concurrently send heartbeats or pull
// jobs; the swap must not race with those reads.
func (c *Client) SetWorkerID(workerID string) {
	c.workerMu.Lock()
	defer c.workerMu.Unlock()
	c.workerID = workerID
}

// getWorkerID returns the current worker identity.
func (c *Client) getWorkerID() string {
	c.workerMu.Lock()
	defer c.workerMu.Unlock()
	return c.workerID
}

// Register registers the worker with the server
func (c *Client) Register(name string, caps protocol.WorkerCapabilities) (string, error) {
	req := protocol.WorkerRegisterRequest{
		WorkerID:     c.getWorkerID(),
		Name:         name,
		Capabilities: caps,
	}

	resp, err := c.doRequest("POST", "/workers/register", req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	var result protocol.WorkerRegisterResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return "", fmt.Errorf("failed to decode response: %w", err)
	}

	return result.WorkerID, nil
}

// Heartbeat sends a heartbeat to the server and returns any cancelled job IDs.
// gpuMetrics carries GPU utilization samples. When Metrics.Valid is false the
// GPU fields are sent as 0, which receivers treat as "no sample available";
// a valid sample with UtilPct == 0 is a real 0% reading and must survive the
// wire. Valid samples may come from nvidia-smi, intel_gpu_top, or
// amdgpu sysfs.
func (c *Client) Heartbeat(status protocol.WorkerStatus, activeJobs []string, jobsPerSec float64, completedJobs int, gpuMetrics gpu.Metrics) ([]string, error) {
	req := protocol.WorkerHeartbeatRequest{
		WorkerID:        c.getWorkerID(),
		Status:          status,
		ActiveJobs:      activeJobs,
		JobsPerSec:      jobsPerSec,
		CompletedJobs:   completedJobs,
		GPUUtilPct:      gpuMetrics.UtilPct,
		GPUMemUsedMB:    gpuMetrics.MemUsedMB,
		GPUMetricsValid: gpuMetrics.Valid,
	}

	resp, err := c.doRequest("POST", "/workers/heartbeat", req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	var result protocol.WorkerHeartbeatResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return result.CancelledJobs, nil
}

// GetJob fetches one job's server-side state. Streaming jobs use it to poll
// for cancellation: the heartbeat response is the designed cancel backstop,
// but its default 30s cadence is far past the bound a Ctrl+C must meet. The
// caller's context bounds the request, so a stop or a slow status endpoint
// never leaves the poll goroutine holding an in-flight request.
func (c *Client) GetJob(ctx context.Context, jobID string) (*protocol.JobInfo, error) {
	resp, err := c.doRequestContext(ctx, "GET", "/jobs/"+url.PathEscape(jobID), nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	var result protocol.JobStatusResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("failed to decode job response: %w", err)
	}
	return &result.Job, nil
}

// PullJobs pulls pending jobs assigned to this worker
func (c *Client) PullJobs() ([]protocol.JobInfo, error) {
	url := fmt.Sprintf("%s%s/workers/%s/jobs", c.baseURL, apiSuffix, url.PathEscape(c.getWorkerID()))

	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	c.setAuthHeader(req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to pull jobs: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusConflict {
			// A 409 conflates two recoverable states: offline (server restart —
			// recover by re-registering) and evicted (slow node — back off). The
			// response code distinguishes them; an undecodable body or an unknown
			// code is treated as evicted (conservative backoff) rather than
			// offline, since C-79 forbids a marked worker from re-registering.
			var errResp protocol.ErrorResponse
			if err := json.NewDecoder(resp.Body).Decode(&errResp); err != nil {
				return nil, fmt.Errorf("%w: %w: pull jobs failed with status: %d (undecodable body)", ErrPullConflict, ErrWorkerEvicted, resp.StatusCode)
			}
			switch errResp.Code {
			case protocol.ErrCodeWorkerEvicted:
				return nil, fmt.Errorf("%w: %w: pull jobs failed with status: %d", ErrPullConflict, ErrWorkerEvicted, resp.StatusCode)
			case protocol.ErrCodeConflict:
				return nil, fmt.Errorf("%w: pull jobs failed with status: %d", ErrPullConflict, resp.StatusCode)
			default:
				return nil, fmt.Errorf("%w: %w: pull jobs failed with status: %d (unknown code %q)", ErrPullConflict, ErrWorkerEvicted, resp.StatusCode, errResp.Code)
			}
		}
		return nil, fmt.Errorf("pull jobs failed with status: %d", resp.StatusCode)
	}

	var result protocol.WorkerJobPullResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return result.Jobs, nil
}

// DownloadInput downloads an input file from the server or directly from a
// remote URL.
// If fileID is an absolute http/https URL it is fetched directly through the
// address-policy client, whose dialer judges the resolved target and refuses a
// denied one before any connection exists, and whose redirect hook re-judges
// every hop (C-128). Otherwise it is treated as a server-side file ID and
// fetched from the server. The context aborts the transfer and the copy when
// the job is cancelled.
func (c *Client) DownloadInput(ctx context.Context, fileID, destPath string) error {
	var downloadURL string
	var req *http.Request
	var err error
	remote := pathutil.IsHTTPRemoteURL(fileID)

	if remote {
		downloadURL = fileID
		req, err = http.NewRequestWithContext(ctx, "GET", downloadURL, nil)
		if err != nil {
			return fmt.Errorf("failed to create request for URL %s: %w", fileID, err)
		}
		// The API PSK (c.token) is never sent to an external URL — that would
		// leak the rffmpeg channel credential to an arbitrary third party.
		// Operators that need authenticated remote input configure
		// input_auth_header instead; it is injected verbatim.
		if c.inputAuthHeader != "" {
			req.Header.Set("Authorization", c.inputAuthHeader)
		}
	} else {
		// Server file ID — fetch from server
		downloadURL = fmt.Sprintf("%s%s/files/%s", c.baseURL, apiSuffix, url.PathEscape(fileID))
		req, err = http.NewRequestWithContext(ctx, "GET", downloadURL, nil)
		if err != nil {
			return fmt.Errorf("failed to create request: %w", err)
		}
		c.setAuthHeader(req)
	}
	httpClient := c.dataClient
	if remote {
		httpClient = c.remoteClient
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return &transportError{err: err}
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download failed with status: %d", resp.StatusCode)
	}

	// Create destination directory if needed
	if err := os.MkdirAll(filepath.Dir(destPath), 0755); err != nil {
		return fmt.Errorf("failed to create directory: %w", err)
	}

	// Create the file
	file, err := os.Create(destPath)
	if err != nil {
		return fmt.Errorf("failed to create file: %w", err)
	}
	defer file.Close()

	// Copy the content with a hard size cap: a hostile remote URL must not
	// be able to fill the disk unbounded via DownloadInput.
	limited := io.LimitReader(resp.Body, MaxRemoteInputBytes)
	written, err := io.Copy(file, limited)
	if err != nil {
		return fmt.Errorf("failed to write file: %w", err)
	}
	if written >= MaxRemoteInputBytes {
		return fmt.Errorf("remote input exceeds maximum size of %d bytes", MaxRemoteInputBytes)
	}

	return nil
}

// UpdateJob updates the job status on the server.
func (c *Client) UpdateJob(jobID string, status protocol.JobStatus, exitCode int, errMsg string, cached bool) error {
	return c.UpdateJobWithFailure(jobID, status, exitCode, errMsg, cached, "", "")
}

// UpdateJobWithFailure updates the job status with optional failure classification.
//
// pushConnections is the optional terminal connection list of a push job. It is
// variadic so reports that carry no list send none at all: the server keeps the
// stored list instead of clearing it.
func (c *Client) UpdateJobWithFailure(jobID string, status protocol.JobStatus, exitCode int, errMsg string, cached bool, failureType, failureDetails string, pushConnections ...protocol.PushConnection) error {
	req := protocol.JobUpdateRequest{
		Status:          status,
		ExitCode:        exitCode,
		Error:           errMsg,
		Cached:          cached,
		FailureType:     failureType,
		FailureDetails:  failureDetails,
		WorkerID:        c.getWorkerID(), // ownership guard: server rejects stale reports from a worker that lost the job
		PushConnections: pushConnections,
	}

	url := fmt.Sprintf("%s%s/jobs/%s", c.baseURL, apiSuffix, url.PathEscape(jobID))
	jsonBody, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("failed to marshal request: %w", err)
	}

	httpReq, err := http.NewRequest("PATCH", url, bytes.NewReader(jsonBody))
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	c.setAuthHeader(httpReq)

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return fmt.Errorf("failed to update job: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		// 409 Conflict: the job already reached a terminal state (e.g. CLI
		// cancel raced the worker's timeout/completion report) or the
		// reporting worker no longer owns it. The final state is already
		// correct, so surface a typed error callers can suppress instead of
		// a generic status string that reads as a server fault.
		if resp.StatusCode == http.StatusConflict {
			return fmt.Errorf("%w: update job failed with status: %d", ErrJobConflict, resp.StatusCode)
		}
		return fmt.Errorf("update job failed with status: %d", resp.StatusCode)
	}

	return nil
}

// SendStderrChunk sends a stderr chunk to the server for real-time log streaming
// without changing the job status. This prevents race conditions where a late
// stderr flush could overwrite a completed status.
func (c *Client) SendStderrChunk(jobID string, chunk string) error {
	req := protocol.JobUpdateRequest{
		StderrChunk: chunk,
		WorkerID:    c.getWorkerID(),
	}

	url := fmt.Sprintf("%s%s/jobs/%s", c.baseURL, apiSuffix, url.PathEscape(jobID))
	jsonBody, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("failed to marshal request: %w", err)
	}

	httpReq, err := http.NewRequest("PATCH", url, bytes.NewReader(jsonBody))
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	c.setAuthHeader(httpReq)

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return fmt.Errorf("failed to send stderr chunk: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("send stderr chunk failed with status: %d", resp.StatusCode)
	}

	return nil
}

// SendStdoutChunk sends a stdout chunk to the server for real-time output streaming.
// This is used in streaming output mode where ffmpeg writes to stdout instead of a file.
// The chunk is arbitrary binary data, so it is base64-encoded before JSON transport:
// encoding/json would otherwise replace invalid UTF-8 bytes with U+FFFD.
func (c *Client) SendStdoutChunk(jobID string, chunk []byte) error {
	req := protocol.JobUpdateRequest{
		StdoutChunk: protocol.EncodeStdoutChunk(chunk),
		WorkerID:    c.getWorkerID(),
	}

	url := fmt.Sprintf("%s%s/jobs/%s", c.baseURL, apiSuffix, url.PathEscape(jobID))
	jsonBody, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("failed to marshal request: %w", err)
	}

	httpReq, err := http.NewRequest("PATCH", url, bytes.NewReader(jsonBody))
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	c.setAuthHeader(httpReq)

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return fmt.Errorf("failed to send stdout chunk: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("send stdout chunk failed with status: %d", resp.StatusCode)
	}
	return nil
}

// UploadOutput uploads an output file to the server. The body is streamed
// through a pipe with an explicit Content-Length (file size plus multipart
// overhead) so the whole file is never buffered in memory and the server can
// pre-flight disk space against a known body size.
func (c *Client) UploadOutput(jobID, filePath string) error {
	file, err := os.Open(filePath)
	if err != nil {
		return fmt.Errorf("failed to open file: %w", err)
	}
	defer file.Close()

	fileInfo, err := file.Stat()
	if err != nil {
		return fmt.Errorf("failed to stat file: %w", err)
	}

	pr, pw := io.Pipe()
	writer := multipart.NewWriter(pw)

	// Exact multipart body size. Without it the transport sends chunked and the
	// server sees Content-Length -1, which skips its disk-space pre-flight.
	contentLength := calculateMultipartSize(writer.Boundary(), fileInfo.Size(), filepath.Base(filePath))

	// Feed the multipart body from a goroutine: io.Pipe is synchronous, so
	// the writer must run concurrently with the HTTP client's reads.
	errChan := make(chan error, 1)
	go func() {
		defer close(errChan)
		part, perr := writer.CreateFormFile("file", filepath.Base(filePath))
		if perr != nil {
			pw.CloseWithError(fmt.Errorf("failed to create form file: %w", perr))
			return
		}
		if _, cerr := io.Copy(part, file); cerr != nil {
			pw.CloseWithError(fmt.Errorf("failed to copy file content: %w", cerr))
			return
		}
		pw.CloseWithError(writer.Close())
	}()

	// worker_id identifies the uploader: the server refuses an upload from a
	// worker that no longer owns the job (migrated after a heartbeat timeout).
	url := fmt.Sprintf("%s%s/jobs/%s/output?worker_id=%s", c.baseURL, apiSuffix, url.PathEscape(jobID),
		url.QueryEscape(c.getWorkerID()))
	httpReq, err := http.NewRequest("POST", url, pr)
	if err != nil {
		pr.Close()
		return fmt.Errorf("failed to create request: %w", err)
	}
	httpReq.Header.Set("Content-Type", writer.FormDataContentType())
	httpReq.ContentLength = contentLength
	c.setAuthHeader(httpReq)
	resp, err := c.dataClient.Do(httpReq)
	if err != nil {
		pr.Close()
		return fmt.Errorf("failed to upload output: %w", err)
	}
	defer resp.Body.Close()

	if copyErr := <-errChan; copyErr != nil {
		return copyErr
	}

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		var env protocol.ErrorResponse
		if jsonErr := json.Unmarshal(body, &env); jsonErr == nil && env.Message != "" {
			return fmt.Errorf("upload output failed with status: %d: %s", resp.StatusCode, env.Message)
		}
		msg := strings.TrimSpace(string(body))
		if msg != "" {
			return fmt.Errorf("upload output failed with status: %d: %s", resp.StatusCode, msg)
		}
		return fmt.Errorf("upload output failed with status: %d", resp.StatusCode)
	}

	return nil
}

// calculateMultipartSize returns the exact byte size of the multipart body
// UploadOutput streams for a single "file" part with the given boundary, file
// size, and filename.
func calculateMultipartSize(boundary string, fileSize int64, filename string) int64 {
	// Wire layout:
	// --boundary\r\n
	// Content-Disposition: form-data; name="file"; filename="..."\r\n
	// Content-Type: application/octet-stream\r\n
	// \r\n
	// [file content]
	// \r\n--boundary--\r\n
	preamble := fmt.Sprintf("--%s\r\n", boundary)
	contentDisposition := fmt.Sprintf("Content-Disposition: form-data; name=\"file\"; filename=\"%s\"\r\n", escapeMultipartQuotes(filename))
	contentType := "Content-Type: application/octet-stream\r\n"
	headerEnd := "\r\n"
	epilogue := fmt.Sprintf("\r\n--%s--\r\n", boundary)

	return int64(len(preamble)+len(contentDisposition)+len(contentType)+len(headerEnd)) +
		fileSize +
		int64(len(epilogue))
}

// escapeMultipartQuotes mirrors mime/multipart's internal escapeQuotes: the
// stdlib escapes " and \ inside form-data parameter values, so the size must
// measure the escaped form or a filename containing a quote disagrees with the
// real body and truncates the request.
func escapeMultipartQuotes(s string) string {
	s = strings.ReplaceAll(s, "\\", "\\\\")
	s = strings.ReplaceAll(s, "\"", "\\\"")
	return s
}

// doRequest is a helper for making JSON requests
func (c *Client) doRequest(method, path string, body interface{}) (*http.Response, error) {
	return c.doRequestContext(context.Background(), method, path, body)
}

// doRequestContext is doRequest bounded by ctx: a caller that abandons the
// request (watcher stop, per-poll deadline) never leaves it in flight.
func (c *Client) doRequestContext(ctx context.Context, method, path string, body interface{}) (*http.Response, error) {
	url := c.baseURL + apiSuffix + path

	var reqBody io.Reader
	if body != nil {
		jsonBody, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("failed to marshal request: %w", err)
		}
		reqBody = bytes.NewReader(jsonBody)
	}

	req, err := http.NewRequestWithContext(ctx, method, url, reqBody)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	c.setAuthHeader(req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request failed: %w", err)
	}

	if resp.StatusCode >= 400 {
		defer resp.Body.Close()
		var errResp protocol.ErrorResponse
		if err := json.NewDecoder(resp.Body).Decode(&errResp); err == nil {
			if errResp.Code == protocol.ErrCodeWorkerEvicted {
				return nil, fmt.Errorf("%w: %s", ErrWorkerEvicted, errResp.Message)
			}
			return nil, fmt.Errorf("%s: %s", errResp.Code, errResp.Message)
		}
		return nil, fmt.Errorf("request failed with status: %d", resp.StatusCode)
	}

	return resp, nil
}
