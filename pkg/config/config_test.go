package config

import (
	"bytes"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	tlspkg "github.com/tsic404/rffmpeg/pkg/tls"
)

func TestDefaultServerConfig(t *testing.T) {
	cfg := DefaultServerConfig()

	if cfg.Port != "8080" {
		t.Errorf("Default port should be 8080, got %s", cfg.Port)
	}
	if cfg.DataDir != "./data" {
		t.Errorf("Default data dir should be ./data, got %s", cfg.DataDir)
	}
	if cfg.TLS == nil {
		t.Error("TLS config should not be nil")
	}
	if cfg.TLS.Enabled {
		t.Error("TLS should be disabled by default")
	}
}

func TestLoadFromFile(t *testing.T) {
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.json")

	// Create a test config file
	configContent := map[string]interface{}{
		"port":     "9090",
		"data_dir": "/data",
		"version":  "2.0.0",
		"tls": map[string]interface{}{
			"enabled":        true,
			"cert_file":      "/certs/server.crt",
			"key_file":       "/certs/server.key",
			"mtls":           true,
			"client_ca_file": "/certs/ca.crt",
		},
	}

	data, err := json.Marshal(configContent)
	if err != nil {
		t.Fatalf("Failed to marshal config: %v", err)
	}

	if err := os.WriteFile(configPath, data, 0644); err != nil {
		t.Fatalf("Failed to write config file: %v", err)
	}

	cfg, err := LoadFromFile(configPath)
	if err != nil {
		t.Fatalf("Failed to load config: %v", err)
	}

	if cfg.Port != "9090" {
		t.Errorf("Port should be 9090, got %s", cfg.Port)
	}
	if cfg.DataDir != "/data" {
		t.Errorf("Data dir should be /data, got %s", cfg.DataDir)
	}
	if cfg.Version != "2.0.0" {
		t.Errorf("Version should be 2.0.0, got %s", cfg.Version)
	}
	if !cfg.TLS.Enabled {
		t.Error("TLS should be enabled")
	}
	if !cfg.TLS.MTLS {
		t.Error("mTLS should be enabled")
	}
}

func TestLoadFromEnv(t *testing.T) {
	// Set environment variables
	os.Setenv("PORT", "7070")
	os.Setenv("DATA_DIR", "/envdata")
	os.Setenv("TLS_ENABLED", "true")
	os.Setenv("TLS_CERT_FILE", "/env/cert.pem")
	os.Setenv("TLS_KEY_FILE", "/env/key.pem")
	os.Setenv("TLS_MTLS", "true")

	defer func() {
		os.Unsetenv("PORT")
		os.Unsetenv("DATA_DIR")
		os.Unsetenv("TLS_ENABLED")
		os.Unsetenv("TLS_CERT_FILE")
		os.Unsetenv("TLS_KEY_FILE")
		os.Unsetenv("TLS_MTLS")
	}()

	cfg := LoadFromEnv()

	if cfg.Port != "7070" {
		t.Errorf("Port should be 7070, got %s", cfg.Port)
	}
	if cfg.DataDir != "/envdata" {
		t.Errorf("Data dir should be /envdata, got %s", cfg.DataDir)
	}
	if !cfg.TLS.Enabled {
		t.Error("TLS should be enabled")
	}
	if cfg.TLS.CertFile != "/env/cert.pem" {
		t.Errorf("Cert file should be /env/cert.pem, got %s", cfg.TLS.CertFile)
	}
	if !cfg.TLS.MTLS {
		t.Error("mTLS should be enabled")
	}
}

