package main

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tsic404/rffmpeg/pkg/server/handlers"
)

// captureServerLog redirects the standard logger into a buffer for the
// duration of the test.
func captureServerLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	buf := &bytes.Buffer{}
	prev := log.Writer()
	log.SetOutput(buf)
	t.Cleanup(func() { log.SetOutput(prev) })
	return buf
}

func TestSetupLogFile__CreatesLogInDataDirAndRoutesStandardLogger(t *testing.T) {
	prevWriter := log.Writer()
	t.Cleanup(func() { log.SetOutput(prevWriter) })

	dir := t.TempDir()
	logFile, err := setupLogFile(dir)
	if err != nil {
		t.Fatalf("setupLogFile: %v", err)
	}
	t.Cleanup(func() { _ = logFile.Close() })

	wantPath := filepath.Join(dir, "rffmpeg-server.log")
	if logFile.Filename != wantPath {
		t.Errorf("Filename = %q, want %q", logFile.Filename, wantPath)
	}
	if _, err := os.Stat(wantPath); err != nil {
		t.Fatalf("log file was not created eagerly: %v", err)
	}
	if log.Writer() == prevWriter {
		t.Fatal("standard logger still writes to its previous sink")
	}

	const marker = "rffmpeg-logfile-test-marker"
	log.Print(marker)

	data, err := os.ReadFile(wantPath)
	if err != nil {
		t.Fatalf("read log file: %v", err)
	}
	if !strings.Contains(string(data), marker) {
		t.Fatalf("log file %q does not contain %q", string(data), marker)
	}
}

func TestSetupLogFile__ReturnsErrorAndKeepsLoggerWhenDataDirMissing(t *testing.T) {
	prevWriter := log.Writer()
	t.Cleanup(func() { log.SetOutput(prevWriter) })

	missingDir := filepath.Join(t.TempDir(), "missing")
	logFile, err := setupLogFile(missingDir)
	if err == nil {
		t.Fatal("setupLogFile = nil error, want open failure for a missing data-dir")
	}
	if logFile != nil {
		t.Fatalf("setupLogFile logger = %+v, want nil on failure", logFile)
	}
	if log.Writer() != prevWriter {
		t.Fatal("standard logger output changed even though setup failed")
	}
}

func TestWarnLowDataDirSpace__LogsCannotDetermineWhenFreeSpaceUnknown(t *testing.T) {
	buf := captureServerLog(t)

	missingDir := filepath.Join(t.TempDir(), "absent")
	warnLowDataDirSpace(missingDir)

	got := buf.String()
	if !strings.Contains(got, "cannot determine free space") {
		t.Fatalf("log = %q, want the cannot-determine warning", got)
	}
	if !strings.Contains(got, missingDir) {
		t.Fatalf("log = %q, want it to name the data dir %q", got, missingDir)
	}
}

func TestWarnLowDataDirSpace__StaysSilentWhenSpaceIsSufficient(t *testing.T) {
	dir := t.TempDir()
	free, err := handlers.FreeSpaceBytes(dir)
	if err != nil {
		t.Fatalf("FreeSpaceBytes(%q): %v", dir, err)
	}
	if free < minDataDirFreeBytes {
		t.Skipf("temporary directory has %d free bytes, below the %d-byte floor", free, minDataDirFreeBytes)
	}

	buf := captureServerLog(t)
	warnLowDataDirSpace(dir)
	if got := buf.String(); got != "" {
		t.Fatalf("log = %q, want no warning when %d bytes are free", got, free)
	}
}

func TestWarnLowDataDirSpace__WarnsWhenFreeSpaceIsBelowFloor(t *testing.T) {
	// /boot is the conventional small filesystem in CI images; use it only
	// when it is genuinely below the floor so the test stays honest.
	const candidate = "/boot"
	free, err := handlers.FreeSpaceBytes(candidate)
	if err != nil {
		t.Skipf("FreeSpaceBytes(%q): %v", candidate, err)
	}
	if free >= minDataDirFreeBytes {
		t.Skipf("%s has %d free bytes, at or above the %d-byte floor", candidate, free, minDataDirFreeBytes)
	}

	buf := captureServerLog(t)
	warnLowDataDirSpace(candidate)

	got := buf.String()
	if !strings.Contains(got, "WARNING: data-dir "+candidate) {
		t.Fatalf("log = %q, want a low-space WARNING for %s", got, candidate)
	}
	if !strings.Contains(got, "below 2.0 GiB") {
		t.Fatalf("log = %q, want the warning to name the free-space floor", got)
	}
}
