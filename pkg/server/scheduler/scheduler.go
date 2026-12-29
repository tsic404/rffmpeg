package scheduler

import (
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/tsic404/rffmpeg/pkg/protocol"
	"github.com/tsic404/rffmpeg/pkg/server/db"
	"github.com/tsic404/rffmpeg/pkg/server/migration"
	"github.com/tsic404/rffmpeg/pkg/server/panicguard"
)

// crashStarvationErrMsg is the terminal error for a pending job that reached
// pending via a worker-crash migration (heartbeat timeout) and was then failed
// by the starvation sweep with no surviving worker. It is distinct from the
// generic no-worker message so the crash semantics stay observable.
const crashStarvationErrMsg = "worker crashed (heartbeat timeout) and no surviving worker to take over the job"

// starvationExpiryMargin is how far past a pending job's no-worker deadline
// the expiry wake runs the sweep. The sweep's cutoff is strict (a job must be
// pending for longer than NoWorkerJobTimeout), so a wake landing exactly on
// the deadline would judge nothing and hand the verdict back to the next
// timeout check — the quantization this wake exists to remove. The margin is
// three orders of magnitude below the default 30s check interval, so the
// verdict stays far inside the (120s, 150s] acceptance window (AC-17) and well
// before the CLI's own no-worker give-up at deadline+check interval.
const starvationExpiryMargin = time.Second

// starvationTrigger records which path invoked the sweep. It is carried into
// the verdict log so a timing complaint can be adjudicated from the server log
// alone: the one-shot expiry wake, the periodic timeout tick, or an arm that
// found the deadline already due. The values are internal (log fields), not a
// wire contract.
type starvationTrigger string

const (
	starvationTriggerWake   starvationTrigger = "wake"
	starvationTriggerTick   starvationTrigger = "tick"
	starvationTriggerDue    starvationTrigger = "deadline_due"
	starvationTriggerDirect starvationTrigger = "direct_tests"
)

type Config struct {
	JobTimeout           time.Duration // Maximum time a job can run before being considered timed out
	ScheduleInterval     time.Duration // Interval for scheduling checks
	TimeoutCheckInterval time.Duration // Interval for timeout checks
	MaxJobsPerWorker     int           // Maximum jobs to assign to a worker at once
	// NoWorkerJobTimeout is how long a pending job may wait with no schedulable
	// worker (offline/evicted pool) before being failed as NO_WORKER_AVAILABLE.
	// 0 disables the check. Pending jobs queued behind busy workers are NOT
	// affected: schedulable workers exist, so the job keeps waiting.
	NoWorkerJobTimeout time.Duration

	// HeartbeatFreshness is the worker liveness window used by the starvation
	// sweep: a worker whose last heartbeat is older than this is dead in
	// practice even before the monitor flips it offline, so pending jobs do
	// not keep waiting on it. 0 disables the freshness filter.
	HeartbeatFreshness time.Duration

	// MaxTimeoutRetries bounds how many times checkTimeouts may requeue the
	// same job before failing it as TIMEOUT (0 = fail on first timeout).
	MaxTimeoutRetries int

	// StuckJobTimeout is how long an active job may sit without progress
	// before the orphan sweep fails it: any job stuck in queued that long, and
	// any active job left on an offline or deleted worker. 0 disables the
	// sweep. It is the last-resort net behind the offline-migration path, not
	// a normal queue wait — assignments happen only when a worker has capacity.
	StuckJobTimeout time.Duration
}

