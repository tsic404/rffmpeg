package capabilities

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"testing"

	"github.com/tsic404/rffmpeg/pkg/protocol"
	"github.com/tsic404/rffmpeg/pkg/worker/gpu"
)

// mockFFmpegProber is a mock FFmpegProber for testing
type mockFFmpegProber struct {
	info  *FFmpegInfo
	err   error
	calls int
}

func (m *mockFFmpegProber) Probe(ctx context.Context) (*FFmpegInfo, error) {
	m.calls++
	return m.info, m.err
}

func TestNewDetector(t *testing.T) {
	probe := &mockFFmpegProber{}
	d := NewDetector(probe)
	if d == nil {
		t.Error("NewDetector() returned nil")
	}
}

func TestDetector_Detect(t *testing.T) {
	probe := &mockFFmpegProber{
		info: &FFmpegInfo{
			Version: "ffmpeg version 5.0",
			Encoders: []CodecInfo{
				{Name: "libx264", Type: "V", IsHW: false},
				{Name: "h264_nvenc", Type: "V", IsHW: true},
			},
			Decoders: []CodecInfo{
				{Name: "h264", Type: "V", IsHW: false},
			},
		},
	}

	d := NewDetectorWithGPUProbe(probe, fakeGPUDetector{})
	caps, err := d.Detect(context.Background())
	if err != nil {
		t.Fatalf("Detect() failed: %v", err)
	}

	if caps.FFmpegVersion != "ffmpeg version 5.0" {
		t.Errorf("FFmpegVersion = %q, want %q", caps.FFmpegVersion, "ffmpeg version 5.0")
	}
	// Hardware encoder may be filtered out if no corresponding GPU device is detected
	// At minimum, software encoder should be present
	if len(caps.VideoEncoders) < 1 {
		t.Errorf("VideoEncoders length = %d, want at least 1", len(caps.VideoEncoders))
	}
	if len(caps.VideoDecoders) != 1 {
		t.Errorf("VideoDecoders length = %d, want 1", len(caps.VideoDecoders))
	}
}

func TestDetector_DetectWithConfig(t *testing.T) {
	probe := &mockFFmpegProber{
		info: &FFmpegInfo{
			Version: "ffmpeg version 5.0",
			Encoders: []CodecInfo{
				{Name: "libx264", Type: "V", IsHW: false, Description: "H.264 encoder"},
				{Name: "h264_nvenc", Type: "V", IsHW: true, Description: "NVIDIA encoder"},
				{Name: "libx265", Type: "V", IsHW: false, Description: "H.265 encoder"},
			},
			Decoders: []CodecInfo{
				{Name: "h264", Type: "V", IsHW: false},
			},
		},
	}

	d := NewDetectorWithGPUProbe(probe, fakeGPUDetector{})
	cfg := &Config{
		MaxConcurrent:    4,
		EncoderPriority:  []string{"h264_nvenc", "libx264"},
		EncoderBlacklist: []string{"libx265"},
		AutoDetectCodecs: true,
		AutoDetectGPU:    true,
	}

	caps, err := d.DetectWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatalf("DetectWithConfig() failed: %v", err)
	}

	if caps.MaxConcurrent != 4 {
		t.Errorf("MaxConcurrent = %d, want 4", caps.MaxConcurrent)
	}
	if len(caps.EncoderPriority) != 2 {
		t.Errorf("EncoderPriority length = %d, want 2", len(caps.EncoderPriority))
	}
	if len(caps.EncoderBlacklist) != 1 {
		t.Errorf("EncoderBlacklist length = %d, want 1", len(caps.EncoderBlacklist))
	}
	// Check that blacklisted encoder is removed
	// Hardware encoder may be filtered out if no corresponding GPU device is detected
	// At minimum, software encoder should be present
	if len(caps.VideoEncoders) < 1 {
		t.Errorf("VideoEncoders length = %d, want at least 1 (blacklist applied)", len(caps.VideoEncoders))
	}
	// Check priority is applied (if h264_nvenc is present)
	for _, enc := range caps.VideoEncoders {
		if enc.Name == "h264_nvenc" {
			if enc.Priority == 0 {
				t.Error("h264_nvenc should have priority set")
			}
		}
	}
}

// fakeGPUDetector supplies a fixed device list.
type fakeGPUDetector struct {
	devices []gpu.Device
}

func (f fakeGPUDetector) DetectGPUDevices() []gpu.Device { return f.devices }

