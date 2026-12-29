package workerconfig

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestDefaultConfig(t *testing.T) {
	config := DefaultConfig()

	if config.ServerURL == "" {
		t.Error("DefaultConfig() ServerURL should not be empty")
	}
	if config.FFmpegPath == "" {
		t.Error("DefaultConfig() FFmpegPath should not be empty")
	}
	if config.Timeout == 0 {
		t.Error("DefaultConfig() Timeout should not be zero")
	}
	if config.IdleTimeout == 0 {
		t.Error("DefaultConfig() IdleTimeout should not be zero")
	}
	if config.HeartbeatInterval == 0 {
		t.Error("DefaultConfig() HeartbeatInterval should not be zero")
	}
	if config.PollInterval == 0 {
		t.Error("DefaultConfig() PollInterval should not be zero")
	}
	if config.StreamingCancelPollInterval <= 0 {
		t.Error("DefaultConfig() StreamingCancelPollInterval should be positive")
	}
	if config.MaxConcurrent <= 0 {
		t.Error("DefaultConfig() MaxConcurrent should be positive")
	}
	if !config.AutoDetectGPU {
		t.Error("DefaultConfig() AutoDetectGPU should be true")
	}
	if !config.AutoDetectCodecs {
		t.Error("DefaultConfig() AutoDetectCodecs should be true")
	}
}

func TestDefaultCacheDirFor(t *testing.T) {
	errUserCacheDir := func() (string, error) { return "", errors.New("no cache dir") }

	// Ownership checks need a home owned by the simulated uid and a home
	// owned by someone else. Use the real uid as the simulated identity;
	// when running as root, simulate a non-root uid so the non-root branch is
	// exercised and chown the owned home accordingly.
	simUID := os.Getuid()
	if simUID == 0 {
		simUID = 1000
	}
	ownedHome := t.TempDir()
	if os.Getuid() == 0 {
		if err := os.Chown(ownedHome, simUID, simUID); err != nil {
			t.Skipf("cannot create home owned by simulated uid: %v", err)
		}
	}
	// "/" is root-owned, so it is foreign to any non-root uid.
	foreignHome := "/"

	tests := []struct {
		name           string
		euid           int
		uid            int
		userCacheDirFn func() (string, error)
		xdgCacheHome   string
		homeDir        string
		tempDir        string
		want           string
	}{
		{
			name:    "root uses FHS path",
			euid:    0,
			uid:     0,
			tempDir: "/tmp",
			want:    RootCacheDir,
		},
		{
			name:           "non-root with owned HOME",
			euid:           simUID,
			uid:            simUID,
			userCacheDirFn: func() (string, error) { return filepath.Join(ownedHome, ".cache"), nil },
			homeDir:        ownedHome,
			tempDir:        "/tmp",
			want:           filepath.Join(ownedHome, ".cache", "rffmpeg"),
		},
		{
			name:           "HOME owned by another user falls back",
			euid:           simUID,
			uid:            simUID,
			userCacheDirFn: func() (string, error) { return "/home/other/.cache", nil },
			homeDir:        foreignHome,
			tempDir:        "/tmp",
			want:           FallbackCacheDir("/tmp", simUID),
		},
		{
			name:           "explicit XDG cache home bypasses HOME ownership",
			euid:           simUID,
			uid:            simUID,
			userCacheDirFn: func() (string, error) { return "/tmp/xdgcache", nil },
			xdgCacheHome:   "/tmp/xdgcache",
			homeDir:        foreignHome,
			tempDir:        "/tmp",
			want:           "/tmp/xdgcache/rffmpeg",
		},
		{
			name:           "non-root fallback is uid-scoped",
			euid:           1000,
			uid:            1000,
			userCacheDirFn: errUserCacheDir,
			tempDir:        "/tmp",
			want:           "/tmp/rffmpeg-1000",
		},
		{
			name:           "different uid scopes fallback",
			euid:           1001,
			uid:            1001,
			userCacheDirFn: errUserCacheDir,
			tempDir:        "/tmp",
			want:           "/tmp/rffmpeg-1001",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := defaultCacheDirFor(tt.euid, tt.uid, tt.userCacheDirFn, tt.xdgCacheHome, tt.homeDir, tt.tempDir)
			if got != tt.want {
				t.Errorf("defaultCacheDirFor(%d, %d, ...) = %q, want %q", tt.euid, tt.uid, got, tt.want)
			}
		})
	}
}

func TestDefaultConfigCacheDir(t *testing.T) {
	if got := DefaultConfig().CacheDir; got != DefaultCacheDir() {
		t.Errorf("DefaultConfig().CacheDir = %q, want DefaultCacheDir() = %q", got, DefaultCacheDir())
	}
}