// DefaultConfig returns the default scheduler configuration
func DefaultConfig() Config {
	return Config{
		JobTimeout:           30 * time.Minute,
		ScheduleInterval:     5 * time.Second,
		TimeoutCheckInterval: 30 * time.Second,
		MaxJobsPerWorker:     1, // One job at a time per worker by default
		NoWorkerJobTimeout:   2 * time.Minute,

		// HeartbeatFreshness must match ServerConfig.WorkerHeartbeatTimeout so
		// the monitor and the scheduler agree on when a worker counts as dead.
		HeartbeatFreshness: 90 * time.Second,

		// MaxTimeoutRetries bounds how many times checkTimeouts may requeue
		// the same job before failing it as TIMEOUT. Without a budget, a hung
		// ffmpeg with healthy heartbeats was rescheduled every JobTimeout
		// forever — each retry also double-executing against the stuck worker.
		MaxTimeoutRetries: 2,

		StuckJobTimeout: 5 * time.Minute,
	}
}

// JobBroadcaster pushes terminal-state WebSocket updates for jobs that reach
// a terminal status outside the HTTP handler path (starvation sweep). The
// websocket.Hub satisfies it; an interface keeps scheduler decoupled from
// the hub package.
type JobBroadcaster interface {
	BroadcastStatus(jobID string, status protocol.JobStatus, exitCode int, err string) error
	// ReleaseJobStream drops the job's per-job WebSocket sequence bookkeeping.
	// The handler path ends a stream with a complete frame, which already
	// releases it; out-of-band terminal verdicts have no such frame, so they
	// must release explicitly or the counter leaks for the process lifetime.
	ReleaseJobStream(jobID string)
}

// SetJobNotifier wires the WS broadcaster for out-of-band job failures.
func (s *Scheduler) SetJobNotifier(n JobBroadcaster) {
	s.jobNotifier = n
}

// Scheduler manages job scheduling and timeout detection
type Scheduler struct {
	db       *db.Database
	config   Config
	stop     chan struct{}
	done     chan struct{}
	mu       sync.Mutex
	started  bool          // Set by Start; guards the Stop-before-Start path
	resched  chan struct{} // Channel to trigger immediate rescheduling
	stopOnce sync.Once     // Guarantees Stop is idempotent

	// jobNotifier broadcasts terminal-state WS messages for jobs failed
	// outside the HTTP handler path. Optional: nil skips broadcast.
	jobNotifier JobBroadcaster

	// starvationObserver, when set, receives the trigger of every starvation
	// verdict. Tests use it to pin which path judged without parsing logs;
	// production leaves it nil. Set before Start.
	starvationObserver func(starvationTrigger)

	// beforeStarvationFail, when set, runs between the starved-job scan and the
	// bulk fail UPDATE. Tests use it to interleave a claim and prove that
	// notifications follow the RETURNING set, not the stale scan; production
	// leaves it nil.
	beforeStarvationFail func()

	// noWorkerEnabled mirrors config.NoWorkerJobTimeout > 0; captured at
	// construction so the loop never sees a torn config read.
	noWorkerEnabled bool
}

// New creates a new scheduler
func New(database *db.Database, config Config) *Scheduler {
	return &Scheduler{
		db:              database,
		config:          config,
		stop:            make(chan struct{}),
		done:            make(chan struct{}),
		resched:         make(chan struct{}, 1), // Buffered to allow non-blocking trigger
		noWorkerEnabled: config.NoWorkerJobTimeout > 0,
	}
}

// Start begins the scheduler loop
func (s *Scheduler) Start() {
	s.mu.Lock()
	s.started = true
	s.mu.Unlock()
	go panicguard.Guard("job scheduler loop", s.run)
}

// Stop stops the scheduler and waits for the loop to exit. Idempotent, and
// safe to call before Start: when the loop goroutine never launched, done is
// closed here so Stop neither double-closes nor blocks forever.
func (s *Scheduler) Stop() {
	s.stopOnce.Do(func() {
		s.mu.Lock()
		started := s.started
		if !started {
			close(s.done) // no loop will ever close it
		}
		s.mu.Unlock()

		close(s.stop)
		if started {
			<-s.done
		}
	})
}

