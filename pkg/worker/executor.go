package worker

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/tsic404/rffmpeg/pkg/ffmpegopts"
	"github.com/tsic404/rffmpeg/pkg/protocol"
)

// StderrHandler is a callback function for processing stderr output
type StderrHandler func(chunk string)

// StdoutHandler is a callback function for processing raw stdout bytes (streaming mode)
type StdoutHandler func(chunk []byte)

// ExecResult holds the result of an ffmpeg command execution
type ExecResult struct {
	ExitCode  int
	Stdout    string
	Stderr    string
	Error     error
	IsTimeout bool
}

// execEnvKey carries per-execution environment overrides. A worker may run
// several jobs concurrently, so protocol helpers such as a judged HTTP proxy
// cannot live in the process environment.
type execEnvKey struct{}

// WithExecEnv returns a context whose ffmpeg subprocess receives env in
// addition to the worker's environment. Values in env replace inherited keys.
func WithExecEnv(ctx context.Context, env []string) context.Context {
	if len(env) == 0 {
		return ctx
	}
	return context.WithValue(ctx, execEnvKey{}, env)
}

func execEnvFrom(ctx context.Context) []string {
	env, _ := ctx.Value(execEnvKey{}).([]string)
	return env
}

// mergeExecEnv replaces inherited keys with the execution's own values. Go's
// os/exec passes the slice to execve as-is, and duplicate keys would let the
// inherited value win in libc's getenv.
func mergeExecEnv(base, extra []string) []string {
	if len(extra) == 0 {
		return base
	}
	replaced := make(map[string]struct{}, len(extra))
	for _, entry := range extra {
		if key, _, ok := strings.Cut(entry, "="); ok {
			replaced[key] = struct{}{}
		}
	}
	merged := make([]string, 0, len(base)+len(extra))
	for _, entry := range base {
		if key, _, ok := strings.Cut(entry, "="); ok {
			if _, override := replaced[key]; override {
				continue
			}
		}
		merged = append(merged, entry)
	}
	return append(merged, extra...)
}

// Executor runs ffmpeg commands
type Executor struct {
	ffmpegPath  string
	timeout     time.Duration
	idleTimeout time.Duration
}

// NewExecutor creates a new ffmpeg executor
func NewExecutor(ffmpegPath string, timeout time.Duration) *Executor {
	if ffmpegPath == "" {
		ffmpegPath = "ffmpeg"
	}
	if timeout == 0 {
		timeout = 2 * time.Hour // Default 2-hour timeout
	}
	return &Executor{
		ffmpegPath: ffmpegPath,
		timeout:    timeout,
	}
}

// SetIdleTimeout sets the stall timeout: ffmpeg is killed when it produces no
// stdout/stderr output for this long. It is the safety net for a transcode that
// hangs without ever reaching its total execution budget (the hang this guards
// against produces no output at all, while a healthy transcode emits a -stats
// line roughly twice a second). Zero disables the check.
func (e *Executor) SetIdleTimeout(d time.Duration) {
	e.idleTimeout = d
}

// idleWatchPollInterval is how often the stall watchdog samples the last-output
// timestamp. It bounds how far past the idle timeout a stall is detected.
const idleWatchPollInterval = 500 * time.Millisecond

// ffmpegSuppressesProgressOutput reports whether the args disable ffmpeg's
// periodic -stats output, which is the stall watchdog's liveness signal. A job
// that suppresses it (e.g. -nostats, or a loglevel at or below warning) emits
// no output while transcoding normally, so the watchdog must not run for it.
func ffmpegSuppressesProgressOutput(args []string) bool {
	suppressed := false
	for i := range args {
		switch arg := args[i]; {
		case arg == "-nostats":
			suppressed = true
		case arg == "-loglevel" || arg == "-v":
			if i+1 < len(args) && isQuietLogLevel(args[i+1]) {
				suppressed = true
			}
		case strings.HasPrefix(arg, "-loglevel="):
			if isQuietLogLevel(strings.TrimPrefix(arg, "-loglevel=")) {
				suppressed = true
			}
		case strings.HasPrefix(arg, "-v="):
			if isQuietLogLevel(strings.TrimPrefix(arg, "-v=")) {
				suppressed = true
			}
		}
	}
	return suppressed
}

