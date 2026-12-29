package worker

import (
	"context"
	"fmt"
	"log"
	"os"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/tsic404/rffmpeg/pkg/encoder"
	"github.com/tsic404/rffmpeg/pkg/encoder/rewrite"
)

// RetryStage represents the stage of execution C-146 permits.
type RetryStage int

const (
	// RetryStageInitial is the first (and possibly only) execution of a claim.
	RetryStageInitial RetryStage = iota
	// RetryStageEncodingRetry is the single encoding retry a claim may run.
	RetryStageEncodingRetry
	// RetryStageExhausted means no further retry is allowed.
	RetryStageExhausted
)

// String returns the string representation of the retry stage.
func (s RetryStage) String() string {
	switch s {
	case RetryStageInitial:
		return "initial"
	case RetryStageEncodingRetry:
		return "encoding_retry"
	case RetryStageExhausted:
		return "exhausted"
	default:
		return "unknown"
	}
}

// Description returns a human-readable description of the retry stage.
func (s RetryStage) Description() string {
	switch s {
	case RetryStageInitial:
		return "Initial execution attempt"
	case RetryStageEncodingRetry:
		return "Encoding retry after the initial attempt failed"
	case RetryStageExhausted:
		return "No further retry permitted for this claim"
	default:
		return "Unknown stage"
	}
}

// RetryConfig holds configuration for the retry executor.
type RetryConfig struct {
	// MaxRetries is the maximum number of retry attempts (default: 3).
	MaxRetries int `json:"max_retries" yaml:"max_retries"`

	// InitialInterval is the initial retry interval (default: 1 second).
	InitialInterval time.Duration `json:"initial_interval" yaml:"initial_interval"`

	// UseExponentialBackoff enables exponential backoff for retry intervals.
	UseExponentialBackoff bool `json:"use_exponential_backoff" yaml:"use_exponential_backoff"`

	// MaxInterval is the maximum retry interval when using exponential backoff.
	MaxInterval time.Duration `json:"max_interval" yaml:"max_interval"`

	// EnableSoftwareFallback allows the single encoding retry to land on a
	// software encoder; hardware candidates are always eligible.
	EnableSoftwareFallback bool `json:"enable_software_fallback" yaml:"enable_software_fallback"`
}

// DefaultRetryConfig returns a RetryConfig with sensible defaults.
func DefaultRetryConfig() *RetryConfig {
	return &RetryConfig{
		MaxRetries:             3,
		InitialInterval:        1 * time.Second,
		UseExponentialBackoff:  false,
		MaxInterval:            30 * time.Second,
		EnableSoftwareFallback: true,
	}
}

// RetryAuditEntry represents a single entry in the retry audit trail.
type RetryAuditEntry struct {
	// Timestamp is when this retry attempt occurred.
	Timestamp time.Time `json:"timestamp"`

	// Stage is the retry stage.
	Stage RetryStage `json:"stage"`

	// AttemptNumber is the attempt number (1-based).
	AttemptNumber int `json:"attempt_number"`

	// Args are the ffmpeg arguments used for this attempt.
	Args []string `json:"args"`

	// ErrorType is the classified error type (if any).
	ErrorType string `json:"error_type,omitempty"`

	// ErrorMessage is the error message from stderr.
	ErrorMessage string `json:"error_message,omitempty"`

	// ExitCode is the ffmpeg exit code.
	ExitCode int `json:"exit_code"`

	// PrunedParams lists parameters that were pruned before this attempt.
	PrunedParams []string `json:"pruned_params,omitempty"`

	// Encoder is the encoder used for this attempt.
	Encoder string `json:"encoder,omitempty"`

	// Success indicates whether this attempt succeeded.
	Success bool `json:"success"`

	// ExecResult is the execution result for this attempt.
	ExecResult ExecResult `json:"-"`
}