func TestMerge(t *testing.T) {
	cfg := DefaultServerConfig()
	flags := &Flags{
		Port:        "6060",
		DataDir:     "/flagdata",
		TLSEnabled:  true,
		TLSCertFile: "/flag/cert.pem",
		TLSKeyFile:  "/flag/key.pem",
		TLSMTLS:     true,
	}

	cfg.Merge(flags)

	if cfg.Port != "6060" {
		t.Errorf("Port should be 6060, got %s", cfg.Port)
	}
	if cfg.DataDir != "/flagdata" {
		t.Errorf("Data dir should be /flagdata, got %s", cfg.DataDir)
	}
	if !cfg.TLS.Enabled {
		t.Error("TLS should be enabled")
	}
	if cfg.TLS.CertFile != "/flag/cert.pem" {
		t.Errorf("Cert file should be /flag/cert.pem, got %s", cfg.TLS.CertFile)
	}
	if !cfg.TLS.MTLS {
		t.Error("mTLS should be enabled")
	}
}

func TestValidate(t *testing.T) {
	// Test valid config
	cfg := DefaultServerConfig()
	if err := cfg.Validate(); err != nil {
		t.Errorf("Valid config should pass: %v", err)
	}

	// Test missing port
	cfg = DefaultServerConfig()
	cfg.Port = ""
	if err := cfg.Validate(); err == nil {
		t.Error("Missing port should fail validation")
	}

	// Test missing data dir
	cfg = DefaultServerConfig()
	cfg.DataDir = ""
	if err := cfg.Validate(); err == nil {
		t.Error("Missing data dir should fail validation")
	}
}

func TestResolvePaths(t *testing.T) {
	cfg := &ServerConfig{
		DataDir: "./relative/data",
		TLS: &tlspkg.Config{
			CertFile:     "./relative/cert.pem",
			KeyFile:      "/absolute/key.pem",
			ClientCAFile: "./relative/ca.pem",
		},
	}

	baseDir := "/base"
	if err := cfg.ResolvePaths(baseDir); err != nil {
		t.Fatalf("Failed to resolve paths: %v", err)
	}

	// Check that relative paths are resolved
	if cfg.DataDir == "./relative/data" {
		t.Error("Data dir should be resolved to absolute path")
	}
	if cfg.TLS.CertFile == "./relative/cert.pem" {
		t.Error("Cert file should be resolved to absolute path")
	}

	// Check that absolute paths are preserved
	if cfg.TLS.KeyFile != "/absolute/key.pem" {
		t.Error("Absolute key file path should be preserved")
	}
}

func TestParseTLSVersion__acceptsCanonicalSpellingsCaseInsensitively(t *testing.T) {
	tests := []struct {
		input    string
		expected uint16
	}{
		{"TLS1.0", 0x0301},
		{"TLS10", 0x0301},
		{"1.0", 0x0301},
		{"TLS1.1", 0x0302},
		{"TLS11", 0x0302},
		{"1.1", 0x0302},
		{"TLS1.2", 0x0303},
		{"TLS12", 0x0303},
		{"1.2", 0x0303},
		{"TLS1.3", 0x0304},
		{"TLS13", 0x0304},
		{"1.3", 0x0304},
		{"tls1.0", 0x0301},
		{"Tls10", 0x0301},
		{"tls1.1", 0x0302},
		{"tLs11", 0x0302},
		{"tls1.2", 0x0303},
		{"tLs12", 0x0303},
		{"tls1.3", 0x0304},
		{"Tls13", 0x0304},
	}

	for _, tt := range tests {
		result, err := parseTLSVersion(tt.input)
		if err != nil {
			t.Errorf("parseTLSVersion(%q) returned error: %v", tt.input, err)
			continue
		}
		if result != tt.expected {
			t.Errorf("parseTLSVersion(%q) = %x, expected %x", tt.input, result, tt.expected)
		}
	}
}

func TestParseTLSVersion__rejectsUnknownAndWhitespaceValues(t *testing.T) {
	inputs := []string{"TLS1.4", "unknown", " TLS1.3", "TLS1.3 ", "   ", "TLS1.3\t"}
	for _, input := range inputs {
		result, err := parseTLSVersion(input)
		if err == nil {
			t.Errorf("parseTLSVersion(%q) = %x, want an error", input, result)
			continue
		}
		if result != 0 {
			t.Errorf("parseTLSVersion(%q) result = %x, want zero on error", input, result)
		}
		for _, want := range []string{
			"--tls-min-version",
			strconv.Quote(input),
			"TLS1.0",
			"TLS1.1",
			"TLS1.2",
			"TLS1.3",
		} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("parseTLSVersion(%q) error = %q, want it to contain %q", input, err, want)
			}
		}
	}
}