func TestDefaultTempDirFor(t *testing.T) {
	okCacheDir := func() (string, error) { return "/home/u/.cache", nil }
	failCacheDir := func() (string, error) { return "", errors.New("no cache dir") }

	tests := []struct {
		name           string
		euid           int
		uid            int
		userCacheDirFn func() (string, error)
		tempDir        string
		workerID       string
		want           string
	}{
		{
			name:           "non-root user cache dir",
			euid:           1000,
			uid:            1000,
			userCacheDirFn: okCacheDir,
			tempDir:        "/tmp",
			workerID:       "abc-123",
			want:           "/home/u/.cache/rffmpeg-worker/abc-123",
		},
		{
			name:           "non-root user cache dir failure falls back to tmp",
			euid:           1000,
			uid:            1000,
			userCacheDirFn: failCacheDir,
			tempDir:        "/tmp",
			workerID:       "abc-123",
			want:           "/tmp/rffmpeg-worker-1000/abc-123",
		},
		{
			name:           "root uses FHS primary path",
			euid:           0,
			uid:            0,
			userCacheDirFn: okCacheDir,
			tempDir:        "/tmp",
			workerID:       "w",
			want:           filepath.Join(RootTempDirBase, "w"),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := defaultTempDirFor(tt.euid, tt.uid, tt.userCacheDirFn, tt.tempDir, tt.workerID)
			if got != tt.want {
				t.Errorf("defaultTempDirFor(%d, %d, fn, %q, %q) = %q, want %q", tt.euid, tt.uid, tt.tempDir, tt.workerID, got, tt.want)
			}
		})
	}
}

func TestLoadFromFile(t *testing.T) {
	// Create a temporary config file
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "worker.json")

	configContent := `{
		"server_url": "http://example.com:8080/api/v1",
		"worker_id": "test-worker-123",
		"name": "test-worker",
		"input_auth_header": "Bearer file-token",
		"ffmpeg_path": "/usr/bin/ffmpeg",
		"timeout": "1h",
		"max_concurrent": 4,
		"auto_detect_gpu": false,
		"encoder_priority": ["h264_nvenc", "libx264"],
		"encoder_blacklist": ["libx265"]
	}`

	if err := os.WriteFile(configPath, []byte(configContent), 0644); err != nil {
		t.Fatalf("Failed to write config file: %v", err)
	}

	config, err := LoadFromFile(configPath)
	if err != nil {
		t.Fatalf("LoadFromFile() failed: %v", err)
	}

	if config.ServerURL != "http://example.com:8080/api/v1" {
		t.Errorf("ServerURL = %q, want %q", config.ServerURL, "http://example.com:8080/api/v1")
	}
	if config.WorkerID != "test-worker-123" {
		t.Errorf("WorkerID = %q, want %q", config.WorkerID, "test-worker-123")
	}
	if config.Name != "test-worker" {
		t.Errorf("Name = %q, want %q", config.Name, "test-worker")
	}
	if config.InputAuthHeader != "Bearer file-token" {
		t.Errorf("InputAuthHeader = %q, want %q", config.InputAuthHeader, "Bearer file-token")
	}
	if config.MaxConcurrent != 4 {
		t.Errorf("MaxConcurrent = %d, want 4", config.MaxConcurrent)
	}
	if config.AutoDetectGPU {
		t.Error("AutoDetectGPU should be false")
	}
	if len(config.EncoderPriority) != 2 {
		t.Errorf("EncoderPriority length = %d, want 2", len(config.EncoderPriority))
	}
	if len(config.EncoderBlacklist) != 1 {
		t.Errorf("EncoderBlacklist length = %d, want 1", len(config.EncoderBlacklist))
	}
}

func TestLoadFromFile_NotFound(t *testing.T) {
	_, err := LoadFromFile("/nonexistent/config.json")
	if err == nil {
		t.Error("LoadFromFile() should return error for nonexistent file")
	}
}

func TestLoadFromFile_InvalidJSON(t *testing.T) {
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "invalid.json")

	if err := os.WriteFile(configPath, []byte("not valid json"), 0644); err != nil {
		t.Fatalf("Failed to write config file: %v", err)
	}

	_, err := LoadFromFile(configPath)
	if err == nil {
		t.Error("LoadFromFile() should return error for invalid JSON")
	}
}

func TestLoadFromEnv(t *testing.T) {
	// Set environment variables
	os.Setenv("RFFMPEG_SERVER_URL", "http://env-test:8080/api/v1")
	os.Setenv("RFFMPEG_WORKER_ID", "env-worker-id")
	os.Setenv("RFFMPEG_WORKER_NAME", "env-worker-name")
	os.Setenv("RFFMPEG_MAX_CONCURRENT", "8")
	os.Setenv("RFFMPEG_SHARED_FS_ROOTS", "/data/media, /mnt/nfs")
	os.Setenv("RFFMPEG_AUTO_DETECT_GPU", "false")
	defer func() {
		os.Unsetenv("RFFMPEG_SERVER_URL")
		os.Unsetenv("RFFMPEG_WORKER_ID")
		os.Unsetenv("RFFMPEG_WORKER_NAME")
		os.Unsetenv("RFFMPEG_MAX_CONCURRENT")
		os.Unsetenv("RFFMPEG_SHARED_FS_ROOTS")
		os.Unsetenv("RFFMPEG_AUTO_DETECT_GPU")
	}()

	config := LoadFromEnv()

	if config.ServerURL != "http://env-test:8080/api/v1" {
		t.Errorf("ServerURL = %q, want %q", config.ServerURL, "http://env-test:8080/api/v1")
	}
	if config.WorkerID != "env-worker-id" {
		t.Errorf("WorkerID = %q, want %q", config.WorkerID, "env-worker-id")
	}
	if config.Name != "env-worker-name" {
		t.Errorf("Name = %q, want %q", config.Name, "env-worker-name")
	}
	if config.MaxConcurrent != 8 {
		t.Errorf("MaxConcurrent = %d, want 8", config.MaxConcurrent)
	}
	if config.SharedFSRoots != "/data/media, /mnt/nfs" {
		t.Errorf("SharedFSRoots = %q, want %q", config.SharedFSRoots, "/data/media, /mnt/nfs")
	}
	if config.AutoDetectGPU {
		t.Error("AutoDetectGPU should be false")
	}
}