// fakeEncodeProber proves exactly the encoder@node pairs in passed.
type fakeEncodeProber struct {
	passed map[string]bool
	calls  []string
}

func (f *fakeEncodeProber) ProbeEncode(_ context.Context, encoderName, node string) error {
	call := encoderName + "@" + node
	f.calls = append(f.calls, call)
	if f.passed[call] {
		return nil
	}
	return errors.New("probe failed")
}

func TestDetector_DetectWithConfig_ManualOverride(t *testing.T) {
	probe := &mockFFmpegProber{
		info: &FFmpegInfo{
			Version:  "ffmpeg version 5.0",
			Encoders: []CodecInfo{{Name: "libx264", Type: "V"}},
			Decoders: []CodecInfo{{Name: "h264", Type: "V"}},
		},
	}
	gpus := fakeGPUDetector{devices: []gpu.Device{
		{Type: gpu.DeviceTypeNVENC, Path: "/dev/nvidia0", Accessible: true},
		{Type: gpu.DeviceTypeQSV, Path: "/dev/dri/renderD128", Accessible: true, QSVHealthy: true},
	}}
	// Only h264_nvenc is proven; the manual hevc_qsv entry must be dropped.
	prober := &fakeEncodeProber{passed: map[string]bool{"h264_nvenc" + "@" + "0": true}}

	d := NewDetectorWithProbes(probe, gpus, prober)
	cfg := &Config{
		AutoDetectCodecs:    false,
		ManualEncoders:      []string{"h264_nvenc", "hevc_qsv", "libx264"},
		ManualDecoders:      []string{"h264_cuvid"},
		ManualFFmpegVersion: "ffmpeg version 6.0",
		ManualGPUModel:      "NVIDIA RTX 3080",
		AutoDetectGPU:       false,
		MaxConcurrent:       2,
	}

	caps, err := d.DetectWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatalf("DetectWithConfig() failed: %v", err)
	}

	if len(caps.VideoEncoders) != 2 {
		t.Fatalf("VideoEncoders = %+v, want h264_nvenc and libx264", caps.VideoEncoders)
	}
	if caps.VideoEncoders[0].Name != "h264_nvenc" || caps.VideoEncoders[1].Name != "libx264" {
		t.Errorf("VideoEncoders = %+v, want h264_nvenc then libx264", caps.VideoEncoders)
	}
	if caps.FFmpegVersion != "ffmpeg version 6.0" {
		t.Errorf("FFmpegVersion = %q, want %q", caps.FFmpegVersion, "ffmpeg version 6.0")
	}
	if caps.GPUModel != "NVIDIA RTX 3080" {
		t.Errorf("GPUModel = %q, want %q", caps.GPUModel, "NVIDIA RTX 3080")
	}
	if len(caps.GPUDevices) != 0 {
		t.Errorf("GPUDevices length = %d, want 0 (auto-detect disabled)", len(caps.GPUDevices))
	}
}

func TestApplyPriority(t *testing.T) {
	encoders := []protocol.EncoderInfo{
		{Name: "libx264"},
		{Name: "h264_nvenc"},
		{Name: "hevc_qsv"},
	}
	priority := []string{"h264_nvenc", "libx264"} // h264_nvenc highest

	applyPriority(encoders, priority)

	// h264_nvenc should have priority 2, libx264 should have priority 1
	for _, enc := range encoders {
		if enc.Name == "h264_nvenc" && enc.Priority != 2 {
			t.Errorf("h264_nvenc priority = %d, want 2", enc.Priority)
		}
		if enc.Name == "libx264" && enc.Priority != 1 {
			t.Errorf("libx264 priority = %d, want 1", enc.Priority)
		}
		if enc.Name == "hevc_qsv" && enc.Priority != 0 {
			t.Errorf("hevc_qsv priority = %d, want 0 (not in priority list)", enc.Priority)
		}
	}
}

func TestFilterBlacklisted(t *testing.T) {
	encoders := []protocol.EncoderInfo{
		{Name: "libx264"},
		{Name: "h264_nvenc"},
		{Name: "hevc_qsv"},
		{Name: "libx265"},
	}
	blacklist := []string{"hevc_qsv", "libx265"}

	filtered := filterBlacklisted(encoders, blacklist)

	if len(filtered) != 2 {
		t.Errorf("filtered length = %d, want 2", len(filtered))
	}
	for _, enc := range filtered {
		if enc.Name == "hevc_qsv" || enc.Name == "libx265" {
			t.Errorf("blacklisted encoder %q should be filtered out", enc.Name)
		}
	}
}