func TestLoadFromFile__parsesDurationStrings(t *testing.T) {
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.json")
	content := `{
		"job_timeout": "45m",
		"no_worker_job_timeout": "90s",
		"worker_heartbeat_timeout": 2500000000,
		"tls": {
			"expiration_check_interval": "12h"
		}
	}`
	if err := os.WriteFile(configPath, []byte(content), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}

	cfg, err := LoadFromFile(configPath)
	if err != nil {
		t.Fatalf("LoadFromFile() error = %v", err)
	}
	if cfg.JobTimeout != 45*time.Minute {
		t.Errorf("JobTimeout = %v, want 45m", cfg.JobTimeout)
	}
	if cfg.NoWorkerJobTimeout != 90*time.Second {
		t.Errorf("NoWorkerJobTimeout = %v, want 90s", cfg.NoWorkerJobTimeout)
	}
	if cfg.WorkerHeartbeatTimeout != 2500*time.Millisecond {
		t.Errorf("WorkerHeartbeatTimeout = %v, want 2.5s from integer nanoseconds", cfg.WorkerHeartbeatTimeout)
	}
	if cfg.TLS == nil || cfg.TLS.ExpirationCheckInterval != 12*time.Hour {
		t.Errorf("TLS.ExpirationCheckInterval = %v, want 12h", cfg.TLS.ExpirationCheckInterval)
	}
}

func TestLoadFromFile__invalidDurationStringKeepsDefault(t *testing.T) {
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.json")
	content := `{"job_timeout": "not-a-duration"}`
	if err := os.WriteFile(configPath, []byte(content), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}

	cfg, err := LoadFromFile(configPath)
	if err != nil {
		t.Fatalf("LoadFromFile() error = %v", err)
	}
	if cfg.JobTimeout != DefaultServerConfig().JobTimeout {
		t.Errorf("JobTimeout = %v, want default %v", cfg.JobTimeout, DefaultServerConfig().JobTimeout)
	}
}

func TestMerge__tlsMinVersionPreservesLowerLayerAndSwitch(t *testing.T) {
	tests := []struct {
		name           string
		lowerMin       uint16
		lowerEnabled   bool
		flagTLSEnabled bool
		flagMinVersion string
		wantMin        uint16
		wantEnabled    bool
	}{
		{
			name:         "unset preserves lower version",
			lowerMin:     0x0304,
			lowerEnabled: true,
			wantMin:      0x0304,
			wantEnabled:  true,
		},
		{
			name:           "valid value overrides lower while TLS enabled",
			lowerMin:       0x0304,
			lowerEnabled:   true,
			flagMinVersion: "TLS1.2",
			wantMin:        0x0303,
			wantEnabled:    true,
		},
		{
			name:           "valid value overrides lower without enabling TLS",
			lowerMin:       0x0303,
			lowerEnabled:   false,
			flagMinVersion: "TLS1.3",
			wantMin:        0x0304,
			wantEnabled:    false,
		},
		{
			name:           "valid value does not disable TLS",
			lowerMin:       0x0303,
			lowerEnabled:   true,
			flagMinVersion: "1.3",
			wantMin:        0x0304,
			wantEnabled:    true,
		},
		{
			name:           "tls flag enables independently of min version",
			lowerMin:       0x0303,
			lowerEnabled:   false,
			flagTLSEnabled: true,
			flagMinVersion: "1.2",
			wantMin:        0x0303,
			wantEnabled:    true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := DefaultServerConfig()
			cfg.TLS.MinVersion = tt.lowerMin
			cfg.TLS.Enabled = tt.lowerEnabled

			if err := cfg.Merge(&Flags{TLSEnabled: tt.flagTLSEnabled, TLSMinVersion: tt.flagMinVersion}); err != nil {
				t.Fatalf("Merge() error = %v", err)
			}
			if cfg.TLS.MinVersion != tt.wantMin {
				t.Errorf("TLS.MinVersion = %x, want %x", cfg.TLS.MinVersion, tt.wantMin)
			}
			if cfg.TLS.Enabled != tt.wantEnabled {
				t.Errorf("TLS.Enabled = %v, want %v", cfg.TLS.Enabled, tt.wantEnabled)
			}
		})
	}
}

