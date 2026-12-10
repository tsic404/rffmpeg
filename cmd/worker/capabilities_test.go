package main

import (
	"bytes"
	"context"
	"log"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tsic404/rffmpeg/pkg/protocol"
	"github.com/tsic404/rffmpeg/pkg/worker"
	"github.com/tsic404/rffmpeg/pkg/worker/capabilities"
	"github.com/tsic404/rffmpeg/pkg/worker/workerconfig"
)

func captureWorkerLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	buf := &bytes.Buffer{}
	prev := log.Writer()
	log.SetOutput(buf)
	t.Cleanup(func() { log.SetOutput(prev) })
	return buf
}

func TestGetDefaultCapabilities__ReportsOnlyManualSoftwareEncodersWithProof(t *testing.T) {
	cfg := &workerconfig.Config{
		MaxConcurrent:       4,
		EncoderPriority:     []string{"libx264", "libx265"},
		EncoderBlacklist:    []string{"libx265"},
		AutoDetectCodecs:    false,
		AutoDetectGPU:       false,
		ManualEncoders:      []string{"libx264", "h264_nvenc", "libx265"},
		ManualDecoders:      []string{"h264"},
		ManualGPUModel:      "Tesla T4",
		ManualFFmpegVersion: "8.1.2-manual",
	}

	logBuf := captureWorkerLog(t)
	caps := getDefaultCapabilities(cfg)

	if caps.MaxConcurrent != 4 {
		t.Errorf("MaxConcurrent = %d, want 4", caps.MaxConcurrent)
	}
	if want := []string{"libx264", "libx265"}; !slices.Equal(caps.Encoders, want) {
		t.Errorf("Encoders = %v, want %v", caps.Encoders, want)
	}
	if len(caps.HWEncoders) != 0 {
		t.Errorf("HWEncoders = %v, want none without an encode proof", caps.HWEncoders)
	}
	if len(caps.VideoEncoders) != 2 {
		t.Fatalf("VideoEncoders = %v, want the two software encoders", caps.VideoEncoders)
	}
	for _, enc := range caps.VideoEncoders {
		if enc.Type != "video" {
			t.Errorf("VideoEncoders entry %q Type = %q, want video", enc.Name, enc.Type)
		}
		if enc.IsHW {
			t.Errorf("VideoEncoders entry %q IsHW = true, want false", enc.Name)
		}
	}
	if want := []string{"h264"}; !slices.Equal(caps.Decoders, want) {
		t.Errorf("Decoders = %v, want %v", caps.Decoders, want)
	}
	if caps.FFmpegVersion != "8.1.2-manual" {
		t.Errorf("FFmpegVersion = %q, want 8.1.2-manual", caps.FFmpegVersion)
	}
	if caps.GPUModel != "Tesla T4" {
		t.Errorf("GPUModel = %q, want Tesla T4", caps.GPUModel)
	}
	if want := []string{"libx264", "libx265"}; !slices.Equal(caps.EncoderPriority, want) {
		t.Errorf("EncoderPriority = %v, want %v", caps.EncoderPriority, want)
	}
	if want := []string{"libx265"}; !slices.Equal(caps.EncoderBlacklist, want) {
		t.Errorf("EncoderBlacklist = %v, want %v", caps.EncoderBlacklist, want)
	}
	if got := logBuf.String(); !strings.Contains(got, "h264_nvenc") {
		t.Errorf("log = %q, want it to name the unproven hardware encoder h264_nvenc", got)
	}
}