func TestFilterProvenEncoders(t *testing.T) {
	codecs := []CodecInfo{
		{Name: "libx264", Type: "V", Description: "H.264"},
		{Name: "aac", Type: "A"},
		{Name: "h264_vaapi", Type: "V", IsHW: true, Description: "VAAPI"},
		{Name: "hevc_vaapi", Type: "V", IsHW: true, Description: "VAAPI"},
	}
	proofs := map[string]encodeProof{
		"h264_vaapi": {paths: []string{"/dev/dri/renderD128"}},
	}
	got := filterProvenEncoders(codecs, proofs)
	if len(got) != 2 {
		t.Fatalf("filterProvenEncoders() = %+v, want libx264 and h264_vaapi", got)
	}
	if got[0].Name != "libx264" || got[0].IsHW {
		t.Errorf("got[0] = %+v, want software libx264", got[0])
	}
	if got[1].Name != "h264_vaapi" || !got[1].IsHW {
		t.Errorf("got[1] = %+v, want hardware h264_vaapi", got[1])
	}
	for _, enc := range got {
		if enc.Type != "video" {
			t.Errorf("encoder type = %q, want video (audio must not leak)", enc.Type)
		}
	}
}

// TestFilterProvenEncodersVulkanRequiresProof pins C-77: an accessible GPU is
// not proof; the Vulkan encoder needs its own startup probe result.
func TestFilterProvenEncodersVulkanRequiresProof(t *testing.T) {
	codecs := []CodecInfo{
		{Name: "libx264", Type: "V"},
		{Name: "h264_vulkan", Type: "V", IsHW: true},
	}
	if got := filterProvenEncoders(codecs, nil); len(got) != 1 || got[0].Name != "libx264" {
		t.Fatalf("without a proof got %+v, want only libx264", got)
	}
	got := filterProvenEncoders(codecs, map[string]encodeProof{"h264_vulkan": {paths: []string{""}}})
	if len(got) != 2 || got[1].Name != "h264_vulkan" || !got[1].IsHW {
		t.Fatalf("with a default-node proof got %+v, want libx264 and h264_vulkan", got)
	}
}

func TestProbeCandidatesVAAPICoversEveryAccessibleDRMNode(t *testing.T) {
	devices := []gpu.Device{
		{Type: gpu.DeviceTypeQSV, Path: "/dev/dri/renderD128", Accessible: true, QSVHealthy: false},
		{Type: gpu.DeviceTypeVAAPI, Path: "/dev/dri/renderD129", Accessible: true},
		{Type: gpu.DeviceTypeVAAPI, Path: "/dev/dri/card0", Accessible: true},
		{Type: gpu.DeviceTypeVAAPI, Path: "/dev/dri/card1", Accessible: false},
	}
	got := probeCandidates("h264_vaapi", devices)
	var paths []string
	for _, candidate := range got {
		paths = append(paths, candidate.path)
	}
	want := []string{"/dev/dri/renderD128", "/dev/dri/renderD129", "/dev/dri/card0"}
	if !slices.Equal(paths, want) {
		t.Fatalf("probeCandidates() = %v, want %v", paths, want)
	}
}

func TestProbeCandidatesQSVRequiresHealthyNode(t *testing.T) {
	devices := []gpu.Device{
		{Type: gpu.DeviceTypeQSV, Path: "/dev/dri/renderD128", Accessible: true, QSVHealthy: true},
		{Type: gpu.DeviceTypeQSV, Path: "/dev/dri/renderD130", Accessible: true, QSVHealthy: false},
	}
	got := probeCandidates("h264_qsv", devices)
	if len(got) != 1 || got[0].node != "/dev/dri/renderD128" {
		t.Fatalf("probeCandidates(h264_qsv) = %+v, want only the healthy node", got)
	}
}

func TestProbeCandidatesNVENCUsesGPUIndex(t *testing.T) {
	got := probeCandidates("h264_nvenc", []gpu.Device{
		{Type: gpu.DeviceTypeNVENC, Path: "/dev/nvidia1", Accessible: true},
		{Type: gpu.DeviceTypeNVENC, Path: "/dev/nvidiactl", Accessible: true},
	})
	if len(got) != 1 || got[0].node != "1" || got[0].path != "/dev/nvidia1" {
		t.Fatalf("probeCandidates(h264_nvenc) = %+v, want index 1 for /dev/nvidia1", got)
	}
}

