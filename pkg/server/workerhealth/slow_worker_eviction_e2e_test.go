package workerhealth

import (
	"math"
	"testing"
	"time"

	"github.com/tsic404/rffmpeg/pkg/protocol"
	"github.com/tsic404/rffmpeg/pkg/server/db"
)

// TestThroughputDrivenSlowWorker__evictedAndNotScheduled is the integration distillation
// of the manual E2E verification: slow-worker eviction works on throughput
// (completed jobs per heartbeat interval) alone — no GPU metrics required. Two
// software-encoding workers (libx264, no GPU) diverge in throughput (the slow
// one's ffmpeg is wrapped with `sleep 3`); once both clear MinJobsForEviction,
// the monitor evicts the slow worker on EWMA throughput below cluster median,
// records the audit event, sets the DB flag, and reschedules its in-flight
// jobs. GPU-metric validation stays a leftover for an nvidia-smi environment.
func TestThroughputDrivenSlowWorker__evictedAndNotScheduled(t *testing.T) {
	database := setupTestDB(t)
	defer database.Close()

	// Two workers, both capable of libx264 (software encoding — what the E2E
	// run used). No GPU capability differences; eviction is throughput-only.
	for _, w := range []struct{ id, name string }{
		{"worker-fast", "fast-worker"},
		{"worker-slow", "slow-worker"},
	} {
		if _, err := database.CreateWorker(w.id, w.name, protocol.WorkerCapabilities{
			Encoders:      []string{"libx264"},
			FFmpegVersion: "n9.0.1",
			MaxConcurrent: 1,
		}); err != nil {
			t.Fatalf("Failed to create worker %s: %v", w.id, err)
		}
	}

	stateTable := NewWorkerStateTable(30 * time.Second)

	// Simulate the EWMA convergence real heartbeats produce: the fast worker
	// reports high per-interval throughput, the slow one low (its 3s sleep
	// dominates the 2s heartbeat). Send enough heartbeats to push both past
	// MinJobsForEviction and let EWMA stabilize away from the first sample —
	// a single sample would make the eviction threshold a coin flip on
	// initialization noise. Fast ≈1.5 jobs/s, slow ≈0.1 jobs/s; CompletedJobs
	// is cumulative, crossing MinJobsForEviction(5) after ~6 heartbeats.
	for i := 1; i <= 8; i++ {
		now := time.Now()
		stateTable.UpdateFromHeartbeat(protocol.WorkerHeartbeatPayload{
			WorkerID:      "worker-fast",
			Status:        string(protocol.WorkerStatusBusy),
			JobsPerSec:    1.5,
			CompletedJobs: i,
			Timestamp:     now,
		})
		stateTable.UpdateFromHeartbeat(protocol.WorkerHeartbeatPayload{
			WorkerID:      "worker-slow",
			Status:        string(protocol.WorkerStatusBusy),
			JobsPerSec:    0.1,
			CompletedJobs: i,
			Timestamp:     now,
		})
	}

	// Monitor wired exactly like cmd/server: state table set, scheduler set.
	monitor := New(database, Config{
		HeartbeatTimeout:    30 * time.Second,
		OfflineThreshold:    10 * time.Minute,
		HealthCheckInterval: 1 * time.Second,
		MaxRetryCount:       3,
	})
	mockSched := &mockScheduler{}
	monitor.SetScheduler(mockSched)
	monitor.SetStateTable(stateTable)

	// Run the eviction detection — this is what the monitor ticker fires
	// every HealthCheckInterval in the real server.
	monitor.detectSlowWorkers()

	// 1. The slow worker is evicted in the DB (MarkWorkerEvicted was called).
	evicted, err := database.IsWorkerEvicted("worker-slow")
	if err != nil {
		t.Fatalf("Failed to check slow worker eviction: %v", err)
	}
	if !evicted {
		t.Fatal("Expected worker-slow to be evicted in DB (throughput below median/SlowNodeThreshold)")
	}

	// 2. The fast worker is NOT evicted — eviction targets the slow node only.
	if evicted, _ := database.IsWorkerEvicted("worker-fast"); evicted {
		t.Error("Expected worker-fast to remain non-evicted")
	}

	// 3. An eviction audit event was recorded for the slow worker carrying
	// the throughput-below-median reason, so operators can trace the decision.
	events, err := database.GetEvictionEventsByWorker("worker-slow", 10)
	if err != nil {
		t.Fatalf("Failed to get eviction events for worker-slow: %v", err)
	}
	if len(events) == 0 {
		t.Fatal("Expected at least one eviction event for worker-slow")
	}
	if events[0].EventType != db.EvictionEventEvicted {
		t.Errorf("Expected most recent event type 'evicted', got %s", events[0].EventType)
	}
	if events[0].CurrentThroughput >= events[0].ClusterMedian {
		t.Errorf("Expected evicted worker throughput (%.4f) below cluster median (%.4f)",
			events[0].CurrentThroughput, events[0].ClusterMedian)
	}

	// 4. The scheduler was triggered to reschedule in-flight jobs away from
	// the newly-evicted worker (same path migration/failover uses).
	if !mockSched.rescheduleCalled {
		t.Error("Expected scheduler.TriggerReschedule to be called after eviction")
	}

	// 5. The evicted worker is excluded from the schedulable pool —
	// GetSchedulableWorkers filters evicted=1, so the slow node gets no new
	// work until it recovers.
	schedulable, err := database.GetSchedulableWorkers()
	if err != nil {
		t.Fatalf("Failed to get schedulable workers: %v", err)
	}
	for _, w := range schedulable {
		if w.ID == "worker-slow" {
			t.Error("Evicted worker-slow must not appear in the schedulable worker pool")
		}
	}
}

