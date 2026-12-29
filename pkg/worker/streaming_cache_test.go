package worker

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/tsic404/rffmpeg/pkg/pathutil"
	"github.com/tsic404/rffmpeg/pkg/protocol"
	"github.com/tsic404/rffmpeg/pkg/worker/gpu"
)

// putRecordingCache records Put attempts so tests can assert whether the
// worker tried to store a job's output in the cache.
type putRecordingCache struct {
	*Cache
	mu      sync.Mutex
	putKeys []string
}

func (c *putRecordingCache) Put(key string, sourcePath string, ttlOverride ...time.Duration) error {
	c.mu.Lock()
	c.putKeys = append(c.putKeys, key)
	c.mu.Unlock()
	return c.Cache.Put(key, sourcePath, ttlOverride...)
}

func (c *putRecordingCache) putCalls() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.putKeys...)
}

// TestProcessJob_StreamingOutputSkipsCachePut is the regression test for
// C-96: streaming outputs go to stdout with no local output file, so the
// worker must not attempt to cache them.
func TestProcessJob_StreamingOutputSkipsCachePut(t *testing.T) {
	tmpDir := t.TempDir()

	ffmpegPath, err := writeStdoutMockFFmpeg(tmpDir)
	if err != nil {
		t.Fatalf("failed to create mock ffmpeg: %v", err)
	}

	mockSrv := newStdoutOrderMockServer()
	defer mockSrv.Close()

	cache, err := NewCache(CacheConfig{
		Enabled: true,
		Dir:     filepath.Join(tmpDir, "cache"),
		TTL:     24 * time.Hour,
	})
	if err != nil {
		t.Fatalf("NewCache failed: %v", err)
	}
	t.Cleanup(cache.Stop)

	recorder := &putRecordingCache{Cache: cache}

	workerTempDir := filepath.Join(tmpDir, "worker-temp")
	if err := os.MkdirAll(workerTempDir, 0755); err != nil {
		t.Fatalf("mkdir worker-temp: %v", err)
	}

	executor := NewExecutor(ffmpegPath, 30*time.Second)
	client := NewClient(mockSrv.URL, "test-worker-001", "")

	rewriteAdapter := NewRewriteAdapter()
	rewriteAdapter.config.Enabled = false

	retryExecutor := NewRetryExecutor(executor, DefaultRetryConfig())

	w := &Worker{
		id:                 "test-worker-001",
		name:               "test-worker",
		client:             client,
		executor:           executor,
		retryExecutor:      retryExecutor,
		rewriteAdapter:     rewriteAdapter,
		cache:              recorder,
		tempDir:            workerTempDir,
		activeJobs:         make(map[string]context.CancelFunc),
		heartbeatInterval:  30 * time.Second,
		pollInterval:       5 * time.Second,
		lastHeartbeatTime:  time.Now(),
		ffprobeExecutor:    NewFFprobeExecutor(""),
		pixelFormatChecker: nil,
		gpuDetector:        gpu.NewDetector(),
		sharedFS:           pathutil.NewSpace(tmpDir),
	}

	ctx := context.Background()
	jobCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	job := protocol.JobInfo{
		ID:              "test-job-streaming-no-cache",
		InputFiles:      []string{testUploadID("input-001")},
		Args:            []string{"-i", "<INPUT_FILE>", "-f", "mp4", "-"},
		OutputFilename:  "-",
		StreamingOutput: true,
	}

	w.processJob(jobCtx, job, cancel, false)

	if puts := recorder.putCalls(); len(puts) != 0 {
		t.Errorf("streaming job must not write to cache, got %d Put call(s) (keys=%v)", len(puts), puts)
	}
	if got := cache.Stats().EntryCount; got != 0 {
		t.Errorf("streaming job must leave cache empty, got %d entr(ies)", got)
	}
}