// isQuietLogLevel reports whether an ffmpeg loglevel is quiet enough to
// suppress -stats output. Stats are emitted at INFO (AV_LOG_INFO, numeric 32),
// so named levels below info and numeric levels at or below WARNING (24) hide
// them.
func isQuietLogLevel(level string) bool {
	switch strings.ToLower(level) {
	case "quiet", "panic", "fatal", "error", "warning":
		return true
	}
	if n, err := strconv.Atoi(level); err == nil && n <= 24 {
		return true
	}
	return false
}

// ffmpegNice is the scheduling priority applied to every ffmpeg subprocess and
// its process group. Lowering ffmpeg below the worker keeps a CPU-saturating
// transcode (e.g. -preset veryslow above 700% CPU) from starving the worker's
// heartbeat goroutine: a stalled heartbeat is read by the server as "worker
// offline", which migrates the still-running job, and repeated false migrations
// exhaust the job's retry budget. CFS applies the difference only under CPU
// contention, so an uncontended dedicated node sees no throughput change.
const ffmpegNice = 10

// setFFmpegPriority lowers the CPU priority of an already-started ffmpeg
// process group. The group (not just the process) is targeted so helper
// subprocesses spawned by ffmpeg filters inherit the same priority. Positive
// nice values are always permitted for unprivileged processes.
func setFFmpegPriority(pid int) error {
	// Setpgid in the caller makes the child's process group ID equal its PID.
	return syscall.Setpriority(syscall.PRIO_PGRP, pid, ffmpegNice)
}

// Execute runs an ffmpeg command with the given arguments
func (e *Executor) Execute(ctx context.Context, args []string) ExecResult {
	return e.ExecuteWithStderrHandler(ctx, args, nil)
}

// ExecuteWithStderrHandler runs an ffmpeg command with real-time stderr streaming
// The stderrHandler callback is called for each line of stderr output
func (e *Executor) ExecuteWithStderrHandler(ctx context.Context, args []string, stderrHandler StderrHandler) ExecResult {
	return e.ExecuteWithHandlers(ctx, args, nil, stderrHandler)
}