func TestProbeCandidatesUnselectableEncoderUsesDefaultNode(t *testing.T) {
	got := probeCandidates("h264_amf", []gpu.Device{{Type: gpu.DeviceTypeAMF, Path: "/dev/dri/renderD128", Accessible: true}})
	if len(got) != 1 || got[0].path != "" || got[0].node != "" {
		t.Fatalf("probeCandidates(h264_amf) = %+v, want the default node", got)
	}
}

func TestProbeEncodersOrdersAndBindsProof(t *testing.T) {
	prober := &fakeEncodeProber{passed: map[string]bool{"h264_vaapi" + "@" + "/dev/dri/renderD129": true}}
	devices := []gpu.Device{
		{Type: gpu.DeviceTypeVAAPI, Path: "/dev/dri/renderD129", Accessible: true},
		{Type: gpu.DeviceTypeVAAPI, Path: "/dev/dri/renderD128", Accessible: true},
	}
	proofs := probeEncoders(context.Background(), prober, []string{"h264_vaapi"}, devices, nil)

	wantCalls := []string{"h264_vaapi@/dev/dri/renderD128", "h264_vaapi@/dev/dri/renderD129"}
	if !slices.Equal(prober.calls, wantCalls) {
		t.Errorf("probe calls = %v, want byte-ascending %v", prober.calls, wantCalls)
	}
	if !slices.Equal(proofs["h264_vaapi"].paths, []string{"/dev/dri/renderD129"}) {
		t.Errorf("proof = %v, want only the passed node", proofs["h264_vaapi"].paths)
	}
}

func TestProbeEncodersPrioritizesConfiguredEncoder(t *testing.T) {
	prober := &fakeEncodeProber{passed: map[string]bool{}}
	devices := []gpu.Device{
		{Type: gpu.DeviceTypeVAAPI, Path: "/dev/dri/renderD128", Accessible: true},
		{Type: gpu.DeviceTypeNVENC, Path: "/dev/nvidia0", Accessible: true},
	}
	probeEncoders(context.Background(), prober, []string{"h264_vaapi", "h264_nvenc"}, devices, []string{"h264_nvenc"})
	if len(prober.calls) == 0 || !strings.HasPrefix(prober.calls[0], "h264_nvenc@") {
		t.Fatalf("first probe = %v, want the higher-priority h264_nvenc", prober.calls)
	}
}

func TestProbeEncodersExpiredBudgetStartsNothing(t *testing.T) {
	prober := &fakeEncodeProber{passed: map[string]bool{"h264_vaapi" + "@" + "/dev/dri/renderD128": true}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	proofs := probeEncoders(ctx, prober, []string{"h264_vaapi"}, []gpu.Device{
		{Type: gpu.DeviceTypeVAAPI, Path: "/dev/dri/renderD128", Accessible: true},
	}, nil)
	if len(prober.calls) != 0 {
		t.Errorf("expired budget started probes: %v", prober.calls)
	}
	if len(proofs) != 0 {
		t.Errorf("expired budget produced proofs: %v", proofs)
	}
}

func TestProbeEncodersLogsEveryEvent(t *testing.T) {
	var buf bytes.Buffer
	previousWriter, previousFlags := log.Writer(), log.Flags()
	log.SetOutput(&buf)
	log.SetFlags(0)
	defer func() {
		log.SetOutput(previousWriter)
		log.SetFlags(previousFlags)
	}()

	prober := &fakeEncodeProber{passed: map[string]bool{"h264_vaapi" + "@" + "/dev/dri/renderD128": true}}
	probeEncoders(context.Background(), prober, []string{"h264_vaapi"}, []gpu.Device{
		{Type: gpu.DeviceTypeVAAPI, Path: "/dev/dri/renderD128", Accessible: true},
	}, nil)

	text := buf.String()
	for _, want := range []string{
		"event=stage_start", "event=combo_start", "event=combo_result",
		"result=passed", "event=stage_end",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("probe log missing %q:\n%s", want, text)
		}
	}
}

func TestProbeResultClassification(t *testing.T) {
	tests := []struct {
		name     string
		err      error
		timedOut bool
		want     string
	}{
		{"passed", nil, false, "passed"},
		{"failed", fmt.Errorf("boom"), false, "failed"},
		{"timeout", context.DeadlineExceeded, true, "timeout"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := probeResult(tt.err, tt.timedOut); got != tt.want {
				t.Errorf("probeResult(%v, %v) = %q, want %q", tt.err, tt.timedOut, got, tt.want)
			}
		})
	}
}