func TestMerge__unknownTLSMinVersionReturnsErrorWithoutMutating(t *testing.T) {
	tests := []struct {
		name       string
		tlsEnabled bool
		lowerMin   uint16
		input      string
	}{
		{name: "TLS enabled", tlsEnabled: true, lowerMin: 0x0303, input: "TLS9.9"},
		{name: "TLS disabled", tlsEnabled: false, lowerMin: 0x0303, input: "TLS9.9"},
		{name: "padded value", tlsEnabled: true, lowerMin: 0x0304, input: " TLS1.3 "},
		{name: "pure whitespace", tlsEnabled: false, lowerMin: 0x0303, input: "   "},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := DefaultServerConfig()
			cfg.TLS.Enabled = tt.tlsEnabled
			cfg.TLS.MinVersion = tt.lowerMin
			flags := &Flags{
				Port:          "9999",
				DataDir:       "/changed",
				TLSEnabled:    true,
				TLSMinVersion: tt.input,
			}

			err := cfg.Merge(flags)
			if err == nil {
				t.Fatal("Merge() error = nil, want unknown TLS version error")
			}
			for _, want := range []string{
				"--tls-min-version",
				strconv.Quote(tt.input),
				"TLS1.0",
				"TLS1.1",
				"TLS1.2",
				"TLS1.3",
			} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("Merge() error = %q, want it to contain %q", err, want)
				}
			}
			if cfg.Port != "8080" {
				t.Errorf("Port = %q, want untouched default 8080", cfg.Port)
			}
			if cfg.DataDir != "./data" {
				t.Errorf("DataDir = %q, want untouched default ./data", cfg.DataDir)
			}
			if cfg.TLS.Enabled != tt.tlsEnabled {
				t.Errorf("TLS.Enabled = %v, want untouched %v on merge error", cfg.TLS.Enabled, tt.tlsEnabled)
			}
			if cfg.TLS.MinVersion != tt.lowerMin {
				t.Errorf("TLS.MinVersion = %x, want untouched %x", cfg.TLS.MinVersion, tt.lowerMin)
			}
		})
	}
}

func TestString(t *testing.T) {
	cfg := DefaultServerConfig()
	str := cfg.String()

	if str == "" {
		t.Error("String representation should not be empty")
	}

	// Test with TLS enabled
	cfg.TLS.Enabled = true
	str = cfg.String()
	if str == "" {
		t.Error("String representation with TLS should not be empty")
	}

	// Test with mTLS enabled
	cfg.TLS.MTLS = true
	str = cfg.String()
	if str == "" {
		t.Error("String representation with mTLS should not be empty")
	}
}

func TestLoadFromFileWithNullTLS(t *testing.T) {
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config_null_tls.json")

	// Create a config file with "tls": null
	configContent := `{
		"port": "9090",
		"data_dir": "/data",
		"version": "2.0.0",
		"tls": null
	}`

	if err := os.WriteFile(configPath, []byte(configContent), 0644); err != nil {
		t.Fatalf("Failed to write config file: %v", err)
	}

	cfg, err := LoadFromFile(configPath)
	if err != nil {
		t.Fatalf("Failed to load config: %v", err)
	}

	// TLS should be initialized with defaults, not nil
	if cfg.TLS == nil {
		t.Fatal("TLS config should not be nil when 'tls': null is in config file")
	}
	if cfg.TLS.Enabled {
		t.Error("TLS should be disabled by default")
	}
	if cfg.TLS.MinVersion != 0x0303 {
		t.Errorf("Default TLS version should be TLS 1.2 (0x0303), got %x", cfg.TLS.MinVersion)
	}
}