func TestGetDefaultCapabilities__LeavesAutoDetectedFieldsEmptyWhenDetectionEnabled(t *testing.T) {
	cfg := workerconfig.DefaultConfig()
	cfg.EncoderPriority = []string{"libx264"}
	cfg.EncoderBlacklist = []string{"libx265"}

	caps := getDefaultCapabilities(cfg)

	if len(caps.Encoders) != 0 {
		t.Errorf("Encoders = %v, want none when codec detection is enabled", caps.Encoders)
	}
	if len(caps.VideoEncoders) != 0 {
		t.Errorf("VideoEncoders = %v, want none when codec detection is enabled", caps.VideoEncoders)
	}
	if len(caps.Decoders) != 0 {
		t.Errorf("Decoders = %v, want none when codec detection is enabled", caps.Decoders)
	}
	if caps.FFmpegVersion != "" {
		t.Errorf("FFmpegVersion = %q, want empty when codec detection is enabled", caps.FFmpegVersion)
	}
	if caps.GPUModel != "" {
		t.Errorf("GPUModel = %q, want empty when GPU detection is enabled", caps.GPUModel)
	}
	if caps.MaxConcurrent != cfg.MaxConcurrent {
		t.Errorf("MaxConcurrent = %d, want %d", caps.MaxConcurrent, cfg.MaxConcurrent)
	}
	if want := []string{"libx264"}; !slices.Equal(caps.EncoderPriority, want) {
		t.Errorf("EncoderPriority = %v, want %v", caps.EncoderPriority, want)
	}
	if want := []string{"libx265"}; !slices.Equal(caps.EncoderBlacklist, want) {
		t.Errorf("EncoderBlacklist = %v, want %v", caps.EncoderBlacklist, want)
	}
}

func TestDetectCapabilities__UsesManualSoftwareCodecsAndSkipsHardwareProof(t *testing.T) {
	cfg := &workerconfig.Config{
		AutoDetectCodecs:    false,
		AutoDetectGPU:       false,
		MaxConcurrent:       3,
		EncoderPriority:     []string{"libx264", "libx265"},
		ManualEncoders:      []string{"libx264", "libx265"},
		ManualDecoders:      []string{"h264"},
		ManualGPUModel:      "manual-gpu",
		ManualFFmpegVersion: "8.1.2-manual",
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	caps, err := detectCapabilities(ctx, cfg)
	if err != nil {
		t.Fatalf("detectCapabilities: %v", err)
	}

	if want := []string{"libx264", "libx265"}; !slices.Equal(caps.Encoders, want) {
		t.Errorf("Encoders = %v, want %v", caps.Encoders, want)
	}
	if len(caps.HWEncoders) != 0 {
		t.Errorf("HWEncoders = %v, want none for software-only manual lists", caps.HWEncoders)
	}
	if len(caps.VideoEncoders) != 2 {
		t.Fatalf("VideoEncoders = %v, want the two manual encoders", caps.VideoEncoders)
	}
	if caps.VideoEncoders[0].Name != "libx264" || caps.VideoEncoders[1].Name != "libx265" {
		t.Errorf("VideoEncoders = %v, want libx264 then libx265", caps.VideoEncoders)
	}
	for _, enc := range caps.VideoEncoders {
		if enc.IsHW {
			t.Errorf("VideoEncoders entry %q IsHW = true, want false", enc.Name)
		}
	}
	if want := []string{"h264"}; !slices.Equal(caps.Decoders, want) {
		t.Errorf("Decoders = %v, want %v", caps.Decoders, want)
	}
	if len(caps.VideoDecoders) != 1 || caps.VideoDecoders[0].Name != "h264" {
		t.Errorf("VideoDecoders = %v, want [h264]", caps.VideoDecoders)
	}
	if caps.FFmpegVersion != "8.1.2-manual" {
		t.Errorf("FFmpegVersion = %q, want the manual override 8.1.2-manual", caps.FFmpegVersion)
	}
	if caps.GPUModel != "manual-gpu" {
		t.Errorf("GPUModel = %q, want manual-gpu", caps.GPUModel)
	}
	if len(caps.GPUDevices) != 0 {
		t.Errorf("GPUDevices = %v, want none when GPU detection is disabled", caps.GPUDevices)
	}
	if caps.MaxConcurrent != 3 {
		t.Errorf("MaxConcurrent = %d, want 3", caps.MaxConcurrent)
	}
	if want := []string{"libx264", "libx265"}; !slices.Equal(caps.EncoderPriority, want) {
		t.Errorf("EncoderPriority = %v, want %v", caps.EncoderPriority, want)
	}
}

func TestLogCapabilities__NamesEncoderCountsHwMarkersAndSettings(t *testing.T) {
	caps := &protocol.WorkerCapabilities{
		FFmpegVersion: "8.1.2",
		MaxConcurrent: 2,
		VideoEncoders: []protocol.EncoderInfo{
			{Name: "libx264", Type: "video"},
			{Name: "h264_nvenc", Type: "video", IsHW: true},
		},
		HWEncoders: []string{"h264_nvenc"},
		VideoDecoders: []protocol.DecoderInfo{
			{Name: "h264", Type: "video"},
		},
		GPUDevices: []protocol.GPUDeviceInfo{
			{Type: "cuda", Name: "Tesla T4", Accessible: true},
			{Type: "cuda", Name: "Locked", Accessible: false},
		},
		EncoderPriority:  []string{"libx264"},
		EncoderBlacklist: []string{"libx265"},
	}

	buf := captureWorkerLog(t)
	logCapabilities(caps)
	got := buf.String()

	for _, want := range []string{
		"Worker capabilities:",
		"FFmpeg version: 8.1.2",
		"Max concurrent: 2",
		"Video encoders: 2 (1 HW)",
		"- libx264",
		"- h264_nvenc [HW]",
		"Video decoders: 1 (0 HW)",
		"GPU devices: 2",
		"- cuda: Tesla T4",
		"- cuda: Locked (not accessible)",
		"Encoder priority: [libx264]",
		"Encoder blacklist: [libx265]",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("log = %q, want it to contain %q", got, want)
		}
	}
}

