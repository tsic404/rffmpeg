package worker

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"syscall"

	"github.com/tsic404/rffmpeg/pkg/pathutil"
	"github.com/tsic404/rffmpeg/pkg/protocol"
)

// ClassifyFailure categorizes an ffmpeg execution failure into one of the
// FailureType values. stderr must be ffmpeg output — generic error text is
// never matched against input/encoder patterns.
//
// Priority (highest first): WORKER_CRASH (incl. OOM-kill / SIGKILL) > TIMEOUT >
// DISK_FULL > INPUT_UNREACHABLE > ENCODER_UNSUPPORTED > FFMPEG_ERROR
func ClassifyFailure(exitCode int, stderr string, errorMessage string, isTimeout bool, isWorkerCrash bool) (protocol.FailureType, string) {
	// Check worker crash first — highest priority
	if isWorkerCrash {
		return protocol.FailureWorkerCrash, "Worker process terminated unexpectedly"
	}

	// Process killed by an OS signal (OOM-kill SIGKILL=137, or a crash
	// signal like SIGABRT=134 / SIGSEGV=139). ffmpeg n9.x sporadically
	// self-aborts under high load / temp-space pressure — surface it as
	// WORKER_CRASH with an explicit reason instead of a generic
	// FFMPEG_ERROR so the job is retryable.
	if isSignalDeath(exitCode) || isOOMKill(stderr) {
		switch {
		case exitCode == 137:
			return protocol.FailureWorkerCrash, "Process killed by the OS out-of-memory killer (SIGKILL)"
		case exitCode == 134:
			return protocol.FailureWorkerCrash, "ffmpeg aborted (SIGABRT, exit 134) — transient crash under load"
		case exitCode == 139:
			return protocol.FailureWorkerCrash, "ffmpeg segfaulted (SIGSEGV, exit 139) — transient crash under load"
		default:
			return protocol.FailureWorkerCrash, fmt.Sprintf("ffmpeg killed by OS signal (exit %d)", exitCode)
		}
	}

	// Check timeout
	if isTimeout {
		return protocol.FailureTimeout, "Job execution timed out"
	}

	// Check disk full
	if isDiskFull(stderr) {
		return protocol.FailureDiskFull, "No space left on device"
	}
	// Check output-open failure BEFORE input unreachable: ffmpeg n9 exits 0
	// for these (stderr: "Error opening output file", "Error initializing
	// the muxer", etc.) but the stderr also carries "... No such file or
	// directory", which would otherwise match isInputUnreachable's
	// "No such file" pattern and misreport the job as an input problem
	// when the real cause is a bad output path/missing directory.
	if isOutputOpenFailure(stderr) {
		return protocol.FailureFFmpegError, "ffmpeg could not open or initialize the output file"
	}

	// Check input unreachable — only against ffmpeg-style stderr. Generic
	// error text (infra failures) must not match these patterns, or a
	// worker↔server "connection refused" would be misread as an input problem.
	if isInputUnreachable(stderr) {
		return protocol.FailureInputUnreachable, "Input file or stream cannot be reached"
	}

	// Check encoder unsupported — use ffmpeg error interceptor types
	if isEncoderUnsupported(stderr) {
		return protocol.FailureEncoderUnsupported, "Requested encoder is not supported or not found"
	}

	// Fallback: FFmpeg error
	return protocol.FailureFFmpegError, extractFFmpegSummary(stderr)
}

// ClassifyInputDownloadFailure classifies a failed input-file download by
// input kind and failure cause. A worker disk-full while writing the
// downloaded input is always DISK_FULL, regardless of input kind: it is a
// local out-of-space condition, not a channel or input problem. Otherwise, a
// remote input URL that cannot be reached — including one refused by the
// address policy (C-128) — is INPUT_UNREACHABLE, and a server file ID failing
// over the worker↔server channel is INFRA.
func ClassifyInputDownloadFailure(fileID string, downloadErr error) protocol.FailureType {
	if isDiskFullError(downloadErr) {
		return protocol.FailureDiskFull
	}
	if pathutil.IsHTTPRemoteURL(fileID) {
		return protocol.FailureInputUnreachable
	}
	return protocol.FailureInfra
}

// isDiskFullError reports whether err is an out-of-disk-space failure. The
// syscall check handles errors wrapped with %w from os.Create/MkdirAll/io.Copy;
// the text fallback catches OS error strings that do not unwrap to ENOSPC.
func isDiskFullError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, syscall.ENOSPC) {
		return true
	}
	return isDiskFull(err.Error())
}