// TestRecoveredThroughput__clearsEvictionAndReschedules verifies the companion path:
// once the previously-slow worker's throughput recovers within
// RecoveryThreshold of the cluster median, the monitor clears its eviction
// flag and records a recovery audit event — restoring it to the schedulable
// pool. This is the throughput-only recovery the E2E environment would observe
// if the slow worker's ffmpeg wrapper were removed.
func TestRecoveredThroughput__clearsEvictionAndReschedules(t *testing.T) {
	database := setupTestDB(t)
	defer database.Close()

	for _, w := range []struct{ id, name string }{
		{"worker-fast", "fast-worker"},
		{"worker-slow", "slow-worker"},
	} {
		if _, err := database.CreateWorker(w.id, w.name, protocol.WorkerCapabilities{
			Encoders:      []string{"libx264"},
			FFmpegVersion: "n9.0.1",
			MaxConcurrent: 1,
		}); err != nil {
			t.Fatalf("Failed to create worker %s: %v", w.id, err)
		}
	}

	stateTable := NewWorkerStateTable(30 * time.Second)
	for i := 1; i <= 8; i++ {
		now := time.Now()
		stateTable.UpdateFromHeartbeat(protocol.WorkerHeartbeatPayload{
			WorkerID: "worker-fast", Status: string(protocol.WorkerStatusBusy),
			JobsPerSec: 1.5, CompletedJobs: i, Timestamp: now,
		})
		stateTable.UpdateFromHeartbeat(protocol.WorkerHeartbeatPayload{
			WorkerID: "worker-slow", Status: string(protocol.WorkerStatusBusy),
			JobsPerSec: 0.1, CompletedJobs: i, Timestamp: now,
		})
	}

	monitor := New(database, Config{
		HeartbeatTimeout:    30 * time.Second,
		OfflineThreshold:    10 * time.Minute,
		HealthCheckInterval: 1 * time.Second,
		MaxRetryCount:       3,
	})
	monitor.SetStateTable(stateTable)

	// Evict the slow worker first.
	monitor.detectSlowWorkers()
	if evicted, _ := database.IsWorkerEvicted("worker-slow"); !evicted {
		t.Fatal("Expected worker-slow to be evicted before recovery test")
	}

	// The slow worker speeds up: many high-throughput heartbeats drive its
	// EWMA above median/RecoveryThreshold. EWMA smoothing (α=0.4) converges
	// toward the new throughput over enough samples.
	for range 15 {
		stateTable.UpdateFromHeartbeat(protocol.WorkerHeartbeatPayload{
			WorkerID: "worker-slow", Status: string(protocol.WorkerStatusBusy),
			JobsPerSec: 1.4, CompletedJobs: MinJobsForEviction + 20, Timestamp: time.Now(),
		})
	}

	monitor.detectSlowWorkers()

	// Eviction cleared in DB.
	if evicted, err := database.IsWorkerEvicted("worker-slow"); err != nil {
		t.Fatalf("Failed to check eviction after recovery: %v", err)
	} else if evicted {
		t.Error("Expected worker-slow eviction cleared after throughput recovery")
	}

	// Recovery audit event recorded.
	events, err := database.GetEvictionEventsByWorker("worker-slow", 10)
	if err != nil {
		t.Fatalf("Failed to get eviction events for worker-slow: %v", err)
	}
	hasRecovery := false
	for _, e := range events {
		if e.EventType == db.EvictionEventRecovered {
			hasRecovery = true
			break
		}
	}
	if !hasRecovery {
		t.Error("Expected a recovery audit event for worker-slow")
	}

	// Worker is back in the schedulable pool.
	schedulable, err := database.GetSchedulableWorkers()
	if err != nil {
		t.Fatalf("Failed to get schedulable workers after recovery: %v", err)
	}
	found := false
	for _, w := range schedulable {
		if w.ID == "worker-slow" {
			found = true
			break
		}
	}
	if !found {
		t.Error("Expected recovered worker-slow to be back in the schedulable pool")
	}
}

