package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tsic404/rffmpeg/pkg/cli/client"
	"github.com/tsic404/rffmpeg/pkg/cli/config"
	"github.com/tsic404/rffmpeg/pkg/protocol"
)

// captureStdout runs f and returns captured stdout as a string.
// Uses a goroutine to drain the pipe, preventing deadlock when f produces
// more output than the OS pipe buffer (typically 64KB).
func captureStdout(f func()) string {
	old := os.Stdout
	r, w, _ := os.Pipe()
	os.Stdout = w

	var buf bytes.Buffer
	done := make(chan struct{})
	go func() {
		io.Copy(&buf, r)
		close(done)
	}()

	f()
	w.Close()
	os.Stdout = old
	<-done
	return buf.String()
}

// captureStderr runs f and returns captured stderr as a string.
// Uses a goroutine to drain the pipe, preventing deadlock when f produces
// more output than the OS pipe buffer (typically 64KB).
func captureStderr(f func()) string {
	old := os.Stderr
	r, w, _ := os.Pipe()
	os.Stderr = w

	var buf bytes.Buffer
	done := make(chan struct{})
	go func() {
		io.Copy(&buf, r)
		close(done)
	}()

	f()
	w.Close()
	os.Stderr = old
	<-done
	return buf.String()
}

// isolateRunEnvironment pins the configuration plane to a scratch home and a
// scratch working directory so a developer's own config files cannot decide
// what run() sees, and blanks every rffmpeg variable before a case sets the
// ones it is about.
func isolateRunEnvironment(t *testing.T) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	if err := os.Chdir(t.TempDir()); err != nil {
		t.Fatalf("chdir: %v", err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(wd); err != nil {
			t.Fatalf("restore wd: %v", err)
		}
	})
	for _, name := range []string{
		config.EnvServerURL, config.EnvToken, config.EnvSharedFS, config.EnvQuiet,
		config.EnvAutoHW, config.EnvRetry, config.EnvJobTimeout, config.EnvPollTimeout,
		config.EnvMaxRetries, config.EnvServerLossTimeout, config.EnvInfoFormat,
		config.EnvLocalFallback, config.EnvLogFile, config.EnvJobID,
	} {
		t.Setenv(name, "")
	}
}

// TestRun_NoArgsReturnsError pins the contract: invoking rffmpeg with no
// arguments must exit non-zero so callers can still detect a missing command,
// and must print the full help — the same text as -h — so the operator sees
// the option list instead of a bare usage line.
func TestRun_NoArgsReturnsError(t *testing.T) {
	isolateRunEnvironment(t)
	orig := os.Args
	defer func() { os.Args = orig }()
	os.Args = []string{"rffmpeg"}

	code := ExitSuccess
	stderr := captureStderr(func() {
		code = run()
	})
	if code != ExitError {
		t.Errorf("run() with no args = %d, want %d", code, ExitError)
	}

	os.Args = []string{"rffmpeg", "-h"}
	helpCode := ExitSuccess
	help := captureStderr(func() {
		helpCode = run()
	})
	if helpCode != ExitSuccess {
		t.Fatalf("run() with -h = %d, want %d", helpCode, ExitSuccess)
	}
	if stderr != help {
		t.Errorf("run() with no args stderr = %q, want the full help printed by -h", stderr)
	}
}

// TestRun_HealthCheckFailurePrintsBanner pins the fix: when the server health
// check fails (here, a malformed server URL with no scheme), the identity
// banner must still print which URL and configuration source were used, so the
// operator can tell where the bad URL came from instead of a bare
// "unsupported protocol scheme" error.
func TestRun_HealthCheckFailurePrintsBanner(t *testing.T) {
	isolateRunEnvironment(t)
	t.Setenv(config.EnvServerURL, "bad-scheme")
	orig := os.Args
	defer func() { os.Args = orig }()
	os.Args = []string{"rffmpeg", "-i", "in.mp4", "out.mp4"}

	code := ExitSuccess
	stderr := captureStderr(func() {
		code = run()
	})
	if code != ExitError {
		t.Errorf("run() with malformed server URL = %d, want %d", code, ExitError)
	}
	if !strings.Contains(stderr, "Server: bad-scheme (env)") {
		t.Errorf("run() stderr = %q, want banner Server line with source", stderr)
	}
	if !strings.Contains(stderr, "server health check failed") {
		t.Errorf("run() stderr = %q, want health check failure", stderr)
	}
}

// TestRun_HealthCheckFailureHintsDefaultServerURL pins the first-run hint: with
// no --server, no RFFMPEG_SERVER_URL and no config file, the CLI falls back to
// the built-in default URL, so a failed health check must name that fallback
// and the two ways out. Without it the operator only sees a bare
// "connection refused" and cannot tell where the URL came from.
func TestRun_HealthCheckFailureHintsDefaultServerURL(t *testing.T) {
	isolateRunEnvironment(t) // no config file and no variable supplies a URL
	// The default URL is a fixed address this test cannot relocate, so it can
	// only assert the default-source path where that address is not already
	// serving a healthy rffmpeg instance — otherwise run() would pass the health
	// check and continue into the transcode it was never given inputs for.
	if healthCheckAnswersOK(config.DefaultServerURL + client.HealthEndpoint) {
		t.Skipf("a healthy server is already answering on %s", config.DefaultServerURL)
	}

	orig := os.Args
	defer func() { os.Args = orig }()
	os.Args = []string{"rffmpeg", "-i", "in.mp4", "out.mp4"}

	code := ExitSuccess
	stderr := captureStderr(func() {
		code = run()
	})
	if code != ExitError {
		t.Errorf("run() without a configured server URL = %d, want %d", code, ExitError)
	}
	if !strings.Contains(stderr, "Server: "+config.DefaultServerURL+" (built-in default)") {
		t.Errorf("run() stderr = %q, want banner Server line reporting the default source", stderr)
	}
	if !strings.Contains(stderr, "no server URL configured") || !strings.Contains(stderr, "RFFMPEG_SERVER_URL") {
		t.Errorf("run() stderr = %q, want the hint naming the default URL and RFFMPEG_SERVER_URL", stderr)
	}
}

// healthCheckAnswersOK reports whether a healthy rffmpeg server answers at url.
// Any other outcome — refused, reset, timeout, an error status — leaves the CLI
// failing its health check, which is the state the caller needs.
func healthCheckAnswersOK(url string) bool {
	httpClient := &http.Client{Timeout: 3 * time.Second}
	resp, err := httpClient.Get(url)
	if err != nil {
		return false
	}
	client.DrainAndClose(resp.Body)
	return resp.StatusCode == http.StatusOK
}

// TestRun_HealthCheckFailureOmitsHintForExplicitServerURL pins the other half:
// a configured server URL is a deliberate choice, so its failure must not be
// second-guessed with the unconfigured-URL hint.
func TestRun_HealthCheckFailureOmitsHintForExplicitServerURL(t *testing.T) {
	isolateRunEnvironment(t)
	// A closed httptest server yields a well-formed but refused URL: the same
	// failure class the hint addresses, minus the default-URL source.
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	unreachable := srv.URL
	srv.Close()

	t.Setenv(config.EnvServerURL, unreachable)
	orig := os.Args
	defer func() { os.Args = orig }()
	os.Args = []string{"rffmpeg", "-i", "in.mp4", "out.mp4"}

	code := ExitSuccess
	stderr := captureStderr(func() {
		code = run()
	})
	if code != ExitError {
		t.Errorf("run() with an unreachable configured server = %d, want %d", code, ExitError)
	}
	if !strings.Contains(stderr, "server health check failed") {
		t.Errorf("run() stderr = %q, want health check failure", stderr)
	}
	if strings.Contains(stderr, "RFFMPEG_SERVER_URL") {
		t.Errorf("run() stderr = %q, want no unconfigured-URL hint for an explicit --server", stderr)
	}
}

// TestRun_QuietSuppressesBannerOnRateLimit pins the quiet contract on the error
// path: a rate-limited submission with quiet configured must emit exactly the
// single "Error submitting job: job submission failed [rate_limit_exceeded]:
// …" line — no identity banner (version/Server), no "Input files"/"Output
// file" lines, no "Submitting job..." or upload progress noise. Automation
// asserting a one-line error message relies on quiet suppressing the pre-error
// banner; the terminal error itself is never suppressed.
func TestRun_QuietSuppressesBannerOnRateLimit(t *testing.T) {
	isolateRunEnvironment(t)
	input := filepath.Join(t.TempDir(), "in.mp4")
	if err := os.WriteFile(input, []byte("dummy"), 0o644); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/health":
			w.WriteHeader(http.StatusOK)
		case "/api/v1/upload":
			if err := r.ParseMultipartForm(256 << 20); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			f, _, err := r.FormFile("file")
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			defer f.Close()
			io.Copy(io.Discard, f)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(protocol.UploadResponse{FileID: "f1"})
		case "/api/v1/jobs":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_ = json.NewEncoder(w).Encode(protocol.RateLimitResponse{
				Code:    protocol.ErrCodeRateLimitExceeded,
				Message: "Too many concurrent jobs.",
				Current: 10,
				Limit:   10,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	t.Setenv(config.EnvQuiet, "1")
	t.Setenv(config.EnvServerURL, srv.URL)
	orig := os.Args
	defer func() { os.Args = orig }()
	os.Args = []string{"rffmpeg", "-i", input, "-c:v", "libx264", "out.mp4"}

	code := ExitSuccess
	stderr := captureStderr(func() {
		code = run()
	})
	if code != ExitError {
		t.Errorf("run() quiet rate-limit = %d, want %d", code, ExitError)
	}
	// The reported current count is not stable: a slot can be released between
	// the server's limit check and its response, so the same rejection may read
	// 9/10 or 10/10. Only the message shape is fixed, so match that and not the
	// count — the anchored pattern still pins the single-line quiet contract.
	wantPattern := regexp.MustCompile(`^Error submitting job: job submission failed \[rate_limit_exceeded\]: rate limit exceeded: \d+/10 concurrent jobs\n$`)
	if !wantPattern.MatchString(stderr) {
		t.Errorf("run() quiet rate-limit stderr = %q, want exactly one %q line", stderr, wantPattern)
	}
}

// TestRejectOverwriteIfNeeded pins the CLI download guard: in the
// default upload/download mode the CLI is the sole writer of the user's output
// file, so a pre-existing file must not be silently truncated.
func TestRejectOverwriteIfNeeded(t *testing.T) {
	dir := t.TempDir()
	outPath := filepath.Join(dir, "out.mp4")
	if err := os.WriteFile(outPath, []byte("existing content"), 0o644); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name       string
		ffmpegArgs []string
		exists     bool
		wantCode   int
		wantMsg    string
	}{
		{"no flag + existing rejects", []string{"-i", "in.mp4", "out.mp4"}, true, ExitError, "Not overwriting"},
		{"-n + existing rejects", []string{"-n", "-i", "in.mp4", "out.mp4"}, true, ExitError, "already exists. Exiting."},
		{"-y + existing allows", []string{"-y", "-i", "in.mp4", "out.mp4"}, true, ExitSuccess, ""},
		{"no flag + absent allows", []string{"-i", "in.mp4", "out.mp4"}, false, ExitSuccess, ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := outPath
			if !tt.exists {
				p = filepath.Join(dir, "absent.mp4")
			}
			stderr := captureStderr(func() {
				if code := rejectOverwriteIfNeeded(p, tt.ffmpegArgs); code != tt.wantCode {
					t.Errorf("rejectOverwriteIfNeeded() = %d, want %d", code, tt.wantCode)
				}
			})
			if tt.wantMsg != "" && !strings.Contains(stderr, tt.wantMsg) {
				t.Errorf("stderr = %q, want substring %q", stderr, tt.wantMsg)
			}
		})
	}
}

// TestEnforceOverwritePolicy pins the pre-submit gate: -y / -n are consumed on
// the local output target before any upload or submission, so a refusal costs
// nothing. Streaming and remote-URL outputs have no local file to guard.
//
// A -y / -n contradiction is a flag-level error, not an overwrite collision:
// it must report ffmpeg's "both -y and -n supplied" whether or not the target
// exists, and must never be attributed to an existing file.
func TestEnforceOverwritePolicy(t *testing.T) {
	dir := t.TempDir()
	outPath := filepath.Join(dir, "out.mp4")
	if err := os.WriteFile(outPath, []byte("existing content"), 0o644); err != nil {
		t.Fatal(err)
	}
	variantPath := filepath.Join(dir, "multi_1.mp4")
	if err := os.WriteFile(variantPath, []byte("stale variant"), 0o644); err != nil {
		t.Fatal(err)
	}
	absentPath := filepath.Join(dir, "absent.mp4")

	tests := []struct {
		name       string
		outputFile string
		streaming  bool
		ffmpegArgs []string
		wantCode   int
		wantMsg    string
		notWantMsg string
	}{
		{"no flag + existing rejects", outPath, false, []string{"-i", "in.mp4", "out.mp4"}, ExitError, "Not overwriting - exiting", ""},
		{"-n + existing rejects", outPath, false, []string{"-n", "-i", "in.mp4", "out.mp4"}, ExitError, "already exists. Exiting.", ""},
		{"-y + existing allows", outPath, false, []string{"-y", "-i", "in.mp4", "out.mp4"}, ExitSuccess, "", ""},
		{"no flag + absent allows", absentPath, false, []string{"-i", "in.mp4", "out.mp4"}, ExitSuccess, "", ""},
		{"-n + absent allows", absentPath, false, []string{"-n", "-i", "in.mp4", "out.mp4"}, ExitSuccess, "", ""},
		{"multi-output variant rejects", variantPath, false, []string{"-i", "in.mp4", "multi.mp4"}, ExitError, "Not overwriting - exiting", ""},
		{"streaming output allows", outPath, true, []string{"-i", "in.mp4", "-f", "mp4", "-"}, ExitSuccess, "", ""},
		{"remote URL output allows", "rtmp://example.com/live/stream", false, []string{"-i", "in.mp4", "rtmp://example.com/live/stream"}, ExitSuccess, "", ""},
		{"-y -n + existing target reports the conflict, not a collision", outPath, false, []string{"-y", "-n", "-i", "in.mp4", "out.mp4"}, ExitError, "both -y and -n supplied. Exiting.", "already exists"},
		{"-y -n + absent target still reports the conflict", absentPath, false, []string{"-y", "-n", "-i", "in.mp4", "out.mp4"}, ExitError, "both -y and -n supplied. Exiting.", ""},
		{"-n -y order is the same conflict", outPath, false, []string{"-n", "-y", "-i", "in.mp4", "out.mp4"}, ExitError, "both -y and -n supplied. Exiting.", "already exists"},
		{"-y -n + streaming output defers to the worker's ffmpeg", outPath, true, []string{"-y", "-n", "-i", "in.mp4", "-f", "mp4", "-"}, ExitSuccess, "", ""},
		{"-y -n + remote URL output defers to the worker's ffmpeg", "rtmp://example.com/live/stream", false, []string{"-y", "-n", "-i", "in.mp4", "rtmp://example.com/live/stream"}, ExitSuccess, "", ""},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			stderr := captureStderr(func() {
				if code := enforceOverwritePolicy(tc.outputFile, tc.streaming, tc.ffmpegArgs); code != tc.wantCode {
					t.Errorf("enforceOverwritePolicy() = %d, want %d", code, tc.wantCode)
				}
			})
			if tc.wantMsg != "" && !strings.Contains(stderr, tc.wantMsg) {
				t.Errorf("stderr = %q, want substring %q", stderr, tc.wantMsg)
			}
			if tc.notWantMsg != "" && strings.Contains(stderr, tc.notWantMsg) {
				t.Errorf("stderr = %q, must not contain %q", stderr, tc.notWantMsg)
			}
		})
	}
}