// ExecuteWithHandlers runs an ffmpeg command with real-time stdout and stderr streaming.
// The stdoutHandler callback is called for each chunk of stdout output (streaming mode).
// The stderrHandler callback is called for each line of stderr output.
func (e *Executor) ExecuteWithHandlers(ctx context.Context, args []string, stdoutHandler StdoutHandler, stderrHandler StderrHandler) ExecResult {
	// Calculate the actual timeout duration for accurate error messages
	// If the incoming context already has a deadline, use the shorter of the two
	actualTimeout := e.timeout
	if deadline, ok := ctx.Deadline(); ok {
		remaining := time.Until(deadline)
		if remaining < e.timeout {
			actualTimeout = remaining
		}
	}

	// Create a context with timeout
	ctx, cancel := context.WithTimeout(ctx, e.timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, e.ffmpegPath, args...)
	cmd.Env = mergeExecEnv(os.Environ(), execEnvFrom(ctx))
	// Run ffmpeg with the job workspace as its working directory: a relative
	// path in the request's argument list then resolves inside the workspace
	// instead of the worker process' own directory (C-126 / C-127).
	if dir := workDirFrom(ctx); dir != "" {
		cmd.Dir = dir
	}

	// Run ffmpeg in its own process group so ctx cancellation kills the whole
	// process tree (filters may spawn helper processes that would otherwise
	// survive as orphans holding the inherited pipe write ends).
	// Pdeathsig ensures ffmpeg is also killed if the worker itself dies
	// (SIGKILL, crash): the kernel delivers the signal to the child the moment
	// the parent exits, preventing orphaned ffmpeg processes from outliving the
	// worker and holding GPU/encoder resources.
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setpgid:   true,
		Pdeathsig: syscall.SIGKILL,
	}
	cmd.Cancel = func() error {
		// ctx cancellation can fire before Start() sets cmd.Process (start vs
		// cancel race window); dereferencing nil would panic the worker.
		if cmd.Process == nil {
			return os.ErrProcessDone
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	// WaitDelay bounds how long cmd.Wait waits for I/O pipes to close after
	// the context is done. Without it, an orphaned grandchild inheriting the
	// stdout/stderr pipe write ends keeps the readers open forever and
	// ExecuteWithHandlers blocks permanently after cancellation.
	cmd.WaitDelay = 30 * time.Second

	// Get pipes for stdout and stderr
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return ExecResult{
			Error:    fmt.Errorf("failed to create stdout pipe: %w", err),
			ExitCode: -1,
		}
	}

	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return ExecResult{
			Error:    fmt.Errorf("failed to create stderr pipe: %w", err),
			ExitCode: -1,
		}
	}

	// Start the command
	if err := cmd.Start(); err != nil {
		return ExecResult{
			Error:    fmt.Errorf("failed to start ffmpeg: %w", err),
			ExitCode: -1,
		}
	}

	// Lower the transcode's CPU priority so it can never starve the worker's
	// own threads (see ffmpegNice). Non-fatal: a priority failure must not fail
	// the job.
	if err := setFFmpegPriority(cmd.Process.Pid); err != nil {
		log.Printf("Failed to lower ffmpeg priority: %v", err)
	}

	// Collect stdout and stderr with optional streaming
	var stdout, stderr bytes.Buffer
	var wg sync.WaitGroup

	// Stall watchdog: kill ffmpeg when it produces no output at all for
	// e.idleTimeout. A hung transcode goes silent, while a healthy one emits a
	// -stats line on stderr roughly twice a second, so silence is the stall
	// signal. Jobs that suppress stats output (-nostats / a quiet loglevel)
	// never emit that signal, so they are excluded to avoid false positives.
	idleEnabled := e.idleTimeout > 0 && !ffmpegSuppressesProgressOutput(args)
	var lastActivity atomic.Int64
	var idleTriggered atomic.Bool
	var idleWatchStop, idleWatchDone chan struct{}
	if idleEnabled {
		lastActivity.Store(time.Now().UnixNano())
		idleWatchStop = make(chan struct{})
		idleWatchDone = make(chan struct{})
		go func() {
			defer close(idleWatchDone)
			ticker := time.NewTicker(idleWatchPollInterval)
			defer ticker.Stop()
			for {
				select {
				case <-idleWatchStop:
					return
				case <-ctx.Done():
					return
				case <-ticker.C:
					if time.Since(time.Unix(0, lastActivity.Load())) <= e.idleTimeout {
						continue
					}
					idleTriggered.Store(true)
					// Kill the whole process group so filter helpers die too.
					if cmd.Process != nil {
						_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
					}
					return
				}
			}
		}()
	}

	// Read stdout with optional chunk streaming
	wg.Add(1)
	go func() {
		defer wg.Done()
		if stdoutHandler != nil {
			// Streaming mode: read in chunks and call handler. The chunk size
			// is part of the wire sizing contract — the batcher concatenates
			// WSStdoutBatchChunks of them per message.
			buf := make([]byte, protocol.WSStdoutChunkBytes)
			for {
				n, readErr := stdoutPipe.Read(buf)
				if n > 0 {
					chunk := buf[:n]
					stdout.Write(chunk)
					stdoutHandler(chunk)
					if idleEnabled {
						lastActivity.Store(time.Now().UnixNano())
					}
				}
				if readErr != nil {
					break
				}
			}
		} else {
			// Buffered mode: collect all stdout
			io.Copy(&stdout, stdoutPipe)
		}
	}()

	// Read stderr with line-by-line streaming
	wg.Add(1)
	go func() {
		defer wg.Done()
		scanner := bufio.NewScanner(stderrPipe)
		scanner.Split(splitProgressLines)
		for scanner.Scan() {
			line := scanner.Text()
			if line == "" {
				continue
			}
			if idleEnabled {
				lastActivity.Store(time.Now().UnixNano())
			}
			stderr.WriteString(line)
			stderr.WriteString("\n")

			// Call the stderr handler if provided
			if stderrHandler != nil {
				stderrHandler(line + "\n")
			}
		}
	}()

	// Wait for pipes to be fully read
	wg.Wait()

	// Wait for command to complete
	err = cmd.Wait()

	result := ExecResult{
		Stdout: stdout.String(),
		Stderr: stderr.String(),
	}

	if idleEnabled {
		// Stop the watchdog (it may still be ticking) and wait for it to exit so
		// the triggered flag is settled before it is read.
		close(idleWatchStop)
		<-idleWatchDone
	}
	if idleTriggered.Load() {
		// The stall kill masks any signal-death exit code: report it as the
		// timeout it is (a stalled process is a hung execution, not a crash).
		result.Error = fmt.Errorf("ffmpeg stalled: no output for %v", e.idleTimeout)
		result.ExitCode = -1
		result.IsTimeout = true
		return result
	}

	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			result.Error = fmt.Errorf("ffmpeg command timed out after %v", actualTimeout)
			result.ExitCode = -1
			result.IsTimeout = true
		} else if exitErr, ok := err.(*exec.ExitError); ok {
			// Go's exec.ExitError.ExitCode() returns -1 when the process
			// was killed by a signal, not the POSIX 128+signal value.
			// Use ProcessState to detect signal death and compute the
			// real exit code (128+signal) so downstream classifiers
			// (ClassifyFailure, ErrorAnalyzer) can recognize SIGABRT,
			// SIGSEGV, etc. as process crashes and trigger retry
			// Without this, SIGABRT falls through as a
			// generic FFMPEG_ERROR (exit -1) and the job never retries.
			exitCode := exitErr.ExitCode()
			if ps := exitErr.ProcessState; ps != nil {
				if ws, ok := ps.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
					exitCode = 128 + int(ws.Signal())
				}
			}
			result.ExitCode = exitCode
			result.Error = fmt.Errorf("ffmpeg exited with code %d", exitCode)
		} else {
			result.Error = fmt.Errorf("failed to execute ffmpeg: %w", err)
			result.ExitCode = -1
		}
	} else {
		result.ExitCode = 0
	}

	return result
}