// TestIdleWorker__notSeededIntoMedianOrEvicted covers the
// load-drain misjudgment: the healthy worker's EWMA decays toward zero (never
// reaching it) while the recovered worker's samples set a high median, and a
// check cycle in that state used to evict the idle worker. An idle worker has
// no current throughput to judge, so it must leave the median sample pool and
// never be marked.
func TestIdleWorker__notSeededIntoMedianOrEvicted(t *testing.T) {
	database := setupTestDB(t)
	defer database.Close()

	for _, w := range []struct{ id, name string }{
		{"worker-fast", "fast-worker"},
		{"worker-slow", "slow-worker"},
		{"worker-other", "other-worker"},
	} {
		if _, err := database.CreateWorker(w.id, w.name, protocol.WorkerCapabilities{
			Encoders:      []string{"libx264"},
			FFmpegVersion: "n9.0.1",
			MaxConcurrent: 1,
		}); err != nil {
			t.Fatalf("Failed to create worker %s: %v", w.id, err)
		}
	}

	stateTable := NewWorkerStateTable(30 * time.Second)

	// Injection window active: worker-slow reports a fraction of its real
	// throughput and is evicted, worker-fast and worker-other stay healthy.
	for i := 1; i <= 8; i++ {
		now := time.Now()
		for _, w := range []struct {
			id   string
			rate float64
		}{{"worker-fast", 1.6}, {"worker-slow", 0.08}, {"worker-other", 1.64}} {
			stateTable.UpdateFromHeartbeat(protocol.WorkerHeartbeatPayload{
				WorkerID: w.id, Status: string(protocol.WorkerStatusBusy),
				JobsPerSec: w.rate, ActiveJobs: []string{"job-" + w.id}, CompletedJobs: i, Timestamp: now,
			})
		}
	}

	monitor := New(database, Config{
		HeartbeatTimeout:    30 * time.Second,
		OfflineThreshold:    10 * time.Minute,
		HealthCheckInterval: 1 * time.Second,
		MaxRetryCount:       3,
	})
	monitor.SetStateTable(stateTable)
	monitor.detectSlowWorkers()

	if evicted, err := database.IsWorkerEvicted("worker-slow"); err != nil || !evicted {
		t.Fatalf("Precondition: worker-slow should be evicted, evicted=%v err=%v", evicted, err)
	}

	// The injection window lapses (worker-slow reports real throughput) in the
	// same stretch of cycles in which the load drains: worker-fast finishes its
	// job and reports zero throughput with no active jobs.
	for range 14 {
		now := time.Now()
		for _, w := range []struct {
			id   string
			rate float64
		}{{"worker-slow", 1.6}, {"worker-other", 1.64}} {
			stateTable.UpdateFromHeartbeat(protocol.WorkerHeartbeatPayload{
				WorkerID: w.id, Status: string(protocol.WorkerStatusBusy),
				JobsPerSec: w.rate, ActiveJobs: []string{"job-" + w.id}, CompletedJobs: 40, Timestamp: now,
			})
		}
		stateTable.UpdateFromHeartbeat(protocol.WorkerHeartbeatPayload{
			WorkerID: "worker-fast", Status: "online",
			JobsPerSec: 0, CompletedJobs: 40, Timestamp: now,
		})
	}

	// The decayed EWMA is nonzero, which is what kept the idle worker inside the
	// eviction evaluation instead of the idle filter.
	fast, _ := stateTable.Get("worker-fast")
	if fast.EWMAJobsPerSec == 0 {
		t.Fatalf("Precondition: expected a nonzero EWMA decay tail, got %f", fast.EWMAJobsPerSec)
	}

	monitor.detectSlowWorkers()

	// 1. The idle healthy worker is not evicted on its decayed EWMA.
	if evicted, err := database.IsWorkerEvicted("worker-fast"); err != nil {
		t.Fatalf("Failed to check worker-fast eviction: %v", err)
	} else if evicted {
		t.Error("Expected idle worker-fast to remain non-evicted (no throughput sample, no jobs)")
	}

	// 2. The recovered worker is still restored in that same cycle.
	if evicted, err := database.IsWorkerEvicted("worker-slow"); err != nil {
		t.Fatalf("Failed to check worker-slow eviction: %v", err)
	} else if evicted {
		t.Error("Expected worker-slow eviction cleared by its throughput recovery")
	}

	// 3. The idle worker left the median sample pool: the reported median is the
	// mean of the two workers that still report throughput.
	slow, _ := stateTable.Get("worker-slow")
	other, _ := stateTable.Get("worker-other")
	wantMedian := (slow.EWMAJobsPerSec + other.EWMAJobsPerSec) / 2
	if got := stateTable.ClusterMedian(); math.Abs(got-wantMedian) > 1e-9 {
		t.Errorf("ClusterMedian = %f, want %f (idle worker must not seed the median)", got, wantMedian)
	}
}