func TestMerge(t *testing.T) {
	fileConfig := &Config{
		ServerURL:       "http://file:8080/api/v1",
		WorkerID:        "file-worker-id",
		MaxConcurrent:   2,
		AutoDetectGPU:   true,
		EncoderPriority: []string{"h264_nvenc", "libx264"},
		SharedFSRoots:   "/data/media",
	}

	envConfig := &Config{
		ServerURL:     "http://env:8080/api/v1",
		WorkerID:      "env-worker-id",
		MaxConcurrent: 4,
		AutoDetectGPU: false,
		SharedFSRoots: "/mnt/nfs",
		setKeys: map[string]bool{
			envServerURL:     true,
			envWorkerID:      true,
			envMaxConcurrent: true,
			envAutoDetectGPU: true,
			envSharedFSRoots: true,
		},
	}

	merged := Merge(fileConfig, envConfig)

	// Env should override file
	if merged.ServerURL != "http://env:8080/api/v1" {
		t.Errorf("ServerURL = %q, want %q", merged.ServerURL, "http://env:8080/api/v1")
	}
	if merged.WorkerID != "env-worker-id" {
		t.Errorf("WorkerID = %q, want %q", merged.WorkerID, "env-worker-id")
	}
	if merged.MaxConcurrent != 4 {
		t.Errorf("MaxConcurrent = %d, want 4", merged.MaxConcurrent)
	}
	if merged.AutoDetectGPU {
		t.Error("AutoDetectGPU should be false (env override)")
	}
	if merged.SharedFSRoots != "/mnt/nfs" {
		t.Errorf("SharedFSRoots = %q, want %q (env override)", merged.SharedFSRoots, "/mnt/nfs")
	}
	// File values should be preserved if not overridden
	if len(merged.EncoderPriority) != 2 {
		t.Errorf("EncoderPriority length = %d, want 2", len(merged.EncoderPriority))
	}
}

// TestInputAuthHeaderEnvAndMerge locks the input_auth_header plumbing: the env
// var is read verbatim (no format validation), recorded as an explicit
// override, and Merge applies env-over-file precedence while preserving a file
// value when the env var is unset.
func TestInputAuthHeaderEnvAndMerge(t *testing.T) {
	os.Setenv("RFFMPEG_INPUT_AUTH_HEADER", "Bearer env-token")
	defer os.Unsetenv("RFFMPEG_INPUT_AUTH_HEADER")

	envCfg := LoadFromEnv()
	if envCfg.InputAuthHeader != "Bearer env-token" {
		t.Errorf("InputAuthHeader = %q, want %q", envCfg.InputAuthHeader, "Bearer env-token")
	}
	if !envCfg.setKeys[envInputAuthHeader] {
		t.Error("RFFMPEG_INPUT_AUTH_HEADER should be recorded as an explicit override")
	}

	fileCfg := &Config{InputAuthHeader: "Basic file-value"}

	merged := Merge(fileCfg, envCfg)
	if merged.InputAuthHeader != "Bearer env-token" {
		t.Errorf("merged InputAuthHeader = %q, want %q (env override)", merged.InputAuthHeader, "Bearer env-token")
	}

	mergedFile := Merge(fileCfg, &Config{setKeys: map[string]bool{}})
	if mergedFile.InputAuthHeader != "Basic file-value" {
		t.Errorf("merged InputAuthHeader = %q, want %q (file preserved)", mergedFile.InputAuthHeader, "Basic file-value")
	}
}

func TestMerge_PreservesFileAutoDetectAndManualWhenEnvUnset(t *testing.T) {
	// Regression test: a config file's false auto-detect flags and
	// manual overrides must survive a merge against LoadFromEnv defaults when
	// RFFMPEG_AUTO_DETECT_* are not set.
	fileConfig := &Config{
		AutoDetectGPU:       false,
		AutoDetectCodecs:    false,
		ManualEncoders:      []string{"libx264", "h264_nvenc"},
		ManualDecoders:      []string{"h264"},
		ManualGPUModel:      "NVIDIA RTX 3080",
		ManualFFmpegVersion: "6.1",
	}

	merged := Merge(fileConfig, DefaultConfig())

	if merged.AutoDetectGPU {
		t.Error("AutoDetectGPU should stay false (file value)")
	}
	if merged.AutoDetectCodecs {
		t.Error("AutoDetectCodecs should stay false (file value)")
	}
	if len(merged.ManualEncoders) != 2 {
		t.Errorf("ManualEncoders length = %d, want 2", len(merged.ManualEncoders))
	}
	if len(merged.ManualDecoders) != 1 {
		t.Errorf("ManualDecoders length = %d, want 1", len(merged.ManualDecoders))
	}
	if merged.ManualGPUModel != "NVIDIA RTX 3080" {
		t.Errorf("ManualGPUModel = %q, want %q", merged.ManualGPUModel, "NVIDIA RTX 3080")
	}
	if merged.ManualFFmpegVersion != "6.1" {
		t.Errorf("ManualFFmpegVersion = %q, want %q", merged.ManualFFmpegVersion, "6.1")
	}
}