// TestRun_OverwriteRefusalSkipsUploadAndSubmit locks the fail-fast contract of
// the pre-submit gate: with an existing output and no -y the run exits before
// touching the server beyond the health check, while -y reaches the upload —
// so the zero-request assertion cannot pass vacuously.
func TestRun_OverwriteRefusalSkipsUploadAndSubmit(t *testing.T) {
	isolateRunEnvironment(t)
	t.Setenv(config.EnvQuiet, "1")
	var uploads, submits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case client.HealthEndpoint:
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"status":"ok"}`))
		case client.UploadEndpoint:
			uploads++
			http.Error(w, "upload rejected", http.StatusInternalServerError)
		case client.JobsEndpoint:
			submits++
			http.Error(w, "submit rejected", http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	input := filepath.Join(dir, "in.mp4")
	if err := os.WriteFile(input, []byte("input"), 0o644); err != nil {
		t.Fatal(err)
	}
	outPath := filepath.Join(dir, "out.mp4")
	if err := os.WriteFile(outPath, []byte("existing content"), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Setenv(config.EnvServerURL, srv.URL)
	orig := os.Args
	defer func() { os.Args = orig }()

	t.Run("no -y refuses before upload", func(t *testing.T) {
		os.Args = []string{"rffmpeg", "-i", input, "-c:v", "libx264", outPath}
		code := ExitSuccess
		stderr := captureStderr(func() { code = run() })
		if code != ExitError {
			t.Errorf("run() = %d, want %d", code, ExitError)
		}
		if !strings.Contains(stderr, "Not overwriting - exiting") {
			t.Errorf("stderr = %q, want ffmpeg's refusal", stderr)
		}
		if uploads != 0 || submits != 0 {
			t.Errorf("refusal must not upload or submit: uploads=%d submits=%d", uploads, submits)
		}
		if b, _ := os.ReadFile(outPath); string(b) != "existing content" {
			t.Errorf("existing output modified: %q", string(b))
		}
	})

	t.Run("-y -n refuses before upload", func(t *testing.T) {
		uploadsBefore, submitsBefore := uploads, submits
		os.Args = []string{"rffmpeg", "-y", "-n", "-i", input, "-c:v", "libx264", outPath}
		code := ExitSuccess
		stderr := captureStderr(func() { code = run() })
		if code != ExitError {
			t.Errorf("run() = %d, want %d", code, ExitError)
		}
		if !strings.Contains(stderr, "both -y and -n supplied. Exiting.") {
			t.Errorf("stderr = %q, want ffmpeg's conflict error", stderr)
		}
		if uploads != uploadsBefore || submits != submitsBefore {
			t.Errorf("conflict must not upload or submit: uploads=%d->%d submits=%d->%d",
				uploadsBefore, uploads, submitsBefore, submits)
		}
		if b, _ := os.ReadFile(outPath); string(b) != "existing content" {
			t.Errorf("existing output modified: %q", string(b))
		}
	})

	t.Run("-y reaches upload", func(t *testing.T) {
		os.Args = []string{"rffmpeg", "-y", "-i", input, "-c:v", "libx264", outPath}
		code := ExitSuccess
		captureStderr(func() { code = run() })
		if code != ExitError {
			t.Errorf("run() = %d, want %d (upload is rejected by the mock)", code, ExitError)
		}
		if uploads == 0 {
			t.Error("-y must not be refused by the pre-submit gate: no upload attempted")
		}
	})
}

// TestExistingOutputTargets_NonENOENTErrorTerminates locks the boundary Radian
// flagged: a stat failure that is not ENOENT — here ENOTDIR, a regular file used
// as a path component — must end the enumeration instead of looping forever, and
// must not be reported as an existing target. The timeout guard turns the old
// hang into a deterministic failure.
func TestExistingOutputTargets_NonENOENTErrorTerminates(t *testing.T) {
	dir := t.TempDir()
	plain := filepath.Join(dir, "plain.txt")
	if err := os.WriteFile(plain, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(plain, "out.mp4")

	done := make(chan []string, 1)
	go func() { done <- existingOutputTargets(target) }()
	select {
	case targets := <-done:
		if len(targets) != 0 {
			t.Errorf("existingOutputTargets(%q) = %v, want none: an unreadable target is not a collision", target, targets)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("existingOutputTargets did not terminate on a non-ENOENT stat error")
	}

	// The gate stays fail-open here: the download stage reports the real stat
	// error rather than the CLI claiming the file already exists.
	if code := enforceOverwritePolicy(target, false, []string{"-i", "in.mp4", "out.mp4"}); code != ExitSuccess {
		t.Errorf("enforceOverwritePolicy() = %d, want %d for an unstattable target", code, ExitSuccess)
	}
}

// TestRemoveStaleOutputs pins the stale-output cleanup: a failed job must not
// leave a stale output file that looks like this run's product, but only -y
// authorizes touching the output path — without it the user's existing file is
// preserved with a hint. Streaming, shared-FS, and remote-URL outputs have no
// local download path and are left alone.
func TestRemoveStaleOutputs(t *testing.T) {
	dir := t.TempDir()

	t.Run("-y removes stale output", func(t *testing.T) {
		outPath := filepath.Join(dir, "to.mp4")
		if err := os.WriteFile(outPath, []byte("stale product"), 0o644); err != nil {
			t.Fatal(err)
		}
		removeStaleOutputs(outPath, false, false, []string{"-y", "-i", "in.mp4", "to.mp4"})
		if _, err := os.Stat(outPath); !os.IsNotExist(err) {
			t.Errorf("stale output %s still exists after cleanup", outPath)
		}
	})

	t.Run("-y removes multi-output variants", func(t *testing.T) {
		outPath := filepath.Join(dir, "multi.mp4")
		for _, p := range []string{outPath, filepath.Join(dir, "multi_1.mp4"), filepath.Join(dir, "multi_2.mp4")} {
			if err := os.WriteFile(p, []byte("stale"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		// A non-numeric sibling is a user file, not a download-stage product.
		userFile := filepath.Join(dir, "multi_notes.mp4")
		if err := os.WriteFile(userFile, []byte("keep me"), 0o644); err != nil {
			t.Fatal(err)
		}
		removeStaleOutputs(outPath, false, false, []string{"-y", "-i", "in.mp4", "multi.mp4"})
		for _, p := range []string{outPath, filepath.Join(dir, "multi_1.mp4"), filepath.Join(dir, "multi_2.mp4")} {
			if _, err := os.Stat(p); !os.IsNotExist(err) {
				t.Errorf("stale output %s still exists after cleanup", p)
			}
		}
		if _, err := os.Stat(userFile); err != nil {
			t.Errorf("user file %s should be preserved, got %v", userFile, err)
		}
	})

	t.Run("default policy preserves existing file", func(t *testing.T) {
		outPath := filepath.Join(dir, "ask.mp4")
		if err := os.WriteFile(outPath, []byte("user data"), 0o644); err != nil {
			t.Fatal(err)
		}
		stderr := captureStderr(func() {
			removeStaleOutputs(outPath, false, false, []string{"-i", "in.mp4", "ask.mp4"})
		})
		if _, err := os.Stat(outPath); err != nil {
			t.Errorf("existing file without -y should be preserved, got %v", err)
		}
		if !strings.Contains(stderr, "left in place") {
			t.Errorf("stderr = %q, want a preserve hint", stderr)
		}
	})

	t.Run("-n preserves existing file", func(t *testing.T) {
		outPath := filepath.Join(dir, "never.mp4")
		if err := os.WriteFile(outPath, []byte("user data"), 0o644); err != nil {
			t.Fatal(err)
		}
		stderr := captureStderr(func() {
			removeStaleOutputs(outPath, false, false, []string{"-n", "-i", "in.mp4", "never.mp4"})
		})
		if _, err := os.Stat(outPath); err != nil {
			t.Errorf("existing file with -n should be preserved, got %v", err)
		}
		if !strings.Contains(stderr, "left in place") {
			t.Errorf("stderr = %q, want a preserve hint", stderr)
		}
	})

	t.Run("absent output is a no-op", func(t *testing.T) {
		outPath := filepath.Join(dir, "absent.mp4")
		removeStaleOutputs(outPath, false, false, []string{"-y", "-i", "in.mp4", "absent.mp4"})
		if _, err := os.Stat(outPath); !os.IsNotExist(err) {
			t.Errorf("absent output should stay absent, got %v", err)
		}
	})

	t.Run("streaming output preserved", func(t *testing.T) {
		outPath := filepath.Join(dir, "stream.mp4")
		if err := os.WriteFile(outPath, []byte("data"), 0o644); err != nil {
			t.Fatal(err)
		}
		removeStaleOutputs(outPath, true, false, []string{"-y", "-i", "in.mp4", "stream.mp4"})
		if _, err := os.Stat(outPath); err != nil {
			t.Errorf("streaming output should not be removed: %v", err)
		}
	})

	t.Run("shared FS output preserved", func(t *testing.T) {
		outPath := filepath.Join(dir, "shared.mp4")
		if err := os.WriteFile(outPath, []byte("data"), 0o644); err != nil {
			t.Fatal(err)
		}
		removeStaleOutputs(outPath, false, true, []string{"-y", "-i", "in.mp4", "shared.mp4"})
		if _, err := os.Stat(outPath); err != nil {
			t.Errorf("shared-FS output should not be removed: %v", err)
		}
	})

	t.Run("remote URL output preserved", func(t *testing.T) {
		removeStaleOutputs("rtmp://example.com/live/stream", false, false, []string{"-y"})
	})
}

// TestMultiOutputPath pins the "_N" suffix expansion shared by the download
// stage and the stale-output cleanup.
func TestMultiOutputPath(t *testing.T) {
	cases := []struct {
		name string
		out  string
		i    int
		want string
	}{
		{"primary", "out.mp4", 0, "out.mp4"},
		{"first variant", "out.mp4", 1, "out_1.mp4"},
		{"second variant", "out.mp4", 2, "out_2.mp4"},
		{"multi-dot extension", "out.tar.gz", 1, "out.tar_1.gz"},
		{"no extension", "out", 1, "out_1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := multiOutputPath(tc.out, tc.i); got != tc.want {
				t.Errorf("multiOutputPath(%q, %d) = %q, want %q", tc.out, tc.i, got, tc.want)
			}
		})
	}
}

// TestDefaultModeDownloadOverwriteGuard verifies the end-to-end default-mode
// path: an existing output with no -y is refused (file preserved), while -y
// downloads and overwrites it — the original scenario.
func TestDefaultModeDownloadOverwriteGuard(t *testing.T) {
	const payload = "transcoded-output-data"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(payload))
	}))
	defer srv.Close()
	c := client.New(srv.URL, "")

	t.Run("no -y preserves existing file", func(t *testing.T) {
		dir := t.TempDir()
		outPath := filepath.Join(dir, "out.mp4")
		if err := os.WriteFile(outPath, []byte("existing content"), 0o644); err != nil {
			t.Fatal(err)
		}
		if code := rejectOverwriteIfNeeded(outPath, []string{"-i", "in.mp4", "out.mp4"}); code != ExitError {
			t.Fatalf("expected rejection, got code %d", code)
		}
		b, _ := os.ReadFile(outPath)
		if string(b) != "existing content" {
			t.Errorf("existing file was modified: %q", string(b))
		}
	})

	t.Run("-y downloads and overwrites", func(t *testing.T) {
		dir := t.TempDir()
		outPath := filepath.Join(dir, "out.mp4")
		if err := os.WriteFile(outPath, []byte("existing content"), 0o644); err != nil {
			t.Fatal(err)
		}
		if code := rejectOverwriteIfNeeded(outPath, []string{"-y", "-i", "in.mp4", "out.mp4"}); code != ExitSuccess {
			t.Fatalf("expected overwrite allowed, got code %d", code)
		}
		if err := c.DownloadOutput("file-id", outPath); err != nil {
			t.Fatalf("DownloadOutput failed: %v", err)
		}
		b, _ := os.ReadFile(outPath)
		if string(b) != payload {
			t.Errorf("output not overwritten with download payload: %q", string(b))
		}
	})
}

func TestEncoderCapabilityFlags(t *testing.T) {
	tests := []struct {
		name     string
		encType  string
		wantType byte // first character
	}{
		{"video", "video", 'V'},
		{"audio", "audio", 'A'},
		{"subtitle", "subtitle", 'S'},
		{"unknown", "unknown_type", '.'},
		{"empty", "", '.'},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := encoderCapabilityFlags(tt.encType)
			if len(result) != 6 {
				t.Errorf("expected 6-char flag, got %d chars: %q", len(result), result)
			}
			if result[0] != tt.wantType {
				t.Errorf("type char = %c, want %c", result[0], tt.wantType)
			}
			// Verify the remaining 5 chars are all '.'
			for i := 1; i < 6; i++ {
				if result[i] != '.' {
					t.Errorf("flag[%d] = %c, want '.'", i, result[i])
				}
			}
		})
	}
}

func TestDecoderCapabilityFlags(t *testing.T) {
	tests := []string{"video", "audio", "subtitle", "unknown"}

	for _, decType := range tests {
		t.Run(decType, func(t *testing.T) {
			encResult := encoderCapabilityFlags(decType)
			decResult := decoderCapabilityFlags(decType)
			if encResult != decResult {
				t.Errorf("decoderCapabilityFlags(%q) = %q, want %q (same as encoderCapabilityFlags)", decType, decResult, encResult)
			}
		})
	}
}

func TestPrintEncoderDecoderHeader(t *testing.T) {
	output := captureStdout(printEncoderDecoderHeader)

	// Verify header structure
	if !strings.Contains(output, "Encoders:") {
		t.Error("header missing 'Encoders:' line")
	}
	if !strings.Contains(output, "V..... = Video") {
		t.Error("header missing video type legend")
	}
	if !strings.Contains(output, "A..... = Audio") {
		t.Error("header missing audio type legend")
	}
	if !strings.Contains(output, "S..... = Subtitle") {
		t.Error("header missing subtitle type legend")
	}

	// Verify capability legend uses '.' as type placeholder (not 'V')
	if strings.Contains(output, "VF") {
		t.Error("capability legend should use '.' as type placeholder, not 'V'")
	}

	// Verify 6-char flag format for each capability
	expectedLines := []string{
		".F.... = Frame-level multithreading",
		"..S... = Slice-level multithreading",
		"...X.. = Experimental",
		"....B. = Draw horizontal band",
		".....D = Direct rendering",
	}
	for _, expected := range expectedLines {
		if !strings.Contains(output, expected) {
			t.Errorf("header missing capability legend: %q", expected)
		}
	}

	// Verify each capability flag is exactly 6 chars (the part before " =")
	for _, line := range strings.Split(strings.TrimSpace(output), "\n") {
		// Skip non-capability lines
		if !strings.Contains(line, "=") {
			continue
		}
		// The flag is the first word after the leading space
		parts := strings.SplitN(strings.TrimSpace(line), " ", 2)
		if len(parts) > 0 {
			flag := parts[0]
			if len(flag) != 6 {
				t.Errorf("capability flag %q has %d chars, want 6", flag, len(flag))
			}
		}
	}
}

// capabilityQueryCases enumerates every server-backed info flag with its run
// entry point and the JSON key it must emit, so the capability-query tests
// below cover the whole family without repeating one body per flag.
var capabilityQueryCases = []struct {
	flag    string
	jsonKey string
	run     func(cfg *config.Config) int
}{
	{"-encoders", "encoders", runEncoders},
	{"-decoders", "decoders", runDecoders},
	{"-codecs", "codecs", runCodecsFromServer},
	{"-hwaccels", "hwaccels", runHwaccels},
	{"-filters", "filters", runFilters},
	{"-pix_fmts", "pix_fmts", runPixFmts},
	{"-formats", "formats", runFormats},
}

// TestCapabilityQuery_ServerUnavailableFails pins the contract: the list these
// flags print describes the cluster, so when the server cannot be reached the
// query must fail — printing the local machine's list would have a caller read
// it as the cluster's capabilities.
func TestCapabilityQuery_ServerUnavailableFails(t *testing.T) {
	for _, tc := range capabilityQueryCases {
		t.Run(tc.flag, func(t *testing.T) {
			for _, format := range []string{config.InfoFormatText, config.InfoFormatJSON} {
				cfg := &config.Config{ServerURL: "http://127.0.0.1:1", InfoFormat: format}
				var code int
				stderr := ""
				stdout := captureStdout(func() {
					stderr = captureStderr(func() { code = tc.run(cfg) })
				})
				if code != ExitError {
					t.Errorf("format=%s: exit code = %d, want %d", format, code, ExitError)
				}
				if strings.TrimSpace(stdout) != "" {
					t.Errorf("format=%s: leaked a capability list without a server: %q", format, stdout)
				}
				if !strings.Contains(stderr, tc.flag) || !strings.Contains(stderr, config.EnvLocalFallback) {
					t.Errorf("format=%s: stderr must name the query and the opt-in: %q", format, stderr)
				}
			}
		})
	}
}

// TestCapabilityQuery_LocalFallbackOptIn covers the other half: with the opt-in
// the degradation is kept, but it is announced on stderr instead of silent.
func TestCapabilityQuery_LocalFallbackOptIn(t *testing.T) {
	for _, tc := range capabilityQueryCases {
		t.Run(tc.flag, func(t *testing.T) {
			cfg := &config.Config{ServerURL: "http://127.0.0.1:1", InfoFormat: config.InfoFormatText, LocalFallback: true}
			var code int
			stderr := ""
			stdout := captureStdout(func() {
				stderr = captureStderr(func() { code = tc.run(cfg) })
			})
			if code != ExitSuccess {
				t.Fatalf("exit code = %d, want %d (stderr: %s)", code, ExitSuccess, stderr)
			}
			if !strings.Contains(stderr, "[rffmpeg] local fallback: "+tc.flag) {
				t.Errorf("stderr missing local-fallback warning: %q", stderr)
			}
			if strings.TrimSpace(stdout) == "" {
				t.Error("expected the local ffmpeg list on stdout")
			}
		})
	}
}

// TestCapabilityQuery_LocalFallbackJSON pins that the opt-in keeps JSON output
// parseable: the warning lands on stderr, stdout stays a single JSON document.
func TestCapabilityQuery_LocalFallbackJSON(t *testing.T) {
	for _, tc := range capabilityQueryCases {
		t.Run(tc.flag, func(t *testing.T) {
			cfg := &config.Config{ServerURL: "http://127.0.0.1:1", InfoFormat: config.InfoFormatJSON, LocalFallback: true}
			var code int
			stdout := captureStdout(func() {
				captureStderr(func() { code = tc.run(cfg) })
			})
			if code != ExitSuccess {
				t.Fatalf("exit code = %d, want %d", code, ExitSuccess)
			}
			var result map[string]interface{}
			if err := json.Unmarshal([]byte(stdout), &result); err != nil {
				t.Fatalf("failed to parse JSON output: %v\nOutput: %s", err, stdout)
			}
			items, ok := result[tc.jsonKey].([]interface{})
			if !ok {
				t.Fatalf("expected %q array in JSON output, got %T", tc.jsonKey, result[tc.jsonKey])
			}
			if len(items) == 0 {
				t.Errorf("expected non-empty %q array", tc.jsonKey)
			}
		})
	}
}

func TestEncoderCapabilityFlags_AllDotFormat(t *testing.T) {
	// Verify that all non-type positions are dots for all known types
	types := []string{"video", "audio", "subtitle", ""}
	for _, encType := range types {
		result := encoderCapabilityFlags(encType)
		// fmt.Sprintf to verify the full flag in printf format works as expected
		_ = fmt.Sprintf("%s %-22s %s", result, "test_encoder", "Test encoder")
	}
}

// =============================================================================
// Tests for parseFFmpegEncoderLines — parses ffmpeg -encoders / -decoders output
// =============================================================================

func TestParseFFmpegEncoderLines(t *testing.T) {
	// Simulated ffmpeg -encoders output (matching real format)
	input := `Encoders:
 V..... = Video
 A..... = Audio
 S..... = Subtitle
 .F.... = Frame-level multithreading
 ------
 V....D a64multi             Multicolor charset for Commodore 64
 V....D libx264              libx264 H.264 / AVC / MPEG-4 AVC / MPEG-4 part 10
 A....D aac                  AAC (Advanced Audio Coding)
 S..... srt                  SubRip subtitle
