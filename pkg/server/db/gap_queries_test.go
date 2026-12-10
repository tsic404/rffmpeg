package db_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/tsic404/rffmpeg/pkg/protocol"
	"github.com/tsic404/rffmpeg/pkg/server/db"
	"github.com/tsic404/rffmpeg/pkg/server/db/dbtest"
)

func newGapWorker(t *testing.T, database *db.Database, id string, encoders, decoders []string) *db.Worker {
	t.Helper()
	worker, err := database.CreateWorker(id, id, protocol.WorkerCapabilities{
		Encoders:      encoders,
		Decoders:      decoders,
		FFmpegVersion: "test",
		MaxConcurrent: 1,
	})
	if err != nil {
		t.Fatalf("CreateWorker(%s): %v", id, err)
	}
	return worker
}

// newGapAssignedJob creates a pending job and commits it to workerID as queued.
func newGapAssignedJob(t *testing.T, database *db.Database, workerID string) *db.Job {
	t.Helper()
	job, err := database.CreateJob(`[]`, `[]`, "out.mkv", false)
	if err != nil {
		t.Fatalf("CreateJob: %v", err)
	}
	if err := database.AssignJobToWorker(job.ID, workerID); err != nil {
		t.Fatalf("AssignJobToWorker(%s): %v", job.ID, err)
	}
	return job
}

func TestJobExists__trueForInsertedAndFalseAfterDeletion(t *testing.T) {
	database, cleanup := setupDBTest(t)
	defer cleanup()

	job, err := database.CreateJob(`["in.mkv"]`, `["-c:v","copy"]`, "out.mkv", false)
	if err != nil {
		t.Fatalf("CreateJob: %v", err)
	}

	exists, err := database.JobExists(job.ID)
	if err != nil {
		t.Fatalf("JobExists(%s): %v", job.ID, err)
	}
	if !exists {
		t.Fatalf("JobExists(%s) = false, want true for the inserted job", job.ID)
	}

	exists, err = database.JobExists("00000000-0000-0000-0000-000000000000")
	if err != nil {
		t.Fatalf("JobExists(missing): %v", err)
	}
	if exists {
		t.Fatal("JobExists(missing) = true, want false for an absent ID")
	}

	if _, err := database.GetDB().Exec(`DELETE FROM jobs WHERE id = ?`, job.ID); err != nil {
		t.Fatalf("delete job: %v", err)
	}
	exists, err = database.JobExists(job.ID)
	if err != nil {
		t.Fatalf("JobExists(%s) after delete: %v", job.ID, err)
	}
	if exists {
		t.Fatalf("JobExists(%s) = true after deletion, want false", job.ID)
	}
}

func TestGetAllDecoders__returnsUniqueUnionAcrossWorkers(t *testing.T) {
	database, cleanup := setupDBTest(t)
	defer cleanup()

	newGapWorker(t, database, "dec-worker-1", nil, []string{"h264", "hevc"})
	newGapWorker(t, database, "dec-worker-2", nil, []string{"hevc", "av1"})

	decoders, err := database.GetAllDecoders()
	if err != nil {
		t.Fatalf("GetAllDecoders: %v", err)
	}

	got := make(map[string]int, len(decoders))
	for _, decoder := range decoders {
		got[decoder]++
	}
	if len(decoders) != 3 {
		t.Fatalf("GetAllDecoders() returned %v, want 3 unique decoders", decoders)
	}
	for _, want := range []string{"h264", "hevc", "av1"} {
		if got[want] != 1 {
			t.Errorf("decoder %q appears %d times in %v, want exactly once", want, got[want], decoders)
		}
	}
}

func TestGetAllDecoders__emptyWhenNoWorkerListsDecoders(t *testing.T) {
	database, cleanup := setupDBTest(t)
	defer cleanup()

	decoders, err := database.GetAllDecoders()
	if err != nil {
		t.Fatalf("GetAllDecoders: %v", err)
	}
	if len(decoders) != 0 {
		t.Fatalf("GetAllDecoders() = %v, want empty with no workers", decoders)
	}
}

func TestGetWorkerCompletedJobCount__countsOnlyCompletedJobsForTheWorker(t *testing.T) {
	database, cleanup := setupDBTest(t)
	defer cleanup()

	newGapWorker(t, database, "count-worker-1", []string{"libx264"}, nil)
	newGapWorker(t, database, "count-worker-2", []string{"libx264"}, nil)

	completed1 := newGapAssignedJob(t, database, "count-worker-1")
	failed1 := newGapAssignedJob(t, database, "count-worker-1")
	queued1 := newGapAssignedJob(t, database, "count-worker-1")
	completed2 := newGapAssignedJob(t, database, "count-worker-2")

	exitZero := 0
	if err := dbtest.SetJobStatus(t, database, completed1.ID, protocol.JobStatusCompleted, &exitZero, nil, nil, nil); err != nil {
		t.Fatalf("stage completed job 1: %v", err)
	}
	if err := dbtest.SetJobStatus(t, database, completed2.ID, protocol.JobStatusCompleted, &exitZero, nil, nil, nil); err != nil {
		t.Fatalf("stage completed job 2: %v", err)
	}
	msg := "ffmpeg failed"
	exitOne := 1
	if err := dbtest.SetJobStatus(t, database, failed1.ID, protocol.JobStatusFailed, &exitOne, &msg, nil, nil); err != nil {
		t.Fatalf("stage failed job: %v", err)
	}

	count, err := database.GetWorkerCompletedJobCount("count-worker-1")
	if err != nil {
		t.Fatalf("GetWorkerCompletedJobCount(count-worker-1): %v", err)
	}
	if count != 1 {
		t.Fatalf("completed count for count-worker-1 = %d, want 1 (only the completed job; failed and queued excluded)", count)
	}

	count, err = database.GetWorkerCompletedJobCount("count-worker-2")
	if err != nil {
		t.Fatalf("GetWorkerCompletedJobCount(count-worker-2): %v", err)
	}
	if count != 1 {
		t.Fatalf("completed count for count-worker-2 = %d, want 1", count)
	}

	count, err = database.GetWorkerCompletedJobCount("count-worker-unknown")
	if err != nil {
		t.Fatalf("GetWorkerCompletedJobCount(unknown): %v", err)
	}
	if count != 0 {
		t.Fatalf("completed count for an unknown worker = %d, want 0", count)
	}

	// queued1 must remain active, not completed, for the assertion above.
	if got, _ := database.GetJob(queued1.ID); got.Status != protocol.JobStatusQueued {
		t.Fatalf("staged queued job status = %q, want queued", got.Status)
	}
}

