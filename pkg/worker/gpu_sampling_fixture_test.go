package worker

import (
	"os"
	"path/filepath"
	"testing"
)

// installFakeNVIDIASMI puts a deterministic nvidia-smi on PATH. GPU metrics
// sampling used by heartbeat tests then takes the NVIDIA branch instead of
// falling through to the host's Intel/AMD probes. The answer matches the
// query sampleNVIDIAMetrics runs.
func installFakeNVIDIASMI(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\n" +
		"if [ \"$1\" = \"--query-gpu=utilization.gpu,memory.used\" ]; then\n" +
		"  printf '0, 0\\n'\n" +
		"  exit 0\n" +
		"fi\n" +
		"exit 1\n"
	if err := os.WriteFile(filepath.Join(dir, "nvidia-smi"), []byte(script), 0o755); err != nil {
		t.Fatalf("write nvidia-smi stub: %v", err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// installFakeIntelGPUTop puts a deterministic intel_gpu_top on PATH. It keeps
// the metrics fallback after an NVIDIA timeout off the host's amdgpu sysfs.
func installFakeIntelGPUTop(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\n" +
		"printf '%s\\n' '[{\"engines\":{\"Render/3D/0\":{\"busy\":1.0,\"sema\":0,\"wait\":0,\"unit\":\"%\"}}}]'\n"
	if err := os.WriteFile(filepath.Join(dir, "intel_gpu_top"), []byte(script), 0o755); err != nil {
		t.Fatalf("write intel_gpu_top stub: %v", err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}