// BuildArgs constructs ffmpeg arguments from job parameters and paths,
// replacing <INPUT_FILE> placeholders with actual input file paths.
// User-supplied -y / -n pass through verbatim: the worker never injects an
// overwrite flag, and RetryExecutor removes partial output before retrying,
// so a pre-existing file follows native ffmpeg behavior. jobArgs is not a
// trusted passthrough: the job trust boundary (C-127) inspects it before ffmpeg
// starts unattended, and an argument naming a host path outside the manifest and
// the workspace fails the job.
func BuildArgs(jobArgs []string, inputPaths []string, outputPath string) []string {
	args := make([]string, 0, len(jobArgs)+1)

	// Replace <INPUT_FILE> only where it is an input option's value: the
	// placeholder names a manifest input, never a position the request chose
	// (C-127). jobargs.Check refuses such a job before execution; keeping the
	// substitution positional here would turn a placeholder in an output slot
	// into a write onto a manifest input.
	inputIdx := 0
	for i := 0; i < len(jobArgs); i++ {
		arg := jobArgs[i]
		if arg == "<INPUT_FILE>" && i > 0 && (jobArgs[i-1] == "-i" || jobArgs[i-1] == "--input") {
			if inputIdx < len(inputPaths) {
				args = append(args, inputPaths[inputIdx])
				inputIdx++
			} else {
				args = append(args, arg)
			}
			continue
		}
		args = append(args, arg)
	}

	// Check if user args contain the "--" separator
	separatorIdx := findSeparatorIndex(args)

	if separatorIdx >= 0 {
		// User included "--" separator
		// If there's no output after "--", we need to add one
		// (user might have mistakenly included "--" thinking it's required)
		if separatorIdx == len(args)-1 {
			// "--" is the last argument, add output after it
			args = append(args, outputPath)
		}
		// Otherwise, user has already provided output after "--", don't add another
	} else {
		// No "--" separator, add output path as the last argument if not already specified
		if !hasOutputArg(args) {
			args = append(args, outputPath)
		}
	}

	return args
}

