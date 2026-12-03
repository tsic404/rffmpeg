package worker

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// probeArgs runs ProbeEncode against a stand-in ffmpeg that records its argv
// and prints progress lines, then returns the recorded arguments.
func probeArgs(t *testing.T, encoderName, node, progress string) ([]string, error) {
	t.Helper()
	dir := t.TempDir()
	argsFile := filepath.Join(dir, "args")
	body := "printf '%s\\n' \"$@\" > " + shellSingleQuote(argsFile) +
		"\nprintf '" + progress + "\\n'\nexit 0\n"
	script := writeFixture(t, dir, "probe-ffmpeg", body)
	err := NewFFmpegProbe(script).ProbeEncode(context.Background(), encoderName, node)
	raw, readErr := os.ReadFile(argsFile)
	if readErr != nil {
		t.Fatalf("probe did not run: %v", readErr)
	}
	return strings.Split(strings.TrimSpace(string(raw)), "\n"), err
}

func indexOfArg(args []string, want string) int {
	for i, arg := range args {
		if arg == want {
			return i
		}
	}
	return -1
}

func valueOfArg(args []string, flag string) string {
	if i := indexOfArg(args, flag); i >= 0 && i+1 < len(args) {
		return args[i+1]
	}
	return ""
}

// TestProbeEncodeVAAPIUploadsSoftwareFrames locks the fixed VAAPI probe: a
// device parameter alone cannot convert software frames, so the probe must
// upload them. Without this a node that can encode fails the probe.
func TestProbeEncodeVAAPIUploadsSoftwareFrames(t *testing.T) {
	args, err := probeArgs(t, "h264_vaapi", "/dev/dri/renderD128", "frame=1")
	if err != nil {
		t.Fatalf("ProbeEncode() = %v, want success", err)
	}
	if got := valueOfArg(args, "-vaapi_device"); got != "/dev/dri/renderD128" {
		t.Errorf("-vaapi_device = %q, want the node", got)
	}
	if indexOfArg(args, "-vaapi_device") > indexOfArg(args, "-i") {
		t.Errorf("-vaapi_device must precede the input: %v", args)
	}
	filter := valueOfArg(args, "-vf")
	if filter != "format=nv12,hwupload" {
		t.Errorf("-vf = %q, want format=nv12,hwupload", filter)
	}
	if indexOfArg(args, "-c:v") > indexOfArg(args, "-vf") {
		t.Errorf("filter must be an output option after the encoder: %v", args)
	}
}

// TestProbeEncodeNVENCGPUIsEncoderOption locks the fixed NVENC probe: ffmpeg
// rejects -gpu before the input as a decoding option; it belongs after -c:v.
func TestProbeEncodeNVENCGPUIsEncoderOption(t *testing.T) {
	args, err := probeArgs(t, "h264_nvenc", "1", "frame=1")
	if err != nil {
		t.Fatalf("ProbeEncode() = %v, want success", err)
	}
	cv := indexOfArg(args, "-c:v")
	gpu := indexOfArg(args, "-gpu")
	input := indexOfArg(args, "-i")
	if gpu < 0 {
		t.Fatalf("-gpu missing: %v", args)
	}
	if gpu < cv {
		t.Errorf("-gpu at %d must follow -c:v at %d: %v", gpu, cv, args)
	}
	if gpu < input {
		t.Errorf("-gpu must not sit before the input: %v", args)
	}
	if got := valueOfArg(args, "-gpu"); got != "1" {
		t.Errorf("-gpu = %q, want the GPU index", got)
	}
}

// TestProbeEncodeRequiresAFrame: a successful exit without an encoded frame is
// not proof.
func TestProbeEncodeRequiresAFrame(t *testing.T) {
	if _, err := probeArgs(t, "h264_vaapi", "/dev/dri/renderD128", "frame=0"); err == nil {
		t.Fatal("ProbeEncode() accepted an encode that produced no frame")
	}
}