func TestGetIdleWorkersByEncoderWithJobCount__ordersByActiveThenCompletedJobs(t *testing.T) {
	database, cleanup := setupDBTest(t)
	defer cleanup()

	newGapWorker(t, database, "sort-worker-a", []string{"libx264"}, nil)
	newGapWorker(t, database, "sort-worker-b", []string{"libx264"}, nil)
	newGapWorker(t, database, "sort-worker-c", []string{"libx264"}, nil)

	// worker-a: two active (queued) jobs, no completed jobs.
	newGapAssignedJob(t, database, "sort-worker-a")
	newGapAssignedJob(t, database, "sort-worker-a")
	// Order the initial query by heartbeat so worker-a (the busiest) comes
	// first: the comparator must then move it behind the idle workers.
	for rank, id := range []string{"sort-worker-a", "sort-worker-b", "sort-worker-c"} {
		aged := time.Now().Add(-time.Duration(rank+1) * time.Minute)
		if _, err := database.GetDB().Exec(`UPDATE workers SET last_heartbeat = ? WHERE id = ?`, aged, id); err != nil {
			t.Fatalf("set heartbeat for %s: %v", id, err)
		}
	}

	// worker-b: no active jobs, five completed.
	// worker-c: no active jobs, one completed.
	exitZero := 0
	for range 5 {
		job := newGapAssignedJob(t, database, "sort-worker-b")
		if err := dbtest.SetJobStatus(t, database, job.ID, protocol.JobStatusCompleted, &exitZero, nil, nil, nil); err != nil {
			t.Fatalf("stage completed job for sort-worker-b: %v", err)
		}
	}
	jobC := newGapAssignedJob(t, database, "sort-worker-c")
	if err := dbtest.SetJobStatus(t, database, jobC.ID, protocol.JobStatusCompleted, &exitZero, nil, nil, nil); err != nil {
		t.Fatalf("stage completed job for sort-worker-c: %v", err)
	}

	workers, err := database.GetIdleWorkersByEncoderWithJobCount("libx264", 0)
	if err != nil {
		t.Fatalf("GetIdleWorkersByEncoderWithJobCount: %v", err)
	}
	if len(workers) != 3 {
		t.Fatalf("returned %d workers, want 3", len(workers))
	}

	order := []string{workers[0].Worker.ID, workers[1].Worker.ID, workers[2].Worker.ID}
	wantOrder := []string{"sort-worker-c", "sort-worker-b", "sort-worker-a"}
	for i := range wantOrder {
		if order[i] != wantOrder[i] {
			t.Fatalf("order = %v, want %v (active ascending, then completed ascending)", order, wantOrder)
		}
	}
	if workers[0].ActiveJobs != 0 || workers[0].CompletedJobs != 1 {
		t.Errorf("worker-c counts = (%d,%d), want (0,1)", workers[0].ActiveJobs, workers[0].CompletedJobs)
	}
	if workers[1].ActiveJobs != 0 || workers[1].CompletedJobs != 5 {
		t.Errorf("worker-b counts = (%d,%d), want (0,5)", workers[1].ActiveJobs, workers[1].CompletedJobs)
	}
	if workers[2].ActiveJobs != 2 || workers[2].CompletedJobs != 0 {
		t.Errorf("worker-a counts = (%d,%d), want (2,0)", workers[2].ActiveJobs, workers[2].CompletedJobs)
	}
}

func TestGetAllEncoders__returnsUniqueUnionAcrossWorkers(t *testing.T) {
	database, cleanup := setupDBTest(t)
	defer cleanup()

	newGapWorker(t, database, "enc-worker-1", []string{"libx264", "h264_nvenc"}, nil)
	newGapWorker(t, database, "enc-worker-2", []string{"h264_nvenc", "libx265"}, nil)

	encoders, err := database.GetAllEncoders()
	if err != nil {
		t.Fatalf("GetAllEncoders: %v", err)
	}
	if len(encoders) != 3 {
		t.Fatalf("GetAllEncoders() = %v, want 3 unique encoders", encoders)
	}

	seen := make(map[string]int, len(encoders))
	for _, encoder := range encoders {
		seen[encoder]++
	}
	for _, want := range []string{"libx264", "h264_nvenc", "libx265"} {
		if seen[want] != 1 {
			t.Errorf("encoder %q appears %d times in %v, want exactly once", want, seen[want], encoders)
		}
	}
}

func TestGetPendingJobs__returnsOnlyPendingJobs(t *testing.T) {
	database, cleanup := setupDBTest(t)
	defer cleanup()

	pending1, err := database.CreateJob(`[]`, `[]`, "p1.mkv", false)
	if err != nil {
		t.Fatalf("CreateJob: %v", err)
	}
	pending2, err := database.CreateJob(`[]`, `[]`, "p2.mkv", false)
	if err != nil {
		t.Fatalf("CreateJob: %v", err)
	}
	claimed := newGapAssignedJob(t, database, "pending-worker")

	jobs, err := database.GetPendingJobs(10)
	if err != nil {
		t.Fatalf("GetPendingJobs: %v", err)
	}
	if len(jobs) != 2 {
		t.Fatalf("GetPendingJobs() returned %d jobs, want 2", len(jobs))
	}
	ids := map[string]bool{jobs[0].ID: true, jobs[1].ID: true}
	if !ids[pending1.ID] || !ids[pending2.ID] {
		t.Errorf("GetPendingJobs() IDs = %v, want both %s and %s", ids, pending1.ID, pending2.ID)
	}
	if ids[claimed.ID] {
		t.Errorf("GetPendingJobs() included claimed job %s, want only pending/unassigned rows", claimed.ID)
	}
	for _, job := range jobs {
		if job.Status != protocol.JobStatusPending {
			t.Errorf("job %s status = %q, want pending", job.ID, job.Status)
		}
	}
}