func TestMerge_EnvOverridesFileAutoDetect(t *testing.T) {
	// An explicitly set env var must override the file value in both
	// directions, and parsing must be case-insensitive.
	fileConfig := &Config{
		AutoDetectGPU:    false,
		AutoDetectCodecs: true,
	}

	os.Setenv("RFFMPEG_AUTO_DETECT_GPU", "TRUE")
	os.Setenv("RFFMPEG_AUTO_DETECT_CODECS", "false")
	defer func() {
		os.Unsetenv("RFFMPEG_AUTO_DETECT_GPU")
		os.Unsetenv("RFFMPEG_AUTO_DETECT_CODECS")
	}()

	merged := Merge(fileConfig, LoadFromEnv())

	if !merged.AutoDetectGPU {
		t.Error("AutoDetectGPU = false, want true (env true overrides file false)")
	}
	if merged.AutoDetectCodecs {
		t.Error("AutoDetectCodecs = true, want false (env false overrides file true)")
	}
}

func TestMerge_InvalidEnvBoolKeepsFileValue(t *testing.T) {
	// A non-empty but unrecognized env boolean must not count as an explicit
	// override; the file value survives.
	fileConfig := &Config{
		AutoDetectGPU:    false,
		AutoDetectCodecs: true,
	}

	os.Setenv("RFFMPEG_AUTO_DETECT_GPU", "banana")
	os.Setenv("RFFMPEG_AUTO_DETECT_CODECS", "banana")
	defer func() {
		os.Unsetenv("RFFMPEG_AUTO_DETECT_GPU")
		os.Unsetenv("RFFMPEG_AUTO_DETECT_CODECS")
	}()

	merged := Merge(fileConfig, LoadFromEnv())

	if merged.AutoDetectGPU {
		t.Error("AutoDetectGPU = true, want false (invalid env value must not override file false)")
	}
	if !merged.AutoDetectCodecs {
		t.Error("AutoDetectCodecs = false, want true (invalid env value must not override file true)")
	}
}

func TestLoadFromEnv_AutoDetectSymmetric(t *testing.T) {
	cases := []struct {
		value string
		want  bool
	}{
		{"true", true},
		{"1", true},
		{"TRUE", true},
		{"yes", true},
		{"on", true},
		{"false", false},
		{"0", false},
		{"False", false},
		{"no", false},
		{"off", false},
		// Invalid values must not flip the flag: DefaultConfig() starts with
		// both auto-detect flags enabled, so the current value stays true.
		{"banana", true},
		{"2", true},
	}
	for _, tc := range cases {
		t.Run(tc.value, func(t *testing.T) {
			t.Setenv("RFFMPEG_AUTO_DETECT_GPU", tc.value)
			t.Setenv("RFFMPEG_AUTO_DETECT_CODECS", tc.value)

			cfg := LoadFromEnv()
			if cfg.AutoDetectGPU != tc.want {
				t.Errorf("AutoDetectGPU = %v, want %v (env=%q)", cfg.AutoDetectGPU, tc.want, tc.value)
			}
			if cfg.AutoDetectCodecs != tc.want {
				t.Errorf("AutoDetectCodecs = %v, want %v (env=%q)", cfg.AutoDetectCodecs, tc.want, tc.value)
			}
		})
	}
}

// TestRTSPSUDPSupported keeps the encrypted-RTSP UDP capability fail-closed by
// default: only an explicit, recognized value may declare a build that honours
// the request.
func TestRTSPSUDPSupported(t *testing.T) {
	if DefaultConfig().RTSPSUDPSupported {
		t.Error("RTSPSUDPSupported must default to false: a stock ffmpeg cannot honour rtsps UDP")
	}

	t.Run("env enables the capability", func(t *testing.T) {
		t.Setenv(envRTSPSUDPSupported, "true")
		if !LoadFromEnv().RTSPSUDPSupported {
			t.Error("RTSPSUDPSupported = false, want true from the environment")
		}
	})

	t.Run("env overrides a file value", func(t *testing.T) {
		t.Setenv(envRTSPSUDPSupported, "false")
		merged, applied := MergeAndReport(&Config{RTSPSUDPSupported: true}, LoadFromEnv())
		if merged.RTSPSUDPSupported {
			t.Error("RTSPSUDPSupported = true, want the environment's false")
		}
		if !slices.Contains(applied, envRTSPSUDPSupported) {
			t.Errorf("applied = %v, want it to contain %q", applied, envRTSPSUDPSupported)
		}
	})

	t.Run("invalid value keeps the file value", func(t *testing.T) {
		t.Setenv(envRTSPSUDPSupported, "banana")
		merged, applied := MergeAndReport(&Config{RTSPSUDPSupported: true}, LoadFromEnv())
		if !merged.RTSPSUDPSupported {
			t.Error("RTSPSUDPSupported = false, want the file value true")
		}
		if slices.Contains(applied, envRTSPSUDPSupported) {
			t.Errorf("applied = %v, want no entry for an unusable value", applied)
		}
	})
}