func TestMergeWithNilTLS(t *testing.T) {
	// Create a config with nil TLS
	cfg := &ServerConfig{
		Port:    "8080",
		DataDir: "./data",
		Version: "1.0.0",
		TLS:     nil,
	}

	flags := &Flags{
		TLSEnabled:  true,
		TLSCertFile: "/cert.pem",
		TLSKeyFile:  "/key.pem",
	}

	cfg.Merge(flags)

	// TLS should be initialized, not nil
	if cfg.TLS == nil {
		t.Fatal("TLS config should not be nil after Merge")
	}
	if !cfg.TLS.Enabled {
		t.Error("TLS should be enabled after Merge")
	}
	if cfg.TLS.CertFile != "/cert.pem" {
		t.Errorf("Cert file should be /cert.pem, got %s", cfg.TLS.CertFile)
	}
}

func TestValidateWithNilTLS(t *testing.T) {
	// Create a config with nil TLS
	cfg := &ServerConfig{
		Port:    "8080",
		DataDir: "./data",
		Version: "1.0.0",
		TLS:     nil,
	}

	// Should not panic
	if err := cfg.Validate(); err != nil {
		t.Errorf("Config with nil TLS should pass validation: %v", err)
	}
}

func TestResolvePathsWithNilTLS(t *testing.T) {
	// Create a config with nil TLS
	cfg := &ServerConfig{
		Port:    "8080",
		DataDir: "./data",
		Version: "1.0.0",
		TLS:     nil,
	}

	// Should not panic
	if err := cfg.ResolvePaths("/base"); err != nil {
		t.Errorf("ResolvePaths with nil TLS should not fail: %v", err)
	}
}

func TestStringWithNilTLS(t *testing.T) {
	// Create a config with nil TLS
	cfg := &ServerConfig{
		Port:    "8080",
		DataDir: "./data",
		Version: "1.0.0",
		TLS:     nil,
	}

	// String must not panic on a nil TLS config and must produce output.
	if str := cfg.String(); str == "" {
		t.Error("String representation should not be empty")
	}
}

func TestAuthTokenFromEnv(t *testing.T) {
	// Set environment variable
	os.Setenv("RFFMPEG_SERVER_TOKEN", "test-token-from-env")
	defer os.Unsetenv("RFFMPEG_SERVER_TOKEN")

	cfg := LoadFromEnv()

	if cfg.AuthToken != "test-token-from-env" {
		t.Errorf("Expected auth token 'test-token-from-env', got '%s'", cfg.AuthToken)
	}
}

func TestAuthTokenFromFile(t *testing.T) {
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.json")

	// Create a test config file with auth_token
	configContent := `{
		"port": "9090",
		"data_dir": "/data",
		"version": "2.0.0",
		"auth_token": "test-token-from-file"
	}`

	if err := os.WriteFile(configPath, []byte(configContent), 0644); err != nil {
		t.Fatalf("Failed to write config file: %v", err)
	}

	cfg, err := LoadFromFile(configPath)
	if err != nil {
		t.Fatalf("Failed to load config: %v", err)
	}

	if cfg.AuthToken != "test-token-from-file" {
		t.Errorf("Expected auth token 'test-token-from-file', got '%s'", cfg.AuthToken)
	}
}

func TestAuthTokenMerge(t *testing.T) {
	cfg := DefaultServerConfig()
	flags := &Flags{
		AuthToken: "test-token-from-flag",
	}

	cfg.Merge(flags)

	if cfg.AuthToken != "test-token-from-flag" {
		t.Errorf("Expected auth token 'test-token-from-flag', got '%s'", cfg.AuthToken)
	}
}

func TestStringWithAuthToken(t *testing.T) {
	cfg := DefaultServerConfig()
	cfg.AuthToken = "my-secret-token"

	str := cfg.String()
	if str == "" {
		t.Error("String representation should not be empty")
	}

	// Check that auth=enabled is in the string
	if !contains(str, "auth=enabled") {
		t.Errorf("String representation should contain 'auth=enabled', got: %s", str)
	}
}

