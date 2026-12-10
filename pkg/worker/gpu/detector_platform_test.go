package gpu

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// writeFakeCommand installs an executable named name in dir. Tests put dir on
// PATH so the detector's exec.Command lookups resolve to the fixed payload
// instead of the host's tooling or GPU.
func writeFakeCommand(t *testing.T, dir, name, body string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatalf("write fake %s: %v", name, err)
	}
}

// isolatePath points PATH at dir only, so no host tool can satisfy the lookup.
func isolatePath(t *testing.T, dir string) {
	t.Helper()
	t.Setenv("PATH", dir)
}

func TestParseWindowsGPUObject__completeObjectCarriesNameVendorAndDriver(t *testing.T) {
	d := NewDetector()

	info := d.parseWindowsGPUObject(`{"Name":"NVIDIA GeForce RTX 4090","VideoProcessor":"NVIDIA GeForce RTX 4090","DriverVersion":"31.0.15.3623"}`)

	if info.Name != "NVIDIA GeForce RTX 4090" {
		t.Errorf("Name = %q, want NVIDIA GeForce RTX 4090", info.Name)
	}
	if info.Vendor != "NVIDIA" {
		t.Errorf("Vendor = %q, want NVIDIA", info.Vendor)
	}
	if info.DriverVersion != "31.0.15.3623" {
		t.Errorf("DriverVersion = %q, want 31.0.15.3623", info.DriverVersion)
	}
}

func TestParseWindowsGPUObject__fallsBackToVideoProcessorForName(t *testing.T) {
	d := NewDetector()

	info := d.parseWindowsGPUObject(`{"VideoProcessor":"Intel(R) UHD Graphics 770","DriverVersion":"30.0.101.1934"}`)

	if info.Name != "Intel(R) UHD Graphics 770" {
		t.Errorf("Name = %q, want the VideoProcessor fallback", info.Name)
	}
	if info.Vendor != "Intel" {
		t.Errorf("Vendor = %q, want Intel", info.Vendor)
	}
	if info.DriverVersion != "30.0.101.1934" {
		t.Errorf("DriverVersion = %q, want 30.0.101.1934", info.DriverVersion)
	}
}

func TestParseWindowsGPUObject__malformedInputYieldsEmptyNameAndUnknownVendor(t *testing.T) {
	d := NewDetector()

	info := d.parseWindowsGPUObject(`{"Name" "DriverVersion"}`)

	if info.Name != "" {
		t.Errorf("Name = %q, want empty for a malformed object", info.Name)
	}
	if info.DriverVersion != "" {
		t.Errorf("DriverVersion = %q, want empty for a malformed object", info.DriverVersion)
	}
	if info.Vendor != "Unknown" {
		t.Errorf("Vendor = %q, want Unknown", info.Vendor)
	}
}