func TestLoadFromEnv_BoolSymmetric(t *testing.T) {
	// the three legacy boolean env vars now follow the same
	// symmetric ParseBool contract as the auto-detect flags — only a
	// recognized boolean counts as an explicit set (written to setKeys).
	// Unrecognized values neither flip the flag nor override a file value,
	// so each field keeps its default.
	cases := []struct {
		value                            string
		wantCache, wantExp, wantFallback bool
		wantSet                          bool
	}{
		{"true", true, true, true, true},
		{"1", true, true, true, true},
		{"TRUE", true, true, true, true},
		{"yes", true, true, true, true},
		{"on", true, true, true, true},
		{"false", false, false, false, true},
		{"0", false, false, false, true},
		{"False", false, false, false, true},
		{"no", false, false, false, true},
		{"off", false, false, false, true},
		// Invalid values keep defaults: cache enabled, exponential backoff
		// disabled, software fallback enabled — and write no setKeys entry.
		{"banana", true, false, true, false},
		{"2", true, false, true, false},
	}
	for _, tc := range cases {
		t.Run(tc.value, func(t *testing.T) {
			t.Setenv("RFFMPEG_CACHE_ENABLED", tc.value)
			t.Setenv("RFFMPEG_RETRY_EXPONENTIAL_BACKOFF", tc.value)
			t.Setenv("RFFMPEG_RETRY_ENABLE_SOFTWARE_FALLBACK", tc.value)

			cfg := LoadFromEnv()
			if cfg.CacheEnabled != tc.wantCache {
				t.Errorf("CacheEnabled = %v, want %v (env=%q)", cfg.CacheEnabled, tc.wantCache, tc.value)
			}
			if cfg.RetryUseExponentialBackoff != tc.wantExp {
				t.Errorf("RetryUseExponentialBackoff = %v, want %v (env=%q)", cfg.RetryUseExponentialBackoff, tc.wantExp, tc.value)
			}
			if cfg.RetryEnableSoftwareFallback != tc.wantFallback {
				t.Errorf("RetryEnableSoftwareFallback = %v, want %v (env=%q)", cfg.RetryEnableSoftwareFallback, tc.wantFallback, tc.value)
			}
			if got := cfg.setKeys[envCacheEnabled]; got != tc.wantSet {
				t.Errorf("setKeys[envCacheEnabled] = %v, want %v (env=%q)", got, tc.wantSet, tc.value)
			}
			if got := cfg.setKeys[envRetryExponentialBackoff]; got != tc.wantSet {
				t.Errorf("setKeys[envRetryExponentialBackoff] = %v, want %v (env=%q)", got, tc.wantSet, tc.value)
			}
			if got := cfg.setKeys[envRetrySoftwareFallback]; got != tc.wantSet {
				t.Errorf("setKeys[envRetrySoftwareFallback] = %v, want %v (env=%q)", got, tc.wantSet, tc.value)
			}
		})
	}
}

func TestMerge_BoolEnvOverridesFileSymmetric(t *testing.T) {
	// A recognized boolean must override the file value in both directions
	// true -> false and false -> true.
	fileConfig := &Config{
		CacheEnabled:                false,
		RetryUseExponentialBackoff:  true,
		RetryEnableSoftwareFallback: false,
	}

	t.Setenv("RFFMPEG_CACHE_ENABLED", "true")
	t.Setenv("RFFMPEG_RETRY_EXPONENTIAL_BACKOFF", "0")
	t.Setenv("RFFMPEG_RETRY_ENABLE_SOFTWARE_FALLBACK", "true")

	merged := Merge(fileConfig, LoadFromEnv())

	if !merged.CacheEnabled {
		t.Error("CacheEnabled = false, want true (env true overrides file false)")
	}
	if merged.RetryUseExponentialBackoff {
		t.Error("RetryUseExponentialBackoff = true, want false (env false overrides file true)")
	}
	if !merged.RetryEnableSoftwareFallback {
		t.Error("RetryEnableSoftwareFallback = false, want true (env true overrides file false)")
	}
}

func TestMerge_InvalidLegacyBoolEnvKeepsFileValue(t *testing.T) {
	// the three legacy boolean env vars now follow the numeric
	// fields' rule — an unrecognized value does not count as an explicit
	// override, so the file value survives.
	fileConfig := &Config{
		CacheEnabled:                false,
		RetryUseExponentialBackoff:  true,
		RetryEnableSoftwareFallback: false,
	}

	t.Setenv("RFFMPEG_CACHE_ENABLED", "banana")
	t.Setenv("RFFMPEG_RETRY_EXPONENTIAL_BACKOFF", "banana")
	t.Setenv("RFFMPEG_RETRY_ENABLE_SOFTWARE_FALLBACK", "banana")

	merged := Merge(fileConfig, LoadFromEnv())

	if merged.CacheEnabled {
		t.Error("CacheEnabled = true, want false (invalid env value must not override file false)")
	}
	if !merged.RetryUseExponentialBackoff {
		t.Error("RetryUseExponentialBackoff = false, want true (invalid env value must not override file true)")
	}
	if merged.RetryEnableSoftwareFallback {
		t.Error("RetryEnableSoftwareFallback = true, want false (invalid env value must not override file false)")
	}
}

func TestMerge_InvalidNumericEnvKeepsFileValue(t *testing.T) {
	// A non-empty but unparseable numeric env var must not count as an
	// explicit override; the file value survives.
	fileConfig := &Config{
		MaxConcurrent: 3,
	}

	os.Setenv("RFFMPEG_MAX_CONCURRENT", "garbage")
	defer os.Unsetenv("RFFMPEG_MAX_CONCURRENT")

	merged := Merge(fileConfig, LoadFromEnv())

	if merged.MaxConcurrent != 3 {
		t.Errorf("MaxConcurrent = %d, want 3 (invalid env value must not override file)", merged.MaxConcurrent)
	}
}

func TestParseIntRejectsTrailingCharacters(t *testing.T) {
	cases := []struct {
		name    string
		input   string
		want    int
		wantErr bool
	}{
		{"valid integer", "5", 5, false},
		{"trailing letters", "5abc", 0, true},
		{"letters only", "abc", 0, true},
		{"empty", "", 0, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseInt(tc.input)
			if (err != nil) != tc.wantErr {
				t.Fatalf("parseInt(%q) error = %v, wantErr %v", tc.input, err, tc.wantErr)
			}
			if !tc.wantErr && got != tc.want {
				t.Errorf("parseInt(%q) = %d, want %d", tc.input, got, tc.want)
			}
		})
	}
}