// contains is a helper function to check if a string contains a substring
func contains(s, substr string) bool {
	for i := 0; i <= len(s)-len(substr); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}
	return false
}

func TestDefaultRateLimitConfig(t *testing.T) {
	cfg := DefaultServerConfig()

	if cfg.RateLimitEnabled != true {
		t.Error("RateLimitEnabled should be true by default")
	}
	if cfg.MaxConcurrentJobsPerClient != 10 {
		t.Errorf("MaxConcurrentJobsPerClient should be 10 by default, got %d", cfg.MaxConcurrentJobsPerClient)
	}
}

func TestRateLimitFromEnv(t *testing.T) {
	os.Setenv("RATE_LIMIT_ENABLED", "false")
	os.Setenv("MAX_CONCURRENT_JOBS_PER_CLIENT", "5")
	defer func() {
		os.Unsetenv("RATE_LIMIT_ENABLED")
		os.Unsetenv("MAX_CONCURRENT_JOBS_PER_CLIENT")
	}()

	cfg := LoadFromEnv()

	if cfg.RateLimitEnabled != false {
		t.Error("RateLimitEnabled should be false")
	}
	if cfg.MaxConcurrentJobsPerClient != 5 {
		t.Errorf("MaxConcurrentJobsPerClient should be 5, got %d", cfg.MaxConcurrentJobsPerClient)
	}
}

func TestRateLimitMerge(t *testing.T) {
	enabled := true
	cfg := DefaultServerConfig()
	flags := &Flags{
		RateLimitEnabled:           &enabled,
		MaxConcurrentJobsPerClient: 20,
	}

	cfg.Merge(flags)

	if cfg.RateLimitEnabled != true {
		t.Error("RateLimitEnabled should be true after merge")
	}
	if cfg.MaxConcurrentJobsPerClient != 20 {
		t.Errorf("MaxConcurrentJobsPerClient should be 20 after merge, got %d", cfg.MaxConcurrentJobsPerClient)
	}
}

// TestRateLimitMergeKeepsConfiguredFalse covers the tri-state contract: a
// config file or environment value of false must survive Merge when the flag
// was not given, and an explicit false flag must override an enabled config.
func TestRateLimitMergeKeepsConfiguredFalse(t *testing.T) {
	cfg := DefaultServerConfig()
	cfg.RateLimitEnabled = false

	cfg.Merge(&Flags{})
	if cfg.RateLimitEnabled {
		t.Error("Merge with no rate-limit flag re-enabled the limiter")
	}

	enabled := DefaultServerConfig()
	disabled := false
	enabled.Merge(&Flags{RateLimitEnabled: &disabled})
	if enabled.RateLimitEnabled {
		t.Error("explicit --rate-limit-enabled=false did not disable the limiter")
	}
}

func TestRedisEnv(t *testing.T) {
	os.Setenv("REDIS_ADDR", "localhost:6379")
	os.Setenv("REDIS_PASSWORD", "secret")
	os.Setenv("REDIS_DB", "1")
	defer func() {
		os.Unsetenv("REDIS_ADDR")
		os.Unsetenv("REDIS_PASSWORD")
		os.Unsetenv("REDIS_DB")
	}()

	cfg := LoadFromEnv()

	if cfg.RedisAddr != "localhost:6379" {
		t.Errorf("RedisAddr should be localhost:6379, got %s", cfg.RedisAddr)
	}
	if cfg.RedisPassword != "secret" {
		t.Errorf("RedisPassword should be secret, got %s", cfg.RedisPassword)
	}
	if cfg.RedisDB != 1 {
		t.Errorf("RedisDB should be 1, got %d", cfg.RedisDB)
	}
}

func TestRetryBudgetDefaults(t *testing.T) {
	cfg := DefaultServerConfig()

	if cfg.MaxTimeoutRetries != 2 {
		t.Errorf("MaxTimeoutRetries default should be 2, got %d", cfg.MaxTimeoutRetries)
	}
	if cfg.MaxRetryCount != 3 {
		t.Errorf("MaxRetryCount default should be 3, got %d", cfg.MaxRetryCount)
	}
}