// RetryResult holds the result of a retry execution.
type RetryResult struct {
	// FinalResult is the final execution result.
	FinalResult ExecResult `json:"final_result"`

	// InterceptedResult is the intercepted result with error analysis.
	InterceptedResult *InterceptedResult `json:"intercepted_result,omitempty"`

	// AuditTrail contains all retry attempts and outcomes.
	AuditTrail []RetryAuditEntry `json:"audit_trail"`

	// TotalAttempts is the total number of execution attempts.
	TotalAttempts int `json:"total_attempts"`

	// FinalStage is the stage at which execution completed.
	FinalStage RetryStage `json:"final_stage"`

	// Success indicates whether execution eventually succeeded.
	Success bool `json:"success"`

	// UsedSoftwareEncoder indicates whether software fallback was used.
	UsedSoftwareEncoder bool `json:"used_software_encoder"`

	// OriginalEncoder is the original encoder requested.
	OriginalEncoder string `json:"original_encoder,omitempty"`

	// FinalEncoder is the encoder used in the final attempt.
	FinalEncoder string `json:"final_encoder,omitempty"`

	// StoppedByEvidence is set when the caller's per-execution evidence vetoed
	// further executions (media was already delivered). No retry ran after the
	// veto, and the job must fail rather than report the interrupted attempt.
	StoppedByEvidence string `json:"stopped_by_evidence,omitempty"`

	// BeginError is set when the caller could not prepare an execution's
	// channel. No ffmpeg process ran for that execution, so the caller must
	// classify the failure itself instead of reading the last result.
	BeginError error `json:"-"`
}

// Executor runs ffmpeg commands. It is extracted as an interface so the
// retry executor can be tested with a fake (the concrete *Executor satisfies
// it).
type executorI interface {
	Execute(ctx context.Context, args []string) ExecResult
	ExecuteWithHandlers(ctx context.Context, args []string, stdoutHandler StdoutHandler, stderrHandler StderrHandler) ExecResult
}

// executionHooks carries the caller's per-execution callbacks into
// ExecuteWithRetry. Every ffmpeg process the retry executor launches — the
// staged retries and the final software fallback alike — gets its own
// Begin/End pair, so a push attempt's connection list records each execution
// instead of only the first one (C-134). End returns stop=true when the
// caller forbids launching any further execution: media was already
// delivered, and a retry would deliver the same product a second time
// (C-137).
type executionHooks struct {
	// Begin starts one execution's evidence and may replace its arguments and
	// environment. A non-nil error means the execution cannot run: its channel
	// could not be prepared, so the caller must fail the job rather than let
	// ffmpeg fall back to the request target.
	Begin func(stage string, attempt int, args []string) ([]string, []string, error)
	// End finalizes the execution's evidence.
	End func(result ExecResult) (stop bool, reason string)
}

// attemptObserver receives one begin/end pair per launched ffmpeg process and
// the fallback notification between attempts (C-145/C-146). Implementations are
// per job; the worker uses it to write the [rffmpeg] attempt lines.
type attemptObserver interface {
	Start(stage string, encodingRetry bool, args []string)
	End(stage string, result ExecResult)
	Fallback(from, to string)
}

// RetryExecutor wraps an Executor with automatic retry and fallback logic.
type RetryExecutor struct {
	// executor is the underlying ffmpeg executor.
	executor executorI

	// interceptor is the error interceptor.
	interceptor *ErrorInterceptor

	// pruner is the parameter pruner.
	pruner *ParamPruner

	// config is the retry configuration.
	config *RetryConfig

	// fallback handles software encoder fallback.
	fallback *EncoderFallback

	// hwCaps carries the worker-reported encoder set to the video encoder
	// parser, matching the rewrite adapter's parse口径. Registration may
	// repeat while jobs run, so it is stored atomically.
	hwCaps atomic.Pointer[rewrite.HardwareCapabilities]
}

// NewRetryExecutor creates a new retry executor.
func NewRetryExecutor(executor *Executor, config *RetryConfig) *RetryExecutor {
	if config == nil {
		config = DefaultRetryConfig()
	}
	return &RetryExecutor{
		executor:    executor,
		interceptor: NewErrorInterceptor(),
		pruner:      NewParamPruner(),
		config:      config,
		fallback:    NewEncoderFallback(),
	}
}

// NewRetryExecutorWithFallback creates a new retry executor with custom encoder fallback.
func NewRetryExecutorWithFallback(executor *Executor, config *RetryConfig, fallback *EncoderFallback) *RetryExecutor {
	if config == nil {
		config = DefaultRetryConfig()
	}
	if fallback == nil {
		fallback = NewEncoderFallback()
	}
	return &RetryExecutor{
		executor:    executor,
		interceptor: NewErrorInterceptor(),
		pruner:      NewParamPruner(),
		config:      config,
		fallback:    fallback,
	}
}

