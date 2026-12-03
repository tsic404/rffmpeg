package capabilities

import (
	"context"
	"log"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/tsic404/rffmpeg/pkg/worker/gpu"
)

const (
	// probeComboTimeout bounds one encoder×node encode attempt (C-144).
	probeComboTimeout = 5 * time.Second
	// probeStageBudget bounds the whole startup encode probe stage (C-144).
	probeStageBudget = 30 * time.Second
)

// EncodeProber runs one encode of encoder on the given node. node is the
// identifier ffmpeg accepts for that encoder's device selection: a device path
// for VAAPI/QSV, a GPU index for NVENC, and "" for encoders that cannot select
// a node. A nil error means ffmpeg exited successfully after encoding at least
// one frame.
type EncodeProber interface {
	ProbeEncode(ctx context.Context, encoderName, node string) error
}

// probeCandidate is one encoder×node combination the startup probe must try.
type probeCandidate struct {
	encoder string
	// node is the identifier passed to ffmpeg's device selection parameter.
	node string
	// path is the reported device path the proof binds to. "" means the
	// encoder's default node, used when ffmpeg cannot select the node.
	path string
}

// encodeProof is the proven set of nodes for one encoder: device paths in
// byte-ascending order, or a single "" entry for a default-node proof.
type encodeProof struct {
	paths []string
}

func (p encodeProof) proven() bool { return len(p.paths) > 0 }

// hardwareEncoderSuffixes mirrors the encoder-name classifier used by the
// ffmpeg probe; duplicated here so the capability filter does not depend on
// the worker package.
var hardwareEncoderSuffixes = []string{
	"_nvenc", "_qsv", "_vaapi", "_amf", "_videotoolbox", "_vulkan",
	"_cuvid", "_vdpau", "_nvdec",
}

// IsHardwareEncoderName reports whether the suffix classifies the name as a
// hardware encoder.
func IsHardwareEncoderName(name string) bool {
	for _, suffix := range hardwareEncoderSuffixes {
		if strings.HasSuffix(name, suffix) {
			return true
		}
	}
	return false
}

// probeCandidates lists the combinations C-143 requires for one encoder. An
// encoder whose device ffmpeg cannot select gets exactly the default-node
// candidate: its proof must come from the same node a job without device
// arguments uses.
func probeCandidates(encoderName string, devices []gpu.Device) []probeCandidate {
	switch {
	case strings.HasSuffix(encoderName, "_vaapi"):
		// VAAPI candidates are every accessible DRM node, render or primary.
		// Vendor, device-type label and QSV health must not exclude a node:
		// whether it can encode is exactly what the probe decides.
		var candidates []probeCandidate
		for _, dev := range devices {
			if dev.Accessible && strings.HasPrefix(dev.Path, "/dev/dri/") {
				candidates = append(candidates, probeCandidate{encoder: encoderName, node: dev.Path, path: dev.Path})
			}
		}
		return candidates
	case strings.HasSuffix(encoderName, "_qsv"):
		// QSV requires the same node to carry a healthy MFX marker (C-77).
		var candidates []probeCandidate
		for _, dev := range devices {
			if dev.Accessible && dev.QSVHealthy && strings.HasPrefix(dev.Path, "/dev/dri/") {
				candidates = append(candidates, probeCandidate{encoder: encoderName, node: dev.Path, path: dev.Path})
			}
		}
		return candidates
	case strings.HasSuffix(encoderName, "_nvenc"):
		// NVENC selects its device by GPU index, so the proof binds the index
		// to the reported /dev/nvidiaN path.
		var candidates []probeCandidate
		for _, dev := range devices {
			index, ok := nvidiaDeviceIndex(dev.Path)
			if dev.Accessible && ok {
				candidates = append(candidates, probeCandidate{encoder: encoderName, node: strconv.Itoa(index), path: dev.Path})
			}
		}
		if len(candidates) > 0 {
			return candidates
		}
		// Hosts whose only NVIDIA evidence is nvidia-smi have no per-device
		// path; the default node is the only candidate.
		for _, dev := range devices {
			if dev.Accessible && dev.Path == "nvidia-smi" {
				return []probeCandidate{{encoder: encoderName, path: ""}}
			}
		}
		return nil
	default:
		// AMF, VideoToolbox, Vulkan and any other hardware encoder cannot name
		// a node here: ffmpeg's default node is the only candidate.
		return []probeCandidate{{encoder: encoderName, path: ""}}
	}
}