// run is the main scheduler loop
func (s *Scheduler) run() {
	defer close(s.done)

	scheduleTicker := time.NewTicker(s.config.ScheduleInterval)
	defer scheduleTicker.Stop()

	timeoutTicker := time.NewTicker(s.config.TimeoutCheckInterval)
	defer timeoutTicker.Stop()

	// starvationWake fires once at the oldest pending job's no-worker deadline.
	// The sweep on the timeout tick alone quantizes the verdict to that tick's
	// phase, which spreads it over the whole (120s, 150s] acceptance window and
	// can leave the CLI giving up (cancelling) before the server's verdict is
	// written. Armed by armStarvationWake; stopped while no verdict is due.
	starvationWake := time.NewTimer(time.Hour)
	starvationWake.Stop()
	defer starvationWake.Stop()

	s.armStarvationWake(starvationWake)

	for {
		select {
		case <-s.stop:
			log.Println("Scheduler stopped")
			return
		case <-scheduleTicker.C:
			s.schedulePendingJobs()
		case <-s.resched:
			// Immediate rescheduling triggered (e.g., after worker offline migration)
			s.schedulePendingJobs()
			s.armStarvationWake(starvationWake)
		case <-timeoutTicker.C:
			s.checkTimeouts()
			s.sweepStuckJobs()
			s.checkNoWorkerStarvation(starvationTriggerTick)
			s.armStarvationWake(starvationWake)
		case <-starvationWake.C:
			// A pending job's no-worker clock just expired: judge it now rather
			// than at the next timeout tick. The sweep is idempotent and keeps
			// its live-worker short-circuit, so an early wake only makes the
			// verdict's timing exact.
			log.Printf("Scheduler: starvation wake fired at %s", time.Now().Format(time.RFC3339Nano))
			s.checkNoWorkerStarvation(starvationTriggerWake)
			s.armStarvationWake(starvationWake)
		}
	}
}

// armStarvationWake (re)points the expiry wake at the oldest pending job's
// no-worker deadline. It runs at loop start, on ticks, after each wake, and
// after a reschedule that may have requeued jobs. A live schedulable worker
// keeps it disarmed; a deadline that is already due is judged immediately,
// never deferred to the next tick, which could add a full interval past the
// acceptance window.
func (s *Scheduler) armStarvationWake(timer *time.Timer) {
	if !s.noWorkerEnabled {
		return
	}
	// Stop and drain before reading: a value delivered while the select took
	// another ready branch would otherwise wake the loop again immediately.
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}

	schedulable, err := s.db.GetLiveSchedulableWorkers(s.config.HeartbeatFreshness)
	if err != nil {
		log.Printf("Scheduler: Failed to check schedulable workers: %v", err)
		return
	}
	if len(schedulable) > 0 {
		// A live worker can still take pending jobs, so no starvation verdict
		// can be due. The timeout tick keeps re-evaluating this guard.
		return
	}

	anchor, ok, err := s.db.EarliestPendingCreatedAt()
	if err != nil {
		log.Printf("Scheduler: Failed to read the earliest pending job: %v", err)
		return
	}
	if !ok {
		// No pending unassigned job: no verdict can be due.
		return
	}
	deadline := anchor.Add(s.config.NoWorkerJobTimeout + starvationExpiryMargin)
	wait := time.Until(deadline)
	if wait <= 0 {
		log.Printf("Scheduler: starvation deadline %s already due (anchor=%s); judging now",
			deadline.Format(time.RFC3339Nano), anchor.Format(time.RFC3339Nano))
		s.checkNoWorkerStarvation(starvationTriggerDue)
		return
	}
	log.Printf("Scheduler: starvation wake armed: anchor=%s deadline=%s wait=%s",
		anchor.Format(time.RFC3339Nano), deadline.Format(time.RFC3339Nano), wait.Round(time.Millisecond))
	timer.Reset(wait)
}