// SetHardwareCapabilities records the worker-reported encoders for the retry
// and fallback encoder parsing. It is called from the registration path;
// re-registration may call it again while jobs run, so the field is atomic.
func (e *RetryExecutor) SetHardwareCapabilities(caps *rewrite.HardwareCapabilities) {
	e.hwCaps.Store(caps)
	if e.fallback != nil {
		e.fallback.SetHardwareCapabilities(caps)
	}
}

// extractEncoder parses the video encoder with the worker-reported encoder set.
func (e *RetryExecutor) extractEncoder(args []string) string {
	return extractEncoderFromArgsWithCaps(args, e.hwCaps.Load())
}

// ExecuteWithRetry executes an ffmpeg command with automatic retry and
// fallback. outputPath keeps the output path consistent across retries.
// networkOutput, or output "-" (streaming mode), skips file existence/size
// validation since no local file is produced. stdoutHandler and
// stderrHandler, when non-nil, receive stdout chunks / stderr lines on every
// retry attempt so streamed data reaches the client and the full ffmpeg log
// streams to the CLI in real time on each attempt.
// onAttemptStart, when non-nil, is called once before each attempt launches
// ffmpeg, so callers can re-base state that is scoped to one ffmpeg process
// (the progress parser's ETA baseline and speed EWMA).
// ExecuteWithRetry executes an ffmpeg command with the single encoding retry
// C-146 permits. The public wrapper treats the encoder as user-selected: a
// failure that does not confirm unavailability keeps it.
func (e *RetryExecutor) ExecuteWithRetry(ctx context.Context, args []string, outputPath string, networkOutput bool, stdoutHandler StdoutHandler, stderrHandler StderrHandler, onAttemptStart func()) *RetryResult {
	return e.executeWithRetryHooks(ctx, args, outputPath, networkOutput, stdoutHandler, stderrHandler, onAttemptStart, nil, false, nil, false, nil)
}

