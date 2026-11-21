package worker

import (
	"fmt"
	"net/netip"
)

// pushExecution is one ffmpeg process of a push job: its relay (or proxy
// sink), its arguments, its environment, and — for a supported RTSPS UDP
// build — the media report that process writes. The initial attempt loop and
// every retry or encoder-fallback execution own one, so each process's
// control session and media flows enter the job's connection list (C-134)
// instead of only the first process's.
type pushExecution struct {
	worker        *Worker
	setup         *pushAttempt
	ledger        *pushLedger
	plannedOutput jobOutput
	pushMode      pushTransport
	addr          netip.Addr
	mark          int

	args        []string
	env         []string
	mediaReport *rtspsMediaReport

	closeAttempt   func()
	collectAttempt func()
}

// close releases this process's listeners and report file. It is idempotent.
func (e *pushExecution) close() {
	if e.closeAttempt != nil {
		e.closeAttempt()
	}
	if e.mediaReport != nil {
		e.mediaReport.remove()
	}
}

// finish closes this process's channel and records its evidence: the control
// session from the relay, then the media flows from the build's report. It
// returns the attempt's digest, which decides address switching, and an error
// when the evidence is incomplete or contradictory.
func (e *pushExecution) finish(result ExecResult) (attemptDigest, error) {
	if e.collectAttempt != nil {
		e.collectAttempt()
	}
	// Bytes the relay carried towards the judged destination are the delivery
	// fact C-137 reads: a session that connected but carried nothing did not
	// deliver media, and may still switch addresses. Datagram transports
	// report delivery through their own elements instead.
	var forwarded int64
	if e.setup != nil && e.setup.forwarded != nil {
		forwarded = e.setup.forwarded()
	}
	digest := e.digestSince(forwarded)
	if e.mediaReport == nil {
		return digest, nil
	}
	flows, err := e.mediaReport.collect()
	e.mediaReport.remove()
	if err != nil {
		return attemptDigest{}, err
	}
	if len(flows) == 0 {
		if result.Error == nil && result.ExitCode == 0 && e.ledger.connectedSince(e.mark) {
			// A completed push must have sent media. Without the build's
			// report the worker cannot write C-134's elements, and silently
			// completing would hide that gap.
			return attemptDigest{}, fmt.Errorf(
				"the supported RTSPS UDP build reported no RTP/RTCP sends for a completed push")
		}
		return digest, nil
	}
	if !e.ledger.connectedSince(e.mark) {
		return attemptDigest{}, fmt.Errorf(
			"the supported RTSPS UDP build reported media sends without a connected control session")
	}
	e.ledger.recordDatagrams(flows)
	return e.digestSince(forwarded), nil
}

// digestSince merges this execution's ledger elements with the relay's own
// delivery counter, so a sent datagram and a byte-carrying control channel are
// both recognized as delivery.
func (e *pushExecution) digestSince(forwarded int64) attemptDigest {
	digest := e.ledger.digestSince(e.mark)
	if forwarded > 0 {
		digest.Sent = true
	}
	return digest
}
