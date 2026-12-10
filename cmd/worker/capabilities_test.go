package main

import (
	"bytes"
	"context"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tsic404/rffmpeg/pkg/protocol"
	"github.com/tsic404/rffmpeg/pkg/worker"
	"github.com/tsic404/rffmpeg/pkg/worker/capabilities"
	"github.com/tsic404/rffmpeg/pkg/worker/gpu"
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

// ffmpegStubScript is a canned ffmpeg. The probe parses these exact shapes, so
// the values the tests assert can only have come from the stub.
const ffmpegStubScript = `#!/bin/sh
case "$1" in
-version)
	echo "ffmpeg version 8.1.2-stub Copyright (c) 2000-2026 the FFmpeg developers"
	;;
-encoders)
	printf '%s\n' \
		"Encoders:" \
		" V..... = Video" \
		" A..... = Audio" \
		" ------" \
		" V....D libx264              libx264 H.264 / AVC / MPEG-4 AVC (codec h264)" \
		" A....D aac                  AAC (Advanced Audio Coding)"
	;;
-decoders)
	printf '%s\n' \
		"Decoders:" \
		" V..... = Video" \
		" ------" \
		" V....D h264                 H.264 / AVC / MPEG-4 AVC (codec h264)"
	;;
-hwaccels)
	printf 'Hardware acceleration methods:\ncuda\nvaapi\n'
	;;
*)
	printf 'stub output for %s\n' "$1"
	;;
esac
`

// installFFmpegStub writes the ffmpeg stub into a fresh temp dir and prepends
// that dir to PATH, so the probe resolves the stub instead of a real binary.
func installFFmpegStub(t *testing.T, script string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ffmpeg"), []byte(script), 0o755); err != nil {
		t.Fatalf("write ffmpeg stub: %v", err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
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

	installFFmpegStub(t, ffmpegStubScript)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	caps, err := detectCapabilities(ctx, cfg, stubGPUDetector{})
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

// stubGPUDetector reports a fixed device list. detectCapabilities tests must
// not probe the host's device nodes, so they inject this source instead of the
// production one.
type stubGPUDetector struct{ devices []gpu.Device }

func (s stubGPUDetector) DetectGPUDevices() []gpu.Device { return s.devices }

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

// TestFFmpegProbeAdapterProbe__ReportsStubVersionAndCodecLists pins the probe's
// parsing against a PATH ffmpeg stub: the version and codec lists the probe
// reports are the stub's, so the unit run needs no real ffmpeg.
func TestFFmpegProbeAdapterProbe__ReportsStubVersionAndCodecLists(t *testing.T) {
	installFFmpegStub(t, ffmpegStubScript)
	adapter := &ffmpegProbeAdapter{probe: worker.NewFFmpegProbe("")}

	info, err := adapter.Probe(context.Background())
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}

	if info.Version != "8.1.2-stub" {
		t.Errorf("Version = %q, want the stub's 8.1.2-stub", info.Version)
	}
	for _, raw := range []struct{ name, got string }{
		{"Hwaccels", info.Hwaccels},
		{"Codecs", info.Codecs},
		{"Filters", info.Filters},
		{"PixFmts", info.PixFmts},
		{"Formats", info.Formats},
	} {
		if raw.got == "" {
			t.Errorf("%s = empty, want the stub's raw output", raw.name)
		}
	}

	var libx264 *capabilities.CodecInfo
	for i := range info.Encoders {
		if info.Encoders[i].Name == "libx264" {
			libx264 = &info.Encoders[i]
			break
		}
	}
	if libx264 == nil {
		t.Fatalf("Encoders = %d entries, want the stub's libx264 entry", len(info.Encoders))
	}
	if libx264.Type != "V" {
		t.Errorf("libx264 Type = %q, want V", libx264.Type)
	}
	if libx264.IsHW {
		t.Error("libx264 IsHW = true, want false")
	}

	var h264 *capabilities.CodecInfo
	for i := range info.Decoders {
		if info.Decoders[i].Name == "h264" {
			h264 = &info.Decoders[i]
			break
		}
	}
	if h264 == nil {
		t.Fatalf("Decoders = %d entries, want the stub's h264 entry", len(info.Decoders))
	}
	if h264.Type != "V" {
		t.Errorf("h264 Type = %q, want V", h264.Type)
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