// executeWithRetryHooks is ExecuteWithRetry with the caller's per-execution
// evidence hooks. A push attempt uses it so every retry records its own
// control session and media flows (C-134), and so a retry cannot re-deliver
// media that has already been sent (C-137).
//
// prior, when non-nil, describes the attempt the caller already ran for this
// claim (the worker executes the first attempt itself). The executor then
// launches at most one additional ffmpeg process, marked as the encoding retry;
// it never repeats the failed command. A nil prior means the executor owns the
// first attempt too (standalone ExecuteWithRetry).
//
// encoderAutoSelected reports whether the encoder was chosen by the worker
// rather than the user; userDeviceParam reports whether the request itself
// names a hardware device (C-146 forbids rewriting it).
func (e *RetryExecutor) executeWithRetryHooks(ctx context.Context, args []string, outputPath string, networkOutput bool, stdoutHandler StdoutHandler, stderrHandler StderrHandler, onAttemptStart func(), hooks *executionHooks, encoderAutoSelected bool, observer attemptObserver, userDeviceParam bool, prior *priorAttempt) *RetryResult {
	result := &RetryResult{
		AuditTrail:    make([]RetryAuditEntry, 0),
		FinalStage:    RetryStageInitial,
		TotalAttempts: 0,
		Success:       false,
	}

	currentArgs := append([]string(nil), args...)
	currentEncoder := e.extractEncoder(args)
	result.OriginalEncoder = currentEncoder

	stage := RetryStageInitial
	attemptNo := 1
	var intercepted *InterceptedResult
	var execResult ExecResult

	if prior != nil {
		// The caller already ran and recorded this attempt. Use its outcome to
		// decide whether the single retry is allowed; do not repeat it.
		attemptNo = prior.attempts
		if attemptNo < 1 {
			attemptNo = 1
		}
		result.TotalAttempts = attemptNo
		intercepted = prior.intercepted
		execResult = prior.result
	} else if ctx.Err() != nil {
		// An already-cancelled claim starts no process (C-146).
		finalize(result, RetryStageExhausted, false, ExecResult{}, nil, currentEncoder)
		return result
	} else {
		out := e.runAttempt(ctx, currentArgs, stage, attemptNo, currentEncoder, outputPath, networkOutput, stdoutHandler, stderrHandler, onAttemptStart, hooks, observer, false)
		if out.beginErr != nil {
			result.BeginError = out.beginErr
			result.FinalStage = stage
			return result
		}
		if out.stopped != "" {
			result.StoppedByEvidence = out.stopped
			finalize(result, stage, false, out.result, out.intercepted, currentEncoder)
			return result
		}
		execResult, intercepted = out.result, out.intercepted
		result.TotalAttempts = 1
		recordAttemptAudit(result, stage, attemptNo, currentArgs, currentEncoder, execResult, intercepted)
		if intercepted != nil && intercepted.IsSuccess {
			return finishSuccess(result, stage, execResult, intercepted, currentEncoder)
		}
	}

	// C-146: at most one encoding retry, and none after cancellation or an
	// exhausted budget.
	nextArgs, nextEncoder := []string(nil), ""
	if ctx.Err() == nil && e.maxEncodingRetries() > 0 {
		nextArgs, nextEncoder = e.planEncodingRetry(currentArgs, currentEncoder, intercepted, encoderAutoSelected, userDeviceParam)
	}
	if nextArgs == nil {
		finalize(result, RetryStageExhausted, false, execResult, intercepted, currentEncoder)
		return result
	}
	if nextEncoder != currentEncoder {
		if observer != nil {
			observer.Fallback(currentEncoder, nextEncoder)
		}
		log.Printf("Switching encoder from %s to %s for encoding retry (C-146)", currentEncoder, nextEncoder)
		result.UsedSoftwareEncoder = !e.fallback.IsHardwareEncoder(nextEncoder)
	}
	currentArgs, currentEncoder = nextArgs, nextEncoder
	stage = RetryStageEncodingRetry
	retryNo := attemptNo + 1

	out := e.runAttempt(ctx, currentArgs, stage, retryNo, currentEncoder, outputPath, networkOutput, stdoutHandler, stderrHandler, onAttemptStart, hooks, observer, true)
	if out.beginErr != nil {
		result.BeginError = out.beginErr
		result.FinalStage = stage
		return result
	}
	result.TotalAttempts = retryNo
	recordAttemptAudit(result, stage, retryNo, currentArgs, currentEncoder, out.result, out.intercepted)
	if out.stopped != "" {
		result.StoppedByEvidence = out.stopped
		finalize(result, stage, false, out.result, out.intercepted, currentEncoder)
		return result
	}
	if out.intercepted != nil && out.intercepted.IsSuccess {
		return finishSuccess(result, stage, out.result, out.intercepted, currentEncoder)
	}
	finalize(result, RetryStageExhausted, false, out.result, out.intercepted, currentEncoder)
	return result
}

// runAttemptOutcome is one launched ffmpeg process's outcome.
type runAttemptOutcome struct {
	result      ExecResult
	intercepted *InterceptedResult
	stopped     string
	beginErr    error
}

// runAttempt launches one ffmpeg process for the claim: caller evidence hooks,
// output cleanup, the C-145 observer records, error interception and the local
// output checks. No retry decision is made here.
func (e *RetryExecutor) runAttempt(ctx context.Context, args []string, stage RetryStage, attemptNo int, currentEncoder string, outputPath string, networkOutput bool, stdoutHandler StdoutHandler, stderrHandler StderrHandler, onAttemptStart func(), hooks *executionHooks, observer attemptObserver, encodingRetry bool) runAttemptOutcome {
	if onAttemptStart != nil {
		onAttemptStart()
	}
	attemptArgs := args
	attemptCtx := ctx
	if hooks != nil && hooks.Begin != nil {
		replacedArgs, env, err := hooks.Begin(stage.String(), attemptNo, args)
		if err != nil {
			return runAttemptOutcome{beginErr: err}
		}
		attemptArgs = replacedArgs
		// The caller's environment describes this execution's channel, so it
		// replaces (not extends) the job-wide retry environment.
		attemptCtx = WithExecEnv(ctx, env)
	}

	clearStaleOutput(outputPath, networkOutput)

	if observer != nil {
		observer.Start(stage.String(), encodingRetry, attemptArgs)
	}
	var execResult ExecResult
	switch {
	case stderrHandler != nil:
		execResult = e.executor.ExecuteWithHandlers(attemptCtx, attemptArgs, stdoutHandler, stderrHandler)
	case stdoutHandler != nil:
		execResult = e.executor.ExecuteWithHandlers(attemptCtx, attemptArgs, stdoutHandler, nil)
	default:
		execResult = e.executor.Execute(attemptCtx, attemptArgs)
	}
	if observer != nil {
		observer.End(stage.String(), execResult)
	}
	if hooks != nil && hooks.End != nil {
		if stop, reason := hooks.End(execResult); stop {
			return runAttemptOutcome{result: execResult, stopped: reason}
		}
	}

	intercepted := e.interceptor.InterceptWithEncoder(ctx, execResult, currentEncoder)
	if intercepted.IsSuccess {
		validateAttemptOutput(intercepted, execResult, outputPath, networkOutput)
	}
	return runAttemptOutcome{result: execResult, intercepted: intercepted}
}

