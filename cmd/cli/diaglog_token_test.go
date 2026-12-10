package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tsic404/rffmpeg/pkg/cli/config"
)

// TestPreSubmitFailureLog__existsWithoutToken pins AC-28's diagnostic-log side:
// a pre-submit failure with a configured token really writes the log file, the
// file records the failure, and neither the token value nor an inline token
// payload reaches disk.
func TestPreSubmitFailureLog__existsWithoutToken(t *testing.T) {
	isolateRunEnvironment(t)
	const token = "SECRET-TOKEN"
	logFile := filepath.Join(t.TempDir(), "diag.log")
	t.Setenv(config.EnvToken, token)
	t.Setenv(config.EnvLogFile, logFile)
	t.Setenv(config.EnvServerURL, "bad-scheme")

	orig := os.Args
	defer func() { os.Args = orig }()
	// The inline token stays a job argument (it is not an rffmpeg option);
	// the health probe for the malformed server URL fails before submission.
	os.Args = []string{"rffmpeg", "-i", "in.mp4", "-c:v", "libx264", "-token", token, "out.mp4"}

	code := ExitSuccess
	stderr := captureStderr(func() { code = run() })
	if code != ExitError {
		t.Errorf("run() = %d, want %d", code, ExitError)
	}

	content, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("diagnostic log was not written: %v", err)
	}
	if strings.Contains(string(content), token) {
		t.Errorf("diagnostic log carries the token: %s", content)
	}
	if !strings.Contains(string(content), "pre-submit-failure") {
		t.Errorf("diagnostic log lacks the failure record: %s", content)
	}
	if !strings.Contains(string(content), "-token <redacted>") {
		t.Errorf("diagnostic log does not mask the inline token: %s", content)
	}
	if !strings.Contains(string(content), "health check failed") {
		t.Errorf("diagnostic log lacks the captured failure: %s", content)
	}
	if strings.Contains(stderr, token) {
		t.Errorf("stderr carries the token: %q", stderr)
	}
}
