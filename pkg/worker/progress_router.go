package worker

import (
	"context"
	"log"
	"net/url"
	"sync"
	"time"

	"github.com/tsic404/rffmpeg/pkg/protocol"
)

// ProgressRouter intercepts stderr lines, parses progress information,
// and sends periodic progress updates to the server. It forwards non-stats
// lines to the underlying StderrHandler so regular stderr batching is
// unaffected, while swallowing ffmpeg's raw -stats output (incremental
// frame/size updates and the terminal summary), which the CLI already
// receives as structured progress pushes.
type ProgressRouter struct {
	// ctx is the job's context: progress pushes bound their request to it so a
	// cancelled job stops waiting on a slow server immediately.
	ctx        context.Context
	parser     *ProgressParser
	client     *Client
	jobID      string
	underlying StderrHandler
	lastSendMu sync.Mutex
	lastSend   time.Time
	sendDelay  time.Duration
}

// NewProgressRouter creates a new ProgressRouter.
// underlying is the handler that receives forwarded stderr lines — ffmpeg's
// raw -stats output is filtered out before reaching it (typically a StderrBatcher).
func NewProgressRouter(ctx context.Context, client *Client, jobID string, underlying StderrHandler) *ProgressRouter {
	if ctx == nil {
		ctx = context.Background()
	}
	return &ProgressRouter{
		ctx:        ctx,
		parser:     NewProgressParser(),
		client:     client,
		jobID:      jobID,
		underlying: underlying,
		sendDelay:  1 * time.Second, // throttle progress updates to once per second
	}
}

// SetDuration sets the known total duration (in microseconds) for more accurate progress.
func (r *ProgressRouter) SetDuration(durationUs int64) {
	r.parser.SetDuration(durationUs)
}

// SetSeekWindow narrows the progress denominator to the span the job's trim
// options select, so percent/ETA reflect the written media.
func (r *ProgressRouter) SetSeekWindow(inputDurationUs int64, sw SeekWindow) {
	r.parser.SetSeekWindow(inputDurationUs, sw)
}

// StartAttempt tells the parser that a new ffmpeg process is starting for the
// same job (the retry executor's next attempt), so it re-bases the attempt-scoped
// state its ETA and displayed speed are derived from. The monotonic floor is
// intentionally not re-based: it spans attempts, which is what keeps a re-run
// from rewinding the progress the CLI already showed.
func (r *ProgressRouter) StartAttempt() {
	r.parser.StartAttempt()
}

// SendFinal sends a terminal 100% progress update to the server so CLI
// clients always see a completed progress line even when ffmpeg's last
// -stats frame landed at ~95%. Bypasses the throttle: the job is done.
func (r *ProgressRouter) SendFinal() {
	dur := r.parser.DurationUs()
	if err := r.client.SendProgress(r.ctx, r.jobID, 100.0, 0, dur, dur, 0); err != nil {
		log.Printf("Job %s: failed to send final progress update: %v", r.jobID, err)
	}
}

// Handler returns a StderrHandler-compatible function.
func (r *ProgressRouter) Handler() StderrHandler {
	return func(line string) {
		// Forward the line to the underlying handler unless it is an ffmpeg
		// -stats update: those are parsed below into structured progress
		// pushes, so the raw frame/fps line must not pollute the CLI log
		// stream. Everything else — headers, warnings, errors and
		// [rffmpeg] notifications — is forwarded unchanged.
		if r.underlying != nil && !isFFmpegStatsLine(line) {
			r.underlying(line)
		}

		// Try to extract Duration: from header lines
		if dur := ParseDurationLine(line); dur > 0 {
			r.parser.SetDuration(dur)
		}

		// Only process progress lines
		if !FilterProgressLine(line) {
			return
		}
		// A line with time= but no parseable timestamp (ffmpeg's opening
		// "time=N/A" stats line) can never become a rendered row; drop it before
		// the throttle so it does not consume a push slot.
		if !timeRegex.MatchString(line) {
			return
		}

		// Throttle first: a line that is not sent is never rendered, and the ETA
		// rate window is measured on the rendered rows alone (C-122, ADR-016).
		// Parsing every -stats line would give the estimator a finer stream than
		// the reader sees, and a step visible between rendered rows would be
		// averaged away before it could render n/a.
		now := time.Now()
		r.lastSendMu.Lock()
		if now.Sub(r.lastSend) < r.sendDelay {
			r.lastSendMu.Unlock()
			return
		}
		r.lastSend = now
		r.lastSendMu.Unlock()

		// Parse the progress line. A frame below the job's monotonic floor (a
		// retry climbing back to the displayed mark) is dropped and costs this
		// slot: it would not be rendered either way and the climb is short.
		frame := r.parser.ParseLine(line)
		if frame == nil {
			return
		}

		// Only send if we have meaningful progress. An unknown duration costs
		// the slot too; it only occurs before Duration:/probe seeds the
		// denominator, a bounded window at attempt start.
		if frame.Percent < 0 {
			return
		}

		// Send progress update to server
		if err := r.client.SendProgress(r.ctx, r.jobID, frame.Percent, frame.EtaSeconds, frame.TimeUs, frame.DurationUs, frame.Speed); err != nil {
			log.Printf("Job %s: failed to send progress update: %v", r.jobID, err)
		}
	}
}

// Reset resets the parser state for a new job.
func (r *ProgressRouter) Reset() {
	r.parser.Reset()
	r.lastSendMu.Lock()
	r.lastSend = time.Time{}
	r.lastSendMu.Unlock()
}

// SendProgress sends a progress update to the server without changing job status.
// The caller's context bounds the PATCH so cancelling the job aborts a stalled
// progress push instead of waiting out the client timeout.
func (c *Client) SendProgress(ctx context.Context, jobID string, progressPercent float64, etaSeconds int, timeUs, durationUs int64, speed float64) error {
	req := protocol.JobUpdateRequest{
		Progress:   progressPercent,
		EtaSeconds: etaSeconds,
		TimeUs:     timeUs,
		DurationUs: durationUs,
		Speed:      speed,
		WorkerID:   c.getWorkerID(),
	}

	resp, err := c.doRequestContext(ctx, "PATCH", "/jobs/"+url.PathEscape(jobID), req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return nil
}