// validateAttemptOutput clears success when ffmpeg exited 0 without producing a
// local output. Network outputs and "-" (stdout) produce no local file.
func validateAttemptOutput(intercepted *InterceptedResult, execResult ExecResult, outputPath string, networkOutput bool) {
	if networkOutput || outputPath == "" || outputPath == "-" {
		return
	}
	if info, err := os.Stat(outputPath); err != nil {
		log.Printf("Output file not accessible after exit code 0: %s: %v", outputPath, err)
		intercepted.IsSuccess = false
		intercepted.FFmpegError = &FFmpegError{
			Type:      ErrorTypeOutputEmpty,
			Message:   fmt.Sprintf("output file not found: %s", outputPath),
			ExitCode:  execResult.ExitCode,
			Stderr:    execResult.Stderr,
			Timestamp: time.Now(),
		}
		return
	} else if info.Size() == 0 {
		log.Printf("Output file is 0 bytes after exit code 0: %s", outputPath)
		intercepted.IsSuccess = false
		intercepted.FFmpegError = &FFmpegError{
			Type:      ErrorTypeOutputEmpty,
			Message:   fmt.Sprintf("output file is empty (0 bytes): %s", outputPath),
			ExitCode:  execResult.ExitCode,
			Stderr:    execResult.Stderr,
			Timestamp: time.Now(),
		}
	}
}

// recordAttemptAudit appends one attempt to the retry audit trail.
func recordAttemptAudit(result *RetryResult, stage RetryStage, attemptNo int, args []string, encoder string, execResult ExecResult, intercepted *InterceptedResult) {
	entry := RetryAuditEntry{
		Timestamp:     time.Now(),
		Stage:         stage,
		AttemptNumber: attemptNo,
		Args:          append([]string(nil), args...),
		ExitCode:      execResult.ExitCode,
		Encoder:       encoder,
		Success:       intercepted != nil && intercepted.IsSuccess,
		ExecResult:    execResult,
	}
	if intercepted != nil && intercepted.FFmpegError != nil {
		entry.ErrorType = intercepted.FFmpegError.Type.String()
		entry.ErrorMessage = intercepted.FFmpegError.Message
	}
	result.AuditTrail = append(result.AuditTrail, entry)
}

// finishSuccess finalizes a successful claim.
func finishSuccess(result *RetryResult, stage RetryStage, execResult ExecResult, intercepted *InterceptedResult, encoder string) *RetryResult {
	result.Success = true
	finalize(result, stage, true, execResult, intercepted, encoder)
	return result
}

// finalize records the terminal outcome of the claim.
func finalize(result *RetryResult, stage RetryStage, success bool, execResult ExecResult, intercepted *InterceptedResult, encoder string) {
	result.FinalStage = stage
	result.Success = success
	result.FinalResult = execResult
	result.InterceptedResult = intercepted
	result.FinalEncoder = encoder
}

// priorAttempt describes an attempt the caller already ran for this claim, so
// the retry executor never repeats it.
type priorAttempt struct {
	attempts    int
	result      ExecResult
	intercepted *InterceptedResult
}