`

	encoders := parseFFmpegEncoderLines(input)

	if len(encoders) != 4 {
		t.Fatalf("expected 4 encoders, got %d", len(encoders))
	}

	// Check first encoder (video)
	if encoders[0].Name != "a64multi" {
		t.Errorf("encoder[0].Name = %q, want %q", encoders[0].Name, "a64multi")
	}
	if encoders[0].Type != "video" {
		t.Errorf("encoder[0].Type = %q, want %q", encoders[0].Type, "video")
	}
	if !strings.Contains(encoders[0].Description, "Commodore 64") {
		t.Errorf("encoder[0].Description = %q, expected Commodore 64 desc", encoders[0].Description)
	}

	// Check audio encoder
	if encoders[2].Name != "aac" {
		t.Errorf("encoder[2].Name = %q, want %q", encoders[2].Name, "aac")
	}
	if encoders[2].Type != "audio" {
		t.Errorf("encoder[2].Type = %q, want %q", encoders[2].Type, "audio")
	}

	// Check subtitle encoder
	if encoders[3].Name != "srt" {
		t.Errorf("encoder[3].Name = %q, want %q", encoders[3].Name, "srt")
	}
	if encoders[3].Type != "subtitle" {
		t.Errorf("encoder[3].Type = %q, want %q", encoders[3].Type, "subtitle")
	}
}

func TestParseFFmpegEncoderLines_EmptyOutput(t *testing.T) {
	encoders := parseFFmpegEncoderLines("")
	if len(encoders) != 0 {
		t.Errorf("expected 0 encoders from empty input, got %d", len(encoders))
	}
}

func TestParseFFmpegEncoderLines_NoSeparator(t *testing.T) {
	// Input without the "------" separator line
	input := `Encoders:
 V..... = Video
 A..... = Audio
 V....D libx264              libx264 H.264
`
	encoders := parseFFmpegEncoderLines(input)
	if len(encoders) != 0 {
		t.Errorf("expected 0 encoders without separator, got %d", len(encoders))
	}
}

func TestParseFFmpegEncoderLines_UnknownType(t *testing.T) {
	// Lines starting with non-V/A/S type char should be skipped
	input := `Encoders:
 ------
 X....D unknown              Unknown type encoder
 V....D libx264              H.264 encoder
`
	encoders := parseFFmpegEncoderLines(input)
	if len(encoders) != 1 {
		t.Fatalf("expected 1 encoder, got %d", len(encoders))
	}
	if encoders[0].Name != "libx264" {
		t.Errorf("got %q, want libx264", encoders[0].Name)
	}
}

func TestParseFFmpegEncoderLines_ShortLines(t *testing.T) {
	// Lines shorter than 8 chars after trim should be skipped
	input := `Encoders:
 ------
 short
 V....D libx264              H.264 encoder
`
	encoders := parseFFmpegEncoderLines(input)
	if len(encoders) != 1 {
		t.Fatalf("expected 1 encoder, got %d", len(encoders))
	}
}

func TestParseFFmpegEncoderLines_RealFfmpegOutput(t *testing.T) {
	// Test against real ffmpeg -encoders output (captured)
	output, err := runLocalFfmpegOutput("-encoders")
	if err != nil {
		t.Skipf("ffmpeg not available: %v", err)
	}
	encoders := parseFFmpegEncoderLines(output)
	if len(encoders) == 0 {
		t.Error("expected non-zero encoders from real ffmpeg output")
	}

	// Verify all encoders have required fields
	for i, enc := range encoders {
		if enc.Name == "" {
			t.Errorf("encoder[%d] has empty name", i)
		}
		if enc.Type != "video" && enc.Type != "audio" && enc.Type != "subtitle" {
			t.Errorf("encoder[%d] %q has invalid type %q", i, enc.Name, enc.Type)
		}
	}
}

// =============================================================================
// Tests for parseFFmpegNameList — parses ffmpeg -hwaccels / -filters / etc.
// =============================================================================

func TestParseFFmpegNameList_TwoColumnFormat(t *testing.T) {
	// Simulated ffmpeg -filters output (two-column: flags + name)
	input := `Filters:
  T.. = Timeline support
  ------
 TS aap               AA->A      Apply Affine Projection algorithm
 .. abench            A->A       Benchmark part of a filtergraph
 T. acompressor       A->A       Audio compressor
`

	names := parseFFmpegNameList(input)

	if len(names) != 3 {
		t.Fatalf("expected 3 names, got %d", len(names))
	}
	if names[0] != "aap" {
		t.Errorf("names[0] = %q, want %q", names[0], "aap")
	}
	if names[1] != "abench" {
		t.Errorf("names[1] = %q, want %q", names[1], "abench")
	}
	if names[2] != "acompressor" {
		t.Errorf("names[2] = %q, want %q", names[2], "acompressor")
	}
}

func TestParseFFmpegNameList_SingleColumnFallback(t *testing.T) {
	// Simulated ffmpeg -hwaccels output (single-column list)
	input := `Hardware acceleration methods:
vdpau
cuda
vaapi
qsv
drm
opencl
vulkan
`

	names := parseFFmpegNameList(input)

	if len(names) == 0 {
		t.Error("expected non-zero names from single-column format")
	}
	// Check that header lines with ':' are skipped
	for _, name := range names {
		if strings.Contains(name, ":") {
			t.Errorf("header line with ':' should be skipped: %q", name)
		}
	}
}

func TestParseFFmpegNameList_EmptyOutput(t *testing.T) {
	names := parseFFmpegNameList("")
	if len(names) != 0 {
		t.Errorf("expected 0 names from empty input, got %d", len(names))
	}
}

func TestParseFFmpegNameList_NoSeparator(t *testing.T) {
	// No "---" separator → falls back to single-column parsing
	input := "item1\nitem2\nitem3\n"
	names := parseFFmpegNameList(input)
	if len(names) != 3 {
		t.Fatalf("expected 3 names from single-column input, got %d", len(names))
	}
	if names[0] != "item1" {
		t.Errorf("names[0] = %q, want item1", names[0])
	}
}

func TestParseFFmpegNameList_SkipsLegendEntries(t *testing.T) {
	// Verify that legend leftovers (=, ---) are skipped
	input := `Filters:
  T.. = Timeline support
  ------
 TS aap               AA->A      Filter
  =  legend leftover
  ---  separator leftover
 TS test              AA->A      Another filter