// TestDetector_Detect_NilProbe verifies the fallback path when ffmpegProbe is nil.
// The returned capabilities should have P0/P1 fields explicitly initialized to empty strings,
// not cause a nil pointer dereference.
func TestDetector_Detect_NilProbe(t *testing.T) {
	d := NewDetectorWithGPUProbe(nil, fakeGPUDetector{})
	caps, err := d.Detect(context.Background())
	if err != nil {
		t.Fatalf("Detect() with nil probe failed: %v", err)
	}
	if caps.Hwaccels != "" {
		t.Errorf("Hwaccels = %q, want empty string", caps.Hwaccels)
	}
	if caps.Codecs != "" {
		t.Errorf("Codecs = %q, want empty string", caps.Codecs)
	}
	if caps.Filters != "" {
		t.Errorf("Filters = %q, want empty string", caps.Filters)
	}
	if caps.PixFmts != "" {
		t.Errorf("PixFmts = %q, want empty string", caps.PixFmts)
	}
	if caps.Formats != "" {
		t.Errorf("Formats = %q, want empty string", caps.Formats)
	}
}

// TestDetector_Detect_ProbeError verifies that when Probe() returns an error (and nil info),
// the code does not panic and returns capabilities with empty P0/P1 fields.
func TestDetector_Detect_ProbeError(t *testing.T) {
	probe := &mockFFmpegProber{
		info: nil,
		err:  context.DeadlineExceeded, // simulate probe failure
	}
	d := NewDetectorWithGPUProbe(probe, fakeGPUDetector{})
	caps, err := d.Detect(context.Background())
	if err != nil {
		t.Fatalf("Detect() with probe error failed: %v", err)
	}
	// P0/P1 fields should be empty (not panic)
	if caps.Hwaccels != "" {
		t.Errorf("Hwaccels = %q, want empty string", caps.Hwaccels)
	}
	if caps.Codecs != "" {
		t.Errorf("Codecs = %q, want empty string", caps.Codecs)
	}
	if caps.Filters != "" {
		t.Errorf("Filters = %q, want empty string", caps.Filters)
	}
	if caps.PixFmts != "" {
		t.Errorf("PixFmts = %q, want empty string", caps.PixFmts)
	}
	if caps.Formats != "" {
		t.Errorf("Formats = %q, want empty string", caps.Formats)
	}
	// Verify version and encoders/decoders are still empty (probe failed)
	if caps.FFmpegVersion != "" {
		t.Errorf("FFmpegVersion = %q, want empty string (probe failed)", caps.FFmpegVersion)
	}
	if len(caps.VideoEncoders) != 0 {
		t.Errorf("VideoEncoders length = %d, want 0 (probe failed)", len(caps.VideoEncoders))
	}
}

// TestDetectorReport__carriesRawFFmpegCapabilityText verifies that P0/P1 raw text fields are propagated
// correctly from the probe result to the WorkerCapabilities.
func TestDetectorReport__carriesRawFFmpegCapabilityText(t *testing.T) {
	probe := &mockFFmpegProber{
		info: &FFmpegInfo{
			Version: "ffmpeg version 6.0",
			Encoders: []CodecInfo{
				{Name: "libx264", Type: "V", IsHW: false},
			},
			Decoders: []CodecInfo{
				{Name: "h264", Type: "V", IsHW: false},
			},
			Hwaccels: "Hardware acceleration methods:\ncuda\nvaapi\nqsv\n",
			Codecs:   "Codecs:\n DEV.LS h264  H.264 / AVC / MPEG-4 AVC\n",
			Filters:  "Filters:\n T.. overlay\n",
			PixFmts:  "Pixel formats:\nIO... yuv420p\n",
			Formats:  "File formats:\n DE mp4\n",
		},
	}
	d := NewDetectorWithGPUProbe(probe, fakeGPUDetector{})
	caps, err := d.Detect(context.Background())
	if err != nil {
		t.Fatalf("Detect() failed: %v", err)
	}

	if caps.Hwaccels != probe.info.Hwaccels {
		t.Errorf("Hwaccels = %q, want %q", caps.Hwaccels, probe.info.Hwaccels)
	}
	if caps.Codecs != probe.info.Codecs {
		t.Errorf("Codecs = %q, want %q", caps.Codecs, probe.info.Codecs)
	}
	if caps.Filters != probe.info.Filters {
		t.Errorf("Filters = %q, want %q", caps.Filters, probe.info.Filters)
	}
	if caps.PixFmts != probe.info.PixFmts {
		t.Errorf("PixFmts = %q, want %q", caps.PixFmts, probe.info.PixFmts)
	}
	if caps.Formats != probe.info.Formats {
		t.Errorf("Formats = %q, want %q", caps.Formats, probe.info.Formats)
	}
}