// clearStaleOutput removes the output left by a previous ffmpeg process before
// the next attempt launches. ffmpeg's native no -y semantics refuse to
// overwrite an existing file, and a failed attempt can leave a 0-byte or
// partial output behind, so every attempt must start from nothing. Network
// outputs and "-" (stdout) write no local file and are skipped.
func clearStaleOutput(outputPath string, networkOutput bool) {
	if networkOutput || outputPath == "" || outputPath == "-" {
		return
	}
	if err := os.Remove(outputPath); err == nil {
		log.Printf("Removed stale output from previous attempt: %s", outputPath)
	}
}

// maxEncodingRetries is the number of encoding retries C-146 permits: at most
// one per claim. The operator's retry count can disable it but never raise it.
func (e *RetryExecutor) maxEncodingRetries() int {
	if e.config == nil || e.config.MaxRetries <= 1 {
		return 0
	}
	return 1
}

// planEncodingRetry returns the arguments and encoder for the single retry
// C-146 permits, or nil when no retry is allowed.
func (e *RetryExecutor) planEncodingRetry(args []string, currentEncoder string, intercepted *InterceptedResult, encoderAutoSelected, userDeviceParam bool) ([]string, string) {
	if intercepted == nil || intercepted.FFmpegError == nil {
		return nil, ""
	}
	if !isEncodingFailure(intercepted.FFmpegError.Type) {
		return nil, ""
	}
	// A user-supplied device must not be rewritten when the device is what
	// failed. Only a proven encoder gap (the encoder itself is gone) may still
	// switch encoders; an init or parameter failure keeps everything (C-146).
	if userDeviceParam && intercepted.FFmpegError.Type != ErrorTypeEncoderNotFound &&
		intercepted.FFmpegError.Type != ErrorTypeUnsupportedCodec {
		log.Printf("Keeping encoder %s: the user's device may be at fault, the encoder is not (C-146)", currentEncoder)
		return nil, ""
	}
	// An explicitly requested encoder that merely fails to initialise or
	// rejects parameters is not proven unavailable: keep it (C-71/F4).
	if !encoderAutoSelected && !isConfirmedUnavailable(intercepted.FFmpegError.Type) {
		log.Printf("Keeping user-selected encoder %s: %s is not a confirmation of unavailability",
			currentEncoder, intercepted.FFmpegError.Type)
		return nil, ""
	}
	caps := e.hwCaps.Load()
	target := sameFamilyCandidate(currentEncoder, caps)
	if target == "" {
		return nil, ""
	}
	// The operator's software-fallback switch governs whether the retry may
	// land on a software encoder; hardware candidates stay eligible.
	if e.config != nil && !e.config.EnableSoftwareFallback && !e.fallback.IsHardwareEncoder(target) {
		return nil, ""
	}
	return retryArgsFor(args, target, caps), target
}

// isEncodingFailure reports whether the error is an encoding failure C-146
// governs. Process crashes, output and I/O failures are not encoding retries.
func isEncodingFailure(t FFmpegErrorType) bool {
	switch t {
	case ErrorTypeEncoderNotFound, ErrorTypeDeviceNotFound, ErrorTypeUnsupportedCodec,
		ErrorTypeHWAccelFailed, ErrorTypeInvalidArgument:
		return true
	default:
		return false
	}
}

// isConfirmedUnavailable reports whether the error proves the encoder cannot be
// used on this node, as opposed to an init or parameter failure.
func isConfirmedUnavailable(t FFmpegErrorType) bool {
	switch t {
	case ErrorTypeEncoderNotFound, ErrorTypeDeviceNotFound, ErrorTypeUnsupportedCodec:
		return true
	default:
		return false
	}
}

