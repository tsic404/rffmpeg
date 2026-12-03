// Package capabilities provides hardware capability detection for workers.
package capabilities

import (
	"context"
	"log"

	"github.com/tsic404/rffmpeg/pkg/protocol"
	"github.com/tsic404/rffmpeg/pkg/worker/gpu"
)

// Detector detects worker capabilities including FFmpeg encoders/decoders and GPU devices.
type Detector struct {
	ffmpegProbe  FFmpegProber
	gpuDetector  GPUDetector
	encodeProber EncodeProber
}

// GPUDetector reports the host's GPU devices. The production detector uses the
// real probe; tests substitute a device list to exercise a host that has a
// usable Vulkan device.
type GPUDetector interface {
	DetectGPUDevices() []gpu.Device
}

// FFmpegProber is an interface for probing FFmpeg capabilities.
type FFmpegProber interface {
	Probe(ctx context.Context) (*FFmpegInfo, error)
}

// FFmpegInfo contains FFmpeg probe results.
type FFmpegInfo struct {
	Version  string
	Encoders []CodecInfo
	Decoders []CodecInfo

	// P0/P1 raw text outputs for info flags
	Hwaccels string
	Codecs   string
	Filters  string
	PixFmts  string
	Formats  string
}

// CodecInfo contains codec information.
type CodecInfo struct {
	Name        string
	Description string
	Type        string // "V", "A", "S"
	IsHW        bool
}

// NewDetector creates a new capabilities detector with the real GPU source and
// no encode prober. Without a prober no hardware encoder has a proof, so only
// software encoders are reported; the worker binary wires the prober itself.
func NewDetector(ffmpegProbe FFmpegProber) *Detector {
	return NewDetectorWithGPUProbe(ffmpegProbe, gpu.NewDetector())
}

// NewDetectorWithGPUProbe creates a detector with an explicit GPU source. The
// real detector passes gpu.NewDetector(); a caller that controls the device
// list can exercise the same encoder registration path.
func NewDetectorWithGPUProbe(ffmpegProbe FFmpegProber, gpus GPUDetector) *Detector {
	return NewDetectorWithProbes(ffmpegProbe, gpus, nil)
}

// NewDetectorWithProbes creates a detector with an explicit GPU source and
// encode prober. The prober decides which hardware encoder×node combinations
// are reportable (C-144); a nil prober reports no hardware encoder.
func NewDetectorWithProbes(ffmpegProbe FFmpegProber, gpus GPUDetector, prober EncodeProber) *Detector {
	return &Detector{
		ffmpegProbe:  ffmpegProbe,
		gpuDetector:  gpus,
		encodeProber: prober,
	}
}

// Detect performs full capability detection without configuration overrides.
func (d *Detector) Detect(ctx context.Context) (*protocol.WorkerCapabilities, error) {
	return d.detect(ctx, nil)
}

// DetectWithConfig performs capability detection with configuration overrides.
func (d *Detector) DetectWithConfig(ctx context.Context, cfg *Config) (*protocol.WorkerCapabilities, error) {
	caps, err := d.detect(ctx, cfg)
	if err != nil {
		return nil, err
	}

	if cfg != nil {
		if len(cfg.EncoderPriority) > 0 {
			caps.EncoderPriority = cfg.EncoderPriority
			applyPriority(caps.VideoEncoders, cfg.EncoderPriority)
		}
		if len(cfg.EncoderBlacklist) > 0 {
			caps.EncoderBlacklist = cfg.EncoderBlacklist
			caps.VideoEncoders = filterBlacklisted(caps.VideoEncoders, cfg.EncoderBlacklist)
		}
		if !cfg.AutoDetectGPU {
			if cfg.ManualGPUModel != "" {
				caps.GPUModel = cfg.ManualGPUModel
				caps.GPUDevices = nil
			}
		}
		caps.MaxConcurrent = cfg.MaxConcurrent
	}

	buildLegacyLists(caps)
	if caps.GPUModel == "" && len(caps.GPUDevices) > 0 && caps.GPUDevices[0].Name != "" {
		caps.GPUModel = caps.GPUDevices[0].Name
	}

	return caps, nil
}