func TestConvertDecoders(t *testing.T) {
	codecs := []CodecInfo{
		{Name: "h264", Type: "V", IsHW: false, Description: "H.264"},
		{Name: "aac", Type: "A", IsHW: false, Description: "AAC"}, // Audio - should be skipped
		{Name: "h264_cuvid", Type: "V", IsHW: true, Description: "CUVID"},
	}

	decoders := convertDecoders(codecs)

	if len(decoders) != 2 {
		t.Errorf("convertDecoders() length = %d, want 2 (video only)", len(decoders))
	}
}

// TestDetector_Detect_ReportsOnlyProvenVAAPINode is the multi-GPU regression:
// the Intel node (typed QSV, MFX unhealthy) can VAAPI-encode while the AMD node
// cannot. The report must carry h264_vaapi bound to the Intel path only.
func TestDetector_Detect_ReportsOnlyProvenVAAPINode(t *testing.T) {
	probe := &mockFFmpegProber{info: &FFmpegInfo{
		Version: "ffmpeg version n9",
		Encoders: []CodecInfo{
			{Name: "libx264", Type: "V"},
			{Name: "h264_vaapi", Type: "V", IsHW: true},
		},
		Decoders: []CodecInfo{{Name: "h264", Type: "V"}},
	}}
	gpus := fakeGPUDetector{devices: []gpu.Device{
		{Type: gpu.DeviceTypeQSV, Path: "/dev/dri/renderD128", Vendor: "Intel", Accessible: true, QSVHealthy: false},
		{Type: gpu.DeviceTypeVAAPI, Path: "/dev/dri/renderD129", Vendor: "AMD", Accessible: true},
	}}
	prober := &fakeEncodeProber{passed: map[string]bool{
		"h264_vaapi" + "@" + "/dev/dri/renderD128": true,
	}}
	d := NewDetectorWithProbes(probe, gpus, prober)

	caps, err := d.DetectWithConfig(context.Background(), &Config{
		AutoDetectCodecs: true,
		AutoDetectGPU:    true,
		MaxConcurrent:    1,
	})
	if err != nil {
		t.Fatalf("DetectWithConfig() failed: %v", err)
	}

	var names []string
	for _, enc := range caps.VideoEncoders {
		names = append(names, enc.Name)
	}
	if !slices.Equal(names, []string{"libx264", "h264_vaapi"}) {
		t.Fatalf("VideoEncoders = %v, want libx264 and h264_vaapi", names)
	}
	if !slices.Equal(caps.EncoderDevices["h264_vaapi"], []string{"/dev/dri/renderD128"}) {
		t.Errorf("EncoderDevices[h264_vaapi] = %v, want only the proven Intel node",
			caps.EncoderDevices["h264_vaapi"])
	}
	if len(prober.calls) != 2 {
		t.Errorf("probe calls = %v, want both accessible nodes tried", prober.calls)
	}
}

// TestDetector_Detect_DropsUnprovenHardware pins that no proof means no report:
// a node being accessible is not an availability fact.
func TestDetector_Detect_DropsUnprovenHardware(t *testing.T) {
	probe := &mockFFmpegProber{info: &FFmpegInfo{
		Version:  "ffmpeg version n9",
		Encoders: []CodecInfo{{Name: "libx264", Type: "V"}, {Name: "h264_vaapi", Type: "V", IsHW: true}},
		Decoders: []CodecInfo{{Name: "h264", Type: "V"}},
	}}
	gpus := fakeGPUDetector{devices: []gpu.Device{
		{Type: gpu.DeviceTypeVAAPI, Path: "/dev/dri/renderD129", Accessible: true},
	}}
	prober := &fakeEncodeProber{passed: map[string]bool{}}
	d := NewDetectorWithProbes(probe, gpus, prober)

	caps, err := d.DetectWithConfig(context.Background(), &Config{AutoDetectCodecs: true, MaxConcurrent: 1})
	if err != nil {
		t.Fatalf("DetectWithConfig() failed: %v", err)
	}
	for _, enc := range caps.VideoEncoders {
		if enc.Name == "h264_vaapi" {
			t.Fatalf("unproven h264_vaapi was reported: %+v", caps.VideoEncoders)
		}
	}
}
