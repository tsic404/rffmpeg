package db_test

import (
	"errors"
	"sync"
	"testing"

	"github.com/tsic404/rffmpeg/pkg/protocol"
)

// TestAssignJobToWorkerEnforcesCapacityUnderConcurrency verifies that
// concurrent assignments to one worker can never push its active (running +
// queued) jobs past MaxConcurrent. Before the capacity COUNT became part of
// the assignment UPDATE, every racing caller checked stale worker state and
// all of them succeeded.
func TestAssignJobToWorkerEnforcesCapacityUnderConcurrency(t *testing.T) {
	database, cleanup := setupIntegrityDB(t)
	defer cleanup()

	if _, err := database.CreateWorker("w1", "w1", protocol.WorkerCapabilities{
		Encoders:      []string{"libx264"},
		FFmpegVersion: "6.0",
		MaxConcurrent: 2,
	}); err != nil {
		t.Fatalf("CreateWorker: %v", err)
	}

	jobs := createNJobs(t, database, 8)

	var wg sync.WaitGroup
	results := make(chan error, len(jobs))
	for _, job := range jobs {
		wg.Add(1)
		go func(jobID string) {
			defer wg.Done()
			results <- database.AssignJobToWorker(jobID, "w1")
		}(job.ID)
	}
	wg.Wait()
	close(results)

	assigned, atCapacity := 0, 0
	for err := range results {
		switch {
		case err == nil:
			assigned++
		case errors.Is(err, protocol.ErrWorkerAtCapacity):
			atCapacity++
		default:
			t.Fatalf("unexpected assignment error: %v", err)
		}
	}
	if assigned != 2 || atCapacity != 6 {
		t.Fatalf("assignments: %d succeeded, %d rejected; want 2 and 6", assigned, atCapacity)
	}

	active, err := database.GetWorkerActiveJobCount("w1")
	if err != nil {
		t.Fatalf("GetWorkerActiveJobCount: %v", err)
	}
	if active != 2 {
		t.Fatalf("active jobs for w1 = %d, want 2", active)
	}

	queued, err := database.GetJobsByStatus(protocol.JobStatusQueued, 100)
	if err != nil {
		t.Fatalf("GetJobsByStatus(queued): %v", err)
	}
	if len(queued) != 2 {
		t.Fatalf("queued jobs = %d, want 2", len(queued))
	}
	pending, err := database.GetPendingJobs(100)
	if err != nil {
		t.Fatalf("GetPendingJobs: %v", err)
	}
	if len(pending) != 6 {
		t.Fatalf("pending jobs = %d, want 6", len(pending))
	}
	for _, job := range pending {
		if job.WorkerID.Valid {
			t.Fatalf("rejected job %s kept worker_id %q", job.ID, job.WorkerID.String)
		}
	}
}

// TestAssignJobToWorkerCapacityDefaultsAndExplicitLimit verifies the two
// capacity sources: an unset worker MaxConcurrent defaults to 1, while the
// scheduler's explicit limit overrides it so selection and assignment agree.
func TestAssignJobToWorkerCapacityDefaultsAndExplicitLimit(t *testing.T) {
	database, cleanup := setupIntegrityDB(t)
	defer cleanup()

	if _, err := database.CreateWorker("w-default", "w-default", protocol.WorkerCapabilities{
		Encoders:      []string{"libx264"},
		FFmpegVersion: "6.0",
	}); err != nil {
		t.Fatalf("CreateWorker(w-default): %v", err)
	}
	if _, err := database.CreateWorker("w-explicit", "w-explicit", protocol.WorkerCapabilities{
		Encoders:      []string{"libx264"},
		FFmpegVersion: "6.0",
	}); err != nil {
		t.Fatalf("CreateWorker(w-explicit): %v", err)
	}
	if _, err := database.CreateWorker("w-other", "w-other", protocol.WorkerCapabilities{
		Encoders:      []string{"libx264"},
		FFmpegVersion: "6.0",
		MaxConcurrent: 1,
	}); err != nil {
		t.Fatalf("CreateWorker(w-other): %v", err)
	}

	jobs := createNJobs(t, database, 6)
	if err := database.AssignJobToWorker(jobs[0].ID, "w-default"); err != nil {
		t.Fatalf("AssignJobToWorker(w-default, first): %v", err)
	}
	if err := database.AssignJobToWorker(jobs[1].ID, "w-default"); !errors.Is(err, protocol.ErrWorkerAtCapacity) {
		t.Fatalf("AssignJobToWorker(w-default, second) = %v, want ErrWorkerAtCapacity", err)
	}

	for i := 2; i < 5; i++ {
		if err := database.AssignJobToWorkerWithMaxConcurrency(jobs[i].ID, "w-explicit", 3); err != nil {
			t.Fatalf("AssignJobToWorkerWithMaxConcurrency(job %d): %v", i, err)
		}
	}
	if err := database.AssignJobToWorkerWithMaxConcurrency(jobs[5].ID, "w-explicit", 3); !errors.Is(err, protocol.ErrWorkerAtCapacity) {
		t.Fatalf("AssignJobToWorkerWithMaxConcurrency past cap = %v, want ErrWorkerAtCapacity", err)
	}

	// A capacity rejection leaves the job pending and assignable elsewhere,
	// while an already-assigned job cannot be claimed by another worker.
	if err := database.AssignJobToWorker(jobs[5].ID, "w-other"); err != nil {
		t.Fatalf("AssignJobToWorker(rejected job, w-other): %v", err)
	}
	if err := database.AssignJobToWorker(jobs[0].ID, "w-other"); !errors.Is(err, protocol.ErrJobNotOwned) {
		t.Fatalf("AssignJobToWorker(already assigned) = %v, want ErrJobNotOwned", err)
	}
}