// TriggerReschedule triggers an immediate scheduling pass.
// This is called by the worker health monitor after jobs have been migrated from an offline worker.
func (s *Scheduler) TriggerReschedule() {
	select {
	case s.resched <- struct{}{}:
		// Signal sent successfully
	default:
		// Channel already has a pending signal, no need to send another
	}
}

// schedulePendingJobs assigns pending jobs to idle workers using capability-aware scheduling
func (s *Scheduler) schedulePendingJobs() {
	s.mu.Lock()
	defer s.mu.Unlock()

	// Get pending jobs
	pendingJobs, err := s.db.GetPendingJobs(100)
	if err != nil {
		log.Printf("Scheduler: Failed to get pending jobs: %v", err)
		return
	}

	if len(pendingJobs) == 0 {
		return
	}

	// Process each pending job
	for _, job := range pendingJobs {
		// Try to schedule this job; a job with no eligible worker (missing
		// encoder capability, no capacity) must not block schedulable jobs
		// behind it in the queue.
		scheduled := s.scheduleJob(job)
		if !scheduled {
			continue
		}
	}
}

// scheduleJob attempts to schedule a single job using capability-aware scheduling.
// Returns true if the job was successfully scheduled.
func (s *Scheduler) scheduleJob(job *db.Job) bool {
	// Extract the requested encoder from job args
	requestedEncoder := ExtractEncoderFromArgs(job.Args)

	// A worker whose capacity was taken by a concurrent dispatch between
	// selection and assignment is excluded so the next candidate can be tried.
	excluded := make(map[string]bool)

	for {
		bestWorker, usedFallbackEncoder := s.selectWorkerForJob(job.ID, requestedEncoder, excluded)
		if bestWorker == nil {
			return false
		}

		maxJobs := bestWorker.MaxConcurrent
		if maxJobs <= 0 {
			maxJobs = s.config.MaxJobsPerWorker
		}
		// Assign the job atomically: one statement sets worker_id and flips the
		// status to queued, eliminating the two-step pending+worker_id orphan
		// window (a failure in between left the job invisible to both the
		// scheduler scan and the starvation fallback). The same statement
		// enforces the worker's capacity, so concurrent ticks cannot push a
		// worker past maxJobs.
		err := s.db.AssignJobToWorkerWithMaxConcurrency(job.ID, bestWorker.ID, maxJobs)
		if err != nil {
			if errors.Is(err, protocol.ErrJobNotOwned) {
				// Another path (pull or another scheduler) assigned it first;
				// not an error.
				return true
			}
			if errors.Is(err, protocol.ErrWorkerAtCapacity) {
				// The candidate snapshot went stale before the conditional
				// update; try another worker, or skip this tick when none
				// remains.
				log.Printf("Scheduler: Worker %s at capacity; reselecting for job %s", bestWorker.ID, job.ID)
				excluded[bestWorker.ID] = true
				continue
			}
			log.Printf("Scheduler: Failed to assign job %s to worker %s: %v", job.ID, bestWorker.ID, err)
			return false
		}

		// write back the migration target so a migrated job's chain
		// (source → target) is resolvable from migration_events alone. Best-effort
		// audit write: assignment already succeeded, so a failure is logged, not
		// surfaced.
		if err := s.db.RecordMigrationTarget(job.ID, bestWorker.ID, bestWorker.Name); err != nil {
			log.Printf("Scheduler: Failed to record migration target for job %s: %v", job.ID, err)
		}

		if requestedEncoder != "" {
			if usedFallbackEncoder != "" {
				log.Printf("Scheduler: Assigned job %s (fallback: %s -> %s) to worker %s", job.ID, requestedEncoder, usedFallbackEncoder, bestWorker.ID)
			} else {
				log.Printf("Scheduler: Assigned job %s (encoder: %s) to worker %s", job.ID, requestedEncoder, bestWorker.ID)
			}
		} else {
			log.Printf("Scheduler: Assigned job %s to worker %s", job.ID, bestWorker.ID)
		}

		return true
	}
}

