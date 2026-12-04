package rewrite

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tsic404/rffmpeg/pkg/encoder"
)

// TestRewriteScenarios__produceExpectedEncoderAndArgs tests all 6 rewrite scenarios end-to-end.
func TestRewriteScenarios__produceExpectedEncoderAndArgs(t *testing.T) {
	tests := []struct {
		name             string
		request          *EncoderRewriteRequest
		expectedScenario ScenarioType
		expectedEncoder  encoder.EncoderFamily
		expectError      bool
		validateResult   func(t *testing.T, response *EncoderRewriteResponse)
	}{
		{
			name: "Scenario 1: Unspecified encoder with hardware available",
			request: &EncoderRewriteRequest{
				OriginalArgs: []string{"-i", "input.mp4", "-crf", "23", "output.mp4"},
				HardwareCapabilities: HardwareCapabilities{
					AvailableEncoders: []encoder.EncoderFamily{
						encoder.EncoderH264NVENC,
						encoder.EncoderLibX264,
					},
					HardwareEncoders: []encoder.EncoderFamily{
						encoder.EncoderH264NVENC,
					},
					SupportedCodecs: []encoder.CodecFormat{encoder.CodecH264},
					GPUDevices: []GPUDevice{
						{Type: "nvenc", Vendor: "NVIDIA", Path: "0", Accessible: true},
					},
					EncoderPriority: DefaultEncoderPriority(),
				},
				EncoderParams: map[string]string{"crf": "23"},
				AutoHW:        true,
			},
			expectedScenario: ScenarioUnspecifiedEncoderWithHW,
			expectedEncoder:  encoder.EncoderH264NVENC,
			validateResult: func(t *testing.T, response *EncoderRewriteResponse) {
				// Should have hardware params injected
				if len(response.AuditRecords) == 0 {
					t.Error("expected audit records for hardware injection")
				}
			},
		},
		{
			name: "Scenario 2: Unspecified encoder without hardware",
			request: &EncoderRewriteRequest{
				OriginalArgs: []string{"-i", "input.mp4", "output.mp4"},
				HardwareCapabilities: HardwareCapabilities{
					AvailableEncoders: []encoder.EncoderFamily{
						encoder.EncoderLibX264,
					},
					SoftwareEncoders: []encoder.EncoderFamily{
						encoder.EncoderLibX264,
					},
					SupportedCodecs: []encoder.CodecFormat{encoder.CodecH264},
				},
			},
			expectedScenario: ScenarioUnspecifiedEncoderNoHW,
			expectedEncoder:  encoder.EncoderLibX264,
		},
		{
			name: "Scenario 3: Specified encoder supported",
			request: &EncoderRewriteRequest{
				OriginalArgs:     []string{"-i", "input.mp4", "-c:v", "h264_nvenc", "-cq", "23", "output.mp4"},
				SpecifiedEncoder: encoder.EncoderH264NVENC,
				HardwareCapabilities: HardwareCapabilities{
					AvailableEncoders: []encoder.EncoderFamily{
						encoder.EncoderH264NVENC,
						encoder.EncoderLibX264,
					},
					HardwareEncoders: []encoder.EncoderFamily{
						encoder.EncoderH264NVENC,
					},
					SupportedCodecs: []encoder.CodecFormat{encoder.CodecH264},
				},
				EncoderParams: map[string]string{"cq": "23"},
			},
			expectedScenario: ScenarioSpecifiedEncoderSupported,
			expectedEncoder:  encoder.EncoderH264NVENC,
		},
		{
			name: "Scenario 4: Specified encoder unsupported with hardware alternative",
			request: &EncoderRewriteRequest{
				OriginalArgs:     []string{"-i", "input.mp4", "-c:v", "h264_qsv", "-global_quality", "23", "output.mp4"},
				SpecifiedEncoder: encoder.EncoderH264QSV,
				HardwareCapabilities: HardwareCapabilities{
					AvailableEncoders: []encoder.EncoderFamily{
						encoder.EncoderH264NVENC,
						encoder.EncoderLibX264,
					},
					HardwareEncoders: []encoder.EncoderFamily{
						encoder.EncoderH264NVENC,
					},
					SupportedCodecs: []encoder.CodecFormat{encoder.CodecH264},
					GPUDevices: []GPUDevice{
						{Type: "nvenc", Vendor: "NVIDIA", Path: "0", Accessible: true},
					},
					EncoderPriority: DefaultEncoderPriority(),
				},
				EncoderParams: map[string]string{"global_quality": "23"},
			},
			expectedScenario: ScenarioSpecifiedEncoderUnsupportedWithAlternative,
			expectedEncoder:  encoder.EncoderH264NVENC,
		},
		{
			name: "Scenario 5: Specified encoder unsupported fallback to software",
			request: &EncoderRewriteRequest{
				OriginalArgs:     []string{"-i", "input.mp4", "-c:v", "h264_nvenc", "-cq", "23", "output.mp4"},
				SpecifiedEncoder: encoder.EncoderH264NVENC,
				HardwareCapabilities: HardwareCapabilities{
					AvailableEncoders: []encoder.EncoderFamily{
						encoder.EncoderLibX264,
					},
					SoftwareEncoders: []encoder.EncoderFamily{
						encoder.EncoderLibX264,
					},
					SupportedCodecs: []encoder.CodecFormat{encoder.CodecH264},
				},
				EncoderParams: map[string]string{"cq": "23"},
			},
			expectedScenario: ScenarioSpecifiedEncoderUnsupportedFallbackSoftware,
			expectedEncoder:  encoder.EncoderLibX264,
		},
		{
			name: "Scenario 6: Format not available",
			request: &EncoderRewriteRequest{
				OriginalArgs:     []string{"-i", "input.mp4", "-c:v", "h264_nvenc", "output.mp4"},
				SpecifiedEncoder: encoder.EncoderH264NVENC,
				HardwareCapabilities: HardwareCapabilities{
					AvailableEncoders: []encoder.EncoderFamily{
						encoder.EncoderLibX265,
					},
					SupportedCodecs: []encoder.CodecFormat{encoder.CodecHEVC},
				},
			},
			expectedScenario: ScenarioFormatNotAvailable,
			expectedEncoder:  "",
			expectError:      true,
			validateResult: func(t *testing.T, response *EncoderRewriteResponse) {
				if len(response.Errors) == 0 {
					t.Error("expected error for format not available scenario")
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Create engine with all components
			engine := NewEngineCoordinator()

			// Set request metadata
			tt.request.RequestID = "test-" + tt.name
			tt.request.Timestamp = time.Now()

			// Perform rewrite
			response, err := engine.Rewrite(context.Background(), tt.request)

			if err != nil && !tt.expectError {
				t.Errorf("unexpected error: %v", err)
				return
			}

			if response == nil {
				t.Error("expected non-nil response")
				return
			}

			// Verify scenario
			if response.Scenario != tt.expectedScenario {
				t.Errorf("expected scenario %v, got %v", tt.expectedScenario, response.Scenario)
			}

			// Verify target encoder
			if response.TargetEncoder != tt.expectedEncoder {
				t.Errorf("expected encoder %s, got %s", tt.expectedEncoder, response.TargetEncoder)
			}

			// Run custom validation
			if tt.validateResult != nil {
				tt.validateResult(t, response)
			}

			// Verify audit records exist
			if len(response.AuditRecords) == 0 {
				t.Error("expected audit records to be generated")
			}

			// Verify request ID is preserved
			if response.RequestID != tt.request.RequestID {
				t.Errorf("expected request ID %s, got %s", tt.request.RequestID, response.RequestID)
			}
		})
	}
}

// TestRewrite__completesWithinTenMilliseconds verifies that single rewrite completes within 10ms.
func TestRewrite__completesWithinTenMilliseconds(t *testing.T) {
	engine := NewEngineCoordinator()

	request := &EncoderRewriteRequest{
		OriginalArgs: []string{"-i", "input.mp4", "-crf", "23", "output.mp4"},
		HardwareCapabilities: HardwareCapabilities{
			AvailableEncoders: []encoder.EncoderFamily{
				encoder.EncoderH264NVENC,
				encoder.EncoderLibX264,
			},
			HardwareEncoders: []encoder.EncoderFamily{
				encoder.EncoderH264NVENC,
			},
			SupportedCodecs: []encoder.CodecFormat{encoder.CodecH264},
			EncoderPriority: DefaultEncoderPriority(),
		},
		EncoderParams: map[string]string{"crf": "23"},
		AutoHW:        true,
	}

	// Measure performance over multiple iterations
	iterations := 100
	start := time.Now()

	for i := 0; i < iterations; i++ {
		_, err := engine.Rewrite(context.Background(), request)
		if err != nil {
			t.Errorf("rewrite failed: %v", err)
			return
		}
	}

	totalDuration := time.Since(start)
	avgDuration := totalDuration / time.Duration(iterations)

	t.Logf("Average rewrite time: %v", avgDuration)

	if avgDuration > 10*time.Millisecond {
		t.Errorf("average rewrite time %v exceeds 10ms requirement", avgDuration)
	}
}

// TestCancelledRewriteContext__returnsError tests that context cancellation is handled properly.
func TestCancelledRewriteContext__returnsError(t *testing.T) {
	engine := NewEngineCoordinator()

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // Cancel immediately

	request := &EncoderRewriteRequest{
		OriginalArgs: []string{"-i", "input.mp4", "output.mp4"},
		HardwareCapabilities: HardwareCapabilities{
			AvailableEncoders: []encoder.EncoderFamily{encoder.EncoderLibX264},
		},
	}

	_, err := engine.Rewrite(ctx, request)
	if err == nil {
		t.Error("expected error from cancelled context")
	}
}

// TestConcurrentRewrites__succeedWithoutError tests concurrent rewrite operations.
func TestConcurrentRewrites__succeedWithoutError(t *testing.T) {
	engine := NewEngineCoordinator()

	// Run multiple concurrent rewrites
	done := make(chan bool, 10)

	for i := 0; i < 10; i++ {
		go func(id int) {
			request := &EncoderRewriteRequest{
				OriginalArgs: []string{"-i", "input.mp4", "output.mp4"},
				HardwareCapabilities: HardwareCapabilities{
					AvailableEncoders: []encoder.EncoderFamily{
						encoder.EncoderH264NVENC,
						encoder.EncoderLibX264,
					},
					HardwareEncoders: []encoder.EncoderFamily{
						encoder.EncoderH264NVENC,
					},
					EncoderPriority: DefaultEncoderPriority(),
				},
				RequestID: "concurrent-" + string(rune('0'+id)),
			}

			response, err := engine.Rewrite(context.Background(), request)
			if err != nil {
				t.Errorf("concurrent rewrite %d failed: %v", id, err)
			}
			if response == nil {
				t.Errorf("concurrent rewrite %d returned nil response", id)
			}
			done <- true
		}(i)
	}

	// Wait for all goroutines to complete
	for i := 0; i < 10; i++ {
		<-done
	}
}

// TestQSVRequestOnNVENCHost__translatesAndRewritesToNVENC tests a complex real-world scenario.
func TestQSVRequestOnNVENCHost__translatesAndRewritesToNVENC(t *testing.T) {
	engine := NewEngineCoordinator()

	// Set up a mock translator that returns translated params
	mockTranslator := &mockTranslator{
		translateFunc: func(ctx context.Context, sourceEncoder, targetEncoder encoder.EncoderFamily, params map[string]string) (*TranslationResult, error) {
			// Translate QSV params to NVENC params
			translated := make(map[string]string)
			if v, ok := params["global_quality"]; ok {
				translated["cq"] = v
			}
			if v, ok := params["preset"]; ok {
				translated["preset"] = v // pass through
			}
			return &TranslationResult{
				TargetEncoder:    targetEncoder,
				TranslatedParams: translated,
				AuditRecords:     []AuditRecord{},
			}, nil
		},
	}
	engine.SetTranslator(mockTranslator)

	// Scenario: User requests QSV encoder but only NVENC is available
	// User also has encoder params that need translation
	request := &EncoderRewriteRequest{
		OriginalArgs: []string{
			"-i", "input.mp4",
			"-c:v", "h264_qsv",
			"-global_quality", "23",
			"-look_ahead", "1",
			"-preset", "medium",
			"output.mp4",
		},
		SpecifiedEncoder: encoder.EncoderH264QSV,
		HardwareCapabilities: HardwareCapabilities{
			AvailableEncoders: []encoder.EncoderFamily{
				encoder.EncoderH264NVENC,
				encoder.EncoderLibX264,
			},
			HardwareEncoders: []encoder.EncoderFamily{
				encoder.EncoderH264NVENC,
			},
			SupportedCodecs: []encoder.CodecFormat{encoder.CodecH264},
			GPUDevices: []GPUDevice{
				{Type: "nvenc", Vendor: "NVIDIA", Path: "0", Accessible: true},
			},
			EncoderPriority: DefaultEncoderPriority(),
		},
		EncoderParams: map[string]string{
			"global_quality": "23",
			"look_ahead":     "1",
			"preset":         "medium",
		},
	}

	response, err := engine.Rewrite(context.Background(), request)
	if err != nil {
		t.Errorf("unexpected error: %v", err)
		return
	}

	// Should have switched to NVENC
	if response.TargetEncoder != encoder.EncoderH264NVENC {
		t.Errorf("expected NVENC, got %s", response.TargetEncoder)
	}

	// Should have performed translation
	if !response.TranslationPerformed {
		t.Error("expected translation to be performed")
	}

	// Should have notifications
	if len(response.Notifications) == 0 {
		t.Error("expected notifications about the rewrite")
	}

	// Rewritten args should have NVENC encoder
	foundNVENC := false
	for _, arg := range response.RewrittenArgs {
		if arg == "h264_nvenc" {
			foundNVENC = true
			break
		}
	}
	if !foundNVENC {
		t.Error("expected h264_nvenc in rewritten args")
	}
}

// TestVAAPIAutoHW__filtersTranslatedParamsAndKeepsUnsupported tests that the full Rewrite pipeline correctly
// filters translated params while preserving non-translated params.
// This uses the real TranslatorAdapter (via NewEngineCoordinator).
func TestVAAPIAutoHW__filtersTranslatedParamsAndKeepsUnsupported(t *testing.T) {
	engine := NewEngineCoordinator()

	// Scenario: libx264 -> h264_vaapi with --auto-hw
	// - crf should be translated to quality (filtered from original args)
	// - preset should be preserved (VAAPI doesn't support preset, so it should NOT be filtered)
	request := &EncoderRewriteRequest{
		OriginalArgs: []string{
			"-i", "input.mp4",
			"-c:v", "libx264",
			"-crf", "23",
			"-preset", "medium",
			"output.mp4",
		},
		SpecifiedEncoder: encoder.EncoderLibX264,
		HardwareCapabilities: HardwareCapabilities{
			AvailableEncoders: []encoder.EncoderFamily{
				encoder.EncoderH264VAAPI,
				encoder.EncoderLibX264,
			},
			HardwareEncoders: []encoder.EncoderFamily{
				encoder.EncoderH264VAAPI,
			},
			SoftwareEncoders: []encoder.EncoderFamily{
				encoder.EncoderLibX264,
			},
			SupportedCodecs: []encoder.CodecFormat{encoder.CodecH264},
			GPUDevices: []GPUDevice{
				{Type: "vaapi", Vendor: "AMD", Path: "/dev/dri/renderD128", Accessible: true},
			},
			EncoderPriority: DefaultEncoderPriority(),
		},
		EncoderParams: map[string]string{
			"crf":    "23",
			"preset": "medium",
		},
		AutoHW: true,
	}

	response, err := engine.Rewrite(context.Background(), request)
	if err != nil {
		t.Fatalf("rewrite failed: %v", err)
	}

	// Verify target encoder
	if response.TargetEncoder != encoder.EncoderH264VAAPI {
		t.Errorf("expected VAAPI target, got %s", response.TargetEncoder)
	}

	// Verify translation was performed
	if !response.TranslationPerformed {
		t.Error("expected translation to be performed")
	}

	// Verify -crf is NOT in rewritten args (should be translated to -quality)
	for _, arg := range response.RewrittenArgs {
		if arg == "-crf" || arg == "23" {
			// The value "23" could also appear as the quality value, so only check -crf flag
			if arg == "-crf" {
				t.Errorf("-crf should NOT be in rewritten args, got %v", response.RewrittenArgs)
			}
		}
	}

	// Verify -quality IS in rewritten args
	foundQuality := false
	for _, arg := range response.RewrittenArgs {
		if arg == "-quality" {
			foundQuality = true
			break
		}
	}
	if !foundQuality {
		t.Error("expected -quality in rewritten args")
	}

	// Verify -preset IS preserved (VAAPI doesn't translate preset, so it should remain)
	foundPreset := false
	for _, arg := range response.RewrittenArgs {
		if arg == "-preset" {
			foundPreset = true
			break
		}
	}
	if !foundPreset {
		t.Errorf("expected -preset to be preserved in rewritten args, got %v", response.RewrittenArgs)
	}
}

// TestNVENCAutoHW__filtersAllTranslatedParams tests the filter behavior for NVENC target.
// For NVENC, both crf->cq and preset mapping are supported, so all original
// params should be filtered.
func TestNVENCAutoHW__filtersAllTranslatedParams(t *testing.T) {
	engine := NewEngineCoordinator()

	request := &EncoderRewriteRequest{
		OriginalArgs: []string{
			"-i", "input.mp4",
			"-c:v", "libx264",
			"-crf", "23",
			"-preset", "slow",
			"output.mp4",
		},
		SpecifiedEncoder: encoder.EncoderLibX264,
		HardwareCapabilities: HardwareCapabilities{
			AvailableEncoders: []encoder.EncoderFamily{
				encoder.EncoderH264NVENC,
				encoder.EncoderLibX264,
			},
			HardwareEncoders: []encoder.EncoderFamily{
				encoder.EncoderH264NVENC,
			},
			SoftwareEncoders: []encoder.EncoderFamily{
				encoder.EncoderLibX264,
			},
			SupportedCodecs: []encoder.CodecFormat{encoder.CodecH264},
			GPUDevices: []GPUDevice{
				{Type: "nvenc", Vendor: "NVIDIA", Path: "0", Accessible: true},
			},
			EncoderPriority: DefaultEncoderPriority(),
		},
		EncoderParams: map[string]string{
			"crf":    "23",
			"preset": "slow",
		},
		AutoHW: true,
	}

	response, err := engine.Rewrite(context.Background(), request)
	if err != nil {
		t.Fatalf("rewrite failed: %v", err)
	}

	// Verify target encoder
	if response.TargetEncoder != encoder.EncoderH264NVENC {
		t.Errorf("expected NVENC target, got %s", response.TargetEncoder)
	}

	// Verify -crf is NOT in rewritten args (translated to -cq)
	for _, arg := range response.RewrittenArgs {
		if arg == "-crf" {
			t.Errorf("-crf should NOT be in rewritten args, got %v", response.RewrittenArgs)
		}
	}

	// Verify -cq IS present
	foundCQ := false
	for _, arg := range response.RewrittenArgs {
		if arg == "-cq" {
			foundCQ = true
			break
		}
	}
	if !foundCQ {
		t.Error("expected -cq in rewritten args")
	}

	// Verify libx264 is NOT in the args (replaced by h264_nvenc)
	for _, arg := range response.RewrittenArgs {
		if arg == "libx264" {
			t.Errorf("libx264 should NOT be in rewritten args, got %v", response.RewrittenArgs)
		}
	}

	// Verify h264_nvenc IS present
	foundNVENC := false
	for _, arg := range response.RewrittenArgs {
		if arg == "h264_nvenc" {
			foundNVENC = true
			break
		}
	}
	if !foundNVENC {
		t.Error("expected h264_nvenc in rewritten args")
	}
}

// TestParamFateLine__reportsEachUserParam pins the transparency contract of an
// auto-hw upgrade: the user's encoder parameters are reported in their
// post-translation form, and a parameter the target encoder cannot carry is
// called out instead of vanishing with the encoder change.
func TestParamFateLine__reportsEachUserParam(t *testing.T) {
	tests := []struct {
		name     string
		target   encoder.EncoderFamily
		params   map[string]string
		wantLine string
	}{
		{
			name:     "crf becomes global_quality, preset becomes its TargetUsage",
			target:   encoder.EncoderH264QSV,
			params:   map[string]string{"crf": "23", "preset": "fast"},
			wantLine: "[rffmpeg] h264_qsv params: -crf 23 → -global_quality 23, -preset fast → -preset 6",
		},
		{
			name:     "parameter the target encoder does not support is called out",
			target:   encoder.EncoderH264QSV,
			params:   map[string]string{"crf": "23", "tune": "film"},
			wantLine: "[rffmpeg] h264_qsv params: -crf 23 → -global_quality 23, -tune film (not supported by h264_qsv)",
		},
		{
			name:     "converted value is reported",
			target:   encoder.EncoderH264NVENC,
			params:   map[string]string{"crf": "23", "preset": "slow"},
			wantLine: "[rffmpeg] h264_nvenc params: -crf 23 → -cq 23, -preset slow → -preset p7",
		},
		{
			name:     "vulkan upgrade reports crf as its qp option",
			target:   encoder.EncoderH264Vulkan,
			params:   map[string]string{"crf": "23"},
			wantLine: "[rffmpeg] h264_vulkan params: -crf 23 → -qp 23",
		},
		{
			name:     "vulkan encoder has no preset option",
			target:   encoder.EncoderH264Vulkan,
			params:   map[string]string{"crf": "23", "preset": "fast"},
			wantLine: "[rffmpeg] h264_vulkan params: -crf 23 → -qp 23, -preset fast (not supported by h264_vulkan)",
		},
		{
			name:     "vulkan tune value domain is converted",
			target:   encoder.EncoderH264Vulkan,
			params:   map[string]string{"tune": "film"},
			wantLine: "[rffmpeg] h264_vulkan params: -tune film → -tune hq",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			engine := NewEngineCoordinator()

			response, err := engine.Rewrite(context.Background(), &EncoderRewriteRequest{
				OriginalArgs:     []string{"-i", "input.mp4", "-c:v", "libx264", "output.mp4"},
				SpecifiedEncoder: encoder.EncoderLibX264,
				HardwareCapabilities: HardwareCapabilities{
					AvailableEncoders: []encoder.EncoderFamily{tt.target, encoder.EncoderLibX264},
					HardwareEncoders:  []encoder.EncoderFamily{tt.target},
					SoftwareEncoders:  []encoder.EncoderFamily{encoder.EncoderLibX264},
					SupportedCodecs:   []encoder.CodecFormat{encoder.CodecH264},
					EncoderPriority:   DefaultEncoderPriority(),
				},
				EncoderParams: tt.params,
				AutoHW:        true,
			})
			if err != nil {
				t.Fatalf("rewrite failed: %v", err)
			}

			var messages []string
			for _, n := range response.Notifications {
				messages = append(messages, n.Message)
			}
			if !slices.Contains(messages, tt.wantLine) {
				t.Errorf("missing parameter report %q in notifications %v", tt.wantLine, messages)
			}
		})
	}
}

