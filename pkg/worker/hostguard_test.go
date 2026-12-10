package worker

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// posixSh is the interpreter every shell fixture declares in its shebang.
// Fixtures and the preflight validate this exact path, never a PATH lookup, so
// the two cannot disagree about which shell runs them.
const posixSh = "/bin/sh"

// bashFixture is the interpreter a fixture needs when it dials with bash's
// /dev/tcp or /dev/udp redirections. A POSIX shell without those redirections
// fails the redirection itself, so the script never reaches the code that
// reports a failed connection and the worker reads as "never dialled".
const bashFixture = "/bin/bash"

// TestMain gates the package on the fixture interpreter before any test runs:
// without posixSh every shell-backed fixture would fail on its own, reading as
// a product defect rather than a host gap. procfs is not gated here — only the
// priority assertion needs it, and that test skips when procfs is absent.
func TestMain(m *testing.M) {
	if err := preflightFixtureInterpreter(); err != nil {
		fmt.Fprintf(os.Stderr, "worker test harness: %v\n", err)
		os.Exit(1)
	}
	if err := preflightBashFixture(); err != nil {
		fmt.Fprintf(os.Stderr, "worker test harness: %v\n", err)
		os.Exit(1)
	}
	cleanup, err := installUnitProfileStubs()
	if err != nil {
		fmt.Fprintf(os.Stderr, "worker test harness: %v\n", err)
		os.Exit(1)
	}
	code := m.Run()
	cleanup()
	os.Exit(code)
}

// unitProfileFFprobeJSON is the fixed answer the isolated coverage profile
// gives to input-duration probes.
const unitProfileFFprobeJSON = `{"format":{"duration":"12.5"},"streams":[]}`

// unitProfileNVIDIASMIOutput is the fixed answer the isolated coverage profile
// gives to GPU metrics sampling. A successful NVIDIA sample short-circuits
// SampleMetrics before the Intel and AMD probes, so heartbeat paths (including
// the implicit one at the end of a job) never read the host's /sys tree.
const unitProfileNVIDIASMIOutput = "0, 0"

// installUnitProfileStubs puts fixed ffprobe and nvidia-smi answers on PATH
// when scripts/check-coverage.sh runs the isolated unit profile
// (RFFMPEG_UNIT_PROFILE=1). Input-duration and metrics probes then never reach
// the host's tools or /sys, and the gate can treat any fall-through to its own
// failing ffmpeg/ffprobe stub as a profile violation. The full suite runs
// without the variable and keeps exercising the real binaries.
func installUnitProfileStubs() (func(), error) {
	if os.Getenv("RFFMPEG_UNIT_PROFILE") != "1" {
		return func() {}, nil
	}
	dir, err := os.MkdirTemp("", "rffmpeg-unit-stubs-")
	if err != nil {
		return nil, fmt.Errorf("create unit-profile stub dir: %w", err)
	}
	ffprobe := "#!/bin/sh\nprintf '%s' '" + unitProfileFFprobeJSON + "'\n"
	if err := os.WriteFile(filepath.Join(dir, "ffprobe"), []byte(ffprobe), 0o755); err != nil {
		os.RemoveAll(dir)
		return nil, fmt.Errorf("write unit-profile ffprobe: %w", err)
	}
	nvidiaSMI := "#!/bin/sh\nprintf '%s\\n' '" + unitProfileNVIDIASMIOutput + "'\n"
	if err := os.WriteFile(filepath.Join(dir, "nvidia-smi"), []byte(nvidiaSMI), 0o755); err != nil {
		os.RemoveAll(dir)
		return nil, fmt.Errorf("write unit-profile nvidia-smi: %w", err)
	}
	previous := os.Getenv("PATH")
	if err := os.Setenv("PATH", dir+string(os.PathListSeparator)+previous); err != nil {
		os.RemoveAll(dir)
		return nil, fmt.Errorf("prepend unit-profile stubs to PATH: %w", err)
	}
	return func() {
		if err := os.Setenv("PATH", previous); err != nil {
			fmt.Fprintf(os.Stderr, "worker test harness: restore PATH: %v\n", err)
		}
		os.RemoveAll(dir)
	}, nil
}

// preflightFixtureInterpreter proves posixSh exists and executes a POSIX
// script. It checks the interpreter only; per-fixture syntax validation stays
// in writeShellFixture.
func preflightFixtureInterpreter() error {
	if _, err := os.Stat(posixSh); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("fixture interpreter %s is missing: %w", posixSh, err)
		}
		return fmt.Errorf("stat fixture interpreter %s: %w", posixSh, err)
	}
	const probe = `i=0; while [ $i -lt 2 ]; do i=$((i+1)); done; printf '%s' "$i"`
	out, err := exec.Command(posixSh, "-c", probe).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s cannot run a POSIX script: %w: %s", posixSh, err, out)
	}
	if strings.TrimSpace(string(out)) != "2" {
		return fmt.Errorf("%s probe printed %q, want \"2\"", posixSh, out)
	}
	return nil
}

// preflightBashFixture proves that a fixture can open a socket through bash's
// /dev/tcp redirection. Fixtures that really dial the worker's relay depend on
// it; proving it here keeps a host without the redirection from looking like a
// worker that never connected.
func preflightBashFixture() error {
	if _, err := os.Stat(bashFixture); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("fixture interpreter %s is missing: %w", bashFixture, err)
		}
		return fmt.Errorf("stat fixture interpreter %s: %w", bashFixture, err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("listen for the %s /dev/tcp probe: %w", bashFixture, err)
	}
	defer listener.Close()
	go func() {
		if conn, err := listener.Accept(); err == nil {
			conn.Close()
		}
	}()
	port := listener.Addr().(*net.TCPAddr).Port
	probe := fmt.Sprintf(`exec 3<>"/dev/tcp/127.0.0.1/%d"`, port)
	out, err := exec.Command(bashFixture, "-c", probe).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s cannot open /dev/tcp: %w: %s", bashFixture, err, out)
	}
	return nil
}