// nvidiaDeviceIndex extracts N from "/dev/nvidiaN".
func nvidiaDeviceIndex(path string) (int, bool) {
	if !strings.HasPrefix(path, "/dev/nvidia") {
		return 0, false
	}
	n, err := strconv.Atoi(strings.TrimPrefix(path, "/dev/nvidia"))
	return n, err == nil
}

// probeEncoders runs the C-144 stage over every candidate combination and
// returns the proven node paths per encoder. Failure, timeout and a combination
// the budget never reached are all "no proof"; the stage never blocks
// registration on a single unproven encoder.
func probeEncoders(ctx context.Context, prober EncodeProber, encoders []string, devices []gpu.Device, priority []string) map[string]encodeProof {
	if prober == nil {
		return map[string]encodeProof{}
	}

	rank := make(map[string]int, len(priority))
	for i, name := range priority {
		rank[name] = len(priority) - i
	}

	var candidates []probeCandidate
	seen := make(map[string]bool)
	for _, name := range encoders {
		if !IsHardwareEncoderName(name) {
			continue
		}
		for _, candidate := range probeCandidates(name, devices) {
			key := candidate.encoder + "\x00" + candidate.path + "\x00" + candidate.node
			if seen[key] {
				continue
			}
			seen[key] = true
			candidates = append(candidates, candidate)
		}
	}
	// C-144 ordering: configured priority from high to low, unconfigured last;
	// equal ranks by encoder name, then by device identifier bytes.
	sort.SliceStable(candidates, func(i, j int) bool {
		ri, rj := rank[candidates[i].encoder], rank[candidates[j].encoder]
		if ri != rj {
			return ri > rj
		}
		if candidates[i].encoder != candidates[j].encoder {
			return candidates[i].encoder < candidates[j].encoder
		}
		return candidates[i].node < candidates[j].node
	})

	proven := make(map[string][]string)
	stageCtx, cancel := context.WithTimeout(ctx, probeStageBudget)
	defer cancel()
	stageStart := time.Now()
	log.Printf("[probe] event=stage_start time=%s candidates=%d budget=%s",
		stageStart.UTC().Format(time.RFC3339Nano), len(candidates), probeStageBudget)

	for _, candidate := range candidates {
		device := candidate.path
		if device == "" {
			device = "default"
		}
		if stageCtx.Err() != nil {
			log.Printf("[probe] event=combo_result time=%s encoder=%s device=%s result=not_started",
				time.Now().UTC().Format(time.RFC3339Nano), candidate.encoder, device)
			continue
		}

		comboStart := time.Now()
		log.Printf("[probe] event=combo_start time=%s encoder=%s device=%s",
			comboStart.UTC().Format(time.RFC3339Nano), candidate.encoder, device)
		comboCtx, comboCancelled := context.WithTimeout(stageCtx, probeComboTimeout)
		err := prober.ProbeEncode(comboCtx, candidate.encoder, candidate.node)
		timedOut := comboCtx.Err() == context.DeadlineExceeded || stageCtx.Err() != nil
		comboCancelled()
		waited := time.Since(comboStart)

		outcome := probeResult(err, timedOut)
		log.Printf("[probe] event=combo_result time=%s encoder=%s device=%s result=%s waited=%s",
			time.Now().UTC().Format(time.RFC3339Nano), candidate.encoder, device, outcome, waited)
		if err == nil {
			proven[candidate.encoder] = append(proven[candidate.encoder], candidate.path)
		}
	}

	result := make(map[string]encodeProof, len(proven))
	for encoder, paths := range proven {
		sort.Strings(paths)
		result[encoder] = encodeProof{paths: paths}
	}
	log.Printf("[probe] event=stage_end time=%s duration=%s proven_encoders=%d",
		time.Now().UTC().Format(time.RFC3339Nano), time.Since(stageStart), len(result))
	return result
}

// probeResult classifies one combination's outcome for the C-144 record.
func probeResult(err error, timedOut bool) string {
	switch {
	case err == nil:
		return "passed"
	case timedOut:
		return "timeout"
	default:
		return "failed"
	}
}