// diskFullPatterns are the text indicators of an out-of-disk-space failure,
// shared by ffmpeg stderr and worker-side download errors. Compared
// case-insensitively: Go error strings are lowercase while ffmpeg stderr is
// sentence-cased.
var diskFullPatterns = []string{
	"no space left on device",
	"enospc",
	"disk full",
	"not enough space",
}

// isDiskFull checks stderr for disk-full patterns.
func isDiskFull(stderr string) bool {
	lower := strings.ToLower(stderr)
	for _, p := range diskFullPatterns {
		if strings.Contains(lower, p) {
			return true
		}
	}
	return false
}

// oomKillPatterns match OOM-kill indicators as words or phrases: a bare
// substring match misreads ordinary output containing "oom" (Zoom, Room) and
// other signal kills (Killed signal 11) as an OOM kill.
var oomKillPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\bout of memory\b`),
	regexp.MustCompile(`(?i)\boom\b`),
	regexp.MustCompile(`(?i)\bcannot allocate memory\b`),
	regexp.MustCompile(`(?i)\bkilled signal 9\b`),
}

// isOOMKill checks stderr for out-of-memory kill indicators.
func isOOMKill(stderr string) bool {
	for _, p := range oomKillPatterns {
		if p.MatchString(stderr) {
			return true
		}
	}
	return false
}

// isInputUnreachable checks if the error indicates input file/stream cannot be reached.
// Only matches ffmpeg-style stderr output (e.g. "file.mp4: No such file or directory").
func isInputUnreachable(stderr string) bool {
	patterns := []string{
		"No such file",
		"No such device",
		"Connection refused",
		"Connection timed out",
		"Name or service not known",
		"No route to host",
		"Network is unreachable",
		// Go net package error strings (lowercase style) — remote inputs are
		// fetched by worker-side Go code, so its error text lands in stderr
		// too.
		"connection refused",
		"i/o timeout",
		"no such host",
		"network is unreachable",
		"Protocol not found",
		"HTTP error 404",
		"HTTP error 403",
		"HTTP error 401",
		"Server returned",
		"end of file",
	}
	for _, p := range patterns {
		if strings.Contains(stderr, p) {
			return true
		}
	}
	return false
}

// isOutputOpenFailure checks stderr for ffmpeg output-file open/muxer-init
// failures. ffmpeg n9 exits 0 for these despite writing the error to stderr,
// and the "... No such file or directory" tail would otherwise match
// isInputUnreachable ("No such file") and misclassify an output-path
// problem as an input problem.
func isOutputOpenFailure(stderr string) bool {
	lower := strings.ToLower(stderr)
	patterns := []string{
		"error opening output file",
		"error opening output files",
		"error initializing the muxer",
		"unable to choose an output format",
		"could not open file",
		"could not open output",
	}
	for _, p := range patterns {
		if strings.Contains(lower, p) {
			return true
		}
	}
	return false
}

// isEncoderUnsupported checks stderr for encoder-related error patterns using existing error interceptor types.
func isEncoderUnsupported(stderr string) bool {
	patterns := []string{
		"No such encoder",
		"Unknown encoder",
		"Encoder not found",
		"Encoder not recognized",
		"is not recognized",
		"not found in encoder list",
		"Requested encoder",
		"Selected encoder not available",
		"Device not found",
		"Cannot open device",
		"device not found",
		"Unsupported codec",
		"Codec not supported",
	}
	for _, p := range patterns {
		if strings.Contains(stderr, p) {
			return true
		}
	}
	return false
}

// extractFFmpegSummary extracts a brief summary from stderr for FFMPEG_ERROR classification.
// Truncation is rune-safe: cutting at a byte offset can split a multi-byte
// UTF-8 character and produce an invalid string on the wire.
func extractFFmpegSummary(stderr string) string {
	const maxLen = 200
	truncate := func(s string) string {
		if len(s) <= maxLen {
			return s
		}
		runes := []rune(s)
		if len(runes) <= maxLen {
			return s // multi-byte: fewer runes than bytes
		}
		return string(runes[:maxLen]) + "..."
	}

	lines := strings.Split(strings.TrimSpace(stderr), "\n")
	// Return last non-empty line, or a truncated version
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line != "" && !strings.HasPrefix(line, "frame=") && !strings.HasPrefix(line, "size=") {
			return truncate(line)
		}
	}
	if stderr != "" {
		return truncate(stderr)
	}
	return "ffmpeg exited with non-zero status"
}