// findSeparatorIndex finds the index of "--" in args, or -1 if not found
func findSeparatorIndex(args []string) int {
	for i, arg := range args {
		if arg == "--" {
			return i
		}
	}
	return -1
}

// outputArgIndex returns the index of the first output file argument, or -1
// when none is present.
// ffmpeg grammar: inputs are introduced by -i/--input, outputs are bare
// positional tokens (or "-"). A bare token is only a clear output after at
// least one "-i <input>" pair; before that it is an input whose "-i" was
// omitted, and treating it as an output would suppress the server-appended
// output path and leave ffmpeg with no input. Does NOT handle the "--"
// separator — use BuildArgs for that.
func outputArgIndex(args []string) int {
	expectingValue := false
	seenInput := false
	for i, arg := range args {
		if expectingValue {
			// This arg is a value for the previous flag, not an output file.
			expectingValue = false
			continue
		}
		if arg == "-i" || arg == "--input" {
			// The next token is the input path.
			seenInput = true
			expectingValue = true
			continue
		}
		if !seenInput {
			// Still in the input section. A bare token here is an input whose
			// "-i" was omitted by the caller (the parser also accepts the first
			// positional as an input); it marks the end of the input section but
			// is never an output. Flag values must still be consumed so a later
			// "-i <input>" is tracked correctly.
			if !strings.HasPrefix(arg, "-") {
				seenInput = true
				continue
			}
			expectingValue = isFlagWithValue(arg)
			continue
		}
		// Output section: "-" is stdout, any other bare token is an output file.
		// A surviving placeholder is not one: it names no path, and the job it
		// came from is refused before execution (C-127). Appending the real
		// output keeps ffmpeg's failure from becoming a misplaced write.
		if arg == "<INPUT_FILE>" {
			continue
		}
		if arg == "-" || !strings.HasPrefix(arg, "-") {
			return i
		}
		expectingValue = isFlagWithValue(arg)
	}
	return -1
}

// hasOutputArg checks if the args already contain an output file argument.
func hasOutputArg(args []string) bool {
	return outputArgIndex(args) >= 0
}

// splitProgressLines is a bufio.SplitFunc that normalizes ffmpeg's
// \r-separated -stats updates into \n-separated lines: ffmpeg rewrites the
// progress line in place with \r roughly every 0.5s, and the default
// bufio.ScanLines collapses the whole run into one token available only at
// job end, starving the ProgressRouter down to 1-2 updates per job. Splitting
// on both keeps the streamed output identical while exposing every
// intermediate update to the parser in real time.
func splitProgressLines(data []byte, atEOF bool) (advance int, token []byte, err error) {
	if atEOF && len(data) == 0 {
		return 0, nil, nil
	}
	for i, b := range data {
		switch b {
		case '\r':
			// Swallow a following \n so a "\r\n" pair yields one empty
			// separator instead of two.
			n := i + 1
			if n < len(data) && data[n] == '\n' {
				n++
			}
			return n, data[:i], nil
		case '\n':
			return i + 1, data[:i], nil
		}
	}
	if atEOF {
		return len(data), data, nil
	}
	return 0, nil, nil
}

// isFlagWithValue returns true if the given ffmpeg flag takes a value argument.
// Boolean flags (like -vn, -an, -y) don't take values and should not consume the
// next arg. Arity comes from the generated table in pkg/ffmpegopts.
func isFlagWithValue(flag string) bool {
	// If flag contains '=', the value is already attached (e.g., -loglevel=verbose)
	// In this case, the flag doesn't consume the next argument
	if strings.Contains(flag, "=") {
		return false
	}
	return !ffmpegopts.IsBoolean(flag)
}

// workDirKey carries the per-job working directory into the executor. It is a
// context value because one Executor serves concurrent jobs: a struct field
// would race, while the job context is already the per-job carrier.
type workDirKey struct{}

// withWorkDir marks ctx as running ffmpeg inside dir.
func withWorkDir(ctx context.Context, dir string) context.Context {
	return context.WithValue(ctx, workDirKey{}, dir)
}

// workDirFrom returns the working directory carried by ctx, or "".
func workDirFrom(ctx context.Context) string {
	dir, _ := ctx.Value(workDirKey{}).(string)
	return dir
}
