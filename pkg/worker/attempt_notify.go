package worker

import (
	"fmt"
	"strings"
	"time"
)

// attemptNotifier writes the C-145 [rffmpeg] attempt records onto the job's
// stderr stream. One instance is per claim: Start/End wrap every launched
// ffmpeg process, including the single encoding retry, so the attempt number
// is sequential across the whole claim.
type attemptNotifier struct {
	workerID string
	claim    string
	handler  StderrHandler
	// flush pushes buffered stderr to the server. A record must reach the job
	// stream before the terminal update, otherwise the server rejects it as
	// post-terminal stderr (409) and the end record disappears.
	flush   func()
	next    int // number of the process currently running
	isRetry bool
}

// newAttemptNotifier binds the notifier to one claim. claimedAt is the C-47
// claim time; a missing value is reported as "unknown" rather than omitted,
// because every C-145 line carries the claim.
func newAttemptNotifier(workerID string, claimedAt *time.Time, handler StderrHandler, flush func()) *attemptNotifier {
	claim := "unknown"
	if claimedAt != nil {
		claim = claimedAt.UTC().Format(time.RFC3339Nano)
	}
	return &attemptNotifier{workerID: workerID, claim: claim, handler: handler, flush: flush}
}

// Count reports how many ffmpeg processes this claim has announced so far.
func (n *attemptNotifier) Count() int {
	if n == nil {
		return 0
	}
	return n.next
}

// Start records a launched ffmpeg process.
func (n *attemptNotifier) Start(stage string, encodingRetry bool, args []string) {
	if n == nil || n.handler == nil {
		return
	}
	n.next++
	n.isRetry = encodingRetry
	if encodingRetry {
		stage = "encoding_retry"
	}
	line := fmt.Sprintf("[rffmpeg] attempt worker=%s claim=%s attempt=%d event=start stage=%s",
		n.workerID, n.claim, n.next, stage)
	if enc := extractEncoderFromArgs(args); enc != "" {
		line += " encoder=" + enc
	}
	if device := attemptDevice(args); device != "" {
		line += " device=" + device
	}
	if vaapi := argValue(args, "-vaapi_device"); vaapi != "" {
		line += " vaapi_device=" + vaapi
	}
	if encodingRetry {
		line += " encoding_retry=true"
	}
	n.handler(line + "\n")
}

// hasUserDeviceParam reports whether the request itself names a hardware
// device. C-146 forbids rewriting such a parameter when only the device fails.
func hasUserDeviceParam(args []string) bool {
	for _, flag := range []string{"-vaapi_device", "-qsv_device", "-hwaccel_device", "-gpu", "-init_hw_device"} {
		if argValue(args, flag) != "" {
			return true
		}
	}
	return false
}

// End records the outcome of the process Start announced.
func (n *attemptNotifier) End(stage string, result ExecResult) {
	if n == nil || n.handler == nil {
		return
	}
	if n.isRetry {
		stage = "encoding_retry"
	}
	line := fmt.Sprintf("[rffmpeg] attempt worker=%s claim=%s attempt=%d event=end stage=%s result=",
		n.workerID, n.claim, n.next, stage)
	switch {
	case result.IsTimeout:
		line += "failure reason=timeout"
	case result.Error == nil && result.ExitCode == 0:
		line += "success"
	case result.Error != nil:
		line += "failure reason=" + oneLine(result.Error.Error())
	default:
		line += fmt.Sprintf("failure reason=exit_%d", result.ExitCode)
	}
	n.handler(line + "\n")
	n.flushNow()
}

// flushNow delivers the record before the next step changes job state.
func (n *attemptNotifier) flushNow() {
	if n.flush != nil {
		n.flush()
	}
}

// Fallback records the C-74 fallback line between the failed attempt and the
// retry that changes encoder.
func (n *attemptNotifier) Fallback(from, to string) {
	if n == nil || n.handler == nil {
		return
	}
	n.handler(fmt.Sprintf("[rffmpeg] %s unavailable, fallback to %s\n", from, to))
}

// attemptDevice returns the device identifier present in the args, if any.
func attemptDevice(args []string) string {
	if path := argValue(args, "-vaapi_device"); path != "" {
		return path
	}
	if path := argValue(args, "-qsv_device"); path != "" {
		return path
	}
	if index := argValue(args, "-gpu"); index != "" {
		return index
	}
	if value := argValue(args, "-init_hw_device"); value != "" {
		if _, rest, ok := strings.Cut(value, "child_device="); ok {
			return rest
		}
	}
	return ""
}

// argValue returns the value following flag in args.
func argValue(args []string, flag string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag {
			return args[i+1]
		}
	}
	return ""
}

// oneLine flattens and truncates an error for a single notification line.
func oneLine(s string) string {
	s = strings.TrimSpace(s)
	if idx := strings.IndexByte(s, '\n'); idx >= 0 {
		s = s[:idx]
	}
	const maxLen = 200
	if len(s) > maxLen {
		s = s[:maxLen]
	}
	return s
}