func TestMerge_TrailingGarbageNumericEnvKeepsFileValue(t *testing.T) {
	// fmt.Sscanf("%d") accepted "5abc" as 5 and marked the env var as an
	// explicit override; a value with trailing garbage must not win over the
	// config file.
	cases := []string{envMaxConcurrent, envCacheMaxSizeMB, envRetryMaxRetries}
	for _, envName := range cases {
		t.Run(envName, func(t *testing.T) {
			t.Setenv(envName, "5abc")
			fileConfig := &Config{
				MaxConcurrent:   3,
				CacheMaxSizeMB:  1024,
				RetryMaxRetries: 2,
			}

			merged := Merge(fileConfig, LoadFromEnv())

			if merged.MaxConcurrent != 3 || merged.CacheMaxSizeMB != 1024 || merged.RetryMaxRetries != 2 {
				t.Errorf("merged = {MaxConcurrent:%d CacheMaxSizeMB:%d RetryMaxRetries:%d}, want file values {3 1024 2}",
					merged.MaxConcurrent, merged.CacheMaxSizeMB, merged.RetryMaxRetries)
			}
		})
	}
}

func TestMerge_EnvExplicitDefaultOverridesFile(t *testing.T) {
	// deliberate semantics change: an env var explicitly set to the
	// default value counts as an explicit override under the setKeys contract,
	// so it now overrides a differing file value. The old DefaultConfig()
	// comparison silently kept the file value here.
	fileConfig := &Config{
		Timeout: Duration(1 * time.Hour),
	}

	t.Setenv("RFFMPEG_TIMEOUT", "2h") // == DefaultConfig().Timeout

	merged := Merge(fileConfig, LoadFromEnv())

	if merged.Timeout != Duration(2*time.Hour) {
		t.Errorf("Timeout = %v, want 2h (env explicitly set to default must override file)", time.Duration(merged.Timeout))
	}
}

func TestMerge_NilFileConfig(t *testing.T) {
	envConfig := DefaultConfig()
	envConfig.WorkerID = "env-worker-id"
	envConfig.setKeys = map[string]bool{envWorkerID: true}

	merged := Merge(nil, envConfig)

	if merged.WorkerID != "env-worker-id" {
		t.Errorf("WorkerID = %q, want %q", merged.WorkerID, "env-worker-id")
	}
}

func TestTimingEnvOverrides(t *testing.T) {
	t.Run("env only", func(t *testing.T) {
		t.Setenv("RFFMPEG_HEARTBEAT_INTERVAL", "45s")
		t.Setenv("RFFMPEG_POLL_INTERVAL", "7s")
		t.Setenv("RFFMPEG_STREAMING_CANCEL_POLL_INTERVAL", "500ms")

		cfg := LoadFromEnv()

		if cfg.HeartbeatInterval.ToDuration() != 45*time.Second {
			t.Errorf("HeartbeatInterval = %v, want %v", cfg.HeartbeatInterval.ToDuration(), 45*time.Second)
		}
		if cfg.PollInterval.ToDuration() != 7*time.Second {
			t.Errorf("PollInterval = %v, want %v", cfg.PollInterval.ToDuration(), 7*time.Second)
		}
		if cfg.StreamingCancelPollInterval.ToDuration() != 500*time.Millisecond {
			t.Errorf("StreamingCancelPollInterval = %v, want %v", cfg.StreamingCancelPollInterval.ToDuration(), 500*time.Millisecond)
		}
	})

	t.Run("idle timeout env override", func(t *testing.T) {
		t.Setenv("RFFMPEG_IDLE_TIMEOUT", "90s")
		fileCfg := &Config{IdleTimeout: Duration(10 * time.Minute)}

		merged := Merge(fileCfg, LoadFromEnv())

		if merged.IdleTimeout.ToDuration() != 90*time.Second {
			t.Errorf("IdleTimeout = %v, want %v (env override)", merged.IdleTimeout.ToDuration(), 90*time.Second)
		}
	})

	t.Run("idle timeout file value kept when env unset", func(t *testing.T) {
		fileCfg := &Config{IdleTimeout: Duration(10 * time.Minute)}

		merged := Merge(fileCfg, LoadFromEnv())

		if merged.IdleTimeout.ToDuration() != 10*time.Minute {
			t.Errorf("IdleTimeout = %v, want %v (file value)", merged.IdleTimeout.ToDuration(), 10*time.Minute)
		}
	})

	t.Run("config only", func(t *testing.T) {
		fileCfg := &Config{
			HeartbeatInterval:           Duration(60 * time.Second),
			PollInterval:                Duration(9 * time.Second),
			StreamingCancelPollInterval: Duration(250 * time.Millisecond),
		}

		merged := Merge(fileCfg, LoadFromEnv())

		if merged.HeartbeatInterval.ToDuration() != 60*time.Second {
			t.Errorf("HeartbeatInterval = %v, want %v", merged.HeartbeatInterval.ToDuration(), 60*time.Second)
		}
		if merged.PollInterval.ToDuration() != 9*time.Second {
			t.Errorf("PollInterval = %v, want %v", merged.PollInterval.ToDuration(), 9*time.Second)
		}
		if merged.StreamingCancelPollInterval.ToDuration() != 250*time.Millisecond {
			t.Errorf("StreamingCancelPollInterval = %v, want %v", merged.StreamingCancelPollInterval.ToDuration(), 250*time.Millisecond)
		}
	})

	t.Run("env overrides config", func(t *testing.T) {
		t.Setenv("RFFMPEG_HEARTBEAT_INTERVAL", "20s")
		t.Setenv("RFFMPEG_POLL_INTERVAL", "3s")
		t.Setenv("RFFMPEG_STREAMING_CANCEL_POLL_INTERVAL", "100ms")
		fileCfg := &Config{
			HeartbeatInterval:           Duration(60 * time.Second),
			PollInterval:                Duration(9 * time.Second),
			StreamingCancelPollInterval: Duration(5 * time.Second),
		}

		merged := Merge(fileCfg, LoadFromEnv())

		if merged.HeartbeatInterval.ToDuration() != 20*time.Second {
			t.Errorf("HeartbeatInterval = %v, want %v", merged.HeartbeatInterval.ToDuration(), 20*time.Second)
		}
		if merged.PollInterval.ToDuration() != 3*time.Second {
			t.Errorf("PollInterval = %v, want %v", merged.PollInterval.ToDuration(), 3*time.Second)
		}
		if merged.StreamingCancelPollInterval.ToDuration() != 100*time.Millisecond {
			t.Errorf("StreamingCancelPollInterval = %v, want %v (env override)", merged.StreamingCancelPollInterval.ToDuration(), 100*time.Millisecond)
		}
	})

	t.Run("missing falls back to defaults", func(t *testing.T) {
		cfg := LoadFromEnv()

		if cfg.HeartbeatInterval.ToDuration() != 30*time.Second {
			t.Errorf("HeartbeatInterval = %v, want default %v", cfg.HeartbeatInterval.ToDuration(), 30*time.Second)
		}
		if cfg.PollInterval.ToDuration() != 1*time.Second {
			t.Errorf("PollInterval = %v, want default %v", cfg.PollInterval.ToDuration(), 1*time.Second)
		}
		if cfg.StreamingCancelPollInterval.ToDuration() != 1*time.Second {
			t.Errorf("StreamingCancelPollInterval = %v, want default %v", cfg.StreamingCancelPollInterval.ToDuration(), 1*time.Second)
		}
	})
}

