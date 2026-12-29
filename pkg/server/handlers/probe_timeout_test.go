package handlers

import (
	"context"
	"testing"
	"time"

	"github.com/tsic404/rffmpeg/pkg/protocol"
	"github.com/tsic404/rffmpeg/pkg/server/db"
	"github.com/tsic404/rffmpeg/pkg/server/storage"
	"github.com/tsic404/rffmpeg/pkg/server/workerhealth"
)

// When the probe wait budget expires the job is still live; it must be
// cancelled so the worker does not keep transcribing after the client got 504.
func TestWaitForProbeTerminalCancelsJobOnWaitTimeout(t *testing.T) {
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

	jobTimeout := 60 * time.Second
	job, err := database.CreateJobWithStreaming("[]", "[]", "probe_result.json", false, false, &jobTimeout, "[]")
	if err != nil {
		t.Fatalf("CreateJobWithStreaming: %v", err)
	}

	finalJob, err := h.waitForProbeTerminal(context.Background(), job.ID, 20*time.Millisecond)
	if err != nil {
		t.Fatalf("waitForProbeTerminal: %v", err)
	}
	if finalJob != nil {
		t.Fatalf("final job = %+v, want nil on wait timeout", finalJob)
	}

	updated, err := database.GetJob(job.ID)
	if err != nil {
		t.Fatalf("GetJob: %v", err)
	}
	if updated.Status != protocol.JobStatusCancelled {
		t.Errorf("job status = %q, want %q", updated.Status, protocol.JobStatusCancelled)
	}
}