// TestNoUserParams__noParamFateLine guards the noise budget: a
// rewrite with no user encoder parameters reports only the encoder change.
func TestNoUserParams__noParamFateLine(t *testing.T) {
	engine := NewEngineCoordinator()

	response, err := engine.Rewrite(context.Background(), &EncoderRewriteRequest{
		OriginalArgs:     []string{"-i", "input.mp4", "-c:v", "libx264", "output.mp4"},
		SpecifiedEncoder: encoder.EncoderLibX264,
		HardwareCapabilities: HardwareCapabilities{
			AvailableEncoders: []encoder.EncoderFamily{encoder.EncoderH264QSV, encoder.EncoderLibX264},
			HardwareEncoders:  []encoder.EncoderFamily{encoder.EncoderH264QSV},
			SoftwareEncoders:  []encoder.EncoderFamily{encoder.EncoderLibX264},
			SupportedCodecs:   []encoder.CodecFormat{encoder.CodecH264},
			EncoderPriority:   DefaultEncoderPriority(),
		},
		EncoderParams: map[string]string{},
		AutoHW:        true,
	})
	if err != nil {
		t.Fatalf("rewrite failed: %v", err)
	}

	for _, n := range response.Notifications {
		if strings.Contains(n.Message, " params: ") {
			t.Errorf("unexpected parameter report for an empty parameter set: %q", n.Message)
		}
	}
}
