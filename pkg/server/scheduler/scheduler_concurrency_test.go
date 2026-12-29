package scheduler

import (
	"fmt"
	"path/filepath"
	"sync"
	"testing"

	"github.com/tsic404/rffmpeg/pkg/protocol"
	"github.com/tsic404/rffmpeg/pkg/server/db"
)

// TestConcurrentSchedulingTicksRespectWorkerCapacity verifies that concurrent
// scheduling ticks never dispatch more jobs to a worker than its MaxConcurrent
// allows. Each tick reads a worker snapshot before assigning; without the
// capacity guard in the assignment UPDATE, racing ticks both saw spare
// capacity and both assigned, overloading the worker.
func TestConcurrentSchedulingTicksRespectWorkerCapacity(t *testing.T) {
	database, err := db.New(filepath.Join(t.TempDir(), "scheduler.db"))
	if err != nil {
		t.Fatalf("db.New: %v", err)
	}
	defer database.Close()

	const (
		workerCount  = 3
		maxPerWorker = 2
		jobCount     = 12
		tickCount    = 6
	)
	for i := range workerCount {
		id := fmt.Sprintf("worker-%d", i+1)
		if _, err := database.CreateWorker(id, id, protocol.WorkerCapabilities{
			Encoders:      []string{"libx264"},
			FFmpegVersion: "6.0",
			MaxConcurrent: maxPerWorker,
		}); err != nil {
			t.Fatalf("CreateWorker(%s): %v", id, err)
		}
	}
	for i := range jobCount {
		if _, err := database.CreateJob(
			fmt.Sprintf(`["in_%d.mkv"]`, i),
			`["-c:v","libx264"]`,
			fmt.Sprintf("out_%d.mkv", i),
			false,
		); err != nil {
			t.Fatalf("CreateJob(%d): %v", i, err)
		}
	}

	tickConfig := DefaultConfig()
	tickConfig.MaxJobsPerWorker = maxPerWorker
	tickers := make([]*Scheduler, tickCount)
	for i := range tickers {
		tickers[i] = New(database, tickConfig)
	}

	var wg sync.WaitGroup
	start := make(chan struct{})
	for _, s := range tickers {
		wg.Add(1)
		go func(s *Scheduler) {
			defer wg.Done()
			<-start
			s.schedulePendingJobs()
		}(s)
	}
	close(start)
	wg.Wait()

	totalQueued := 0
	for i := range workerCount {
		id := fmt.Sprintf("worker-%d", i+1)
		active, err := database.GetWorkerActiveJobCount(id)
		if err != nil {
			t.Fatalf("GetWorkerActiveJobCount(%s): %v", id, err)
		}
		if active > maxPerWorker {
			t.Errorf("worker %s has %d active jobs, exceeds MaxConcurrent %d", id, active, maxPerWorker)
		}
		if active != maxPerWorker {
			t.Errorf("worker %s has %d active jobs, want %d after concurrent ticks", id, active, maxPerWorker)
		}
		totalQueued += active
	}

	queued, err := database.GetJobsByStatus(protocol.JobStatusQueued, 100)
	if err != nil {
		t.Fatalf("GetJobsByStatus(queued): %v", err)
	}
	if len(queued) != totalQueued {
		t.Errorf("queued jobs = %d, worker active jobs total = %d", len(queued), totalQueued)
	}
	pending, err := database.GetPendingJobs(100)
	if err != nil {
		t.Fatalf("GetPendingJobs: %v", err)
	}
	if len(pending) != jobCount-workerCount*maxPerWorker {
		t.Errorf("pending jobs = %d, want %d", len(pending), jobCount-workerCount*maxPerWorker)
	}
}