func TestDetermineVendorFromName__mapsEveryVendorBranchCaseInsensitively(t *testing.T) {
	d := NewDetector()

	cases := []struct {
		name string
		want string
	}{
		{"NVIDIA GeForce RTX 3080", "NVIDIA"},
		{"GeForce GTX 1660", "NVIDIA"},
		{"Quadro RTX 6000", "NVIDIA"},
		{"nvidia tesla t4", "NVIDIA"},
		{"AMD Radeon RX 7900 XTX", "AMD"},
		{"Radeon Pro W6800", "AMD"},
		{"amd instinct mi210", "AMD"},
		{"Intel(R) UHD Graphics 630", "Intel"},
		{"intel arc a770", "Intel"},
		{"Apple M2 Max", "Apple"},
		{"Apple GPU", "Apple"},
		{"m1", "Apple"},
		{"m2 pro", "Apple"},
		{"m3 max", "Apple"},
		{"Microsoft Basic Display Adapter", "Microsoft"},
		{"Some Unknown Graphics Device", "Unknown"},
		{"", "Unknown"},
	}

	for _, tc := range cases {
		if got := d.determineVendorFromName(tc.name); got != tc.want {
			t.Errorf("determineVendorFromName(%q) = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestGetMacOSGPUInfo__parsesChipsetAndVendorFromSystemProfiler(t *testing.T) {
	dir := t.TempDir()
	writeFakeCommand(t, dir, "system_profiler", "#!/bin/sh\n"+
		"printf 'Graphics/Displays:\\n\\n    Apple M2 Max:\\n\\n      Chipset Model: Apple M2 Max\\n      Type: GPU\\n      Vendor: Apple (0x106b)\\n'\n")
	isolatePath(t, dir)

	name, vendor := NewDetector().getMacOSGPUInfo()
	if name != "Apple M2 Max" {
		t.Errorf("name = %q, want Apple M2 Max", name)
	}
	if vendor != "Apple (0x106b)" {
		t.Errorf("vendor = %q, want Apple (0x106b)", vendor)
	}
}

func TestGetMacOSGPUInfo__commandFailureReportsNoDevice(t *testing.T) {
	dir := t.TempDir()
	writeFakeCommand(t, dir, "system_profiler", "#!/bin/sh\nexit 1\n")
	isolatePath(t, dir)

	name, vendor := NewDetector().getMacOSGPUInfo()
	if name != "" || vendor != "" {
		t.Errorf("getMacOSGPUInfo() = (%q, %q), want empty on command failure", name, vendor)
	}
}

func TestDetectMacOS__reportsVideoToolboxDeviceFromProbe(t *testing.T) {
	dir := t.TempDir()
	writeFakeCommand(t, dir, "system_profiler", `#!/bin/sh
printf '      Chipset Model: Apple M1 Pro\n      Vendor: Apple (0x106b)\n'
`)
	isolatePath(t, dir)

	devices := NewDetector().detectMacOS()
	if len(devices) != 1 {
		t.Fatalf("detectMacOS() returned %d devices, want 1", len(devices))
	}
	dev := devices[0]
	if dev.Type != DeviceTypeVideoToolbox {
		t.Errorf("Type = %q, want %q", dev.Type, DeviceTypeVideoToolbox)
	}
	if dev.Path != "VideoToolbox" {
		t.Errorf("Path = %q, want VideoToolbox", dev.Path)
	}
	if dev.Name != "Apple M1 Pro" {
		t.Errorf("Name = %q, want Apple M1 Pro", dev.Name)
	}
	if dev.Vendor != "Apple (0x106b)" {
		t.Errorf("Vendor = %q, want Apple (0x106b)", dev.Vendor)
	}
	if !dev.Accessible {
		t.Error("VideoToolbox device should be reported accessible")
	}
}

func TestDetectMacOS__fallsBackToAppleGPUWhenProbeFails(t *testing.T) {
	dir := t.TempDir()
	writeFakeCommand(t, dir, "system_profiler", "#!/bin/sh\nexit 1\n")
	isolatePath(t, dir)

	devices := NewDetector().detectMacOS()
	if len(devices) != 1 {
		t.Fatalf("detectMacOS() returned %d devices, want 1 fallback device", len(devices))
	}
	dev := devices[0]
	if dev.Type != DeviceTypeVideoToolbox || dev.Name != "Apple GPU" || dev.Vendor != "Apple" || !dev.Accessible {
		t.Errorf("fallback device = %+v, want accessible Apple VideoToolbox GPU", dev)
	}
}

func TestGetWindowsGPUInfo__singleObjectYieldsOneDevice(t *testing.T) {
	dir := t.TempDir()
	writeFakeCommand(t, dir, "powershell", `#!/bin/sh
printf '{"Name":"NVIDIA GeForce RTX 3060","VideoProcessor":"NVIDIA GeForce RTX 3060","DriverVersion":"31.0.15.3699"}'
`)
	isolatePath(t, dir)

	infos := NewDetector().getWindowsGPUInfo()
	if len(infos) != 1 {
		t.Fatalf("getWindowsGPUInfo() returned %d infos, want 1", len(infos))
	}
	if infos[0].Name != "NVIDIA GeForce RTX 3060" {
		t.Errorf("Name = %q, want NVIDIA GeForce RTX 3060", infos[0].Name)
	}
	if infos[0].Vendor != "NVIDIA" {
		t.Errorf("Vendor = %q, want NVIDIA", infos[0].Vendor)
	}
	if infos[0].DriverVersion != "31.0.15.3699" {
		t.Errorf("DriverVersion = %q, want 31.0.15.3699", infos[0].DriverVersion)
	}
}

func TestGetWindowsGPUInfo__arraySplitsMultipleDevices(t *testing.T) {
	dir := t.TempDir()
	writeFakeCommand(t, dir, "powershell", `#!/bin/sh
printf '[{"Name":"Intel(R) UHD Graphics 630","DriverVersion":"27.20.100.9316"},{"Name":"NVIDIA GeForce GTX 1650","DriverVersion":"31.0.15.3699"}]'
`)
	isolatePath(t, dir)

	infos := NewDetector().getWindowsGPUInfo()
	if len(infos) != 2 {
		t.Fatalf("getWindowsGPUInfo() returned %d infos, want 2", len(infos))
	}
	if infos[0].Name != "Intel(R) UHD Graphics 630" || infos[0].Vendor != "Intel" {
		t.Errorf("first info = %+v, want the Intel device", infos[0])
	}
	if infos[1].Name != "NVIDIA GeForce GTX 1650" || infos[1].Vendor != "NVIDIA" {
		t.Errorf("second info = %+v, want the NVIDIA device", infos[1])
	}
}

func TestGetWindowsGPUInfo__emptyOutputYieldsNoDevices(t *testing.T) {
	dir := t.TempDir()
	writeFakeCommand(t, dir, "powershell", "#!/bin/sh\nexit 0\n")
	isolatePath(t, dir)

	if infos := NewDetector().getWindowsGPUInfo(); len(infos) != 0 {
		t.Fatalf("getWindowsGPUInfo() returned %d infos, want 0 for empty output", len(infos))
	}
}

func TestGetWindowsGPUInfo__commandFailureYieldsNoDevices(t *testing.T) {
	dir := t.TempDir()
	writeFakeCommand(t, dir, "powershell", "#!/bin/sh\nexit 1\n")
	isolatePath(t, dir)

	if infos := NewDetector().getWindowsGPUInfo(); len(infos) != 0 {
		t.Fatalf("getWindowsGPUInfo() returned %d infos, want 0 on command failure", len(infos))
	}
}

func TestDetectWindows__mapsGPUInfoToD3D11Devices(t *testing.T) {
	dir := t.TempDir()
	writeFakeCommand(t, dir, "powershell", `#!/bin/sh
printf '{"Name":"AMD Radeon RX 6800","VideoProcessor":"AMD Radeon RX 6800","DriverVersion":"31.0.12027.9001"}'
`)
	isolatePath(t, dir)

	devices := NewDetector().detectWindows()
	if len(devices) != 1 {
		t.Fatalf("detectWindows() returned %d devices, want 1", len(devices))
	}
	dev := devices[0]
	if dev.Type != DeviceTypeD3D11 {
		t.Errorf("Type = %q, want %q", dev.Type, DeviceTypeD3D11)
	}
	if dev.Path != "AMD Radeon RX 6800" || dev.Name != "AMD Radeon RX 6800" {
		t.Errorf("Path/Name = %q/%q, want both AMD Radeon RX 6800", dev.Path, dev.Name)
	}
	if dev.Vendor != "AMD" {
		t.Errorf("Vendor = %q, want AMD", dev.Vendor)
	}
	if dev.DriverVersion != "31.0.12027.9001" {
		t.Errorf("DriverVersion = %q, want 31.0.12027.9001", dev.DriverVersion)
	}
	if !dev.Accessible {
		t.Error("detected Windows device should be reported accessible")
	}
}

func TestDetectWindows__reportsNoDevicesWhenQueryFails(t *testing.T) {
	dir := t.TempDir()
	writeFakeCommand(t, dir, "powershell", "#!/bin/sh\nexit 1\n")
	isolatePath(t, dir)

	if devices := NewDetector().detectWindows(); len(devices) != 0 {
		t.Fatalf("detectWindows() returned %d devices, want 0 on query failure", len(devices))
	}
}

func TestCheckQSVHealth__reportsHealthyWhenProbeSucceeds(t *testing.T) {
	dir := t.TempDir()
	writeFakeCommand(t, dir, "ffmpeg", "#!/bin/sh\nexit 0\n")
	isolatePath(t, dir)

	healthy, errMsg := CheckQSVHealth("/dev/dri/renderD128")
	if !healthy {
		t.Errorf("CheckQSVHealth() = (false, %q), want healthy", errMsg)
	}
	if errMsg != "" {
		t.Errorf("errMsg = %q, want empty for a healthy probe", errMsg)
	}
}

func TestCheckQSVHealth__reportsMissingMediaSDKForMFXFailures(t *testing.T) {
	markers := []string{
		"MFX session: -9",
		"MFX_ERR_DEVICE_FAILED",
		"Device creation failed",
	}

	for _, marker := range markers {
		t.Run(marker, func(t *testing.T) {
			dir := t.TempDir()
			writeFakeCommand(t, dir, "ffmpeg", "#!/bin/sh\necho '"+marker+"' >&2\nexit 1\n")
			isolatePath(t, dir)

			healthy, errMsg := CheckQSVHealth("/dev/dri/renderD128")
			if healthy {
				t.Fatal("CheckQSVHealth() reported healthy for a failed MFX session")
			}
			if !strings.Contains(errMsg, "Intel Media SDK") {
				t.Errorf("errMsg = %q, want the missing Intel Media SDK diagnostic", errMsg)
			}
		})
	}
}

func TestCheckQSVHealth__returnsRawStderrForUnclassifiedFailure(t *testing.T) {
	dir := t.TempDir()
	writeFakeCommand(t, dir, "ffmpeg", "#!/bin/sh\necho 'unexpected ffmpeg failure' >&2\nexit 1\n")
	isolatePath(t, dir)

	healthy, errMsg := CheckQSVHealth("/dev/dri/renderD128")
	if healthy {
		t.Fatal("CheckQSVHealth() reported healthy for a failing probe")
	}
	if !strings.Contains(errMsg, "unexpected ffmpeg failure") {
		t.Errorf("errMsg = %q, want the probe's stderr", errMsg)
	}
}

func TestCheckQSVHealth__failsWhenFFmpegIsMissing(t *testing.T) {
	isolatePath(t, t.TempDir())

	healthy, errMsg := CheckQSVHealth("/dev/dri/renderD128")
	if healthy {
		t.Fatal("CheckQSVHealth() reported healthy without an ffmpeg binary")
	}
	if errMsg != "" {
		t.Errorf("errMsg = %q, want empty when no command ran", errMsg)
	}
}

func TestDetectNVIDIA__reportsSMIDeviceWithoutDeviceNodes(t *testing.T) {
	if matches, _ := filepath.Glob("/dev/nvidia*"); len(matches) > 0 {
		t.Skip("host exposes /dev/nvidia*; the nvidia-smi-only branch needs no device nodes")
	}

	dir := t.TempDir()
	writeFakeCommand(t, dir, "nvidia-smi", `#!/bin/sh
case "$1" in
--query-gpu=name*) printf 'NVIDIA GeForce RTX 4090\n' ;;
--query-gpu=driver_version*) printf '550.54.14\n' ;;
*) exit 1 ;;
esac
`)
	isolatePath(t, dir)

	devices := NewDetector().detectNVIDIA()
	if len(devices) != 1 {
		t.Fatalf("detectNVIDIA() returned %d devices, want 1", len(devices))
	}
	dev := devices[0]
	if dev.Type != DeviceTypeNVENC || dev.Path != "nvidia-smi" {
		t.Errorf("device = %+v, want an NVENC device identified by nvidia-smi", dev)
	}
	if dev.Name != "NVIDIA GeForce RTX 4090" || dev.DriverVersion != "550.54.14" {
		t.Errorf("Name/DriverVersion = %q/%q, want the SMI values", dev.Name, dev.DriverVersion)
	}
	if dev.Vendor != "NVIDIA" || !dev.Accessible {
		t.Errorf("Vendor/Accessible = %q/%v, want NVIDIA/true", dev.Vendor, dev.Accessible)
	}
}

func TestGetDRMDriverVersion__readsDriverNameFromDebugFS(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("debugfs paths are not meaningful on Windows")
	}

	root := t.TempDir()
	nameDir := filepath.Join(root, "kernel/debug/dri/0")
	if err := os.MkdirAll(nameDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nameDir, "name"), []byte("i915 0000:00:02.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	d := NewDetector()
	d.sysfsRoot = root
	if got := d.getDRMDriverVersion("/dev/dri/renderD128"); got != "i915" {
		t.Errorf("getDRMDriverVersion() = %q, want i915", got)
	}
}

func TestGetDRMDriverVersion__returnsEmptyWithoutDebugFS(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("debugfs paths are not meaningful on Windows")
	}

	d := NewDetector()
	d.sysfsRoot = t.TempDir()
	if got := d.getDRMDriverVersion("/dev/dri/renderD128"); got != "" {
		t.Errorf("getDRMDriverVersion() = %q, want empty without debugfs", got)
	}
}