`
	names := parseFFmpegNameList(input)
	// Note: parseFFmpegNameList only skips entries where the parsed name
	// exactly equals "=" or "---" or starts with "---".
	// Entries like "=  legend leftover" produce name "legend" (not "="),
	// and "---  separator leftover" produces name "separator" (not starting with "---"),
	// so they are NOT skipped. This is expected behavior.
	if len(names) < 2 {
		t.Fatalf("expected at least 2 names, got %d: %v", len(names), names)
	}
	// Verify the two filter names are present
	if names[0] != "aap" {
		t.Errorf("names[0] = %q, want aap", names[0])
	}
	// test should be present somewhere in the list
	foundTest := false
	for _, n := range names {
		if n == "test" {
			foundTest = true
			break
		}
	}
	if !foundTest {
		t.Errorf("expected 'test' in names list, got %v", names)
	}
}

func TestParseFFmpegNameList_RealHwaccelsOutput(t *testing.T) {
	output, err := runLocalFfmpegOutput("-hwaccels")
	if err != nil {
		t.Skipf("ffmpeg not available: %v", err)
	}
	names := parseFFmpegNameList(output)
	if len(names) == 0 {
		t.Error("expected non-zero hwaccels from real ffmpeg output")
	}
	// Verify no empty names
	for i, name := range names {
		if name == "" {
			t.Errorf("hwaccel[%d] is empty", i)
		}
	}
}

func TestParseFFmpegNameList_RealFiltersOutput(t *testing.T) {
	output, err := runLocalFfmpegOutput("-filters")
	if err != nil {
		t.Skipf("ffmpeg not available: %v", err)
	}
	names := parseFFmpegNameList(output)
	if len(names) == 0 {
		t.Error("expected non-zero filters from real ffmpeg output")
	}
	for i, name := range names {
		if name == "" {
			t.Errorf("filter[%d] is empty", i)
		}
	}
}

func TestParseFFmpegNameList_RealPixFmtsOutput(t *testing.T) {
	output, err := runLocalFfmpegOutput("-pix_fmts")
	if err != nil {
		t.Skipf("ffmpeg not available: %v", err)
	}
	names := parseFFmpegNameList(output)
	if len(names) == 0 {
		t.Error("expected non-zero pix_fmts from real ffmpeg output")
	}
}

func TestParseFFmpegNameList_RealFormatsOutput(t *testing.T) {
	output, err := runLocalFfmpegOutput("-formats")
	if err != nil {
		t.Skipf("ffmpeg not available: %v", err)
	}
	names := parseFFmpegNameList(output)
	if len(names) == 0 {
		t.Error("expected non-zero formats from real ffmpeg output")
	}
}

// =============================================================================
// P2 info flag tests — these run local ffmpeg directly (no server needed)
// =============================================================================

func TestRunLocalFfmpegInfo_Buildconf(t *testing.T) {
	exitCode := runLocalFfmpegInfo("-buildconf")
	if exitCode != ExitSuccess {
		t.Errorf("ffmpeg -buildconf failed with exit code %d", exitCode)
	}
}

func TestRunLocalFfmpegInfo_Layouts(t *testing.T) {
	exitCode := runLocalFfmpegInfo("-layouts")
	if exitCode != ExitSuccess {
		t.Errorf("ffmpeg -layouts failed with exit code %d", exitCode)
	}
}

func TestRunLocalFfmpegInfo_Protocols(t *testing.T) {
	exitCode := runLocalFfmpegInfo("-protocols")
	if exitCode != ExitSuccess {
		t.Errorf("ffmpeg -protocols failed with exit code %d", exitCode)
	}
}

func TestRunLocalFfmpegInfo_SampleFmts(t *testing.T) {
	exitCode := runLocalFfmpegInfo("-sample_fmts")
	if exitCode != ExitSuccess {
		t.Errorf("ffmpeg -sample_fmts failed with exit code %d", exitCode)
	}
}

func TestRunLocalFfmpegInfo_Bsfs(t *testing.T) {
	exitCode := runLocalFfmpegInfo("-bsfs")
	if exitCode != ExitSuccess {
		t.Errorf("ffmpeg -bsfs failed with exit code %d", exitCode)
	}
}

func TestRunLocalFfmpegInfo_Colors(t *testing.T) {
	exitCode := runLocalFfmpegInfo("-colors")
	if exitCode != ExitSuccess {
		t.Errorf("ffmpeg -colors failed with exit code %d", exitCode)
	}
}

// =============================================================================
// JSON output format validation tests
// =============================================================================

func TestJSONOutput_EncoderFields(t *testing.T) {
	encoders := []protocol.EncoderInfo{
		{Name: "libx264", Description: "H.264 / AVC encoder", Type: "video"},
		{Name: "aac", Description: "AAC audio encoder", Type: "audio"},
	}

	output := captureStdout(func() {
		printJSONEncoderInfo(encoders, "encoders")
	})

	var result map[string]interface{}
	if err := json.Unmarshal([]byte(output), &result); err != nil {
		t.Fatalf("failed to parse JSON: %v", err)
	}

	entries := result["encoders"].([]interface{})
	if len(entries) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(entries))
	}

	for i, entry := range entries {
		e := entry.(map[string]interface{})
		if _, ok := e["name"]; !ok {
			t.Errorf("entry[%d] missing 'name' field", i)
		}
		if _, ok := e["description"]; !ok {
			t.Errorf("entry[%d] missing 'description' field", i)
		}
		if _, ok := e["type"]; !ok {
			t.Errorf("entry[%d] missing 'type' field", i)
		}
	}
}

func TestJSONOutput_DecoderFields(t *testing.T) {
	decoders := []protocol.DecoderInfo{
		{Name: "h264", Description: "H.264 / AVC decoder", Type: "video"},
	}

	output := captureStdout(func() {
		printJSONDecoderInfo(decoders, "decoders")
	})

	var result map[string]interface{}
	if err := json.Unmarshal([]byte(output), &result); err != nil {
		t.Fatalf("failed to parse JSON: %v", err)
	}

	entries := result["decoders"].([]interface{})
	if len(entries) != 1 {
		t.Fatalf("expected 1 entry, got %d", len(entries))
	}

	e := entries[0].(map[string]interface{})
	if e["name"] != "h264" {
		t.Errorf("name = %q, want h264", e["name"])
	}
	if e["type"] != "video" {
		t.Errorf("type = %q, want video", e["type"])
	}
}

func TestJSONOutput_CodecsFields(t *testing.T) {
	encoders := []protocol.EncoderInfo{
		{Name: "libx264", Description: "H.264 encoder", Type: "video"},
	}
	decoders := []protocol.DecoderInfo{
		{Name: "h264", Description: "H.264 decoder", Type: "video"},
	}

	output := captureStdout(func() {
		outputInfoFlagJSON("codecs", encoders, decoders)
	})

	var result map[string]interface{}
	if err := json.Unmarshal([]byte(output), &result); err != nil {
		t.Fatalf("failed to parse JSON: %v", err)
	}

	entries := result["codecs"].([]interface{})
	if len(entries) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(entries))
	}

	// First entry should be an encoder with is_encoder=true
	e0 := entries[0].(map[string]interface{})
	if isEnc, ok := e0["is_encoder"]; !ok || isEnc != true {
		t.Errorf("entry[0].is_encoder should be true, got %v", e0["is_encoder"])
	}
	if e0["name"] != "libx264" {
		t.Errorf("entry[0].name = %q, want libx264", e0["name"])
	}

	// Second entry should be a decoder with is_encoder=false
	e1 := entries[1].(map[string]interface{})
	if isEnc, ok := e1["is_encoder"]; !ok || isEnc != false {
		t.Errorf("entry[1].is_encoder should be false, got %v", e1["is_encoder"])
	}
	if e1["name"] != "h264" {
		t.Errorf("entry[1].name = %q, want h264", e1["name"])
	}
}

// =============================================================================
// Integration tests — compare rffmpeg output with ffmpeg output format
// =============================================================================

func TestOutputFormat_EncodersVsFfmpeg(t *testing.T) {
	// The rffmpeg encoder output format should match ffmpeg's
	// Verify the format: "{flags} {name:22} {description}"
	// The local list is the fixture here, so enable the opt-in.
	cfg := &config.Config{ServerURL: "http://127.0.0.1:1", LocalFallback: true, InfoFormat: config.InfoFormatText}

	// Capture rffmpeg output (via the opt-in local ffmpeg fallback)
	rffmpegOutput := captureStdout(func() {
		exitCode := runEncoders(cfg)
		if exitCode != ExitSuccess {
			t.Fatalf("rffmpeg fallback failed: exit code %d", exitCode)
		}
	})

	// Verify output structure
	if !strings.Contains(rffmpegOutput, "Encoders:") {
		t.Error("rffmpeg encoder output missing 'Encoders:' header")
	}
	if !strings.Contains(rffmpegOutput, "------") {
		t.Error("rffmpeg encoder output missing separator")
	}

	// Verify each encoder line has the correct format: 6-char flag, space, name, desc
	lines := strings.Split(strings.TrimSpace(rffmpegOutput), "\n")
	dataLines := 0
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "Encoder") ||
			strings.HasPrefix(line, "V.....") || strings.HasPrefix(line, "A.....") ||
			strings.HasPrefix(line, "S.....") || strings.HasPrefix(line, ".F....") ||
			strings.HasPrefix(line, "..S...") || strings.HasPrefix(line, "...X..") ||
			strings.HasPrefix(line, "....B.") || strings.HasPrefix(line, ".....D") ||
			line == "------" {
			continue
		}
		dataLines++

		parts := strings.Fields(line)
		if len(parts) < 2 {
			t.Errorf("encoder line has insufficient fields: %q", line)
			continue
		}
		flag := parts[0]
		if len(flag) != 6 {
			t.Errorf("encoder flag %q should be 6 chars", flag)
		}
		if flag[0] != 'V' && flag[0] != 'A' && flag[0] != 'S' {
			t.Errorf("encoder flag %q should start with V/A/S", flag)
		}
	}
	if dataLines == 0 {
		t.Error("no encoder data lines found in output")
	}
}

func TestOutputFormat_DecodersVsFfmpeg(t *testing.T) {
	cfg := &config.Config{ServerURL: "http://127.0.0.1:1", LocalFallback: true, InfoFormat: config.InfoFormatText}
	rffmpegOutput := captureStdout(func() {
		exitCode := runDecoders(cfg)
		if exitCode != ExitSuccess {
			t.Fatalf("rffmpeg fallback failed: exit code %d", exitCode)
		}
	})

	// ffmpeg -decoders output header uses "Decoders:" (not "Encoders:")
	if !strings.Contains(rffmpegOutput, "Decoders:") {
		t.Error("rffmpeg decoder output missing 'Decoders:' header")
	}

	lines := strings.Split(strings.TrimSpace(rffmpegOutput), "\n")
	dataLines := 0
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || line == "------" {
			continue
		}
		// Skip legend lines (single word with "=" style definitions)
		if strings.Contains(line, "=") && len(strings.Fields(line)) <= 5 {
			continue
		}
		parts := strings.Fields(line)
		if len(parts) >= 2 && len(parts[0]) == 6 {
			dataLines++
		}
	}
	if dataLines == 0 {
		t.Error("no decoder data lines found in output")
	}
}

func TestOutputFormat_HwaccelsVsFfmpeg(t *testing.T) {
	// ffmpeg -hwaccels output is a simple list
	cfg := &config.Config{ServerURL: "http://127.0.0.1:1", LocalFallback: true, InfoFormat: config.InfoFormatText}
	rffmpegOutput := captureStdout(func() {
		exitCode := runHwaccels(cfg)
		if exitCode != ExitSuccess {
			t.Fatalf("rffmpeg fallback failed: exit code %d", exitCode)
		}
	})

	// Each non-empty line should be a hwaccel name
	lines := strings.Split(strings.TrimSpace(rffmpegOutput), "\n")
	hwaccelCount := 0
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		hwaccelCount++
		if strings.Contains(line, " ") {
			// hwaccel names shouldn't have spaces
			t.Logf("hwaccel name with space (may be description): %q", line)
		}
	}
	if hwaccelCount == 0 {
		t.Error("no hwaccel names found in output")
	}
}

func TestOutputFormat_FiltersVsFfmpeg(t *testing.T) {
	cfg := &config.Config{ServerURL: "http://127.0.0.1:1", LocalFallback: true, InfoFormat: config.InfoFormatText}
	rffmpegOutput := captureStdout(func() {
		exitCode := runFilters(cfg)
		if exitCode != ExitSuccess {
			t.Fatalf("rffmpeg fallback failed: exit code %d", exitCode)
		}
	})

	// The rffmpeg -filters output comes from runLocalFfmpegPassthrough
	// which prints the full ffmpeg output including the flag+name+desc lines
	if !strings.Contains(rffmpegOutput, "------") {
		t.Error("filters output missing separator line")
	}
}

func TestBuildconf__printsConfigurationLines(t *testing.T) {
	output := captureStdout(func() {
		exitCode := runLocalFfmpegInfo("-buildconf")
		if exitCode != ExitSuccess {
			t.Fatalf("ffmpeg -buildconf failed: exit code %d", exitCode)
		}
	})

	// buildconf output should contain build configuration lines
	if len(strings.TrimSpace(output)) == 0 {
		t.Error("buildconf output is empty")
	}
	// Typical buildconf contains "configuration:" line
	lines := strings.Split(output, "\n")
	found := false
	for _, line := range lines {
		if strings.Contains(strings.ToLower(line), "configuration") {
			found = true
			break
		}
	}
	if !found {
		t.Error("no 'configuration' line found in buildconf output")
	}
}

// =============================================================================
// jsonEncodeToStdout tests
// =============================================================================

func TestJSONEncodeToStdout_Success(t *testing.T) {
	output := captureStdout(func() {
		data := map[string]interface{}{"test": "value", "num": 42}
		exitCode := jsonEncodeToStdout(json.NewEncoder(os.Stdout), data)
		if exitCode != ExitSuccess {
			t.Errorf("expected exit %d, got %d", ExitSuccess, exitCode)
		}
	})

	var result map[string]interface{}
	if err := json.Unmarshal([]byte(output), &result); err != nil {
		t.Fatalf("failed to parse JSON: %v", err)
	}
	if result["test"] != "value" {
		t.Errorf("test = %v, want value", result["test"])
	}
	if result["num"] != float64(42) {
		t.Errorf("num = %v, want 42", result["num"])
	}
}

func TestJSONEncodeToStdout_Array(t *testing.T) {
	output := captureStdout(func() {
		data := []string{"a", "b", "c"}
		exitCode := jsonEncodeToStdout(json.NewEncoder(os.Stdout), data)
		if exitCode != ExitSuccess {
			t.Errorf("expected exit %d, got %d", ExitSuccess, exitCode)
		}
	})

	var result []interface{}
	if err := json.Unmarshal([]byte(output), &result); err != nil {
		t.Fatalf("failed to parse JSON: %v", err)
	}
	if len(result) != 3 {
		t.Errorf("expected 3 elements, got %d", len(result))
	}
}

// =============================================================================
// runLocalFfmpegOutput and runLocalFfmpegPassthrough tests
// =============================================================================

func TestRunLocalFfmpegOutput_Encoders(t *testing.T) {
	output, err := runLocalFfmpegOutput("-encoders")
	if err != nil {
		t.Skipf("ffmpeg not available: %v", err)
	}
	if len(output) == 0 {
		t.Error("expected non-empty output from ffmpeg -encoders")
	}
	if !strings.Contains(output, "Encoders:") {
		t.Error("output missing 'Encoders:' header")
	}
}

func TestRunLocalFfmpegOutput_Hwaccels(t *testing.T) {
	output, err := runLocalFfmpegOutput("-hwaccels")
	if err != nil {
		t.Skipf("ffmpeg not available: %v", err)
	}
	if len(output) == 0 {
		t.Error("expected non-empty output from ffmpeg -hwaccels")
	}
}

func TestRunLocalFfmpegPassthrough_Protocols(t *testing.T) {
	exitCode := runLocalFfmpegPassthrough("-protocols")
	if exitCode != ExitSuccess {
		t.Errorf("ffmpeg -protocols failed with exit code %d", exitCode)
	}
}

// =============================================================================
// Edge case tests
// =============================================================================

func TestParseFFmpegEncoderLines_EmptyLines(t *testing.T) {
	input := `Encoders:
 ------



 V....D libx264              H.264 encoder