func TestResolvePaths(t *testing.T) {
	tmpDir := t.TempDir()
	absTmpDir, err := filepath.Abs(tmpDir)
	if err != nil {
		t.Fatalf("Failed to get absolute path: %v", err)
	}

	config := &Config{
		TempDir:    "relative/temp",
		FFmpegPath: "relative/ffmpeg",
	}

	if err := config.ResolvePaths(tmpDir); err != nil {
		t.Fatalf("ResolvePaths() failed: %v", err)
	}

	expectedTempDir := filepath.Join(absTmpDir, "relative/temp")
	if config.TempDir != expectedTempDir {
		t.Errorf("TempDir = %q, want %q", config.TempDir, expectedTempDir)
	}

	expectedFFmpegPath := filepath.Join(absTmpDir, "relative/ffmpeg")
	if config.FFmpegPath != expectedFFmpegPath {
		t.Errorf("FFmpegPath = %q, want %q", config.FFmpegPath, expectedFFmpegPath)
	}
}

func TestResolvePaths_AbsolutePath(t *testing.T) {
	config := &Config{
		TempDir:    "/absolute/temp",
		FFmpegPath: "/absolute/ffmpeg",
	}

	if err := config.ResolvePaths("/some/base"); err != nil {
		t.Fatalf("ResolvePaths() failed: %v", err)
	}

	// Absolute paths should remain unchanged
	if config.TempDir != "/absolute/temp" {
		t.Errorf("TempDir = %q, want %q", config.TempDir, "/absolute/temp")
	}
	if config.FFmpegPath != "/absolute/ffmpeg" {
		t.Errorf("FFmpegPath = %q, want %q", config.FFmpegPath, "/absolute/ffmpeg")
	}
}

func TestConfig_DurationParsing(t *testing.T) {
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "worker.json")

	configContent := `{
		"timeout": "30m",
		"idle_timeout": "3m",
		"heartbeat_interval": "10s",
		"poll_interval": "2s"
	}`

	if err := os.WriteFile(configPath, []byte(configContent), 0644); err != nil {
		t.Fatalf("Failed to write config file: %v", err)
	}

	config, err := LoadFromFile(configPath)
	if err != nil {
		t.Fatalf("LoadFromFile() failed: %v", err)
	}

	if config.Timeout.ToDuration() != 30*time.Minute {
		t.Errorf("Timeout = %v, want %v", config.Timeout.ToDuration(), 30*time.Minute)
	}
	if config.IdleTimeout.ToDuration() != 3*time.Minute {
		t.Errorf("IdleTimeout = %v, want %v", config.IdleTimeout.ToDuration(), 3*time.Minute)
	}
	if config.HeartbeatInterval.ToDuration() != 10*time.Second {
		t.Errorf("HeartbeatInterval = %v, want %v", config.HeartbeatInterval.ToDuration(), 10*time.Second)
	}
	if config.PollInterval.ToDuration() != 2*time.Second {
		t.Errorf("PollInterval = %v, want %v", config.PollInterval.ToDuration(), 2*time.Second)
	}
}

