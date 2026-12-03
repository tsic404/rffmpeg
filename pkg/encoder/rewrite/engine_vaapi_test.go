package rewrite

import (
	"context"
	"slices"
	"testing"

	"github.com/tsic404/rffmpeg/pkg/encoder"
)

func vaapiCaps() *HardwareCapabilities {
	return &HardwareCapabilities{
		AvailableEncoders: []encoder.EncoderFamily{encoder.EncoderH264VAAPI, encoder.EncoderLibX264},
		HardwareEncoders:  []encoder.EncoderFamily{encoder.EncoderH264VAAPI},
		SoftwareEncoders:  []encoder.EncoderFamily{encoder.EncoderLibX264},
		GPUDevices: []GPUDevice{
			{Type: "vaapi", Path: "/dev/dri/renderD129", Vendor: "AMD", Accessible: true},
			{Type: "qsv", Path: "/dev/dri/renderD128", Vendor: "Intel", Accessible: true},
		},
		ProvenDevicePaths: map[encoder.EncoderFamily][]string{
			encoder.EncoderH264VAAPI: {"/dev/dri/renderD128"},
		},
	}
}

func valueOfArg(args []string, flag string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag {
			return args[i+1]
		}
	}
	return ""
}

func rewriteArgs(t *testing.T, args []string, specified encoder.EncoderFamily) []string {
	t.Helper()
	resp, err := NewEngineCoordinator().Rewrite(context.Background(), &EncoderRewriteRequest{
		OriginalArgs:         args,
		SpecifiedEncoder:     specified,
		HardwareCapabilities: *vaapiCaps(),
	})
	if err != nil {
		t.Fatalf("Rewrite() failed: %v", err)
	}
	return resp.RewrittenArgs
}

// TestRewriteVAAPIInjectsProvenDeviceAndUpload locks the job-side half of the
// fix: an explicit VAAPI encoder gets the proven device and the frame upload
// the encoder needs, in the same shape the working probe uses.
func TestRewriteVAAPIInjectsProvenDeviceAndUpload(t *testing.T) {
	args := rewriteArgs(t, []string{"-i", "in.mp4", "-c:v", "h264_vaapi", "out.mp4"}, encoder.EncoderH264VAAPI)

	if got := valueOfArg(args, "-vaapi_device"); got != "/dev/dri/renderD128" {
		t.Errorf("-vaapi_device = %q, want the proven node", got)
	}
	if got := valueOfArg(args, "-vf"); got != "format=nv12,hwupload" {
		t.Errorf("-vf = %q, want format=nv12,hwupload", got)
	}
	if got := valueOfArg(args, "-pix_fmt"); got != "vaapi" {
		t.Errorf("-pix_fmt = %q, want vaapi", got)
	}
}

// TestRewriteVAAPIExtendsUserFilter keeps C-73: the upload is appended to the
// user's graph instead of replacing it.
func TestRewriteVAAPIExtendsUserFilter(t *testing.T) {
	args := rewriteArgs(t, []string{"-i", "in.mp4", "-vf", "scale=320:240", "-c:v", "h264_vaapi", "out.mp4"}, encoder.EncoderH264VAAPI)

	if got := valueOfArg(args, "-vf"); got != "scale=320:240,format=nv12,hwupload" {
		t.Errorf("-vf = %q, want the user filter extended with the upload", got)
	}
	filters := 0
	for _, arg := range args {
		if arg == "-vf" {
			filters++
		}
	}
	if filters != 1 {
		t.Errorf("rewrite produced %d -vf options, want 1: %v", filters, args)
	}
}

// TestRewriteVAAPIDoesNotDuplicateUpload leaves a user-provided upload alone.
func TestRewriteVAAPIDoesNotDuplicateUpload(t *testing.T) {
	original := "format=nv12,hwupload"
	args := rewriteArgs(t, []string{"-i", "in.mp4", "-vf", original, "-c:v", "h264_vaapi", "out.mp4"}, encoder.EncoderH264VAAPI)
	if got := valueOfArg(args, "-vf"); got != original {
		t.Errorf("-vf = %q, want %q", got, original)
	}
}

// TestRewriteVAAPISkipsUploadForHardwareFrames leaves a hardware-frame decode
// chain untouched: there is nothing to upload.
func TestRewriteVAAPISkipsUploadForHardwareFrames(t *testing.T) {
	args := rewriteArgs(t, []string{
		"-hwaccel", "vaapi", "-hwaccel_output_format", "vaapi",
		"-i", "in.mp4", "-c:v", "h264_vaapi", "out.mp4",
	}, encoder.EncoderH264VAAPI)
	for _, arg := range args {
		if arg == "-vf" {
			t.Fatalf("hardware-frame decode received an upload filter: %v", args)
		}
	}
	if !slices.Contains(args, "vaapi") {
		t.Fatalf("vaapi args were lost: %v", args)
	}
}

// TestRewriteVAAPILeavesComplexFilterGraphAlone keeps a user's complex filter
// graph usable: ffmpeg rejects a job that mixes -filter_complex with a simple
// -vf for the same stream, so the upload must stay inside the graph.
func TestRewriteVAAPILeavesComplexFilterGraphAlone(t *testing.T) {
	const graph = "[0:v]format=nv12,hwupload[v]"
	args := rewriteArgs(t, []string{
		"-i", "in.mp4", "-filter_complex", graph, "-map", "[v]",
		"-c:v", "h264_vaapi", "out.mp4",
	}, encoder.EncoderH264VAAPI)

	for _, arg := range args {
		if arg == "-vf" || arg == "-filter:v" {
			t.Fatalf("complex filter graph received a simple -vf: %v", args)
		}
	}
	if got := valueOfArg(args, "-filter_complex"); got != graph {
		t.Errorf("-filter_complex = %q, want the user graph untouched", got)
	}
}

// TestRewriteVAAPILeavesComplexFilterScriptAlone covers the script file form.
func TestRewriteVAAPILeavesComplexFilterScriptAlone(t *testing.T) {
	args := rewriteArgs(t, []string{
		"-i", "in.mp4", "-filter_complex_script", "graph.txt", "-map", "[v]",
		"-c:v", "h264_vaapi", "out.mp4",
	}, encoder.EncoderH264VAAPI)

	for _, arg := range args {
		if arg == "-vf" || arg == "-filter:v" {
			t.Fatalf("complex filter script received a simple -vf: %v", args)
		}
	}
	if got := valueOfArg(args, "-filter_complex_script"); got != "graph.txt" {
		t.Errorf("-filter_complex_script = %q, want graph.txt", got)
	}
}

// TestRewriteVAAPIExtendsLastSimpleFilter pins the option ffmpeg actually keeps:
// with repeated -vf the last one wins, so the upload belongs there.
func TestRewriteVAAPIExtendsLastSimpleFilter(t *testing.T) {
	args := rewriteArgs(t, []string{
		"-i", "in.mp4", "-vf", "scale=320:240", "-vf", "fps=24",
		"-c:v", "h264_vaapi", "out.mp4",
	}, encoder.EncoderH264VAAPI)

	var vfs []string
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "-vf" {
			vfs = append(vfs, args[i+1])
		}
	}
	if len(vfs) != 2 {
		t.Fatalf("-vf options = %v, want the user's two options kept", vfs)
	}
	if vfs[0] != "scale=320:240" {
		t.Errorf("first -vf = %q, want it untouched", vfs[0])
	}
	if vfs[1] != "fps=24,format=nv12,hwupload" {
		t.Errorf("last -vf = %q, want the upload appended to the option ffmpeg keeps", vfs[1])
	}
}
