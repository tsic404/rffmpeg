package worker

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/tsic404/rffmpeg/pkg/encoder"
	"github.com/tsic404/rffmpeg/pkg/encoder/rewrite"
)

// scriptedExecutor returns the scripted results in order and records argv.
type scriptedExecutor struct {
	calls    int
	results  []ExecResult
	argLists [][]string
}

func (s *scriptedExecutor) Execute(_ context.Context, args []string) ExecResult {
	return s.record(args)
}

func (s *scriptedExecutor) ExecuteWithHandlers(_ context.Context, args []string, _ StdoutHandler, _ StderrHandler) ExecResult {
	return s.record(args)
}

func (s *scriptedExecutor) record(args []string) ExecResult {
	index := s.calls
	s.calls++
	s.argLists = append(s.argLists, append([]string(nil), args...))
	if index < len(s.results) {
		return s.results[index]
	}
	if len(s.results) == 0 {
		return ExecResult{ExitCode: 0}
	}
	return s.results[len(s.results)-1]
}

// testHardwareCapabilities builds a capability set from the reported encoders
// and their proven device paths.
func testHardwareCapabilities(encoders []encoder.EncoderFamily, proofs map[encoder.EncoderFamily][]string) *rewrite.HardwareCapabilities {
	caps := &rewrite.HardwareCapabilities{
		AvailableEncoders: encoders,
		ProvenDevicePaths: proofs,
	}
	for _, enc := range encoders {
		if enc.IsHardware() {
			caps.HardwareEncoders = append(caps.HardwareEncoders, enc)
			continue
		}
		caps.SoftwareEncoders = append(caps.SoftwareEncoders, enc)
	}
	return caps
}

// failedPrior describes the first attempt the worker already ran.
func failedPrior(errorType FFmpegErrorType) *priorAttempt {
	result := ExecResult{ExitCode: 1, Error: errors.New("initial attempt failed")}
	return &priorAttempt{
		attempts:    1,
		result:      result,
		intercepted: &InterceptedResult{ExecResult: result, FFmpegError: &FFmpegError{Type: errorType}},
	}
}

func runPriorRetry(re *RetryExecutor, prior *priorAttempt, encoderAutoSelected bool) *RetryResult {
	args := []string{"-i", "in.mp4", "-c:v", "h264_vaapi", "-f", "null", "-"}
	return re.executeWithRetryHooks(context.Background(), args, "-", true, nil, nil, nil, nil, encoderAutoSelected, nil, false, prior)
}

// TestEncodingRetry_NoPlanStartsNoProcess pins C-146: after a user-selected
// encoder fails to initialise, no retry may run.
func TestEncodingRetry_NoPlanStartsNoProcess(t *testing.T) {
	exec := &scriptedExecutor{}
	re := retryExecutorWithH264Caps(exec)

	result := runPriorRetry(re, failedPrior(ErrorTypeInvalidArgument), false)

	if exec.calls != 0 {
		t.Fatalf("started %d ffmpeg processes, want 0 (no permitted retry)", exec.calls)
	}
	if result.Success {
		t.Fatal("reported success without a successful attempt")
	}
	if result.TotalAttempts != 1 {
		t.Errorf("TotalAttempts = %d, want the claim's single attempt", result.TotalAttempts)
	}
	if result.FinalStage != RetryStageExhausted {
		t.Errorf("FinalStage = %s, want exhausted", result.FinalStage)
	}
}

// TestEncodingRetry_SwitchesFamilyExactlyOnce pins the retry path: after the
// initial failure the executor launches exactly one process, numbered as the
// claim's second attempt and marked as an encoding retry.
func TestEncodingRetry_SwitchesFamilyExactlyOnce(t *testing.T) {
	exec := &scriptedExecutor{results: []ExecResult{{ExitCode: 0}}}
	re := retryExecutorWithH264Caps(exec)

	var lines []string
	notifier := newAttemptNotifier("worker-1", nil, func(chunk string) {
		lines = append(lines, strings.TrimSuffix(chunk, "\n"))
	}, nil)
	notifier.Start("initial", false, []string{"-i", "in.mp4", "-c:v", "h264_vaapi", "-f", "null", "-"})

	args := []string{"-i", "in.mp4", "-c:v", "h264_vaapi", "-f", "null", "-"}
	result := re.executeWithRetryHooks(context.Background(), args, "-", true, nil, nil, nil, nil, true, notifier, false, failedPrior(ErrorTypeEncoderNotFound))

	if exec.calls != 1 {
		t.Fatalf("started %d ffmpeg processes, want exactly one retry", exec.calls)
	}
	if got := extractEncoderFromArgs(exec.argLists[0]); got != "libx264" {
		t.Errorf("retry encoder = %q, want libx264", got)
	}
	if !result.Success {
		t.Fatalf("retry success not reported: stage=%s", result.FinalStage)
	}
	if result.TotalAttempts != 2 || result.FinalStage != RetryStageEncodingRetry {
		t.Errorf("TotalAttempts/FinalStage = %d/%s, want 2/encoding_retry", result.TotalAttempts, result.FinalStage)
	}
	if len(lines) != 4 {
		t.Fatalf("attempt lines = %v, want initial, fallback, retry start and end", lines)
	}
	if !strings.Contains(lines[2], "attempt=2") || !strings.Contains(lines[2], "encoding_retry=true") {
		t.Errorf("retry line = %q, want attempt=2 marked as an encoding retry", lines[2])
	}
}