// sameFamilyCandidate picks the retry encoder: same codec family, hardware
// candidates with a proven node first (C-70), then software.
func sameFamilyCandidate(current string, caps *rewrite.HardwareCapabilities) string {
	family := encoder.EncoderFamily(current).CodecFormat()
	if family == "" {
		return ""
	}
	var hardware, software []string
	if caps != nil {
		for _, candidate := range caps.AvailableEncoders {
			name := string(candidate)
			if name == current || candidate.CodecFormat() != family {
				continue
			}
			if candidate.IsHardware() || containsEncoder(caps.HardwareEncoders, candidate) {
				if _, proven := caps.ProvenDevicePaths[candidate]; !proven {
					continue
				}
				hardware = append(hardware, name)
				continue
			}
			software = append(software, name)
		}
		hardware = sortByEncoderPriority(hardware, caps.EncoderPriority)
	}
	if len(hardware) > 0 {
		return hardware[0]
	}
	if len(software) == 0 {
		if sw := string(rewrite.SoftwareEncoderForCodec(family)); sw != "" && sw != current {
			software = append(software, sw)
		}
	}
	if len(software) > 0 {
		return software[0]
	}
	return ""
}

func containsEncoder(list []encoder.EncoderFamily, target encoder.EncoderFamily) bool {
	for _, candidate := range list {
		if candidate == target {
			return true
		}
	}
	return false
}

func sortByEncoderPriority(names []string, priority []rewrite.EncoderPriorityEntry) []string {
	if len(names) < 2 || len(priority) == 0 {
		return names
	}
	rank := make(map[string]int, len(priority))
	for _, entry := range priority {
		rank[string(entry.Encoder)] = entry.Priority
	}
	sort.SliceStable(names, func(i, j int) bool {
		ri, rj := rank[names[i]], rank[names[j]]
		if ri != rj {
			return ri > rj
		}
		return names[i] < names[j]
	})
	return names
}

// retryArgsFor rebuilds arguments for the retry encoder: the encoder token is
// replaced in place, the failed encoder's device parameters are removed, and a
// hardware target gets its own proven node. User parameters are untouched.
func retryArgsFor(args []string, target string, caps *rewrite.HardwareCapabilities) []string {
	result := rewrite.ReplacePrimaryVideoEncoder(args, encoder.EncoderFamily(target), caps)
	result = pruneDeviceParams(result)
	deviceParams := retryDeviceParams(encoder.EncoderFamily(target), caps)
	if len(deviceParams) == 0 {
		// The upload filter belongs to the failed VAAPI encoder; a software
		// target cannot upload frames without a hardware device. Hardware
		// targets keep it: QSV uploads the same way VAAPI does.
		result = stripVAAPIUploadFilter(result)
	}
	if strings.HasSuffix(target, "_qsv") {
		// -init_hw_device is a global option and must precede the input; the
		// per-file qsv_device option goes before the output path. Without a
		// proven node there are no device parameters to insert; a partial pair
		// would corrupt the arguments and mask the real failure as a crash.
		if len(deviceParams) >= 4 {
			result = rewrite.InsertBeforeOutputPath(result, deviceParams[2:])
			prepend := append([]string{}, deviceParams[:2]...)
			result = append(prepend, result...)
		}
	} else if len(deviceParams) > 0 {
		result = rewrite.InsertBeforeOutputPath(result, deviceParams)
	}
	if strings.HasSuffix(target, "_vaapi") {
		result = rewrite.EnsureVAAPIUploadFilter(result)
	}
	return result
}

// pruneDeviceParams removes the failed encoder's device selection and the VAAPI
// pixel format the injector added.
func pruneDeviceParams(args []string) []string {
	dropWithValue := map[string]bool{
		"-vaapi_device":   true,
		"-qsv_device":     true,
		"-init_hw_device": true,
		"-hwaccel_device": true,
		"-gpu":            true,
	}
	result := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			result = append(result, args[i:]...)
			break
		}
		if dropWithValue[arg] {
			if i+1 < len(args) {
				i++
			}
			continue
		}
		if arg == "-pix_fmt" && i+1 < len(args) && args[i+1] == "vaapi" {
			i++
			continue
		}
		result = append(result, arg)
	}
	return result
}

// stripVAAPIUploadFilter removes the upload the VAAPI injection added, or its
// appended suffix when the user's own filter graph preceded it.
func stripVAAPIUploadFilter(args []string) []string {
	result := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if isVideoFilterFlag(arg) && i+1 < len(args) {
			value := args[i+1]
			switch {
			case value == "format=nv12,hwupload":
				i++
				continue
			case strings.HasSuffix(value, ",format=nv12,hwupload"):
				result = append(result, arg, strings.TrimSuffix(value, ",format=nv12,hwupload"))
				i++
				continue
			}
		}
		result = append(result, arg)
	}
	return result
}