// selectWorkerForJob picks the best worker for a job among those not in
// excluded, preserving the encoder matching and fallback rules.
func (s *Scheduler) selectWorkerForJob(jobID, requestedEncoder string, excluded map[string]bool) (*db.Worker, string) {
	var bestWorker *db.Worker
	var usedFallbackEncoder string // Tracks which fallback encoder was used, if any

	if requestedEncoder != "" {
		// Capability-aware scheduling: find workers with the requested encoder
		workers, err := s.db.GetIdleWorkersByEncoderWithJobCount(requestedEncoder, s.config.HeartbeatFreshness)
		if err != nil {
			log.Printf("Scheduler: Failed to get workers by encoder %s: %v", requestedEncoder, err)
			// Fall back to regular scheduling
		} else if len(workers) > 0 {
			bestWorker = s.selectBestWorker(filterExcludedWorkers(workers, excluded))
			if bestWorker != nil {
				log.Printf("Scheduler: Job %s requests encoder %s, found worker %s with capability",
					jobID, requestedEncoder, bestWorker.ID)
			} else {
				log.Printf("Scheduler: Job %s requests encoder %s, but no workers have capacity",
					jobID, requestedEncoder)
			}
		} else {
			log.Printf("Scheduler: Job %s requests encoder %s, but no idle workers have this capability",
				jobID, requestedEncoder)

			// Try encoder fallback within the same codec family
			bestWorker, usedFallbackEncoder = s.tryEncoderFallback(jobID, requestedEncoder, excluded)
			if bestWorker != nil {
				log.Printf("Scheduler: Job %s falling back from %s to encoder %s on worker %s",
					jobID, requestedEncoder, usedFallbackEncoder, bestWorker.ID)
			}
		}
	}

	// Fall back to regular scheduling only when the job did NOT request a
	// specific encoder. A job explicitly requesting an encoder no worker has
	// must stay pending: assigning it to an incapable worker guarantees
	// failure, and the old behavior also made such jobs schedule-eligible,
	// masking capability gaps.
	if bestWorker == nil && requestedEncoder == "" {
		workers, err := s.db.GetIdleWorkersWithJobCount(s.config.HeartbeatFreshness)
		if err != nil {
			log.Printf("Scheduler: Failed to get idle workers: %v", err)
			return nil, ""
		}
		bestWorker = s.selectBestWorker(filterExcludedWorkers(workers, excluded))
	}

	return bestWorker, usedFallbackEncoder
}

// filterExcludedWorkers drops workers already tried for the current job.
func filterExcludedWorkers(workers []db.WorkerWithJobCount, excluded map[string]bool) []db.WorkerWithJobCount {
	if len(excluded) == 0 {
		return workers
	}
	filtered := make([]db.WorkerWithJobCount, 0, len(workers))
	for _, w := range workers {
		if !excluded[w.Worker.ID] {
			filtered = append(filtered, w)
		}
	}
	return filtered
}

// selectBestWorker picks the worker with the most spare capacity (active jobs
// furthest below its MaxConcurrent). Ties are broken by the least completed
// job count so a late-registered worker is preferred over an earlier one that
// would otherwise always win on the first-wins tie. Callers may
// pass an unordered slice — GetIdleWorkersWithJobCount does not sort, while
// GetIdleWorkersByEncoderWithJobCount does — so this explicit scan makes the
// selection robust regardless of input ordering.
func (s *Scheduler) selectBestWorker(workers []db.WorkerWithJobCount) *db.Worker {
	var bestWorker *db.Worker
	var bestActive int = -1
	var bestCompleted int
	for _, w := range workers {
		maxJobs := w.Worker.MaxConcurrent
		if maxJobs <= 0 {
			maxJobs = s.config.MaxJobsPerWorker
		}
		if w.ActiveJobs >= maxJobs {
			continue
		}
		if bestActive == -1 ||
			w.ActiveJobs < bestActive ||
			(w.ActiveJobs == bestActive && w.CompletedJobs < bestCompleted) {
			bestWorker = w.Worker
			bestActive = w.ActiveJobs
			bestCompleted = w.CompletedJobs
		}
	}
	return bestWorker
}