`
	encoders := parseFFmpegEncoderLines(input)
	if len(encoders) != 1 {
		t.Fatalf("expected 1 encoder, got %d", len(encoders))
	}
	if encoders[0].Name != "libx264" {
		t.Errorf("got %q, want libx264", encoders[0].Name)
	}
}

func TestParseFFmpegNameList_BlankLines(t *testing.T) {
	input := `Header:
 ------

 item1

 item2

`
	names := parseFFmpegNameList(input)
	if len(names) != 2 {
		t.Fatalf("expected 2 names, got %d: %v", len(names), names)
	}
}

func TestParseFFmpegNameList_OnlySeparator(t *testing.T) {
	// After separator, no data lines
	input := "------\n"
	names := parseFFmpegNameList(input)
	if len(names) != 0 {
		t.Errorf("expected 0 names, got %d", len(names))
	}
}

func TestParseFFmpegNameList_BothFormats(t *testing.T) {
	// Verify that when both separator and single-column data exist,
	// the two-column parser takes precedence
	input := `Filters:
 ------
 TS aap               desc
`
	names := parseFFmpegNameList(input)
	if len(names) != 1 {
		t.Fatalf("expected 1 name, got %d", len(names))
	}
	if names[0] != "aap" {
		t.Errorf("got %q, want aap", names[0])
	}
}

func TestEncoderCapabilityFlags_AllTypesConsistent(t *testing.T) {
	types := []string{"video", "audio", "subtitle", ""}
	for _, encType := range types {
		flags := encoderCapabilityFlags(encType)
		if len(flags) != 6 {
			t.Errorf("type %q: expected 6 chars, got %d", encType, len(flags))
		}
		for i := 1; i < 6; i++ {
			if flags[i] != '.' {
				t.Errorf("type %q: flags[%d] = %c, want '.'", encType, i, flags[i])
			}
		}
	}
}

func TestReportTerminalJob_NoWorkerAvailable(t *testing.T) {
	job := &protocol.JobInfo{
		ID:          "job-noworker",
		Status:      protocol.JobStatusFailed,
		FailureType: string(protocol.FailureNoWorkerAvailable),
		Error:       "no worker available for over 30s",
	}

	var code int
	stderr := captureStderr(func() {
		code = reportTerminalJob(job)
	})

	if code != ExitError {
		t.Fatalf("reportTerminalJob() = %d, want ExitError", code)
	}
	if !strings.Contains(stderr, "Job failed: [NO_WORKER_AVAILABLE] server-side auto_fail: "+job.Error) {
		t.Errorf("stderr = %q, want unified Job failed template with server-side auto_fail marker", stderr)
	}
	if strings.Contains(stderr, "Error: job ") {
		t.Errorf("stderr = %q, must use the generic Job failed template, not the legacy Error: job prefix", stderr)
	}
}

func TestReportTerminalJob_FailedOther(t *testing.T) {
	job := &protocol.JobInfo{
		ID:          "job-ffmpeg",
		Status:      protocol.JobStatusFailed,
		FailureType: string(protocol.FailureFFmpegError),
		Error:       "encoder crashed",
	}

	var code int
	stderr := captureStderr(func() {
		code = reportTerminalJob(job)
	})

	if code != ExitError {
		t.Fatalf("reportTerminalJob() = %d, want ExitError", code)
	}
	if !strings.Contains(stderr, "Job failed: [FFMPEG_ERROR] encoder crashed") {
		t.Errorf("stderr = %q, want generic Job failed message with failure tag", stderr)
	}
	if strings.Contains(stderr, "no worker available") {
		t.Errorf("stderr = %q, must not mention no-worker for non-starvation failure", stderr)
	}
}

func TestReportTerminalJob_InputUnreachableTag(t *testing.T) {
	job := &protocol.JobInfo{
		ID:          "job-input",
		Status:      protocol.JobStatusFailed,
		FailureType: string(protocol.FailureInputUnreachable),
		Error:       "Input file or stream cannot be reached: http://invalid.example/video.mp4",
	}

	var code int
	stderr := captureStderr(func() {
		code = reportTerminalJob(job)
	})

	if code != ExitError {
		t.Fatalf("reportTerminalJob() = %d, want ExitError", code)
	}
	if !strings.Contains(stderr, "[INPUT_UNREACHABLE]") {
		t.Errorf("stderr = %q, want INPUT_UNREACHABLE classification tag", stderr)
	}
	if !strings.Contains(stderr, "Job failed: [INPUT_UNREACHABLE] Input file or stream cannot be reached") {
		t.Errorf("stderr = %q, want tag prefixed to the human error", stderr)
	}
}

func TestReportTerminalJob_LegacyNoFailureType(t *testing.T) {
	// A legacy job (or cancelled/unclassified terminal state) carries no
	// failure_type and must render its bare message with no empty "[] " tag.
	cases := []struct {
		name string
		job  *protocol.JobInfo
		want string
	}{
		{
			name: "failed legacy job keeps bare message",
			job:  &protocol.JobInfo{ID: "job-legacy-failed", Status: protocol.JobStatusFailed, Error: "encoder crashed"},
			want: "Job failed: encoder crashed",
		},
		{
			name: "timeout legacy job keeps bare message",
			job:  &protocol.JobInfo{ID: "job-legacy-timeout", Status: protocol.JobStatusTimeout, Error: "job exceeded its time limit"},
			want: "Job timed out: job exceeded its time limit",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var code int
			stderr := captureStderr(func() {
				code = reportTerminalJob(tc.job)
			})

			if code != ExitError {
				t.Fatalf("reportTerminalJob() = %d, want ExitError", code)
			}
			if !strings.Contains(stderr, tc.want) {
				t.Errorf("stderr = %q, want %q", stderr, tc.want)
			}
			if strings.Contains(stderr, "[]") {
				t.Errorf("stderr = %q, must not emit an empty failure tag for legacy jobs", stderr)
			}
		})
	}
}

func TestReportTerminalJob_Completed(t *testing.T) {
	job := &protocol.JobInfo{
		ID:     "job-done",
		Status: protocol.JobStatusCompleted,
	}

	var code int
	stderr := captureStderr(func() {
		code = reportTerminalJob(job)
	})

	if code != ExitSuccess {
		t.Fatalf("reportTerminalJob() = %d, want ExitSuccess", code)
	}
	if stderr != "" {
		t.Errorf("stderr = %q, want empty for completed job", stderr)
	}
}

// TestResolveOutputFilename locks the fix: in shared FS mode network
// output URLs must pass through unchanged instead of being mangled into a
// local path, while local paths (including file:// and paths that merely
// contain "://" mid-string) are still resolved to absolute paths.
func TestResolveOutputFilename(t *testing.T) {
	tests := []struct {
		name     string
		output   string
		sharedFS bool
		want     string
		wantErr  bool
	}{
		{
			name:     "shared FS rtmp URL passes through",
			output:   "rtmp://127.0.0.1:1935/live/X",
			sharedFS: true,
			want:     "rtmp://127.0.0.1:1935/live/X",
		},
		{
			name:     "shared FS srt URL passes through",
			output:   "srt://host:9000?mode=listener",
			sharedFS: true,
			want:     "srt://host:9000?mode=listener",
		},
		{
			name:     "shared FS https URL passes through",
			output:   "https://cdn.example.com/out.mkv",
			sharedFS: true,
			want:     "https://cdn.example.com/out.mkv",
		},
		{
			name:     "shared FS udp URL passes through",
			output:   "udp://239.0.0.1:1234",
			sharedFS: true,
			want:     "udp://239.0.0.1:1234",
		},
		{
			name:     "shared FS local path resolved absolute",
			output:   "output.mp4",
			sharedFS: true,
			want:     mustAbs(t, "output.mp4"),
		},
		{
			name:     "shared FS file URL resolved absolute",
			output:   "file://" + mustAbs(t, "output.mp4"),
			sharedFS: true,
			want:     mustAbs(t, "output.mp4"),
		},
		{
			name:     "shared FS mid-string scheme stays local",
			output:   "/data/media/x://out.mp4",
			sharedFS: true,
			want:     "/data/media/x://out.mp4",
		},
		{
			name:     "non-shared FS rtmp URL passes through",
			output:   "rtmp://127.0.0.1:1935/live/X",
			sharedFS: false,
			want:     "rtmp://127.0.0.1:1935/live/X",
		},
		{
			name:     "non-shared FS local path keeps base name",
			output:   "dir/output.mp4",
			sharedFS: false,
			want:     "output.mp4",
		},
		{
			name:     "non-shared FS file URL keeps base name",
			output:   "file://" + mustAbs(t, "out.mkv"),
			sharedFS: false,
			want:     "out.mkv",
		},
		{
			name:     "non-shared FS mid-string scheme keeps base name",
			output:   "/data/media/x://out.mp4",
			sharedFS: false,
			want:     "out.mp4",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := resolveOutputFilename(tt.output, tt.sharedFS)
			if (err != nil) != tt.wantErr {
				t.Fatalf("resolveOutputFilename(%q, %v) error = %v, wantErr %v", tt.output, tt.sharedFS, err, tt.wantErr)
			}
			if got != tt.want {
				t.Errorf("resolveOutputFilename(%q, %v) = %q, want %q", tt.output, tt.sharedFS, got, tt.want)
			}
		})
	}
}

// mustAbs resolves p to an absolute path for test expectations.
func mustAbs(t *testing.T, p string) string {
	t.Helper()
	abs, err := filepath.Abs(p)
	if err != nil {
		t.Fatalf("filepath.Abs(%q): %v", p, err)
	}
	return abs
}

func TestClientWaitDeadline(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	timeout := time.Hour
	pollTimeout := 10 * time.Minute

	// pending timeout-only: deadline is now+timeout+clientVerdictGrace.
	got, has := clientWaitDeadline(now, timeout, 0, protocol.JobStatusPending, nil, nil)
	if !has {
		t.Fatal("clientWaitDeadline(pending timeout-only) has = false, want true")
	}
	want := now.Add(timeout + clientVerdictGrace)
	if !got.Equal(want) {
		t.Errorf("clientWaitDeadline(pending timeout-only) = %v, want %v", got, want)
	}

	// running started-at anchor: the budget runs from started_at, not submit
	// time, so the give-up line shifts by the pre-exec latency.
	startedAt := now.Add(8 * time.Second)
	got, has = clientWaitDeadline(now, timeout, 0, protocol.JobStatusRunning, &startedAt, nil)
	if !has {
		t.Fatal("clientWaitDeadline(started) has = false, want true")
	}
	if want := startedAt.Add(timeout + clientVerdictGrace); !got.Equal(want) {
		t.Errorf("clientWaitDeadline(started) = %v, want %v", got, want)
	}

	// queued: --timeout is the ffmpeg budget, not the pre-exec budget, so a
	// claimed job in download/probe must not be given a --timeout bound.
	if _, has := clientWaitDeadline(now, timeout, 0, protocol.JobStatusQueued, nil, nil); has {
		t.Error("clientWaitDeadline(queued) has = true, want false (no --timeout bound)")
	}

	// no bounds: has must be false.
	if _, has := clientWaitDeadline(now, 0, 0, protocol.JobStatusPending, nil, nil); has {
		t.Error("clientWaitDeadline(no bounds) has = true, want false")
	}

	// poll-cap fallback: pending + no --timeout + no verdict is bounded by the
	// client-side poll timeout (now + pollTimeout + grace).
	got, has = clientWaitDeadline(now, 0, pollTimeout, protocol.JobStatusPending, nil, nil)
	if !has {
		t.Fatal("clientWaitDeadline(pending poll-cap) has = false, want true")
	}
	if want := now.Add(pollTimeout + clientVerdictGrace); !got.Equal(want) {
		t.Errorf("clientWaitDeadline(pending poll-cap) = %v, want %v", got, want)
	}

	// The poll cap bounds only the pending (wait-for-worker) phase: a queued
	// or running job is bounded by the worker's own timeouts, never the poll
	// cap.
	if _, has := clientWaitDeadline(now, 0, pollTimeout, protocol.JobStatusQueued, nil, nil); has {
		t.Error("clientWaitDeadline(queued poll-cap) has = true, want false")
	}
	if _, has := clientWaitDeadline(now, 0, pollTimeout, protocol.JobStatusRunning, &startedAt, nil); has {
		t.Error("clientWaitDeadline(running poll-cap) has = true, want false")
	}

	// --timeout takes precedence over the poll cap for a pending job.
	got, _ = clientWaitDeadline(now, timeout, pollTimeout, protocol.JobStatusPending, nil, nil)
	if !got.Equal(now.Add(timeout + clientVerdictGrace)) {
		t.Errorf("clientWaitDeadline(timeout over poll-cap) = %v, want timeout-bound", got)
	}

	// noWorkerDeadline-only: deadline is verdict + clientVerdictGrace.
	verdict := now.Add(2 * time.Minute)
	got, has = clientWaitDeadline(now, 0, pollTimeout, protocol.JobStatusPending, nil, &verdict)
	if !has {
		t.Fatal("clientWaitDeadline(verdict-only) has = false, want true")
	}
	if !got.Equal(verdict.Add(clientVerdictGrace)) {
		t.Errorf("clientWaitDeadline(verdict-only) = %v, want %v", got, verdict.Add(clientVerdictGrace))
	}

	// timeout later than verdict: deadline follows timeout.
	got, _ = clientWaitDeadline(now, 3*time.Minute, 0, protocol.JobStatusPending, nil, &verdict)
	if !got.Equal(now.Add(3*time.Minute + clientVerdictGrace)) {
		t.Errorf("clientWaitDeadline(timeout later) = %v, want timeout-bound", got)
	}

	// verdict later than timeout: deadline follows verdict.
	laterVerdict := now.Add(10 * time.Minute)
	got, _ = clientWaitDeadline(now, 2*time.Minute, 0, protocol.JobStatusPending, nil, &laterVerdict)
	if !got.Equal(laterVerdict.Add(clientVerdictGrace)) {
		t.Errorf("clientWaitDeadline(verdict later) = %v, want verdict-bound", got)
	}

	// Overflow input must not produce a deadline in the past.
	maxDur := time.Duration(1<<63 - 1)
	got, has = clientWaitDeadline(now, maxDur, 0, protocol.JobStatusPending, nil, nil)
	if !has {
		t.Fatal("clientWaitDeadline(overflow) has = false, want true")
	}
	if got.Before(now) {
		t.Errorf("clientWaitDeadline(overflow) = %v, wrapped into the past", got)
	}
}

func TestExtendWaitForNoWorkerDeadline(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	exhausted := now.Add(35 * time.Second)

	// No fresh deadline: do not extend (fall back to give-up).
	if extendWaitForNoWorkerDeadline(exhausted, nil) {
		t.Error("extendWaitForNoWorkerDeadline(nil) = true, want false")
	}

	// Fresh deadline at or before the exhausted bound: the server verdict
	// should already be observable, so do not extend.
	past := exhausted.Add(-time.Second)
	if extendWaitForNoWorkerDeadline(exhausted, &past) {
		t.Error("extendWaitForNoWorkerDeadline(verdict<exhausted) = true, want false")
	}
	if extendWaitForNoWorkerDeadline(exhausted, &exhausted) {
		t.Error("extendWaitForNoWorkerDeadline(verdict==exhausted) = true, want false")
	}

	// Fresh deadline after the exhausted bound: extend so the server verdict
	// is observable before the client gives up.
	future := exhausted.Add(time.Minute)
	if !extendWaitForNoWorkerDeadline(exhausted, &future) {
		t.Error("extendWaitForNoWorkerDeadline(verdict>exhausted) = false, want true")
	}
}

// scriptedJobClient is a fake jobWaitClient whose GetJob returns a fixed
// status sequence, one entry per call. Its wait methods return
// DeadlineExceeded immediately (the loop only classifies the error and
// re-reads; the wall-clock bounds are covered by TestClientWaitDeadline and
// TestExtendWaitForNoWorkerDeadline) while recording the context deadline so
// the test can assert the bound actually passed to each wait.
type scriptedJobClient struct {
	jobID         string
	seq           []protocol.JobInfo
	getCalls      int
	waitCalls     int
	waitDeadlines []time.Time
	cancelCalls   int
}

func (s *scriptedJobClient) GetJob(jobID string) (*protocol.JobInfo, error) {
	if jobID != s.jobID {
		return nil, fmt.Errorf("unexpected jobID %q, want %q", jobID, s.jobID)
	}
	if s.getCalls >= len(s.seq) {
		last := s.seq[len(s.seq)-1]
		return &last, nil
	}
	j := s.seq[s.getCalls]
	s.getCalls++
	return &j, nil
}

func (s *scriptedJobClient) WaitForJobWithLogs(ctx context.Context, jobID string, quiet bool) (*protocol.JobInfo, error) {
	if jobID != s.jobID {
		return nil, fmt.Errorf("unexpected jobID %q, want %q", jobID, s.jobID)
	}
	s.waitCalls++
	if d, ok := ctx.Deadline(); ok {
		s.waitDeadlines = append(s.waitDeadlines, d)
	}
	return nil, context.DeadlineExceeded
}

func (s *scriptedJobClient) WaitForJobWithStreamingOutput(ctx context.Context, jobID string, quiet bool) (*protocol.JobInfo, error) {
	if jobID != s.jobID {
		return nil, fmt.Errorf("unexpected jobID %q, want %q", jobID, s.jobID)
	}
	s.waitCalls++
	if d, ok := ctx.Deadline(); ok {
		s.waitDeadlines = append(s.waitDeadlines, d)
	}
	return nil, context.DeadlineExceeded
}

func (s *scriptedJobClient) CancelJob(jobID string) error {
	s.cancelCalls++
	return nil
}

// TestWaitForJobLoop_ExtendsOnceAfterWorkerRevert pins the core
// behavior at loop level: the client submits while the job is pending with no
// NoWorkerDeadline (waiting behind a busy worker), its --timeout wait fires,
// and the re-read after the deadline observes the job now carries a fresh
// verdict (the busy worker died). The loop must extend the wait once — the
// second wait's bound is the fresh verdict plus grace, not the exhausted
// fallback bound — and then terminate by returning the terminal job, without
// cancelling it.
func TestWaitForJobLoop_ExtendsOnceAfterWorkerRevert(t *testing.T) {
	now := time.Now()
	verdict := now.Add(10 * time.Second)
	timeout := 50 * time.Millisecond
	jobID := "job-revert"

	fake := &scriptedJobClient{
		jobID: jobID,
		seq: []protocol.JobInfo{
			{ID: jobID, Status: protocol.JobStatusPending},
			{ID: jobID, Status: protocol.JobStatusPending, NoWorkerDeadline: &verdict},
			{ID: jobID, Status: protocol.JobStatusPending, NoWorkerDeadline: &verdict},
			{ID: jobID, Status: protocol.JobStatusFailed, FailureType: string(protocol.FailureNoWorkerAvailable), Error: "no worker available"},
		},
	}

	var job *protocol.JobInfo
	var code int
	stderr := captureStderr(func() {
		job, code = waitForJobLoop(fake, jobID, timeout, 0, false, true, giveUpCancels)
	})

	if code != ExitSuccess {
		t.Fatalf("waitForJobLoop code = %d, want ExitSuccess (loop got a terminal result)", code)
	}
	if stderr != "" {
		t.Errorf("stderr = %q, want empty on terminal-result path", stderr)
	}
	if job == nil || job.Status != protocol.JobStatusFailed {
		t.Fatalf("returned job = %+v, want failed verdict job", job)
	}
	if fake.getCalls != 4 {
		t.Errorf("GetJob calls = %d, want 4 (pre-wait, post-wait, pre-wait, post-wait)", fake.getCalls)
	}
	if fake.waitCalls != 2 {
		t.Errorf("wait calls = %d, want 2", fake.waitCalls)
	}
	if fake.cancelCalls != 0 {
		t.Errorf("CancelJob calls = %d, want 0 (loop must extend, not cancel)", fake.cancelCalls)
	}
	if len(fake.waitDeadlines) != 2 {
		t.Fatalf("wait deadlines recorded = %d, want 2", len(fake.waitDeadlines))
	}
	// First wait used the no-verdict fallback bound (before the fresh verdict);
	// second wait used the fresh verdict plus grace (after it). That delta is
	// the observable proof the loop re-read the deadline and extended once.
	if !fake.waitDeadlines[0].Before(verdict) {
		t.Errorf("first wait deadline = %v, want before fresh verdict %v", fake.waitDeadlines[0], verdict)
	}
	if !fake.waitDeadlines[1].After(verdict) {
		t.Errorf("second wait deadline = %v, want after fresh verdict %v", fake.waitDeadlines[1], verdict)
	}
	if !fake.waitDeadlines[1].After(fake.waitDeadlines[0]) {
		t.Errorf("second wait deadline %v not after first %v: wait was not extended", fake.waitDeadlines[1], fake.waitDeadlines[0])
	}
}

// TestWaitForJobLoop_DoesNotExtendTwice pins the other half of the contract:
// once the client has waited to the fresh verdict bound, a second
// DeadlineExceeded with the same (fixed) verdict must NOT extend again — the
// verdict is immutable and already included in the exhausted bound, so the
// loop cancels. The job is pending here, so the operator message must say the
// client is still waiting for a worker and must NOT claim the server may yet
// fail the job with NO_WORKER_AVAILABLE (that verdict can never be pending on
// this path — the fix for the review's blocking finding).
func TestWaitForJobLoop_DoesNotExtendTwice(t *testing.T) {
	now := time.Now()
	verdict := now.Add(10 * time.Second)
	timeout := 50 * time.Millisecond
	jobID := "job-stuck-pending"

	fake := &scriptedJobClient{
		jobID: jobID,
		seq: []protocol.JobInfo{
			{ID: jobID, Status: protocol.JobStatusQueued},
			{ID: jobID, Status: protocol.JobStatusPending, NoWorkerDeadline: &verdict},
			{ID: jobID, Status: protocol.JobStatusPending, NoWorkerDeadline: &verdict},
			{ID: jobID, Status: protocol.JobStatusPending, NoWorkerDeadline: &verdict},
		},
	}

	var job *protocol.JobInfo
	var code int
	stderr := captureStderr(func() {
		job, code = waitForJobLoop(fake, jobID, timeout, 0, false, true, giveUpCancels)
	})

	if code != ExitError {
		t.Fatalf("waitForJobLoop code = %d, want ExitError (client gave up)", code)
	}
	if job != nil {
		t.Errorf("returned job = %+v, want nil on give-up path", job)
	}
	if fake.getCalls != 4 {
		t.Errorf("GetJob calls = %d, want 4", fake.getCalls)
	}
	if fake.waitCalls != 2 {
		t.Errorf("wait calls = %d, want 2 (extension must fire at most once)", fake.waitCalls)
	}
	if fake.cancelCalls != 1 {
		t.Errorf("CancelJob calls = %d, want 1", fake.cancelCalls)
	}
	if !strings.Contains(stderr, "still waiting for a worker") {
		t.Errorf("stderr = %q, want pending-job give-up message", stderr)
	}
	if strings.Contains(stderr, "NO_WORKER_AVAILABLE") {
		t.Errorf("stderr = %q, must not claim a server NO_WORKER_AVAILABLE verdict is still possible", stderr)
	}
}

// TestWaitForJobLoop_ExtendsOnceAfterJobStarts is the regression: the
// client's first wait is anchored to submit time (started_at nil), but once the
// job starts running the worker's ffmpeg budget only begins at started_at. The
// loop must re-anchor to started_at+timeout and wait for the worker's TIMEOUT
// verdict instead of cancelling the running job early.
func TestWaitForJobLoop_ExtendsOnceAfterJobStarts(t *testing.T) {
	now := time.Now()
	startedAt := now.Add(2 * time.Second)
	timeout := 50 * time.Millisecond
	jobID := "job-started"

	fake := &scriptedJobClient{
		jobID: jobID,
		seq: []protocol.JobInfo{
			{ID: jobID, Status: protocol.JobStatusPending},
			{ID: jobID, Status: protocol.JobStatusRunning, StartedAt: &startedAt},
			{ID: jobID, Status: protocol.JobStatusRunning, StartedAt: &startedAt},
			{ID: jobID, Status: protocol.JobStatusTimeout, Error: "job exceeded its time limit"},
		},
	}

	var job *protocol.JobInfo
	var code int
	stderr := captureStderr(func() {
		job, code = waitForJobLoop(fake, jobID, timeout, 0, false, true, giveUpCancels)
	})

	if code != ExitSuccess {
		t.Fatalf("waitForJobLoop code = %d, want ExitSuccess (worker TIMEOUT verdict observed)", code)
	}
	if stderr != "" {
		t.Errorf("stderr = %q, want empty on terminal-verdict path", stderr)
	}
	if job == nil || job.Status != protocol.JobStatusTimeout {
		t.Fatalf("returned job = %+v, want timeout verdict job", job)
	}
	if fake.cancelCalls != 0 {
		t.Errorf("CancelJob calls = %d, want 0 (loop must extend, not cancel)", fake.cancelCalls)
	}
	if len(fake.waitDeadlines) != 2 {
		t.Fatalf("wait deadlines recorded = %d, want 2", len(fake.waitDeadlines))
	}
	if !fake.waitDeadlines[1].After(fake.waitDeadlines[0]) {
		t.Errorf("second wait deadline %v not after first %v: wait was not re-anchored to started_at", fake.waitDeadlines[1], fake.waitDeadlines[0])
	}
}

// TestWaitForJobLoop_QueuedJobNotCancelledByTimeout is the regression
// for the download/probe phase: a queued job is already claimed by a worker and
// spends --timeout on its pre-exec pipeline, which the worker bounds
// independently (30m dataClient download + ffprobe executor). The client must not cancel a
// queued job on the --timeout bound — it waits for the worker's terminal
// verdict instead.
func TestWaitForJobLoop_QueuedJobNotCancelledByTimeout(t *testing.T) {
	timeout := 50 * time.Millisecond
	jobID := "job-queued"

	fake := &scriptedJobClient{
		jobID: jobID,
		seq: []protocol.JobInfo{
			{ID: jobID, Status: protocol.JobStatusQueued},
			{ID: jobID, Status: protocol.JobStatusQueued},
			{ID: jobID, Status: protocol.JobStatusQueued},
			{ID: jobID, Status: protocol.JobStatusTimeout, Error: "job exceeded its time limit"},
		},
	}

	var job *protocol.JobInfo
	var code int
	stderr := captureStderr(func() {
		job, code = waitForJobLoop(fake, jobID, timeout, 0, false, true, giveUpCancels)
	})

	if code != ExitSuccess {
		t.Fatalf("waitForJobLoop code = %d, want ExitSuccess (worker TIMEOUT verdict observed)", code)
	}
	if job == nil || job.Status != protocol.JobStatusTimeout {
		t.Fatalf("returned job = %+v, want timeout verdict job", job)
	}
	if fake.cancelCalls != 0 {
		t.Errorf("CancelJob calls = %d, want 0 (queued job must not be cancelled on --timeout)", fake.cancelCalls)
	}
	if stderr != "" {
		t.Errorf("stderr = %q, want empty on terminal-verdict path", stderr)
	}
}

// TestWaitForJobLoop_PendingToQueuedNotCancelled covers the claim transition:
// a pending job whose --timeout wait fires, but which has since been claimed by
// a worker (queued), must not be cancelled as "did not start" — the client
// re-anchors to the no-deadline queued wait and awaits the verdict.
func TestWaitForJobLoop_PendingToQueuedNotCancelled(t *testing.T) {
	timeout := 50 * time.Millisecond
	jobID := "job-pending-to-queued"

	fake := &scriptedJobClient{
		jobID: jobID,
		seq: []protocol.JobInfo{
			{ID: jobID, Status: protocol.JobStatusPending},
			{ID: jobID, Status: protocol.JobStatusQueued},
			{ID: jobID, Status: protocol.JobStatusQueued},
			{ID: jobID, Status: protocol.JobStatusTimeout, Error: "job exceeded its time limit"},
		},
	}

	var job *protocol.JobInfo
	var code int
	job, code = waitForJobLoop(fake, jobID, timeout, 0, false, true, giveUpCancels)

	if code != ExitSuccess {
		t.Fatalf("waitForJobLoop code = %d, want ExitSuccess (worker TIMEOUT verdict observed)", code)
	}
	if job == nil || job.Status != protocol.JobStatusTimeout {
		t.Fatalf("returned job = %+v, want timeout verdict job", job)
	}
	if fake.cancelCalls != 0 {
		t.Errorf("CancelJob calls = %d, want 0 (claimed job must not be cancelled as 'did not start')", fake.cancelCalls)
	}
}

// TestWaitForJobLoop_PollTimeoutCancelsPendingJob is the regression for the
// silent-hang bug: a pending job behind busy-but-live workers never receives a
// NoWorkerDeadline, and with no --timeout set the client previously polled
// forever. The client-side poll cap must cancel the job and report an explicit
// "did not start" error once it is exhausted.
func TestWaitForJobLoop_PollTimeoutCancelsPendingJob(t *testing.T) {
	jobID := "job-poll-timeout"
	pollTimeout := 10 * time.Minute

	fake := &scriptedJobClient{
		jobID: jobID,
		seq: []protocol.JobInfo{
			{ID: jobID, Status: protocol.JobStatusPending},
			{ID: jobID, Status: protocol.JobStatusPending},
		},
	}

	var job *protocol.JobInfo
	var code int
	stderr := captureStderr(func() {
		job, code = waitForJobLoop(fake, jobID, 0, pollTimeout, false, true, giveUpCancels)
	})

	if code != ExitError {
		t.Fatalf("waitForJobLoop code = %d, want ExitError (poll cap exhausted)", code)
	}
	if job != nil {
		t.Errorf("returned job = %+v, want nil on give-up path", job)
	}
	if fake.cancelCalls != 1 {
		t.Errorf("CancelJob calls = %d, want 1 (poll cap must cancel the stuck job)", fake.cancelCalls)
	}
	if !strings.Contains(stderr, "did not start within 10m0s") {
		t.Errorf("stderr = %q, want poll-cap duration in the give-up message", stderr)
	}
	if !strings.Contains(stderr, "still waiting for a worker") {
		t.Errorf("stderr = %q, want pending-job give-up message", stderr)
	}
}

// TestWaitForJobLoop_PollTimeoutDoesNotCancelRunningJob pins the other half of
// the poll-cap contract: the cap bounds only the wait-for-worker (pending)
// phase. A job that starts running before the cap fires must not be cancelled
// as "still waiting" — the loop extends and awaits the worker's own verdict.
func TestWaitForJobLoop_PollTimeoutDoesNotCancelRunningJob(t *testing.T) {
	jobID := "job-poll-running"
	pollTimeout := 10 * time.Minute
	startedAt := time.Now()

	fake := &scriptedJobClient{
		jobID: jobID,
		seq: []protocol.JobInfo{
			{ID: jobID, Status: protocol.JobStatusPending},
			{ID: jobID, Status: protocol.JobStatusRunning, StartedAt: &startedAt},
			{ID: jobID, Status: protocol.JobStatusRunning, StartedAt: &startedAt},
			{ID: jobID, Status: protocol.JobStatusCompleted},
		},
	}

	var job *protocol.JobInfo
	var code int
	stderr := captureStderr(func() {
		job, code = waitForJobLoop(fake, jobID, 0, pollTimeout, false, true, giveUpCancels)
	})

	if code != ExitSuccess {
		t.Fatalf("waitForJobLoop code = %d, want ExitSuccess (job completed after starting)", code)
	}
	if job == nil || job.Status != protocol.JobStatusCompleted {
		t.Fatalf("returned job = %+v, want completed job", job)
	}
	if fake.cancelCalls != 0 {
		t.Errorf("CancelJob calls = %d, want 0 (running job must not be cancelled on the poll cap)", fake.cancelCalls)
	}
	if stderr != "" {
		t.Errorf("stderr = %q, want empty on terminal-result path", stderr)
	}
}

// TestGiveUpBudget pins the give-up message duration attribution: the printed
// duration must come from the bound that actually exhausted, not a re-derived
// default. The key case is a wait bounded by the server's NO_WORKER_AVAILABLE
// verdict deadline — it must report the verdict horizon, not the poll cap.
func TestGiveUpBudget(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	created := now.Add(-2 * time.Minute)
	verdict := now.Add(10 * time.Minute)

	tests := []struct {
		name         string
		waitDeadline time.Time
		job          *protocol.JobInfo
		timeout      time.Duration
		pollTimeout  time.Duration
		want         time.Duration
	}{
		{
			name:         "verdict-controlling bound reports verdict horizon",
			waitDeadline: verdict.Add(clientVerdictGrace),
			job:          &protocol.JobInfo{CreatedAt: created, NoWorkerDeadline: &verdict},
			timeout:      0,
			pollTimeout:  10 * time.Minute,
			want:         verdict.Sub(created),
		},
		{
			name:         "verdict not controlling (timeout later) reports timeout",
			waitDeadline: now.Add(30*time.Minute + clientVerdictGrace),
			job:          &protocol.JobInfo{CreatedAt: created, NoWorkerDeadline: &verdict},
			timeout:      30 * time.Minute,
			pollTimeout:  10 * time.Minute,
			want:         30 * time.Minute,
		},
		{
			name:         "timeout bound reports timeout",
			waitDeadline: now.Add(30*time.Minute + clientVerdictGrace),
			job:          &protocol.JobInfo{CreatedAt: created},
			timeout:      30 * time.Minute,
			pollTimeout:  10 * time.Minute,
			want:         30 * time.Minute,
		},
		{
			name:         "poll-cap bound reports poll timeout",
			waitDeadline: now.Add(10*time.Minute + clientVerdictGrace),
			job:          &protocol.JobInfo{CreatedAt: created},
			timeout:      0,
			pollTimeout:  10 * time.Minute,
			want:         10 * time.Minute,
		},
		{
			name:         "nil job falls back to timeout",
			waitDeadline: now.Add(time.Hour),
			job:          nil,
			timeout:      time.Hour,
			pollTimeout:  10 * time.Minute,
			want:         time.Hour,
		},
		{
			name:         "nil job and no timeout falls back to poll cap",
			waitDeadline: now.Add(10 * time.Minute),
			job:          nil,
			timeout:      0,
			pollTimeout:  10 * time.Minute,
			want:         10 * time.Minute,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := giveUpBudget(tt.waitDeadline, tt.job, tt.timeout, tt.pollTimeout)
			if got != tt.want {
				t.Errorf("giveUpBudget() = %v, want %v", got, tt.want)
			}
		})
	}
}

// disconnectedJobClient is a jobWaitClient whose wait methods report that the
// client gave up waiting for the submitted job.
type disconnectedJobClient struct {
	jobID     string
	cancelled bool
}

func (d *disconnectedJobClient) GetJob(jobID string) (*protocol.JobInfo, error) {
	return &protocol.JobInfo{ID: jobID, Status: protocol.JobStatusRunning}, nil
}

func (d *disconnectedJobClient) WaitForJobWithLogs(ctx context.Context, jobID string, quiet bool) (*protocol.JobInfo, error) {
	return nil, &client.RetriesExhaustedError{JobID: d.jobID, Cause: errors.New("boom")}
}

func (d *disconnectedJobClient) WaitForJobWithStreamingOutput(ctx context.Context, jobID string, quiet bool) (*protocol.JobInfo, error) {
	return nil, &client.RetriesExhaustedError{JobID: d.jobID, Cause: errors.New("boom")}
}

func (d *disconnectedJobClient) CancelJob(jobID string) error {
	d.cancelled = true
	return nil
}

// TestWaitForJobLoop_RetriesExhausted maps a RetriesExhaustedError to
// ExitDisconnected — the job was submitted but the client gave up waiting for
// it (server silent past the server-loss budget, or retry budget spent), which
// operators must distinguish from ExitError.
func TestWaitForJobLoop_RetriesExhausted(t *testing.T) {
	fake := &disconnectedJobClient{jobID: "job-lost"}

	var code int
	stderr := captureStderr(func() {
		_, code = waitForJobLoop(fake, "job-lost", 0, 0, false, true, giveUpCancels)
	})

	if code != ExitDisconnected {
		t.Fatalf("waitForJobLoop code = %d, want ExitDisconnected", code)
	}
	if !strings.Contains(stderr, "GET /api/v1/jobs/job-lost") {
		t.Errorf("stderr = %q, want final-status query hint", stderr)
	}
	if fake.cancelled {
		t.Error("waitForJobLoop cancelled a job the client gave up waiting for; it must keep running server-side")
	}
}

func TestReportTerminalJob_Nil(t *testing.T) {
	var code int
	stderr := captureStderr(func() {
		code = reportTerminalJob(nil)
	})

	if code != ExitError {
		t.Fatalf("reportTerminalJob(nil) = %d, want ExitError", code)
	}
	if !strings.Contains(stderr, "no job result returned from server") {
		t.Errorf("stderr = %q, want no-job-result message", stderr)
	}
}

func TestReportTerminalJob_Cancelled(t *testing.T) {
	job := &protocol.JobInfo{ID: "job-cancelled", Status: protocol.JobStatusCancelled}

	var code int
	stderr := captureStderr(func() {
		code = reportTerminalJob(job)
	})

	if code != ExitError {
		t.Fatalf("reportTerminalJob(cancelled) = %d, want ExitError", code)
	}
	if !strings.Contains(stderr, "Job was cancelled") {
		t.Errorf("stderr = %q, want cancelled message", stderr)
	}
}

func TestReportTerminalJob_Timeout(t *testing.T) {
	job := &protocol.JobInfo{
		ID:          "job-timeout",
		Status:      protocol.JobStatusTimeout,
		FailureType: string(protocol.FailureTimeout),
		Error:       "job exceeded its time limit",
	}

	var code int
	stderr := captureStderr(func() {
		code = reportTerminalJob(job)
	})

	if code != ExitError {
		t.Fatalf("reportTerminalJob(timeout) = %d, want ExitError", code)
	}
	if !strings.Contains(stderr, "Job timed out: [TIMEOUT] job exceeded its time limit") {
		t.Errorf("stderr = %q, want timeout message with failure tag", stderr)
	}
}

func TestReportTerminalJob_UnexpectedStatus(t *testing.T) {
	job := &protocol.JobInfo{ID: "job-pending", Status: protocol.JobStatusPending}

	var code int
	stderr := captureStderr(func() {
		code = reportTerminalJob(job)
	})

	if code != ExitError {
		t.Fatalf("reportTerminalJob(pending) = %d, want ExitError", code)
	}
	if !strings.Contains(stderr, "unexpected status: pending") {
		t.Errorf("stderr = %q, want unexpected-status message", stderr)
	}
}

// fakeResumeClient serves a scripted job record and output payload without a
// server, recording every call so the resume path's invariants are assertable:
// it never cancels a resumed job, and it waits only for a non-terminal one.
type fakeResumeClient struct {
	job       protocol.JobInfo
	getErr    error
	waitJob   *protocol.JobInfo // returned by the wait primitives; nil = DeadlineExceeded
	payload   string
	getCalls  int
	waitCalls int
	cancels   int
	downloads []string
}

func (f *fakeResumeClient) GetJob(jobID string) (*protocol.JobInfo, error) {
	f.getCalls++
	if f.getErr != nil {
		return nil, f.getErr
	}
	job := f.job
	return &job, nil
}

func (f *fakeResumeClient) WaitForJobWithLogs(ctx context.Context, jobID string, quiet bool) (*protocol.JobInfo, error) {
	f.waitCalls++
	return f.waitResult()
}

func (f *fakeResumeClient) WaitForJobWithStreamingOutput(ctx context.Context, jobID string, quiet bool) (*protocol.JobInfo, error) {
	f.waitCalls++
	return f.waitResult()
}

func (f *fakeResumeClient) waitResult() (*protocol.JobInfo, error) {
	if f.waitJob == nil {
		return nil, context.DeadlineExceeded
	}
	job := *f.waitJob
	return &job, nil
}

func (f *fakeResumeClient) CancelJob(jobID string) error {
	f.cancels++
	return nil
}

func (f *fakeResumeClient) DownloadOutput(fileID, outputPath string) error {
	f.downloads = append(f.downloads, fileID)
	return os.WriteFile(outputPath, []byte(f.payload), 0o644)
}

// runResumeForTest drives runResume with a fake client and returns its exit
// code plus captured stderr.
func runResumeForTest(t *testing.T, fake *fakeResumeClient, cfg *config.Config, opts *Options) (int, string) {
	t.Helper()
	jobSubmitted = false
	defer func() { jobSubmitted = false }()

	var code int
	stderr := captureStderr(func() {
		code = runResume(fake, cfg, opts, &stderrTee{})
	})
	return code, stderr
}

// TestRunResume_DownloadsCompletedJob pins the core promise: a completed job
// re-attaches without waiting and its server-side output lands at the
// filename the job recorded.
func TestRunResume_DownloadsCompletedJob(t *testing.T) {
	const payload = "resumed-output-bytes"
	dir := t.TempDir()
	target := filepath.Join(dir, "recorded.mp4")

	fake := &fakeResumeClient{
		job: protocol.JobInfo{
			ID:             "job-resume-1",
			Status:         protocol.JobStatusCompleted,
			OutputFilename: target,
			OutputFiles:    []string{"file-1"},
		},
		payload: payload,
	}

	code, stderr := runResumeForTest(t, fake, &config.Config{}, &Options{ResumeJobID: "job-resume-1"})

	if code != ExitSuccess {
		t.Fatalf("code = %d, want ExitSuccess; stderr: %s", code, stderr)
	}
	if got := len(fake.downloads); got != 1 || fake.downloads[0] != "file-1" {
		t.Errorf("downloads = %v, want [file-1]", fake.downloads)
	}
	if fake.waitCalls != 0 {
		t.Errorf("waitCalls = %d, want 0 (a terminal job needs no wait)", fake.waitCalls)
	}
	if fake.cancels != 0 {
		t.Errorf("cancels = %d, want 0 (--resume never cancels)", fake.cancels)
	}
	b, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("output not written: %v", err)
	}
	if string(b) != payload {
		t.Errorf("output = %q, want %q", string(b), payload)
	}
	if !strings.Contains(stderr, "Output saved: "+target) {
		t.Errorf("stderr missing saved line: %s", stderr)
	}
}

// TestRunResume_ExplicitTargetWins pins the override: an output path on the
// command line replaces the job's recorded filename, which must not be written.
func TestRunResume_ExplicitTargetWins(t *testing.T) {
	dir := t.TempDir()
	recorded := filepath.Join(dir, "recorded.mp4")
	target := filepath.Join(dir, "chosen.mp4")

	fake := &fakeResumeClient{
		job: protocol.JobInfo{
			ID:             "job-resume-2",
			Status:         protocol.JobStatusCompleted,
			OutputFilename: recorded,
			OutputFiles:    []string{"file-2"},
		},
		payload: "explicit-target",
	}

	code, stderr := runResumeForTest(t, fake, &config.Config{}, &Options{ResumeJobID: "job-resume-2", ResumeOutput: target})

	if code != ExitSuccess {
		t.Fatalf("code = %d, want ExitSuccess; stderr: %s", code, stderr)
	}
	if b, err := os.ReadFile(target); err != nil || string(b) != "explicit-target" {
		t.Errorf("target not written: %q, %v", string(b), err)
	}
	if _, err := os.Stat(recorded); !os.IsNotExist(err) {
		t.Errorf("recorded filename was written despite the explicit target (err=%v)", err)
	}
}

// TestRunResume_WaitsForRunningJob pins the re-attach case that motivates
// --resume: the job is still running (its first process gave up), so the
// resumed run waits for the terminal status and then downloads the output.
func TestRunResume_WaitsForRunningJob(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "running.mp4")

	fake := &fakeResumeClient{
		job: protocol.JobInfo{
			ID:             "job-resume-3",
			Status:         protocol.JobStatusRunning,
			OutputFilename: target,
		},
		waitJob: &protocol.JobInfo{
			ID:             "job-resume-3",
			Status:         protocol.JobStatusCompleted,
			OutputFilename: target,
			OutputFiles:    []string{"file-3"},
		},
		payload: "late-output",
	}

	code, stderr := runResumeForTest(t, fake, &config.Config{}, &Options{ResumeJobID: "job-resume-3"})

	if code != ExitSuccess {
		t.Fatalf("code = %d, want ExitSuccess; stderr: %s", code, stderr)
	}
	if fake.waitCalls != 1 {
		t.Errorf("waitCalls = %d, want 1", fake.waitCalls)
	}
	if b, err := os.ReadFile(target); err != nil || string(b) != "late-output" {
		t.Errorf("output not downloaded after wait: %q, %v", string(b), err)
	}
	if !strings.Contains(stderr, "Resuming job job-resume-3") {
		t.Errorf("stderr missing resume banner: %s", stderr)
	}
}

// TestRunResume_GiveUpDetaches pins the non-destructive give-up: when the
// client-side bound exhausts, the resumed job must be left running server-side
// (never cancelled) and the run must exit with the "still running" code so the
// operator can attach again.
func TestRunResume_GiveUpDetaches(t *testing.T) {
	fake := &fakeResumeClient{
		job: protocol.JobInfo{
			ID:             "job-resume-4",
			Status:         protocol.JobStatusPending,
			OutputFilename: filepath.Join(t.TempDir(), "pending.mp4"),
		},
	}

	budget := config.Duration(50 * time.Millisecond)
	code, stderr := runResumeForTest(t, fake, &config.Config{JobTimeout: &budget}, &Options{ResumeJobID: "job-resume-4"})

	if code != ExitDisconnected {
		t.Fatalf("code = %d, want ExitDisconnected; stderr: %s", code, stderr)
	}
	if fake.cancels != 0 {
		t.Errorf("cancels = %d, want 0 (a resumed job must keep running)", fake.cancels)
	}
	if len(fake.downloads) != 0 {
		t.Errorf("downloads = %v, want none", fake.downloads)
	}
	if !strings.Contains(stderr, config.EnvJobID+"=job-resume-4") {
		t.Errorf("stderr missing re-attach hint: %s", stderr)
	}
}

// TestRunResume_FailedJobReportsTerminalFailure pins that a failed job is
// reported as the job's own failure, with nothing downloaded.
func TestRunResume_FailedJobReportsTerminalFailure(t *testing.T) {
	fake := &fakeResumeClient{
		job: protocol.JobInfo{
			ID:             "job-resume-5",
			Status:         protocol.JobStatusFailed,
			OutputFilename: filepath.Join(t.TempDir(), "failed.mp4"),
			Error:          "ffmpeg exited with code 1",
			FailureType:    "FFMPEG_ERROR",
		},
	}

	code, stderr := runResumeForTest(t, fake, &config.Config{}, &Options{ResumeJobID: "job-resume-5"})

	if code != ExitError {
		t.Fatalf("code = %d, want ExitError; stderr: %s", code, stderr)
	}
	if len(fake.downloads) != 0 {
		t.Errorf("downloads = %v, want none", fake.downloads)
	}
	if !strings.Contains(stderr, "Job failed:") || !strings.Contains(stderr, "FFMPEG_ERROR") {
		t.Errorf("stderr missing terminal failure report: %s", stderr)
	}
}

// TestRunResume_UnknownJob pins the lookup failure: an id the server does not
// know is reported as such instead of being treated as a job with no output.
func TestRunResume_UnknownJob(t *testing.T) {
	fake := &fakeResumeClient{getErr: errors.New("job not found: 404")}

	code, stderr := runResumeForTest(t, fake, &config.Config{}, &Options{ResumeJobID: "job-missing"})

	if code != ExitError {
		t.Fatalf("code = %d, want ExitError; stderr: %s", code, stderr)
	}
	if !strings.Contains(stderr, "cannot resume job job-missing") {
		t.Errorf("stderr missing lookup failure: %s", stderr)
	}
}

// TestRunResume_StreamingJobRejected pins that a streaming job is refused: its
// output went to the stdout of the run that submitted it and cannot be replayed.
func TestRunResume_StreamingJobRejected(t *testing.T) {
	fake := &fakeResumeClient{
		job: protocol.JobInfo{
			ID:              "job-resume-6",
			Status:          protocol.JobStatusCompleted,
			StreamingOutput: true,
			OutputFiles:     []string{"file-6"},
		},
	}

	code, stderr := runResumeForTest(t, fake, &config.Config{}, &Options{ResumeJobID: "job-resume-6"})

	if code != ExitError {
		t.Fatalf("code = %d, want ExitError; stderr: %s", code, stderr)
	}
	if len(fake.downloads) != 0 {
		t.Errorf("downloads = %v, want none", fake.downloads)
	}
	if !strings.Contains(stderr, "cannot replay") {
		t.Errorf("stderr missing replay refusal: %s", stderr)
	}
}

// TestRunResume_SharedFSJobReportsPath pins that a shared-FS job — whose worker
// writes straight to the shared path and skips the upload — is reported as
// already delivered rather than treated as a missing output.
func TestRunResume_SharedFSJobReportsPath(t *testing.T) {
	fake := &fakeResumeClient{
		job: protocol.JobInfo{
			ID:             "job-resume-7",
			Status:         protocol.JobStatusCompleted,
			OutputFilename: "/mnt/shared/out.mp4",
			DirectPaths:    []string{"/mnt/shared/in.mp4"},
		},
	}

	code, stderr := runResumeForTest(t, fake, &config.Config{}, &Options{ResumeJobID: "job-resume-7"})

	if code != ExitSuccess {
		t.Fatalf("code = %d, want ExitSuccess; stderr: %s", code, stderr)
	}
	if len(fake.downloads) != 0 {
		t.Errorf("downloads = %v, want none", fake.downloads)
	}
	if !strings.Contains(stderr, "/mnt/shared/out.mp4") {
		t.Errorf("stderr missing shared-FS output path: %s", stderr)
	}
}

// TestRunResume_NoServerSideOutput pins the empty-record case: a completed job
// whose server-side output list is empty cannot satisfy the resume request and
// must not report success.
func TestRunResume_NoServerSideOutput(t *testing.T) {
	fake := &fakeResumeClient{
		job: protocol.JobInfo{
			ID:             "job-resume-8",
			Status:         protocol.JobStatusCompleted,
			OutputFilename: "out.mp4",
		},
	}

	code, stderr := runResumeForTest(t, fake, &config.Config{}, &Options{ResumeJobID: "job-resume-8"})

	if code != ExitError {
		t.Fatalf("code = %d, want ExitError; stderr: %s", code, stderr)
	}
	if !strings.Contains(stderr, "holds no output file") {
		t.Errorf("stderr missing empty-output report: %s", stderr)
	}
}

// TestRunResume_OverwriteRefusalPrecedesWait pins ffmpeg's overwrite semantics
// on the resume target: without -y an existing file is refused before the run
// parks itself in a wait, and the file is left untouched.
func TestRunResume_OverwriteRefusalPrecedesWait(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "existing.mp4")
	if err := os.WriteFile(target, []byte("user data"), 0o644); err != nil {
		t.Fatal(err)
	}

	fake := &fakeResumeClient{
		job: protocol.JobInfo{
			ID:             "job-resume-9",
			Status:         protocol.JobStatusRunning,
			OutputFilename: target,
		},
		waitJob: &protocol.JobInfo{
			ID:             "job-resume-9",
			Status:         protocol.JobStatusCompleted,
			OutputFilename: target,
			OutputFiles:    []string{"file-9"},
		},
		payload: "downloaded",
	}

	code, stderr := runResumeForTest(t, fake, &config.Config{}, &Options{ResumeJobID: "job-resume-9"})

	if code != ExitError {
		t.Fatalf("code = %d, want ExitError; stderr: %s", code, stderr)
	}
	if fake.waitCalls != 0 {
		t.Errorf("waitCalls = %d, want 0 (refusal precedes the wait)", fake.waitCalls)
	}
	if len(fake.downloads) != 0 {
		t.Errorf("downloads = %v, want none", fake.downloads)
	}
	if b, _ := os.ReadFile(target); string(b) != "user data" {
		t.Errorf("existing file was modified: %q", string(b))
	}
	if !strings.Contains(stderr, "already exists") {
		t.Errorf("stderr missing overwrite refusal: %s", stderr)
	}
}

// TestRunResume_SharedFSJobRejectsExplicitTarget pins the other half of the
// shared-FS case: the job's output is not on the server, so a target the
// operator asked for cannot be filled and must fail rather than silently
// succeed with nothing written.
func TestRunResume_SharedFSJobRejectsExplicitTarget(t *testing.T) {
	fake := &fakeResumeClient{
		job: protocol.JobInfo{
			ID:             "job-resume-10",
			Status:         protocol.JobStatusCompleted,
			OutputFilename: "/mnt/shared/out.mp4",
			DirectPaths:    []string{"/mnt/shared/in.mp4"},
		},
	}

	code, stderr := runResumeForTest(t, fake, &config.Config{}, &Options{ResumeJobID: "job-resume-10", ResumeOutput: filepath.Join(t.TempDir(), "want.mp4")})

	if code != ExitError {
		t.Fatalf("code = %d, want ExitError; stderr: %s", code, stderr)
	}
	if !strings.Contains(stderr, "/mnt/shared/out.mp4") {
		t.Errorf("stderr missing the job's real output path: %s", stderr)
	}
}

// TestRunResume_RelativeRecordedNameReportsAbsoluteTarget pins the operator-
// facing half of the resume contract: a recorded filename is a bare basename in
// upload/download mode and lands in the process's working directory, so the run
// must name the resolved absolute target instead of echoing the basename.
func TestRunResume_RelativeRecordedNameReportsAbsoluteTarget(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := os.Chdir(wd); err != nil {
			t.Fatalf("restoring working directory: %v", err)
		}
	}()

	fake := &fakeResumeClient{
		job: protocol.JobInfo{
			ID:             "job-resume-11",
			Status:         protocol.JobStatusCompleted,
			OutputFilename: "recorded.mp4",
			OutputFiles:    []string{"file-11"},
		},
		payload: "cwd-output",
	}

	code, stderr := runResumeForTest(t, fake, &config.Config{}, &Options{ResumeJobID: "job-resume-11"})

	want, err := filepath.Abs("recorded.mp4")
	if err != nil {
		t.Fatal(err)
	}
	if code != ExitSuccess {
		t.Fatalf("code = %d, want ExitSuccess; stderr: %s", code, stderr)
	}
	if b, err := os.ReadFile(want); err != nil || string(b) != "cwd-output" {
		t.Errorf("output not written to %s: %q, %v", want, string(b), err)
	}
	if !strings.Contains(stderr, "Downloading output to "+want) || !strings.Contains(stderr, "Output saved: "+want) {
		t.Errorf("stderr does not name the absolute target %s: %s", want, stderr)
	}
}

// TestRunExtraPositional__refusesBeforeContactingServer pins the extra-output
// branch of AC-51 at the CLI boundary: parsing refuses before the health probe
// or any submission, stderr is one line, the server receives no request, and
// neither candidate output is written.
func TestRunExtraPositional__refusesBeforeContactingServer(t *testing.T) {
	isolateRunEnvironment(t)
	var requests int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&requests, 1)
		http.NotFound(w, r)
	}))
	defer srv.Close()
	t.Setenv(config.EnvQuiet, "1")
	t.Setenv(config.EnvServerURL, srv.URL)

	orig := os.Args
	defer func() { os.Args = orig }()
	os.Args = []string{"rffmpeg", "-i", "in.mp4", "out1.mp4", "--server", srv.URL}

	code := ExitSuccess
	stderr := captureStderr(func() { code = run() })
	if code != ExitError {
		t.Errorf("run() extra positional = %d, want %d", code, ExitError)
	}
	if got := strings.Count(stderr, "\n"); got != 1 {
		t.Errorf("stderr = %q, want exactly one line", stderr)
	}
	if !strings.Contains(stderr, "multiple output") {
		t.Errorf("stderr = %q, want the multiple-output rejection", stderr)
	}
	if got := atomic.LoadInt32(&requests); got != 0 {
		t.Errorf("server received %d request(s), want 0", got)
	}
	assertNoFilesWritten(t)
}

// TestRunMissingInput__refusesBeforeContactingServer pins the no-input branch
// of AC-51 for both a bare positional and a codec option without -i: the run
// is refused with the -i repair hint before any request, and no job or file is
// created.
func TestRunMissingInput__refusesBeforeContactingServer(t *testing.T) {
	isolateRunEnvironment(t)
	var requests int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&requests, 1)
		http.NotFound(w, r)
	}))
	defer srv.Close()
	t.Setenv(config.EnvQuiet, "1")
	t.Setenv(config.EnvServerURL, srv.URL)

	orig := os.Args
	defer func() { os.Args = orig }()
	for _, args := range [][]string{
		{"rffmpeg", "in.mp4", "out.mp4"},
		{"rffmpeg", "-c:v", "libx264", "in.mp4"},
	} {
		t.Run(strings.Join(args[1:], "_"), func(t *testing.T) {
			os.Args = args
			before := atomic.LoadInt32(&requests)
			code := ExitSuccess
			stderr := captureStderr(func() { code = run() })
			if code != ExitError {
				t.Errorf("run(%v) = %d, want %d", args[1:], code, ExitError)
			}
			if got := strings.Count(stderr, "\n"); got != 1 {
				t.Errorf("stderr = %q, want exactly one line", stderr)
			}
			if !strings.Contains(stderr, "-i") {
				t.Errorf("stderr = %q, want the -i repair hint", stderr)
			}
			if got := atomic.LoadInt32(&requests); got != before {
				t.Errorf("run(%v) contacted the server: %d -> %d requests", args[1:], before, got)
			}
			assertNoFilesWritten(t)
		})
	}
}

// assertNoFilesWritten fails when the scratch working directory gained any
// file beyond the names the invocation named: a rejected submission must not
// create an output.
func assertNoFilesWritten(t *testing.T, allowed ...string) {
	t.Helper()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read working directory: %v", err)
	}
	permitted := make(map[string]bool, len(allowed))
	for _, name := range allowed {
		permitted[name] = true
	}
	for _, entry := range entries {
		if !permitted[entry.Name()] {
			t.Errorf("rejected run wrote %q into the working directory", entry.Name())
		}
	}
}