// TestCollapsedSamplePool__keepsExistingEviction pins the exclusivity of
// the recovery path: an evicted worker stays evicted when the median sample
// pool drops below two samples. Clearing the mark there would return the
// worker to scheduling on a sampling gap instead of a throughput recovery.
func TestCollapsedSamplePool__keepsExistingEviction(t *testing.T) {
	database := setupTestDB(t)
	defer database.Close()

	for _, w := range []struct{ id, name string }{
		{"worker-fast", "fast-worker"},
		{"worker-slow", "slow-worker"},
	} {
		if _, err := database.CreateWorker(w.id, w.name, protocol.WorkerCapabilities{
			Encoders:      []string{"libx264"},
			FFmpegVersion: "n9.0.1",
			MaxConcurrent: 1,
		}); err != nil {
			t.Fatalf("Failed to create worker %s: %v", w.id, err)
		}
	}

	stateTable := NewWorkerStateTable(30 * time.Second)
	for i := 1; i <= 8; i++ {
		now := time.Now()
		stateTable.UpdateFromHeartbeat(protocol.WorkerHeartbeatPayload{
			WorkerID: "worker-fast", Status: string(protocol.WorkerStatusBusy),
			JobsPerSec: 1.5, ActiveJobs: []string{"job-fast"}, CompletedJobs: i, Timestamp: now,
		})
		stateTable.UpdateFromHeartbeat(protocol.WorkerHeartbeatPayload{
			WorkerID: "worker-slow", Status: string(protocol.WorkerStatusBusy),
			JobsPerSec: 0.1, ActiveJobs: []string{"job-slow"}, CompletedJobs: i, Timestamp: now,
		})
	}

	monitor := New(database, Config{
		HeartbeatTimeout:    30 * time.Second,
		OfflineThreshold:    10 * time.Minute,
		HealthCheckInterval: 1 * time.Second,
		MaxRetryCount:       3,
	})
	mockSched := &mockScheduler{}
	monitor.SetScheduler(mockSched)
	monitor.SetStateTable(stateTable)

	monitor.detectSlowWorkers()
	if evicted, err := database.IsWorkerEvicted("worker-slow"); err != nil || !evicted {
		t.Fatalf("Precondition: worker-slow should be evicted, evicted=%v err=%v", evicted, err)
	}

	// The healthy worker drains and leaves the median sample pool after two
	// consecutive zero-throughput heartbeats; the evicted worker still holds
	// its long job, so it is the pool's only remaining sample.
	for range MinZeroSamplesForIdle + 1 {
		now := time.Now()
		stateTable.UpdateFromHeartbeat(protocol.WorkerHeartbeatPayload{
			WorkerID: "worker-fast", Status: "online",
			JobsPerSec: 0, CompletedJobs: 30, Timestamp: now,
		})
		stateTable.UpdateFromHeartbeat(protocol.WorkerHeartbeatPayload{
			WorkerID: "worker-slow", Status: string(protocol.WorkerStatusBusy),
			JobsPerSec: 0, ActiveJobs: []string{"job-slow"}, CompletedJobs: 30, Timestamp: now,
		})
	}
	if median := stateTable.ClusterMedian(); median != 0 {
		t.Fatalf("Precondition: expected a collapsed sample pool (median 0), got %f", median)
	}

	mockSched.rescheduleCalled = false
	monitor.detectSlowWorkers()

	// 1. The mark survives the collapse: no recovery without recovered throughput.
	if evicted, err := database.IsWorkerEvicted("worker-slow"); err != nil {
		t.Fatalf("Failed to check eviction after pool collapse: %v", err)
	} else if !evicted {
		t.Error("Expected worker-slow to stay evicted while the sample pool is too small to judge")
	}

	// 2. No recovery audit event was written for the collapsed cycle.
	events, err := database.GetEvictionEventsByWorker("worker-slow", 10)
	if err != nil {
		t.Fatalf("Failed to get eviction events for worker-slow: %v", err)
	}
	if len(events) == 0 || events[0].EventType != db.EvictionEventEvicted {
		t.Errorf("Expected the newest event to remain 'evicted', got %+v", events)
	}

	// 3. No state change means no reschedule is triggered.
	if mockSched.rescheduleCalled {
		t.Error("Expected no reschedule when the eviction state is unchanged")
	}

	// 4. The evicted worker is still out of the schedulable pool.
	schedulable, err := database.GetSchedulableWorkers()
	if err != nil {
		t.Fatalf("Failed to get schedulable workers: %v", err)
	}
	for _, w := range schedulable {
		if w.ID == "worker-slow" {
			t.Error("Evicted worker-slow must not re-enter the schedulable pool on pool collapse")
		}
	}
}