func TestGetTimedOutJobs__returnsRunningJobsStartedBeforeCutoff(t *testing.T) {
	database, cleanup := setupDBTest(t)
	defer cleanup()

	newGapWorker(t, database, "timeout-worker", nil, nil)

	oldJob := newGapAssignedJob(t, database, "timeout-worker")
	if err := dbtest.SetJobStatus(t, database, oldJob.ID, protocol.JobStatusRunning, nil, nil, nil, nil); err != nil {
		t.Fatalf("stage running job: %v", err)
	}
	if _, err := database.GetDB().Exec(`UPDATE jobs SET started_at = ? WHERE id = ?`, time.Now().Add(-2*time.Hour), oldJob.ID); err != nil {
		t.Fatalf("age started_at: %v", err)
	}

	recentJob := newGapAssignedJob(t, database, "timeout-worker")
	if err := dbtest.SetJobStatus(t, database, recentJob.ID, protocol.JobStatusRunning, nil, nil, nil, nil); err != nil {
		t.Fatalf("stage recent running job: %v", err)
	}

	completedJob := newGapAssignedJob(t, database, "timeout-worker")
	completedExit := 0
	if err := dbtest.SetJobStatus(t, database, completedJob.ID, protocol.JobStatusCompleted, &completedExit, nil, nil, nil); err != nil {
		t.Fatalf("stage completed job: %v", err)
	}

	jobs, err := database.GetTimedOutJobs(time.Hour)
	if err != nil {
		t.Fatalf("GetTimedOutJobs: %v", err)
	}
	if len(jobs) != 1 || jobs[0].ID != oldJob.ID {
		var gotIDs []string
		for _, job := range jobs {
			gotIDs = append(gotIDs, job.ID)
		}
		t.Fatalf("GetTimedOutJobs() = %v, want only the long-running job %s", gotIDs, oldJob.ID)
	}
}

func TestGetStarvedPendingJobs__reportsOldUnassignedPendingJobs(t *testing.T) {
	database, cleanup := setupDBTest(t)
	defer cleanup()

	starved, err := database.CreateJob(`[]`, `[]`, "starved.mkv", false)
	if err != nil {
		t.Fatalf("CreateJob: %v", err)
	}
	claimed, err := database.CreateJob(`[]`, `[]`, "claimed.mkv", false)
	if err != nil {
		t.Fatalf("CreateJob: %v", err)
	}
	if err := database.AssignJobToWorker(claimed.ID, "starved-worker"); err != nil {
		t.Fatalf("AssignJobToWorker: %v", err)
	}

	jobs, err := database.GetStarvedPendingJobs(time.Now().Add(time.Minute), string(protocol.FailureWorkerCrash))
	if err != nil {
		t.Fatalf("GetStarvedPendingJobs: %v", err)
	}
	if len(jobs) != 1 {
		t.Fatalf("GetStarvedPendingJobs() returned %d jobs, want only the unassigned pending job", len(jobs))
	}
	if jobs[0].ID != starved.ID {
		t.Errorf("starved job ID = %q, want %q", jobs[0].ID, starved.ID)
	}
	if jobs[0].Crashed {
		t.Errorf("Crashed = true for a job with no migration audit entry, want false")
	}

	jobs, err = database.GetStarvedPendingJobs(time.Now().Add(-time.Hour), string(protocol.FailureWorkerCrash))
	if err != nil {
		t.Fatalf("GetStarvedPendingJobs(old cutoff): %v", err)
	}
	if len(jobs) != 0 {
		t.Fatalf("GetStarvedPendingJobs(old cutoff) returned %d jobs, want 0", len(jobs))
	}
}

func TestGetSchedulableWorkers__includesBusyAndExcludesOfflineAndEvicted(t *testing.T) {
	database, cleanup := setupDBTest(t)
	defer cleanup()

	newGapWorker(t, database, "sched-idle", []string{"libx264"}, nil)
	newGapWorker(t, database, "sched-busy", []string{"libx264"}, nil)
	newGapWorker(t, database, "sched-offline", []string{"libx264"}, nil)
	newGapWorker(t, database, "sched-evicted", []string{"libx264"}, nil)

	if err := database.UpdateWorkerStatus("sched-busy", protocol.WorkerStatusBusy); err != nil {
		t.Fatalf("mark busy: %v", err)
	}
	if err := database.UpdateWorkerStatus("sched-offline", protocol.WorkerStatusOffline); err != nil {
		t.Fatalf("mark offline: %v", err)
	}
	if err := database.MarkWorkerEvicted("sched-evicted"); err != nil {
		t.Fatalf("mark evicted: %v", err)
	}

	workers, err := database.GetSchedulableWorkers()
	if err != nil {
		t.Fatalf("GetSchedulableWorkers: %v", err)
	}
	got := make(map[string]bool, len(workers))
	for _, worker := range workers {
		got[worker.ID] = true
	}
	if len(workers) != 2 || !got["sched-idle"] || !got["sched-busy"] {
		t.Fatalf("GetSchedulableWorkers() = %v, want idle and busy only", got)
	}
}

func TestGetWorkerEncoders__returnsCapabilitiesOrNotFound(t *testing.T) {
	database, cleanup := setupDBTest(t)
	defer cleanup()

	newGapWorker(t, database, "encoders-worker", []string{"libx264", "h264_nvenc"}, nil)

	encoders, err := database.GetWorkerEncoders("encoders-worker")
	if err != nil {
		t.Fatalf("GetWorkerEncoders: %v", err)
	}
	if len(encoders) != 2 || encoders[0] != "libx264" || encoders[1] != "h264_nvenc" {
		t.Errorf("GetWorkerEncoders() = %v, want [libx264 h264_nvenc]", encoders)
	}

	if _, err := database.GetWorkerEncoders("no-such-worker"); !errors.Is(err, protocol.ErrWorkerNotFound) {
		t.Errorf("GetWorkerEncoders(unknown) error = %v, want ErrWorkerNotFound", err)
	}
}

func TestGetWorkersByEncoder__excludesOfflineWorkers(t *testing.T) {
	database, cleanup := setupDBTest(t)
	defer cleanup()

	newGapWorker(t, database, "enc-idle", []string{"h264_nvenc"}, nil)
	newGapWorker(t, database, "enc-offline", []string{"h264_nvenc"}, nil)
	newGapWorker(t, database, "enc-other", []string{"libx264"}, nil)

	if err := database.UpdateWorkerStatus("enc-offline", protocol.WorkerStatusOffline); err != nil {
		t.Fatalf("mark offline: %v", err)
	}

	workers, err := database.GetWorkersByEncoder("h264_nvenc")
	if err != nil {
		t.Fatalf("GetWorkersByEncoder: %v", err)
	}
	if len(workers) != 1 || workers[0].ID != "enc-idle" {
		t.Fatalf("GetWorkersByEncoder() = %+v, want only the online idle worker", workers)
	}
}