// tryEncoderFallback attempts to find a worker with a compatible encoder in the same codec family.
// Returns the worker and the fallback encoder name if found, or nil and empty string if not.
func (s *Scheduler) tryEncoderFallback(jobID, requestedEncoder string, excluded map[string]bool) (*db.Worker, string) {
	// Get the codec family for the requested encoder
	codecFamily := GetCodecFamily(requestedEncoder)
	if codecFamily == "" {
		log.Printf("Scheduler: Job %s encoder %s has unknown codec family, cannot fallback", jobID, requestedEncoder)
		return nil, ""
	}

	// Get all compatible encoders in priority order
	compatibleEncoders := GetCompatibleEncoders(requestedEncoder)
	if len(compatibleEncoders) == 0 {
		return nil, ""
	}

	log.Printf("Scheduler: Job %s trying fallback encoders for codec family %s: %v", jobID, codecFamily, compatibleEncoders)

	// Try each compatible encoder in priority order
	for _, fallbackEncoder := range compatibleEncoders {
		// Skip the originally requested encoder (we already checked it)
		if fallbackEncoder == requestedEncoder {
			continue
		}

		// Check if any idle worker has this encoder
		workers, err := s.db.GetIdleWorkersByEncoderWithJobCount(fallbackEncoder, s.config.HeartbeatFreshness)
		if err != nil {
			log.Printf("Scheduler: Failed to get workers for fallback encoder %s: %v", fallbackEncoder, err)
			continue
		}

		workers = filterExcludedWorkers(workers, excluded)
		if len(workers) == 0 {
			continue
		}

		// Pick the worker with the most spare capacity; ties broken by
		// least completed jobs so late-registered workers are not starved.
		bestWorker := s.selectBestWorker(workers)

		if bestWorker != nil {
			return bestWorker, fallbackEncoder
		}
	}

	log.Printf("Scheduler: Job %s no compatible encoder found for codec family %s", jobID, codecFamily)
	return nil, ""
}

// checkTimeouts detects and reschedules timed out jobs
func (s *Scheduler) checkTimeouts() {
	s.mu.Lock()
	defer s.mu.Unlock()

	// Get running jobs that have exceeded timeout
	timedOutJobs, err := s.db.GetTimedOutJobs(s.config.JobTimeout)
	if err != nil {
		log.Printf("Scheduler: Failed to get timed out jobs: %v", err)
		return
	}

	for _, job := range timedOutJobs {
		log.Printf("Scheduler: Job %s timed out (started at %v)", job.ID, job.StartedAt.Time)

		// Retry budget: once the job has already been requeued MaxTimeoutRetries
		// times, stop rescheduling and fail it as TIMEOUT. Unbounded requeue
		retries, err := s.db.GetJobTimeoutRetryCount(job.ID)
		if err != nil {
			log.Printf("Scheduler: Failed to get retry count for job %s: %v", job.ID, err)
			continue
		}
		if retries >= s.config.MaxTimeoutRetries {
			errMsg := fmt.Sprintf("job exceeded maximum timeout retries (%d)", s.config.MaxTimeoutRetries)
			if err := s.db.FailJob(job.ID, errMsg, string(protocol.FailureTimeout)); err != nil {
				log.Printf("Scheduler: Failed to fail timed-out job %s: %v", job.ID, err)
				continue
			}
			if s.jobNotifier != nil {
				s.jobNotifier.ReleaseJobStream(job.ID)
			}
			log.Printf("Scheduler: Job %s failed after %d timeout retries", job.ID, retries)
		} else {
			// Record the migration event + per-job redistribution placeholder
			// and reschedule the job atomically. If the job already left the
			// running set nothing is written, and an event/placeholder failure
			// rolls the whole transaction back — no ghost migration event and
			// no permanently-NULL placeholder.
			rescheduled, err := s.db.RecordJobTimeoutMigration(job.WorkerID.String, job.ID, retries+1)
			if err != nil {
				log.Printf("Scheduler: Failed to record timeout migration for job %s: %v", job.ID, err)
				continue
			}
			if !rescheduled {
				// Job left running between the snapshot and this sweep.
				continue
			}
			log.Printf("Scheduler: Job %s rescheduled (timeout retry %d/%d)", job.ID, retries+1, s.config.MaxTimeoutRetries)
		}
	}
}