// detect runs the probes and applies the C-77/C-81 filter. The startup encode
// probe runs here, before the first registration, so a hardware encoder is
// reported only when a node actually encoded with it (C-144).
func (d *Detector) detect(ctx context.Context, cfg *Config) (*protocol.WorkerCapabilities, error) {
	gpuDevices := d.gpuDetector.DetectGPUDevices()
	log.Printf("Detected %d GPU device(s)", len(gpuDevices))

	caps := &protocol.WorkerCapabilities{}
	var codecs []CodecInfo
	var decoders []CodecInfo

	if d.ffmpegProbe != nil {
		info, err := d.ffmpegProbe.Probe(ctx)
		if err != nil {
			log.Printf("Warning: FFmpeg probe failed: %v", err)
		} else {
			caps.FFmpegVersion = info.Version
			caps.Hwaccels = info.Hwaccels
			caps.Codecs = info.Codecs
			caps.Filters = info.Filters
			caps.PixFmts = info.PixFmts
			caps.Formats = info.Formats
			codecs = info.Encoders
			decoders = info.Decoders
			log.Printf("Detected FFmpeg version: %s", info.Version)
		}
	}

	// C-109: a manual list replaces auto-detected candidates, but its hardware
	// entries still need the same proof before they can be reported (C-81).
	if cfg != nil && !cfg.AutoDetectCodecs {
		codecs = manualEncoderCodecs(cfg.ManualEncoders)
		decoders = manualDecoderCodecs(cfg.ManualDecoders)
		if cfg.ManualFFmpegVersion != "" {
			caps.FFmpegVersion = cfg.ManualFFmpegVersion
		}
	}

	proofs := probeEncoders(ctx, d.encodeProber, hardwareEncoderNames(codecs), gpuDevices, encoderPriority(cfg))
	caps.VideoEncoders = filterProvenEncoders(codecs, proofs)
	caps.VideoDecoders = convertDecoders(decoders)
	caps.GPUDevices = convertGPUDevices(gpuDevices)
	caps.EncoderDevices = provenDevicePaths(proofs)
	log.Printf("Detected %d encoders (%d video), %d decoders (%d video)",
		len(codecs), len(caps.VideoEncoders), len(decoders), len(caps.VideoDecoders))
	return caps, nil
}

// encoderPriority returns the configured priority list, if any.
func encoderPriority(cfg *Config) []string {
	if cfg == nil {
		return nil
	}
	return cfg.EncoderPriority
}

// hardwareEncoderNames returns the unique hardware encoder names among codecs.
func hardwareEncoderNames(codecs []CodecInfo) []string {
	var names []string
	seen := make(map[string]bool)
	for _, codec := range codecs {
		if codec.Type != "V" {
			continue
		}
		if !codec.IsHW && !IsHardwareEncoderName(codec.Name) {
			continue
		}
		if seen[codec.Name] {
			continue
		}
		seen[codec.Name] = true
		names = append(names, codec.Name)
	}
	return names
}

// provenDevicePaths converts internal proofs to the request-side metadata the
// worker keeps for job-time device selection.
func provenDevicePaths(proofs map[string]encodeProof) map[string][]string {
	if len(proofs) == 0 {
		return nil
	}
	paths := make(map[string][]string, len(proofs))
	for encoderName, proof := range proofs {
		paths[encoderName] = proof.paths
	}
	return paths
}

// buildLegacyLists rebuilds the canonical flat encoder/decoder lists from the
// video entries.
func buildLegacyLists(caps *protocol.WorkerCapabilities) {
	caps.Encoders = nil
	caps.Decoders = nil
	caps.HWEncoders = nil
	caps.HWDecoders = nil
	for _, enc := range caps.VideoEncoders {
		caps.Encoders = append(caps.Encoders, enc.Name)
		if enc.IsHW {
			caps.HWEncoders = append(caps.HWEncoders, enc.Name)
		}
	}
	for _, dec := range caps.VideoDecoders {
		caps.Decoders = append(caps.Decoders, dec.Name)
		if dec.IsHW {
			caps.HWDecoders = append(caps.HWDecoders, dec.Name)
		}
	}
}