func TestGetSchedulableWorkersByEncoder__filtersByCapabilityAndLiveness(t *testing.T) {
	database, cleanup := setupDBTest(t)
	defer cleanup()

	newGapWorker(t, database, "byenc-fresh", []string{"h264_nvenc"}, nil)
	newGapWorker(t, database, "byenc-offline", []string{"h264_nvenc"}, nil)
	newGapWorker(t, database, "byenc-other", []string{"libx264"}, nil)
	newGapWorker(t, database, "byenc-stale", []string{"h264_nvenc"}, nil)

	if err := database.UpdateWorkerStatus("byenc-offline", protocol.WorkerStatusOffline); err != nil {
		t.Fatalf("mark offline: %v", err)
	}
	if _, err := database.GetDB().Exec(`UPDATE workers SET last_heartbeat = ? WHERE id = ?`, time.Now().Add(-2*time.Hour), "byenc-stale"); err != nil {
		t.Fatalf("age heartbeat: %v", err)
	}

	workers, err := database.GetSchedulableWorkersByEncoder("h264_nvenc")
	if err != nil {
		t.Fatalf("GetSchedulableWorkersByEncoder: %v", err)
	}
	got := make(map[string]bool, len(workers))
	for _, worker := range workers {
		got[worker.ID] = true
	}
	if len(workers) != 2 || !got["byenc-fresh"] || !got["byenc-stale"] {
		t.Fatalf("GetSchedulableWorkersByEncoder() = %v, want fresh and stale capability matches", got)
	}

	live, err := database.GetLiveSchedulableWorkersByEncoder("h264_nvenc", time.Hour)
	if err != nil {
		t.Fatalf("GetLiveSchedulableWorkersByEncoder: %v", err)
	}
	if len(live) != 1 || live[0].ID != "byenc-fresh" {
		t.Fatalf("GetLiveSchedulableWorkersByEncoder() = %+v, want only the fresh worker", live)
	}
}

func TestGetIdleWorkersWithJobCount__reportsCountsForIdleWorkers(t *testing.T) {
	database, cleanup := setupDBTest(t)
	defer cleanup()

	newGapWorker(t, database, "idle-count-worker", []string{"libx264"}, nil)
	newGapAssignedJob(t, database, "idle-count-worker")
	completed := newGapAssignedJob(t, database, "idle-count-worker")
	exitZero := 0
	if err := dbtest.SetJobStatus(t, database, completed.ID, protocol.JobStatusCompleted, &exitZero, nil, nil, nil); err != nil {
		t.Fatalf("stage completed job: %v", err)
	}

	workers, err := database.GetIdleWorkersWithJobCount(0)
	if err != nil {
		t.Fatalf("GetIdleWorkersWithJobCount: %v", err)
	}
	if len(workers) != 1 {
		t.Fatalf("GetIdleWorkersWithJobCount() returned %d workers, want 1", len(workers))
	}
	if workers[0].Worker.ID != "idle-count-worker" {
		t.Errorf("worker ID = %q, want idle-count-worker", workers[0].Worker.ID)
	}
	if workers[0].ActiveJobs != 1 || workers[0].CompletedJobs != 1 {
		t.Errorf("counts = (%d,%d), want (1,1)", workers[0].ActiveJobs, workers[0].CompletedJobs)
	}
}

func TestCreateFileGetFile__roundTripsRecordAndRejectsMissingID(t *testing.T) {
	database, cleanup := setupDBTest(t)
	defer cleanup()

	checksum := "abc123"
	file, err := database.CreateFile("in.mkv", "/tmp/in.mkv", 2048, &checksum)
	if err != nil {
		t.Fatalf("CreateFile: %v", err)
	}
	if file.Filename != "in.mkv" || file.Path != "/tmp/in.mkv" || file.Size != 2048 {
		t.Errorf("CreateFile returned %+v, want the inserted fields", file)
	}
	if !file.Checksum.Valid || file.Checksum.String != checksum {
		t.Errorf("Checksum = %+v, want %q", file.Checksum, checksum)
	}

	noChecksum, err := database.CreateFile("nocsum.mkv", "/tmp/nocsum.mkv", 1, nil)
	if err != nil {
		t.Fatalf("CreateFile without checksum: %v", err)
	}
	if noChecksum.Checksum.Valid {
		t.Errorf("Checksum = %+v, want NULL when none supplied", noChecksum.Checksum)
	}

	if _, err := database.GetFile("no-such-file"); !errors.Is(err, protocol.ErrInvalidFileID) {
		t.Errorf("GetFile(unknown) error = %v, want ErrInvalidFileID", err)
	}
}