func TestGetEnv__ReturnsFallbackWhenUnsetAndValueWhenSet(t *testing.T) {
	const key = "RFFMPEG_TEST_GETENV_KEY"

	t.Run("unset", func(t *testing.T) {
		t.Setenv(key, "")
		if got := getEnv(key, "fallback"); got != "fallback" {
			t.Fatalf("getEnv(%q) = %q, want fallback", key, got)
		}
	})

	t.Run("set", func(t *testing.T) {
		t.Setenv(key, "value")
		if got := getEnv(key, "fallback"); got != "value" {
			t.Fatalf("getEnv(%q) = %q, want value", key, got)
		}
	})
}

func TestFFmpegProbeAdapterProbe__ReportsRealVersionAndCodecLists(t *testing.T) {
	probe := worker.NewFFmpegProbe("")
	if err := probe.ValidatePath(); err != nil {
		t.Skipf("ffmpeg not available: %v", err)
	}
	adapter := &ffmpegProbeAdapter{probe: probe}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	info, err := adapter.Probe(ctx)
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}

	if info.Version == "" {
		t.Fatal("Version = empty, want the probed ffmpeg version")
	}
	if !strings.Contains(info.Version, ".") {
		t.Errorf("Version = %q, want a dotted version string", info.Version)
	}
	if info.Codecs == "" {
		t.Error("Codecs = empty, want the raw ffmpeg -codecs output")
	}
	if info.Filters == "" {
		t.Error("Filters = empty, want the raw ffmpeg -filters output")
	}
	if info.Formats == "" {
		t.Error("Formats = empty, want the raw ffmpeg -formats output")
	}

	var libx264 *capabilities.CodecInfo
	for i := range info.Encoders {
		if info.Encoders[i].Name == "libx264" {
			libx264 = &info.Encoders[i]
			break
		}
	}
	if libx264 == nil {
		t.Fatalf("Encoders = %d entries, want a libx264 entry", len(info.Encoders))
	}
	if libx264.Type != "V" {
		t.Errorf("libx264 Type = %q, want V", libx264.Type)
	}
	if libx264.IsHW {
		t.Error("libx264 IsHW = true, want false")
	}
}

func TestFFmpegProbeAdapterProbe__ReturnsErrorWhenFfmpegMissing(t *testing.T) {
	adapter := &ffmpegProbeAdapter{probe: worker.NewFFmpegProbe(filepath.Join(t.TempDir(), "no-ffmpeg"))}

	info, err := adapter.Probe(context.Background())
	if err == nil {
		t.Fatal("Probe = nil error, want a missing-ffmpeg error")
	}
	if info != nil {
		t.Fatalf("Probe info = %+v, want nil on error", info)
	}
	if !strings.Contains(err.Error(), "ffmpeg executable not found") {
		t.Fatalf("error = %q, want it to name the missing ffmpeg executable", err)
	}
}

func TestFFmpegProbeAdapterProbeEncode__ReturnsErrorWhenFfmpegMissing(t *testing.T) {
	adapter := &ffmpegProbeAdapter{probe: worker.NewFFmpegProbe(filepath.Join(t.TempDir(), "no-ffmpeg"))}

	if err := adapter.ProbeEncode(context.Background(), "libx264", ""); err == nil {
		t.Fatal("ProbeEncode = nil error, want the missing-ffmpeg error")
	}
}