// TestEncodingRetry_FailingRetryStops pins the cap: a failed retry is not
// retried again, and the claim ends in failure.
func TestEncodingRetry_FailingRetryStops(t *testing.T) {
	exec := &scriptedExecutor{results: []ExecResult{{ExitCode: 1, Error: errors.New("retry failed")}}}
	re := retryExecutorWithH264Caps(exec)

	result := runPriorRetry(re, failedPrior(ErrorTypeEncoderNotFound), true)

	if exec.calls != 1 {
		t.Fatalf("started %d ffmpeg processes, want exactly one retry", exec.calls)
	}
	if result.Success {
		t.Fatal("a failed retry was reported as success")
	}
	if result.TotalAttempts != 2 {
		t.Errorf("TotalAttempts = %d, want 2 (initial + one retry)", result.TotalAttempts)
	}
	if result.FinalStage != RetryStageExhausted {
		t.Errorf("FinalStage = %s, want exhausted", result.FinalStage)
	}
}

// TestEncodingRetry_KeepsHardwareTargetDevice checks a hardware retry uses the
// target's proven node and gets its required VAAPI upload.
func TestEncodingRetry_KeepsHardwareTargetDevice(t *testing.T) {
	exec := &scriptedExecutor{results: []ExecResult{{ExitCode: 0}}}
	re := &RetryExecutor{
		executor:    exec,
		interceptor: NewErrorInterceptor(),
		pruner:      NewParamPruner(),
		config:      DefaultRetryConfig(),
		fallback:    NewEncoderFallback(),
	}
	re.SetHardwareCapabilities(testHardwareCapabilities(
		[]encoder.EncoderFamily{encoder.EncoderH264VAAPI, encoder.EncoderH264QSV},
		map[encoder.EncoderFamily][]string{
			encoder.EncoderH264VAAPI: {"/dev/dri/renderD128"},
			encoder.EncoderH264QSV:   {"/dev/dri/renderD130"},
		}))

	result := re.executeWithRetryHooks(context.Background(),
		[]string{"-i", "in.mp4", "-c:v", "h264_vaapi", "-vaapi_device", "/dev/dri/renderD128", "-vf", "format=nv12,hwupload", "-f", "null", "-"},
		"-", true, nil, nil, nil, nil, true, nil, false, failedPrior(ErrorTypeEncoderNotFound))

	if exec.calls != 1 || !result.Success {
		t.Fatalf("retry calls/success = %d/%v", exec.calls, result.Success)
	}
	args := exec.argLists[0]
	if got := argValue(args, "-qsv_device"); got != "/dev/dri/renderD130" {
		t.Errorf("retry -qsv_device = %q, want the QSV target's proven node", got)
	}
	if argValue(args, "-vaapi_device") != "" {
		t.Errorf("retry kept the failed VAAPI device: %v", args)
	}
	if argValue(args, "-vf") != "format=nv12,hwupload" && argValue(args, "-vf") != "format=nv12,hwupload,format=nv12,hwupload" {
		t.Errorf("retry -vf = %q, want nv12 upload", argValue(args, "-vf"))
	}
}

// TestEncodingRetry_QSVWithoutProvenDeviceSkipsDeviceParams covers a QSV retry
// whose proven path is empty: retryDeviceParams returns nil, so the retry must
// run without device parameters instead of panicking on a short slice and
// having the failure misclassified as WORKER_CRASH.
func TestEncodingRetry_QSVWithoutProvenDeviceSkipsDeviceParams(t *testing.T) {
	exec := &scriptedExecutor{results: []ExecResult{{ExitCode: 0}}}
	re := &RetryExecutor{
		executor:    exec,
		interceptor: NewErrorInterceptor(),
		pruner:      NewParamPruner(),
		config:      DefaultRetryConfig(),
		fallback:    NewEncoderFallback(),
	}
	re.SetHardwareCapabilities(testHardwareCapabilities(
		[]encoder.EncoderFamily{encoder.EncoderH264VAAPI, encoder.EncoderH264QSV},
		map[encoder.EncoderFamily][]string{
			encoder.EncoderH264VAAPI: {"/dev/dri/renderD128"},
			encoder.EncoderH264QSV:   {""},
		}))

	result := re.executeWithRetryHooks(context.Background(),
		[]string{"-i", "in.mp4", "-c:v", "h264_vaapi", "-vaapi_device", "/dev/dri/renderD128", "-f", "null", "-"},
		"-", true, nil, nil, nil, nil, true, nil, false, failedPrior(ErrorTypeEncoderNotFound))

	if exec.calls != 1 || !result.Success {
		t.Fatalf("retry calls/success = %d/%v, want one successful retry", exec.calls, result.Success)
	}
	if result.FinalStage != RetryStageEncodingRetry {
		t.Errorf("FinalStage = %s, want %s", result.FinalStage, RetryStageEncodingRetry)
	}
	args := exec.argLists[0]
	if got := extractEncoderFromArgs(args); got != "h264_qsv" {
		t.Errorf("retry encoder = %q, want h264_qsv", got)
	}
	if argValue(args, "-qsv_device") != "" || argValue(args, "-init_hw_device") != "" {
		t.Errorf("retry carried QSV device params without a proven path: %v", args)
	}
	last := result.AuditTrail[len(result.AuditTrail)-1]
	if !last.Success || last.ErrorType != "" {
		t.Errorf("retry attempt = %+v, want a successful attempt with no error classification", last)
	}
}