func TestCreateEvictionEventGetEvictionEvents__recordsAndListsEvents(t *testing.T) {
	database, cleanup := setupDBTest(t)
	defer cleanup()

	evicted, err := database.CreateEvictionEvent("evict-w1", db.EvictionEventEvicted, 3.5, 7.25, "below throughput floor")
	if err != nil {
		t.Fatalf("CreateEvictionEvent: %v", err)
	}
	recovered, err := database.CreateEvictionEvent("evict-w2", db.EvictionEventRecovered, 9.0, 6.0, db.EvictionReasonManualClear)
	if err != nil {
		t.Fatalf("CreateEvictionEvent: %v", err)
	}

	events, err := database.GetEvictionEvents(10, 0)
	if err != nil {
		t.Fatalf("GetEvictionEvents: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("GetEvictionEvents() returned %d events, want 2", len(events))
	}

	byWorker := make(map[string]db.EvictionEvent, len(events))
	for _, event := range events {
		byWorker[event.WorkerID] = event
	}

	gotEvicted, ok := byWorker["evict-w1"]
	if !ok {
		t.Fatalf("eviction event for evict-w1 missing from %v", events)
	}
	if gotEvicted.ID != evicted.ID || gotEvicted.EventType != db.EvictionEventEvicted {
		t.Errorf("event = %+v, want the recorded eviction", gotEvicted)
	}
	if gotEvicted.CurrentThroughput != 3.5 || gotEvicted.ClusterMedian != 7.25 || gotEvicted.DecisionReason != "below throughput floor" {
		t.Errorf("event = %+v, want the recorded throughput/median/reason", gotEvicted)
	}

	gotRecovered, ok := byWorker["evict-w2"]
	if !ok {
		t.Fatalf("recovery event for evict-w2 missing from %v", events)
	}
	if gotRecovered.ID != recovered.ID || gotRecovered.EventType != db.EvictionEventRecovered || gotRecovered.DecisionReason != db.EvictionReasonManualClear {
		t.Errorf("event = %+v, want the recorded recovery", gotRecovered)
	}

	workerEvents, err := database.GetEvictionEventsByWorker("evict-w1", 10)
	if err != nil {
		t.Fatalf("GetEvictionEventsByWorker: %v", err)
	}
	if len(workerEvents) != 1 || workerEvents[0].ID != evicted.ID {
		t.Fatalf("GetEvictionEventsByWorker() = %+v, want only evict-w1's event", workerEvents)
	}
}

func TestRestoreWorkerStatusAfterFailedMigration__derivesBusyOrIdleFromAttachedJobs(t *testing.T) {
	database, cleanup := setupDBTest(t)
	defer cleanup()

	newGapWorker(t, database, "restore-with-job", nil, nil)
	newGapWorker(t, database, "restore-no-job", nil, nil)
	newGapAssignedJob(t, database, "restore-with-job")

	for _, id := range []string{"restore-with-job", "restore-no-job"} {
		if err := database.UpdateWorkerStatus(id, protocol.WorkerStatusOffline); err != nil {
			t.Fatalf("mark %s offline: %v", id, err)
		}
		if err := database.RestoreWorkerStatusAfterFailedMigration(id); err != nil {
			t.Fatalf("RestoreWorkerStatusAfterFailedMigration(%s): %v", id, err)
		}
	}

	withJob, err := database.GetWorker("restore-with-job")
	if err != nil {
		t.Fatalf("GetWorker: %v", err)
	}
	if withJob.Status != protocol.WorkerStatusBusy {
		t.Errorf("restored status with attached job = %q, want busy", withJob.Status)
	}

	noJob, err := database.GetWorker("restore-no-job")
	if err != nil {
		t.Fatalf("GetWorker: %v", err)
	}
	if noJob.Status != protocol.WorkerStatusIdle {
		t.Errorf("restored status without attached job = %q, want idle", noJob.Status)
	}
}

func TestUpdateWorkerCapabilities__persistsCapabilitiesOrNotFound(t *testing.T) {
	database, cleanup := setupDBTest(t)
	defer cleanup()

	newGapWorker(t, database, "caps-worker", []string{"libx264"}, []string{"h264"})

	newCaps := protocol.WorkerCapabilities{
		Encoders:      []string{"h264_nvenc", "libx265"},
		Decoders:      []string{"hevc"},
		FFmpegVersion: "7.0",
		MaxConcurrent: 3,
	}
	if err := database.UpdateWorkerCapabilities("caps-worker", newCaps); err != nil {
		t.Fatalf("UpdateWorkerCapabilities: %v", err)
	}

	worker, err := database.GetWorker("caps-worker")
	if err != nil {
		t.Fatalf("GetWorker: %v", err)
	}
	var encoders []string
	if err := json.Unmarshal([]byte(worker.Encoders), &encoders); err != nil {
		t.Fatalf("unmarshal stored encoders: %v", err)
	}
	if len(encoders) != 2 || encoders[0] != "h264_nvenc" || encoders[1] != "libx265" {
		t.Errorf("stored encoders = %v, want [h264_nvenc libx265]", encoders)
	}
	if worker.FFmpegVersion != "7.0" || worker.MaxConcurrent != 3 {
		t.Errorf("stored version/max_concurrent = %q/%d, want 7.0/3", worker.FFmpegVersion, worker.MaxConcurrent)
	}

	if err := database.UpdateWorkerCapabilities("no-such-worker", newCaps); !errors.Is(err, protocol.ErrWorkerNotFound) {
		t.Errorf("UpdateWorkerCapabilities(unknown) error = %v, want ErrWorkerNotFound", err)
	}
}

func TestClearWorkerEviction__writesRecoveryEventOnce(t *testing.T) {
	database, cleanup := setupDBTest(t)
	defer cleanup()

	newGapWorker(t, database, "clear-evict", nil, nil)
	if err := database.MarkWorkerEvicted("clear-evict"); err != nil {
		t.Fatalf("MarkWorkerEvicted: %v", err)
	}

	cleared, err := database.ClearWorkerEviction("clear-evict", 8.5, 4.0, db.EvictionReasonManualClear)
	if err != nil {
		t.Fatalf("ClearWorkerEviction: %v", err)
	}
	if !cleared {
		t.Fatal("ClearWorkerEviction() = false for a marked worker, want true")
	}

	worker, err := database.GetWorker("clear-evict")
	if err != nil {
		t.Fatalf("GetWorker: %v", err)
	}
	if worker.Evicted {
		t.Error("worker still marked evicted after a successful clear")
	}

	cleared, err = database.ClearWorkerEviction("clear-evict", 8.5, 4.0, db.EvictionReasonManualClear)
	if err != nil {
		t.Fatalf("second ClearWorkerEviction: %v", err)
	}
	if cleared {
		t.Error("second ClearWorkerEviction() = true for an already-clear worker, want false")
	}

	events, err := database.GetEvictionEventsByWorker("clear-evict", 10)
	if err != nil {
		t.Fatalf("GetEvictionEventsByWorker: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("recovery events = %d, want exactly 1 (the second clear must not write one)", len(events))
	}
	if events[0].EventType != db.EvictionEventRecovered || events[0].DecisionReason != db.EvictionReasonManualClear {
		t.Errorf("recovery event = %+v, want recovered/manual-clear", events[0])
	}
	if events[0].CurrentThroughput != 8.5 || events[0].ClusterMedian != 4.0 {
		t.Errorf("recovery event throughput/median = %v/%v, want 8.5/4.0", events[0].CurrentThroughput, events[0].ClusterMedian)
	}
}

func TestRemoveOfflineWorkers__removesOnlyStaleUnmarkedOfflineRows(t *testing.T) {
	database, cleanup := setupDBTest(t)
	defer cleanup()

	for _, id := range []string{"stale-off", "fresh-off", "stale-idle", "stale-evicted-off"} {
		newGapWorker(t, database, id, nil, nil)
	}
	for _, id := range []string{"stale-off", "fresh-off", "stale-evicted-off"} {
		if err := database.UpdateWorkerStatus(id, protocol.WorkerStatusOffline); err != nil {
			t.Fatalf("mark %s offline: %v", id, err)
		}
	}
	for _, id := range []string{"stale-off", "stale-idle", "stale-evicted-off"} {
		if _, err := database.GetDB().Exec(`UPDATE workers SET last_heartbeat = ? WHERE id = ?`, time.Now().Add(-2*time.Hour), id); err != nil {
			t.Fatalf("age heartbeat for %s: %v", id, err)
		}
	}
	if err := database.MarkWorkerEvicted("stale-evicted-off"); err != nil {
		t.Fatalf("MarkWorkerEvicted: %v", err)
	}

	removed, err := database.RemoveOfflineWorkers(time.Hour)
	if err != nil {
		t.Fatalf("RemoveOfflineWorkers: %v", err)
	}
	if len(removed) != 1 || removed[0] != "stale-off" {
		t.Fatalf("RemoveOfflineWorkers() = %v, want only stale-off", removed)
	}

	for _, id := range []string{"fresh-off", "stale-idle", "stale-evicted-off"} {
		if _, err := database.GetWorker(id); err != nil {
			t.Errorf("GetWorker(%s) after sweep: %v; the row should remain", id, err)
		}
	}
	if _, err := database.GetWorker("stale-off"); !errors.Is(err, protocol.ErrWorkerNotFound) {
		t.Errorf("GetWorker(stale-off) error = %v, want ErrWorkerNotFound after removal", err)
	}

	removed, err = database.RemoveOfflineWorkers(time.Hour)
	if err != nil {
		t.Fatalf("second RemoveOfflineWorkers: %v", err)
	}
	if len(removed) != 0 {
		t.Fatalf("second RemoveOfflineWorkers() = %v, want no workers left to remove", removed)
	}
}

func TestGetAllEncodersInfo__keepsHardwareAndLongestDescription(t *testing.T) {
	database, cleanup := setupDBTest(t)
	defer cleanup()

	_, err := database.CreateWorker("merge-enc-1", "merge-enc-1", protocol.WorkerCapabilities{
		VideoEncoders: []protocol.EncoderInfo{
			{Name: "h264_nvenc", Description: "short", Type: "video", IsHW: false},
			{Name: "libx265", Description: "low priority", Type: "video", Priority: 0},
		},
	})
	if err != nil {
		t.Fatalf("CreateWorker: %v", err)
	}
	_, err = database.CreateWorker("merge-enc-2", "merge-enc-2", protocol.WorkerCapabilities{
		VideoEncoders: []protocol.EncoderInfo{
			{Name: "h264_nvenc", Description: "hardware encoder", Type: "video", IsHW: true},
			{Name: "libx264", Description: "software encoder", Type: "video", IsHW: false},
			{Name: "libx265", Description: "high priority", Type: "video", Priority: 2},
		},
	})
	if err != nil {
		t.Fatalf("CreateWorker: %v", err)
	}
	_, err = database.CreateWorker("merge-enc-3", "merge-enc-3", protocol.WorkerCapabilities{
		VideoEncoders: []protocol.EncoderInfo{
			{Name: "h264_nvenc", Description: "hardware encoder with a longer description", Type: "video", IsHW: true},
			{Name: "libx265", Description: "medium priority with a longer description", Type: "video", Priority: 1},
		},
	})
	if err != nil {
		t.Fatalf("CreateWorker: %v", err)
	}

	encoders, err := database.GetAllEncodersInfo()
	if err != nil {
		t.Fatalf("GetAllEncodersInfo: %v", err)
	}
	byName := make(map[string]protocol.EncoderInfo, len(encoders))
	for _, encoder := range encoders {
		byName[encoder.Name] = encoder
	}
	h264, ok := byName["h264_nvenc"]
	if !ok {
		t.Fatalf("h264_nvenc missing from %v", encoders)
	}
	if !h264.IsHW {
		t.Errorf("h264_nvenc IsHW = false, want the hardware metadata to win")
	}
	if h264.Description != "hardware encoder with a longer description" {
		t.Errorf("h264_nvenc description = %q, want the longest description", h264.Description)
	}
	x265 := byName["libx265"]
	if x265.Priority != 2 || x265.Description != "high priority" {
		t.Errorf("libx265 = %+v, want the highest-priority entry", x265)
	}
}

func TestGetAllDecodersInfo__keepsHardwareAndLongestDescription(t *testing.T) {
	database, cleanup := setupDBTest(t)
	defer cleanup()

	_, err := database.CreateWorker("merge-dec-1", "merge-dec-1", protocol.WorkerCapabilities{
		VideoDecoders: []protocol.DecoderInfo{
			{Name: "hevc", Description: "short", Type: "video", IsHW: false},
		},
	})
	if err != nil {
		t.Fatalf("CreateWorker: %v", err)
	}
	_, err = database.CreateWorker("merge-dec-2", "merge-dec-2", protocol.WorkerCapabilities{
		VideoDecoders: []protocol.DecoderInfo{
			{Name: "hevc", Description: "hardware decoder", Type: "video", IsHW: true},
			{Name: "av1", Description: "software decoder", Type: "video", IsHW: false},
		},
	})
	if err != nil {
		t.Fatalf("CreateWorker: %v", err)
	}
	_, err = database.CreateWorker("merge-dec-3", "merge-dec-3", protocol.WorkerCapabilities{
		VideoDecoders: []protocol.DecoderInfo{
			{Name: "hevc", Description: "hardware decoder with a longer description", Type: "video", IsHW: true},
		},
	})
	if err != nil {
		t.Fatalf("CreateWorker: %v", err)
	}

	decoders, err := database.GetAllDecodersInfo()
	if err != nil {
		t.Fatalf("GetAllDecodersInfo: %v", err)
	}
	byName := make(map[string]protocol.DecoderInfo, len(decoders))
	for _, decoder := range decoders {
		byName[decoder.Name] = decoder
	}
	hevc, ok := byName["hevc"]
	if !ok {
		t.Fatalf("hevc missing from %v", decoders)
	}
	if !hevc.IsHW {
		t.Errorf("hevc IsHW = false, want the hardware metadata to win")
	}
	if hevc.Description != "hardware decoder with a longer description" {
		t.Errorf("hevc description = %q, want the longest description", hevc.Description)
	}
}

func TestActiveInputFileIDs__collectsOnlyNonTerminalJobInputs(t *testing.T) {
	database, cleanup := setupDBTest(t)
	defer cleanup()

	active, err := database.CreateJob(`["file-a","file-b"]`, `[]`, "active.mkv", false)
	if err != nil {
		t.Fatalf("CreateJob: %v", err)
	}
	completed, err := database.CreateJob(`["file-c"]`, `[]`, "done.mkv", false)
	if err != nil {
		t.Fatalf("CreateJob: %v", err)
	}
	exitZero := 0
	if err := dbtest.SetJobStatus(t, database, completed.ID, protocol.JobStatusCompleted, &exitZero, nil, nil, nil); err != nil {
		t.Fatalf("stage completed job: %v", err)
	}
	if active.Status != protocol.JobStatusPending {
		t.Fatalf("active job status = %q, want pending", active.Status)
	}

	ids, err := database.ActiveInputFileIDs()
	if err != nil {
		t.Fatalf("ActiveInputFileIDs: %v", err)
	}
	if _, ok := ids["file-a"]; !ok {
		t.Errorf("ActiveInputFileIDs() = %v, want file-a for the pending job", ids)
	}
	if _, ok := ids["file-b"]; !ok {
		t.Errorf("ActiveInputFileIDs() = %v, want file-b for the pending job", ids)
	}
	if _, ok := ids["file-c"]; ok {
		t.Errorf("ActiveInputFileIDs() = %v, want file-c excluded for a completed job", ids)
	}
}

func TestUpdateJobTerminalStatusWithOwnerAndConnections__persistsPushConnections(t *testing.T) {
	database, cleanup := setupDBTest(t)
	defer cleanup()

	newGapWorker(t, database, "conn-worker", nil, nil)
	job := newGapAssignedJob(t, database, "conn-worker")

	exitZero := 0
	connections := `[]`
	if err := database.UpdateJobTerminalStatusWithOwnerAndConnections(
		job.ID, "conn-worker", protocol.JobStatusCompleted, &exitZero, nil, nil, nil, &connections, false,
	); err != nil {
		t.Fatalf("UpdateJobTerminalStatusWithOwnerAndConnections: %v", err)
	}

	stored, err := database.GetJob(job.ID)
	if err != nil {
		t.Fatalf("GetJob: %v", err)
	}
	if stored.Status != protocol.JobStatusCompleted {
		t.Errorf("status = %q, want completed", stored.Status)
	}
	if stored.PushConnections != connections {
		t.Errorf("push_connections = %q, want %q", stored.PushConnections, connections)
	}
}

func TestGetWorkerByReference__fallsBackToNameAndRejectsMissing(t *testing.T) {
	database, cleanup := setupDBTest(t)
	defer cleanup()

	worker, err := database.CreateWorker("", "reference-name", protocol.WorkerCapabilities{})
	if err != nil {
		t.Fatalf("CreateWorker: %v", err)
	}

	byName, err := database.GetWorkerByReference("reference-name")
	if err != nil {
		t.Fatalf("GetWorkerByReference(name): %v", err)
	}
	if byName.ID != worker.ID {
		t.Errorf("GetWorkerByReference(name) = %q, want worker ID %q", byName.ID, worker.ID)
	}

	byID, err := database.GetWorkerByReference(worker.ID)
	if err != nil {
		t.Fatalf("GetWorkerByReference(id): %v", err)
	}
	if byID.ID != worker.ID {
		t.Errorf("GetWorkerByReference(id) = %q, want %q", byID.ID, worker.ID)
	}

	for _, ref := range []string{"", "no-such-worker"} {
		if _, err := database.GetWorkerByReference(ref); !errors.Is(err, protocol.ErrWorkerNotFound) {
			t.Errorf("GetWorkerByReference(%q) error = %v, want ErrWorkerNotFound", ref, err)
		}
	}
}

func TestIsWorkerEvicted__reportsStateOrNotFound(t *testing.T) {
	database, cleanup := setupDBTest(t)
	defer cleanup()

	newGapWorker(t, database, "evict-state", nil, nil)

	evicted, err := database.IsWorkerEvicted("evict-state")
	if err != nil {
		t.Fatalf("IsWorkerEvicted: %v", err)
	}
	if evicted {
		t.Fatalf("IsWorkerEvicted() = true for a fresh worker, want false")
	}

	if err := database.MarkWorkerEvicted("evict-state"); err != nil {
		t.Fatalf("MarkWorkerEvicted: %v", err)
	}
	evicted, err = database.IsWorkerEvicted("evict-state")
	if err != nil {
		t.Fatalf("IsWorkerEvicted after mark: %v", err)
	}
	if !evicted {
		t.Fatalf("IsWorkerEvicted() = false after MarkWorkerEvicted, want true")
	}

	if _, err := database.IsWorkerEvicted("no-such-worker"); !errors.Is(err, protocol.ErrWorkerNotFound) {
		t.Errorf("IsWorkerEvicted(unknown) error = %v, want ErrWorkerNotFound", err)
	}
}

func TestMarkWorkerEvicted__unknownWorkerReturnsNotFound(t *testing.T) {
	database, cleanup := setupDBTest(t)
	defer cleanup()

	if err := database.MarkWorkerEvicted("no-such-worker"); !errors.Is(err, protocol.ErrWorkerNotFound) {
		t.Errorf("MarkWorkerEvicted(unknown) error = %v, want ErrWorkerNotFound", err)
	}
}

func TestUpdateWorkerStatus__unknownWorkerReturnsNotFound(t *testing.T) {
	database, cleanup := setupDBTest(t)
	defer cleanup()

	if err := database.UpdateWorkerStatus("no-such-worker", protocol.WorkerStatusBusy); !errors.Is(err, protocol.ErrWorkerNotFound) {
		t.Errorf("UpdateWorkerStatus(unknown) error = %v, want ErrWorkerNotFound", err)
	}
}

func TestClearWorkerEviction__unknownWorkerReturnsNotFound(t *testing.T) {
	database, cleanup := setupDBTest(t)
	defer cleanup()

	cleared, err := database.ClearWorkerEviction("no-such-worker", 1.0, 2.0, db.EvictionReasonManualClear)
	if cleared {
		t.Error("ClearWorkerEviction(unknown) = true, want false")
	}
	if !errors.Is(err, protocol.ErrWorkerNotFound) {
		t.Errorf("ClearWorkerEviction(unknown) error = %v, want ErrWorkerNotFound", err)
	}
}

func TestUploadLookups__missingSessionAndChunkReportNotFound(t *testing.T) {
	database, cleanup := setupDBTest(t)
	defer cleanup()

	if _, err := database.GetUploadSession("no-such-session"); err == nil {
		t.Fatal("GetUploadSession(unknown) returned nil error")
	} else if !strings.Contains(err.Error(), "not found") {
		t.Errorf("GetUploadSession(unknown) error = %v, want a not-found error", err)
	}

	if _, err := database.GetUploadChunk("no-such-session", 0); err == nil {
		t.Fatal("GetUploadChunk(unknown) returned nil error")
	} else if !strings.Contains(err.Error(), "not found") {
		t.Errorf("GetUploadChunk(unknown) error = %v, want a not-found error", err)
	}

	chunks, err := database.GetUploadChunks("no-such-session")
	if err != nil {
		t.Fatalf("GetUploadChunks(unknown): %v", err)
	}
	if len(chunks) != 0 {
		t.Fatalf("GetUploadChunks(unknown) = %v, want empty", chunks)
	}

	exists, err := database.ChunkExists("no-such-session", 0)
	if err != nil {
		t.Fatalf("ChunkExists(unknown): %v", err)
	}
	if exists {
		t.Fatal("ChunkExists(unknown) = true, want false")
	}
}

func TestDatabaseQueries__failClosedWhenTheHandleIsClosed(t *testing.T) {
	database, cleanup := setupDBTest(t)
	defer cleanup()

	if err := database.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	calls := []struct {
		name string
		call func() error
	}{
		{"GetAllEncoders", func() error { _, err := database.GetAllEncoders(); return err }},
		{"GetAllDecoders", func() error { _, err := database.GetAllDecoders(); return err }},
		{"GetAllEncodersInfo", func() error { _, err := database.GetAllEncodersInfo(); return err }},
		{"GetAllDecodersInfo", func() error { _, err := database.GetAllDecodersInfo(); return err }},
		{"GetAllHwaccels", func() error { _, err := database.GetAllHwaccels(); return err }},
		{"GetAllCodecs", func() error { _, err := database.GetAllCodecs(); return err }},
		{"GetAllFilters", func() error { _, err := database.GetAllFilters(); return err }},
		{"GetAllPixFmts", func() error { _, err := database.GetAllPixFmts(); return err }},
		{"GetAllFormats", func() error { _, err := database.GetAllFormats(); return err }},
		{"GetPendingJobs", func() error { _, err := database.GetPendingJobs(1); return err }},
		{"GetTimedOutJobs", func() error { _, err := database.GetTimedOutJobs(time.Minute); return err }},
		{"GetStarvedPendingJobs", func() error {
			_, err := database.GetStarvedPendingJobs(time.Now(), string(protocol.FailureWorkerCrash))
			return err
		}},
		{"GetIdleWorkers", func() error { _, err := database.GetIdleWorkers(0); return err }},
		{"GetSchedulableWorkers", func() error { _, err := database.GetSchedulableWorkers(); return err }},
		{"GetWorkersByEncoder", func() error { _, err := database.GetWorkersByEncoder("libx264"); return err }},
		{"GetIdleWorkersByEncoder", func() error { _, err := database.GetIdleWorkersByEncoder("libx264", 0); return err }},
		{"GetAllWorkers", func() error { _, err := database.GetAllWorkers(); return err }},
		{"GetEvictionEvents", func() error { _, err := database.GetEvictionEvents(1, 0); return err }},
		{"GetWorkerEncoders", func() error { _, err := database.GetWorkerEncoders("any-worker"); return err }},
		{"GetWorker", func() error { _, err := database.GetWorker("any-worker"); return err }},
		{"GetWorkerByReference", func() error { _, err := database.GetWorkerByReference("any-worker"); return err }},
		{"GetWorkerActiveJobCount", func() error { _, err := database.GetWorkerActiveJobCount("any-worker"); return err }},
		{"GetJob", func() error { _, err := database.GetJob("any-job"); return err }},
		{"CreateJob", func() error { _, err := database.CreateJob(`[]`, `[]`, "out.mkv", false); return err }},
		{"CreateEvictionEvent", func() error {
			_, err := database.CreateEvictionEvent("any-worker", db.EvictionEventEvicted, 1, 2, "reason")
			return err
		}},
		{"CreateUploadChunk", func() error {
			_, err := database.CreateUploadChunk("any-session", 0, 1, "sum", "/tmp/chunk")
			return err
		}},
		{"ClaimUploadSessionAssembly", func() error {
			_, err := database.ClaimUploadSessionAssembly("any-session")
			return err
		}},
		{"ReopenUploadSession", func() error { return database.ReopenUploadSession("any-session") }},
		{"CompleteUploadSession", func() error { return database.CompleteUploadSession("any-session", "file-id") }},
		{"CancelUploadSession", func() error { return database.CancelUploadSession("any-session") }},
		{"ExpireUploadSessions", func() error { _, err := database.ExpireUploadSessions(); return err }},
		{"DeleteUploadSession", func() error { return database.DeleteUploadSession("any-session") }},
		{"DeleteUploadChunks", func() error { return database.DeleteUploadChunks("any-session") }},
		{"GetExpiredUploadSessionIDs", func() error { _, err := database.GetExpiredUploadSessionIDs(); return err }},
		{"CreateUploadSession", func() error {
			_, err := database.CreateUploadSession("chunk.mkv", 1024, 512, 2, nil)
			return err
		}},
		{"RemoveOfflineWorkers", func() error { _, err := database.RemoveOfflineWorkers(time.Hour); return err }},
		{"MarkOfflineWorkers", func() error { _, err := database.MarkOfflineWorkers(time.Hour); return err }},
		{"RemoveStaleWorkers", func() error { _, err := database.RemoveStaleWorkers(time.Hour); return err }},
		{"GetActiveWorkers", func() error { _, err := database.GetActiveWorkers(); return err }},
		{"GetSchedulableWorkersByEncoder", func() error {
			_, err := database.GetSchedulableWorkersByEncoder("libx264")
			return err
		}},
		{"GetIdleWorkersByEncoderWithJobCount", func() error {
			_, err := database.GetIdleWorkersByEncoderWithJobCount("libx264", 0)
			return err
		}},
		{"GetMigrationEvents", func() error { _, err := database.GetMigrationEvents(1, 0); return err }},
		{"GetMigrationEvent", func() error { _, err := database.GetMigrationEvent("any-event"); return err }},
		{"UpdateWorkerHeartbeat", func() error {
			return database.UpdateWorkerHeartbeat("any-worker", protocol.WorkerStatusIdle)
		}},
		{"UpdateWorkerStatus", func() error {
			return database.UpdateWorkerStatus("any-worker", protocol.WorkerStatusBusy)
		}},
		{"MarkWorkerEvicted", func() error { return database.MarkWorkerEvicted("any-worker") }},
		{"UpdateWorkerCapabilities", func() error {
			return database.UpdateWorkerCapabilities("any-worker", protocol.WorkerCapabilities{})
		}},
		{"ClearWorkerEviction", func() error {
			_, err := database.ClearWorkerEviction("any-worker", 1, 2, db.EvictionReasonManualClear)
			return err
		}},
		{"GetUploadSession", func() error { _, err := database.GetUploadSession("any-session"); return err }},
		{"GetUploadChunk", func() error { _, err := database.GetUploadChunk("any-session", 0); return err }},
		{"GetUploadChunks", func() error { _, err := database.GetUploadChunks("any-session"); return err }},
		{"ChunkExists", func() error { _, err := database.ChunkExists("any-session", 0); return err }},
	}

	for _, tc := range calls {
		if err := tc.call(); err == nil {
			t.Errorf("%s on a closed database returned nil error, want a failure", tc.name)
		}
	}
}