// sweepStuckJobs is the last-resort net for active jobs that can no longer
// make progress: a job left in queued past StuckJobTimeout (its worker never
// picked it up), or a queued/running job whose worker went offline or was
// deleted before the migration path could requeue it. Without it such a job
// sits in queued forever — checkTimeouts only looks at running jobs, and the
// starvation sweep only looks at pending ones.
//
// Each verdict releases the per-client quota and broadcasts the terminal
// status, mirroring the starvation sweep: both bypass the HTTP handler that
// normally does it.
func (s *Scheduler) sweepStuckJobs() {
	if s.config.StuckJobTimeout <= 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	stuck, err := s.db.GetStuckActiveJobs(s.config.StuckJobTimeout)
	if err != nil {
		log.Printf("Scheduler: Failed to list stuck active jobs: %v", err)
		return
	}
	if len(stuck) == 0 {
		return
	}

	infraMsg := fmt.Sprintf("job stuck in queued for over %s without being picked up by its worker",
		s.config.StuckJobTimeout)
	crashMsg := "worker went offline or disappeared before finishing the job and no surviving worker took over"

	failedIDs, err := s.db.FailStuckActiveJobs(s.config.StuckJobTimeout, stuck, infraMsg, crashMsg)
	if err != nil {
		log.Printf("Scheduler: Failed to sweep stuck active jobs: %v", err)
		return
	}
	if len(failedIDs) == 0 {
		return
	}
	log.Printf("Scheduler: stuck-job sweep failed %d job(s) (queued for over %s, or owned by an offline/missing worker)",
		len(failedIDs), s.config.StuckJobTimeout)

	// Only the IDs the sweep actually failed are notified: a job that
	// recovered between the scan and the update (its worker came back, another
	// path claimed it) must keep its quota slot and its stream.
	crashed := make(map[string]bool, len(stuck))
	for _, sj := range stuck {
		crashed[sj.ID] = sj.Crashed
	}
	for _, jobID := range failedIDs {
		msg := infraMsg
		if crashed[jobID] {
			msg = crashMsg
		}
		if s.jobNotifier != nil {
			if err := s.jobNotifier.BroadcastStatus(jobID, protocol.JobStatusFailed, -1, msg); err != nil {
				log.Printf("Scheduler: Failed to broadcast stuck-job failure for job %s: %v", jobID, err)
			}
			// No complete frame follows this out-of-band verdict; release the
			// sequence bookkeeping the progress broadcasts created.
			s.jobNotifier.ReleaseJobStream(jobID)
		}
		// Releases the client's quota slot through the database terminal hook
		// (idempotent) and wakes probe waiters; this sweep bypasses the
		// per-job terminal writers that normally notify.
		s.db.NotifyTerminal(jobID)
	}
}