// Config holds configuration for capability detection.
type Config struct {
	AutoDetectCodecs    bool
	AutoDetectGPU       bool
	MaxConcurrent       int
	EncoderPriority     []string
	EncoderBlacklist    []string
	ManualEncoders      []string
	ManualDecoders      []string
	ManualGPUModel      string
	ManualFFmpegVersion string
}

// filterProvenEncoders keeps every video encoder that is either software or
// hardware with at least one proven node. A hardware encoder without a proof
// is never reported, however many accessible devices exist (C-77).
func filterProvenEncoders(codecs []CodecInfo, proofs map[string]encodeProof) []protocol.EncoderInfo {
	var result []protocol.EncoderInfo
	for _, c := range codecs {
		if c.Type != "V" { // Video only
			continue
		}
		if c.IsHW || IsHardwareEncoderName(c.Name) {
			if !proofs[c.Name].proven() {
				continue
			}
		}
		result = append(result, protocol.EncoderInfo{
			Name:        c.Name,
			Description: c.Description,
			Type:        "video",
			IsHW:        c.IsHW || IsHardwareEncoderName(c.Name),
		})
	}
	return result
}

// manualEncoderCodecs turns a manual encoder list into candidates. Hardware
// names stay candidates: filterProvenEncoders proves or drops them.
func manualEncoderCodecs(names []string) []CodecInfo {
	result := make([]CodecInfo, 0, len(names))
	for _, name := range names {
		result = append(result, CodecInfo{Name: name, Type: "V", IsHW: IsHardwareEncoderName(name)})
	}
	return result
}

// manualDecoderCodecs turns a manual decoder list into candidates.
func manualDecoderCodecs(names []string) []CodecInfo {
	result := make([]CodecInfo, 0, len(names))
	for _, name := range names {
		result = append(result, CodecInfo{Name: name, Type: "V", IsHW: IsHardwareEncoderName(name)})
	}
	return result
}

// convertDecoders converts internal CodecInfo to protocol.DecoderInfo.
func convertDecoders(codecs []CodecInfo) []protocol.DecoderInfo {
	var result []protocol.DecoderInfo
	for _, c := range codecs {
		if c.Type == "V" { // Video only
			result = append(result, protocol.DecoderInfo{
				Name:        c.Name,
				Description: c.Description,
				Type:        "video",
				IsHW:        c.IsHW,
			})
		}
	}
	return result
}

// convertGPUDevices converts gpu.Device to protocol.GPUDeviceInfo.
func convertGPUDevices(devices []gpu.Device) []protocol.GPUDeviceInfo {
	var result []protocol.GPUDeviceInfo
	for _, d := range devices {
		result = append(result, protocol.GPUDeviceInfo{
			Type:          string(d.Type),
			Path:          d.Path,
			Name:          d.Name,
			DriverVersion: d.DriverVersion,
			Vendor:        d.Vendor,
			Accessible:    d.Accessible,
			QSVHealthy:    d.QSVHealthy,
			QSVError:      d.QSVError,
		})
	}
	return result
}

// applyPriority applies user-defined priority to encoders.
func applyPriority(encoders []protocol.EncoderInfo, priority []string) {
	priorityMap := make(map[string]int)
	for i, name := range priority {
		priorityMap[name] = len(priority) - i // Higher index = higher priority
	}
	for i := range encoders {
		if p, ok := priorityMap[encoders[i].Name]; ok {
			encoders[i].Priority = p
		}
	}
}

// filterBlacklisted removes blacklisted encoders.
func filterBlacklisted(encoders []protocol.EncoderInfo, blacklist []string) []protocol.EncoderInfo {
	blacklistSet := make(map[string]bool)
	for _, name := range blacklist {
		blacklistSet[name] = true
	}
	var result []protocol.EncoderInfo
	for _, enc := range encoders {
		if !blacklistSet[enc.Name] {
			result = append(result, enc)
		}
	}
	return result
}