func TestRetryBudgetFromEnv(t *testing.T) {
	os.Setenv("MAX_TIMEOUT_RETRIES", "5")
	os.Setenv("MAX_RETRY_COUNT", "7")
	defer func() {
		os.Unsetenv("MAX_TIMEOUT_RETRIES")
		os.Unsetenv("MAX_RETRY_COUNT")
	}()

	cfg := LoadFromEnv()

	if cfg.MaxTimeoutRetries != 5 {
		t.Errorf("MaxTimeoutRetries should be 5, got %d", cfg.MaxTimeoutRetries)
	}
	if cfg.MaxRetryCount != 7 {
		t.Errorf("MaxRetryCount should be 7, got %d", cfg.MaxRetryCount)
	}
}

func TestRetryBudgetFromEnvAllowsZero(t *testing.T) {
	os.Setenv("MAX_TIMEOUT_RETRIES", "0")
	os.Setenv("MAX_RETRY_COUNT", "0")
	defer func() {
		os.Unsetenv("MAX_TIMEOUT_RETRIES")
		os.Unsetenv("MAX_RETRY_COUNT")
	}()

	cfg := LoadFromEnv()

	if cfg.MaxTimeoutRetries != 0 {
		t.Errorf("MaxTimeoutRetries should be 0 (disable retries), got %d", cfg.MaxTimeoutRetries)
	}
	if cfg.MaxRetryCount != 0 {
		t.Errorf("MaxRetryCount should be 0 (disable migration), got %d", cfg.MaxRetryCount)
	}
}

func TestRetryBudgetMerge(t *testing.T) {
	intPtr := func(n int) *int { return &n }

	// nil (flag unset) must keep the defaults.
	cfg := DefaultServerConfig()
	cfg.Merge(&Flags{})
	if cfg.MaxTimeoutRetries != 2 {
		t.Errorf("MaxTimeoutRetries should keep default 2 when flag unset, got %d", cfg.MaxTimeoutRetries)
	}
	if cfg.MaxRetryCount != 3 {
		t.Errorf("MaxRetryCount should keep default 3 when flag unset, got %d", cfg.MaxRetryCount)
	}

	// Explicit 0 is expressible and overrides the default.
	cfg = DefaultServerConfig()
	cfg.Merge(&Flags{MaxTimeoutRetries: intPtr(0), MaxRetryCount: intPtr(0)})
	if cfg.MaxTimeoutRetries != 0 {
		t.Errorf("MaxTimeoutRetries should be 0 when flag set to 0, got %d", cfg.MaxTimeoutRetries)
	}
	if cfg.MaxRetryCount != 0 {
		t.Errorf("MaxRetryCount should be 0 when flag set to 0, got %d", cfg.MaxRetryCount)
	}

	// Positive values pass through.
	cfg = DefaultServerConfig()
	cfg.Merge(&Flags{MaxTimeoutRetries: intPtr(9), MaxRetryCount: intPtr(11)})
	if cfg.MaxTimeoutRetries != 9 {
		t.Errorf("MaxTimeoutRetries should be 9, got %d", cfg.MaxTimeoutRetries)
	}
	if cfg.MaxRetryCount != 11 {
		t.Errorf("MaxRetryCount should be 11, got %d", cfg.MaxRetryCount)
	}
}