// checkNoWorkerStarvation fails pending jobs that have been waiting longer
// than NoWorkerJobTimeout while the cluster has NO schedulable worker (all
// offline or evicted); without it such a job stays pending forever and CLI
// clients hang. Jobs queued behind busy workers are untouched: a schedulable
// worker exists, so they start once one frees up. trigger is logged with the
// verdict so the judging path (expiry wake, timeout tick, due-at-arm) is
// decidable from the server log alone.
func (s *Scheduler) checkNoWorkerStarvation(trigger starvationTrigger) {
	if !s.noWorkerEnabled {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	pendingJobs, err := s.db.GetPendingJobs(1)
	// GetPendingJobs(1) is a sentinel probe, not a work batch: we only need
	// to know whether ANY pending job exists. FailStarvedPendingJobs below
	// fails ALL qualifying starved jobs in one statement, so fetching more
	// rows here would be wasted work.
	if err != nil {
		log.Printf("Scheduler: Failed to get pending jobs: %v", err)
		return
	}
	if len(pendingJobs) == 0 {
		return
	}

	schedulable, err := s.db.GetLiveSchedulableWorkers(s.config.HeartbeatFreshness)
	if err != nil {
		log.Printf("Scheduler: Failed to get schedulable workers: %v", err)
		return
	}
	if len(schedulable) > 0 {
		// At least one live worker can still take jobs; keep waiting
		// Workers with stale heartbeats don't count:
		// they would never pick up the job anyway.
		return
	}

	cutoff := time.Now().Add(-s.config.NoWorkerJobTimeout)
	errMsg := fmt.Sprintf(
		"no worker available for over %s (all workers offline or evicted); submit again once a worker is online",
		s.config.NoWorkerJobTimeout)

	// The bulk UPDATE bypasses the per-job terminal writers that notify. Every
	// failed job still needs its terminal notification: it releases the
	// client's quota slot through the database terminal hook and wakes probe
	// waiters, or the client stays 429'd and CLI listeners never learn their
	// job died. A job migrated off a crashed worker (heartbeat timeout) keeps
	// WORKER_CRASH; the rest are genuine starvation (NO_WORKER_AVAILABLE).
	starved, err := s.db.GetStarvedPendingJobs(cutoff, string(migration.ReasonHeartbeatTimeout))
	if err != nil {
		log.Printf("Scheduler: Failed to list starved pending jobs: %v", err)
		return
	}
	if len(starved) == 0 {
		return
	}

	if s.beforeStarvationFail != nil {
		s.beforeStarvationFail()
	}

	failedIDs, err := s.db.FailStarvedPendingJobs(cutoff, starved, errMsg, crashStarvationErrMsg)
	if err != nil {
		log.Printf("Scheduler: Failed to fail starved pending jobs: %v", err)
		return
	}
	if len(failedIDs) == 0 {
		return
	}
	log.Printf("Scheduler: starvation verdict via %s: failed %d job(s) after waiting %s with no schedulable worker (judged_at=%s)",
		trigger, len(failedIDs), s.config.NoWorkerJobTimeout, time.Now().Format(time.RFC3339Nano))
	if s.starvationObserver != nil {
		s.starvationObserver(trigger)
	}

	// Only the IDs the UPDATE actually changed are terminal. A job a worker
	// claimed after the scan is still running: it must not receive a failed
	// frame, lose its WS sequence, or have its quota slot released.
	crashed := make(map[string]bool, len(starved))
	for _, sj := range starved {
		crashed[sj.ID] = sj.Crashed
	}
	for _, jobID := range failedIDs {
		msg := errMsg
		if crashed[jobID] {
			msg = crashStarvationErrMsg
		}
		if s.jobNotifier != nil {
			if err := s.jobNotifier.BroadcastStatus(jobID, protocol.JobStatusFailed, -1, msg); err != nil {
				log.Printf("Scheduler: Failed to broadcast starvation failure for job %s: %v", jobID, err)
			}
			// No complete frame follows this out-of-band verdict; release the
			// sequence bookkeeping its progress broadcasts created.
			s.jobNotifier.ReleaseJobStream(jobID)
		}
		// The bulk UPDATE bypasses the terminal-status writers, so the
		// terminal notification must run here: it releases the quota slot and
		// wakes in-process DB waiters (probe handler).
		s.db.NotifyTerminal(jobID)
	}
}