// isVideoFilterFlag reports whether the token selects the video filter graph.
func isVideoFilterFlag(arg string) bool {
	return arg == "-vf" || arg == "-filter:v" || strings.HasPrefix(arg, "-filter:v:")
}

// retryDeviceParams returns the C-143 device arguments for a proven hardware
// target. A default-node proof needs no argument.
func retryDeviceParams(target encoder.EncoderFamily, caps *rewrite.HardwareCapabilities) []string {
	if caps == nil {
		return nil
	}
	paths := caps.ProvenDevicePaths[target]
	if len(paths) == 0 || paths[0] == "" {
		return nil
	}
	path := paths[0]
	switch {
	case strings.HasSuffix(string(target), "_vaapi"):
		return []string{"-vaapi_device", path, "-pix_fmt", "vaapi"}
	case strings.HasSuffix(string(target), "_qsv"):
		return []string{"-init_hw_device", "qsv=hw,child_device=" + path, "-qsv_device", path}
	case strings.HasSuffix(string(target), "_nvenc"):
		return []string{"-gpu", nvencIndex(path)}
	}
	return nil
}

// nvencIndex converts "/dev/nvidiaN" to the -gpu index; other identifiers pass
// through.
func nvencIndex(path string) string {
	if index, ok := strings.CutPrefix(path, "/dev/nvidia"); ok {
		return index
	}
	return path
}

// applyRetryInterval applies the configured retry interval.
func (e *RetryExecutor) applyRetryInterval(ctx context.Context, attempt int) {
	interval := e.config.InitialInterval

	if e.config.UseExponentialBackoff {
		// Exponential backoff: interval * 2^(attempt-1)
		for i := 1; i < attempt; i++ {
			interval *= 2
			if interval > e.config.MaxInterval {
				interval = e.config.MaxInterval
				break
			}
		}
	}

	select {
	case <-ctx.Done():
	case <-time.After(interval):
	}
}

// extractEncoderFromArgs extracts the video encoder using only the built-in
// encoder families. Callers that have the worker capabilities use
// extractEncoderFromArgsWithCaps.
func extractEncoderFromArgs(args []string) string {
	return extractEncoderFromArgsWithCaps(args, nil)
}

// extractEncoderFromArgsWithCaps parses the video encoder with the same rule
// and last-declaration precedence as the rewrite path. hwCaps supplies the
// worker-reported encoders so a generic -c / -codec value outside the built-in
// families is still recognized.
func extractEncoderFromArgsWithCaps(args []string, hwCaps *rewrite.HardwareCapabilities) string {
	flag, ok := rewrite.PrimaryVideoEncoderFlag(rewrite.ParseVideoEncoderFlags(args, hwCaps))
	if !ok {
		return ""
	}
	return flag.Value
}

// GetAuditTrailSummary returns a human-readable summary of the audit trail.
func (r *RetryResult) GetAuditTrailSummary() string {
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("Total attempts: %d\n", r.TotalAttempts))
	sb.WriteString(fmt.Sprintf("Final stage: %s\n", r.FinalStage))
	sb.WriteString(fmt.Sprintf("Success: %v\n", r.Success))
	sb.WriteString(fmt.Sprintf("Original encoder: %s\n", r.OriginalEncoder))
	sb.WriteString(fmt.Sprintf("Final encoder: %s\n", r.FinalEncoder))
	sb.WriteString(fmt.Sprintf("Used software fallback: %v\n", r.UsedSoftwareEncoder))
	sb.WriteString("\nAttempt details:\n")

	for _, entry := range r.AuditTrail {
		sb.WriteString(fmt.Sprintf("  - Attempt %d (%s): ", entry.AttemptNumber, entry.Stage))
		if entry.Success {
			sb.WriteString("SUCCESS\n")
		} else {
			sb.WriteString(fmt.Sprintf("FAILED (exit_code=%d, error_type=%s)\n", entry.ExitCode, entry.ErrorType))
		}
		if len(entry.PrunedParams) > 0 {
			sb.WriteString(fmt.Sprintf("    Pruned params: %v\n", entry.PrunedParams))
		}
	}

	return sb.String()
}