func TestBusyTimeoutMerge(t *testing.T) {
	intPtr := func(n int) *int { return &n }

	if got := DefaultServerConfig().BusyTimeoutMS; got != 5000 {
		t.Errorf("BusyTimeoutMS default should be 5000, got %d", got)
	}

	// nil (flag unset) keeps the default.
	cfg := DefaultServerConfig()
	cfg.Merge(&Flags{})
	if cfg.BusyTimeoutMS != 5000 {
		t.Errorf("BusyTimeoutMS should keep default 5000 when flag unset, got %d", cfg.BusyTimeoutMS)
	}

	// A positive value overrides it.
	cfg = DefaultServerConfig()
	cfg.Merge(&Flags{BusyTimeoutMS: intPtr(25)})
	if cfg.BusyTimeoutMS != 25 {
		t.Errorf("BusyTimeoutMS should be 25, got %d", cfg.BusyTimeoutMS)
	}

	// Explicit 0 is expressible: it disables the wait, the setting that makes
	// the submit_conflict path reachable from an E2E burst.
	cfg = DefaultServerConfig()
	cfg.Merge(&Flags{BusyTimeoutMS: intPtr(0)})
	if cfg.BusyTimeoutMS != 0 {
		t.Errorf("BusyTimeoutMS should be 0 when flag set to 0, got %d", cfg.BusyTimeoutMS)
	}
}

func TestBusyTimeoutFromEnv(t *testing.T) {
	os.Setenv("BUSY_TIMEOUT_MS", "250")
	defer os.Unsetenv("BUSY_TIMEOUT_MS")

	if got := LoadFromEnv().BusyTimeoutMS; got != 250 {
		t.Errorf("BusyTimeoutMS should be 250, got %d", got)
	}
}

// TestBusyTimeoutFromEnvInvalidKeepsDefault pins that an unparsable or negative
// BUSY_TIMEOUT_MS keeps the default (5s) rather than being silently coerced to
// a value that changes SQLite's locking behavior.
func TestBusyTimeoutFromEnvInvalidKeepsDefault(t *testing.T) {
	for _, value := range []string{"abc", "-5", "1.5"} {
		os.Setenv("BUSY_TIMEOUT_MS", value)
		if got := LoadFromEnv().BusyTimeoutMS; got != 5000 {
			t.Errorf("BUSY_TIMEOUT_MS=%q should keep default 5000, got %d", value, got)
		}
	}
	os.Unsetenv("BUSY_TIMEOUT_MS")

	// 0 stays expressible: it disables the wait, the E2E trigger setting.
	os.Setenv("BUSY_TIMEOUT_MS", "0")
	defer os.Unsetenv("BUSY_TIMEOUT_MS")
	if got := LoadFromEnv().BusyTimeoutMS; got != 0 {
		t.Errorf("BUSY_TIMEOUT_MS=0 should be honored, got %d", got)
	}
}

// TestParseIntOrLog pins the helper's fallback and that the rejected value is
// reported to the operator rather than dropped silently.
func TestParseIntOrLog(t *testing.T) {
	fallback := 7

	if got := parseIntOrLog("X", "12", fallback); got != 12 {
		t.Errorf("valid integer should parse, got %d", got)
	}

	for _, value := range []string{"abc", "-3", ""} {
		var logged bytes.Buffer
		old := log.Writer()
		log.SetOutput(&logged)
		got := parseIntOrLog("BUSY_TIMEOUT_MS", value, fallback)
		log.SetOutput(old)

		if got != fallback {
			t.Errorf("parseIntOrLog(%q) = %d, want fallback %d", value, got, fallback)
		}
		if !strings.Contains(logged.String(), "BUSY_TIMEOUT_MS") {
			t.Errorf("rejected %q must be reported naming the setting, got log %q", value, logged.String())
		}
	}
}

// TestValidateRejectsNegativeBusyTimeout pins the config-file channel: a
// negative busy_timeout_ms fails startup instead of silently becoming the
// default.
func TestValidateRejectsNegativeBusyTimeout(t *testing.T) {
	cfg := DefaultServerConfig()
	cfg.BusyTimeoutMS = -1
	if err := cfg.Validate(); err == nil {
		t.Fatal("negative BusyTimeoutMS should fail validation")
	}

	// 0 (disable the wait) is valid.
	cfg = DefaultServerConfig()
	cfg.BusyTimeoutMS = 0
	if err := cfg.Validate(); err != nil {
		t.Errorf("BusyTimeoutMS=0 should pass validation: %v", err)
	}
}