func TestConfigValidate(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*Config)
		wantErr bool
	}{
		{
			name:    "defaults valid",
			mutate:  func(*Config) {},
			wantErr: false,
		},
		{
			name:    "zero heartbeat interval",
			mutate:  func(c *Config) { c.HeartbeatInterval = 0 },
			wantErr: true,
		},
		{
			name:    "negative timeout",
			mutate:  func(c *Config) { c.Timeout = -1 },
			wantErr: true,
		},
		{
			name:    "negative idle timeout",
			mutate:  func(c *Config) { c.IdleTimeout = -1 },
			wantErr: true,
		},
		{
			name:    "zero idle timeout disables the stall watchdog",
			mutate:  func(c *Config) { c.IdleTimeout = 0 },
			wantErr: false,
		},
		{
			name:    "zero poll interval",
			mutate:  func(c *Config) { c.PollInterval = 0 },
			wantErr: true,
		},
		{
			name:    "zero streaming cancel poll interval",
			mutate:  func(c *Config) { c.StreamingCancelPollInterval = 0 },
			wantErr: true,
		},
		{
			name:    "auto detect codecs disabled without manual encoders",
			mutate:  func(c *Config) { c.AutoDetectCodecs = false },
			wantErr: true,
		},
		{
			name: "auto detect codecs disabled without manual decoders",
			mutate: func(c *Config) {
				c.AutoDetectCodecs = false
				c.ManualEncoders = []string{"libx264"}
			},
			wantErr: true,
		},
		{
			name: "auto detect codecs disabled with manual overrides",
			mutate: func(c *Config) {
				c.AutoDetectCodecs = false
				c.ManualEncoders = []string{"libx264"}
				c.ManualDecoders = []string{"h264"}
			},
			wantErr: false,
		},
		{
			name:    "auto detect gpu disabled without manual gpu model",
			mutate:  func(c *Config) { c.AutoDetectGPU = false },
			wantErr: true,
		},
		{
			name: "auto detect gpu disabled with manual gpu model",
			mutate: func(c *Config) {
				c.AutoDetectGPU = false
				c.ManualGPUModel = "NVIDIA RTX 3080"
			},
			wantErr: false,
		},
		{
			name:    "negative cache ttl",
			mutate:  func(c *Config) { c.CacheTTL = -1 },
			wantErr: true,
		},
		{
			name:    "zero cache ttl valid",
			mutate:  func(c *Config) { c.CacheTTL = 0 },
			wantErr: false,
		},
		{
			name:    "negative cache max size",
			mutate:  func(c *Config) { c.CacheMaxSizeMB = -1 },
			wantErr: true,
		},
		{
			name:    "zero cache max size valid",
			mutate:  func(c *Config) { c.CacheMaxSizeMB = 0 },
			wantErr: false,
		},
		{
			name: "cache max size at int64 byte boundary valid",
			mutate: func(c *Config) {
				c.CacheMaxSizeMB = math.MaxInt64 / (1024 * 1024)
			},
			wantErr: false,
		},
		{
			name: "cache max size overflows int64 byte size",
			mutate: func(c *Config) {
				c.CacheMaxSizeMB = math.MaxInt64/(1024*1024) + 1
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := DefaultConfig()
			tt.mutate(cfg)
			err := cfg.Validate()
			if tt.wantErr && err == nil {
				t.Fatal("Validate() = nil, want error")
			}
			if !tt.wantErr && err != nil {
				t.Fatalf("Validate() = %v, want nil", err)
			}
		})
	}
}

// TestMergeAndReport locks the reporting the worker startup notice relies on:
// only environment variables that actually replace a config-file value are
// named, sorted for stable log output.
func TestMergeAndReport(t *testing.T) {
	t.Run("reports only variables that changed a value", func(t *testing.T) {
		t.Setenv(envServerURL, "http://env:19090")
		t.Setenv(envWorkerName, "same-name")
		t.Setenv(envMaxConcurrent, "8")

		fileCfg := &Config{
			ServerURL:     "http://file:18080",
			Name:          "same-name", // identical to the env value: no override
			MaxConcurrent: 3,
		}

		merged, applied := MergeAndReport(fileCfg, LoadFromEnv())

		if merged.ServerURL != "http://env:19090" {
			t.Errorf("ServerURL = %q, want env value", merged.ServerURL)
		}
		if merged.MaxConcurrent != 8 {
			t.Errorf("MaxConcurrent = %d, want env value 8", merged.MaxConcurrent)
		}
		if !slices.IsSorted(applied) {
			t.Errorf("applied = %v, want sorted order", applied)
		}
		if slices.Contains(applied, envWorkerName) {
			t.Errorf("applied = %v, want no entry for %q (value equals the file's)", applied, envWorkerName)
		}
		for _, want := range []string{envServerURL, envMaxConcurrent} {
			if !slices.Contains(applied, want) {
				t.Errorf("applied = %v, want it to contain %q", applied, want)
			}
		}
	})

	t.Run("ignores a value LoadFromEnv rejected", func(t *testing.T) {
		t.Setenv(envMaxConcurrent, "not-a-number")

		merged, applied := MergeAndReport(&Config{MaxConcurrent: 3}, LoadFromEnv())

		if merged.MaxConcurrent != 3 {
			t.Errorf("MaxConcurrent = %d, want the file value 3", merged.MaxConcurrent)
		}
		if slices.Contains(applied, envMaxConcurrent) {
			t.Errorf("applied = %v, want no entry for an unusable value", applied)
		}
	})
}
