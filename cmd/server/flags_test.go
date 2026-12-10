package main

import (
	"flag"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tsic404/rffmpeg/pkg/config"
)

// parseServerFlags installs a private flag set as flag.CommandLine and parses
// args through parseFlags, restoring the process-wide flag and os.Args state
// when the test ends.
func parseServerFlags(t *testing.T, args ...string) *config.Flags {
	t.Helper()
	prevCommandLine := flag.CommandLine
	prevArgs := os.Args
	fs := flag.NewFlagSet("server-flag-test", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	flag.CommandLine = fs
	os.Args = append([]string{"rffmpeg-server"}, args...)
	t.Cleanup(func() {
		flag.CommandLine = prevCommandLine
		os.Args = prevArgs
	})
	return parseFlags()
}

// clearServerEnv removes the environment variables loadConfig's environment
// path reads for the fields these tests assert on.
func clearServerEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{"PORT", "DATA_DIR", "VERSION", "RFFMPEG_SERVER_TOKEN"} {
		t.Setenv(key, "")
	}
}

func writeServerConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write config file: %v", err)
	}
	return path
}

func boolPtr(v bool) *bool { return &v }

func TestParseFlagsAllFields__MapsEveryFlagToConfigFlags(t *testing.T) {
	flags := parseServerFlags(t,
		"--port=9090",
		"--data-dir=/srv/data",
		"--multipart-tmp-dir=/srv/multipart",
		"--busy-timeout-ms=250",
		"--version=2.5.0",
		"--config=/etc/rffmpeg.json",
		"--worker-heartbeat-timeout=45s",
		"--worker-offline-threshold=5m",
		"--worker-health-check-interval=15s",
		"--input-file-ttl=1h",
		"--input-file-cleanup-interval=7m",
		"--job-timeout=1h30m",
		"--schedule-interval=2s",
		"--timeout-check-interval=20s",
		"--max-timeout-retries=4",
		"--max-retry-count=6",
		"--no-worker-job-timeout=90s",
		"--tls",
		"--tls-cert=/etc/cert.pem",
		"--tls-key=/etc/key.pem",
		"--tls-client-ca=/etc/ca.pem",
		"--mtls",
		"--tls-min-version=TLS1.3",
		"--tls-expiration-warning=14",
		"--auth-token=secret-token",
		"--rate-limit-enabled=false",
		"--max-concurrent-jobs-per-client=3",
		"--redis-addr=redis:6379",
		"--shared-fs-roots=/mnt/a,/mnt/b",
	)

	if flags.Port != "9090" {
		t.Errorf("Port = %q, want 9090", flags.Port)
	}
	if flags.DataDir != "/srv/data" {
		t.Errorf("DataDir = %q, want /srv/data", flags.DataDir)
	}
	if flags.MultipartTmpDir != "/srv/multipart" {
		t.Errorf("MultipartTmpDir = %q, want /srv/multipart", flags.MultipartTmpDir)
	}
	if flags.BusyTimeoutMS == nil || *flags.BusyTimeoutMS != 250 {
		t.Errorf("BusyTimeoutMS = %v, want 250", flags.BusyTimeoutMS)
	}
	if flags.Version != "2.5.0" {
		t.Errorf("Version = %q, want 2.5.0", flags.Version)
	}
	if flags.Config != "/etc/rffmpeg.json" {
		t.Errorf("Config = %q, want /etc/rffmpeg.json", flags.Config)
	}
	if flags.WorkerHeartbeatTimeout != "45s" {
		t.Errorf("WorkerHeartbeatTimeout = %q, want 45s", flags.WorkerHeartbeatTimeout)
	}
	if flags.WorkerOfflineThreshold != "5m" {
		t.Errorf("WorkerOfflineThreshold = %q, want 5m", flags.WorkerOfflineThreshold)
	}
	if flags.WorkerHealthCheckInterval != "15s" {
		t.Errorf("WorkerHealthCheckInterval = %q, want 15s", flags.WorkerHealthCheckInterval)
	}
	if flags.InputFileTTL != "1h" {
		t.Errorf("InputFileTTL = %q, want 1h", flags.InputFileTTL)
	}
	if flags.InputFileCleanupInterval != "7m" {
		t.Errorf("InputFileCleanupInterval = %q, want 7m", flags.InputFileCleanupInterval)
	}
	if flags.JobTimeout != "1h30m" {
		t.Errorf("JobTimeout = %q, want 1h30m", flags.JobTimeout)
	}
	if flags.ScheduleInterval != "2s" {
		t.Errorf("ScheduleInterval = %q, want 2s", flags.ScheduleInterval)
	}
	if flags.TimeoutCheckInterval != "20s" {
		t.Errorf("TimeoutCheckInterval = %q, want 20s", flags.TimeoutCheckInterval)
	}
	if flags.MaxTimeoutRetries == nil || *flags.MaxTimeoutRetries != 4 {
		t.Errorf("MaxTimeoutRetries = %v, want 4", flags.MaxTimeoutRetries)
	}
	if flags.MaxRetryCount == nil || *flags.MaxRetryCount != 6 {
		t.Errorf("MaxRetryCount = %v, want 6", flags.MaxRetryCount)
	}
	if flags.NoWorkerJobTimeout != "90s" {
		t.Errorf("NoWorkerJobTimeout = %q, want 90s", flags.NoWorkerJobTimeout)
	}
	if !flags.TLSEnabled {
		t.Error("TLSEnabled = false, want true")
	}
	if flags.TLSCertFile != "/etc/cert.pem" {
		t.Errorf("TLSCertFile = %q, want /etc/cert.pem", flags.TLSCertFile)
	}
	if flags.TLSKeyFile != "/etc/key.pem" {
		t.Errorf("TLSKeyFile = %q, want /etc/key.pem", flags.TLSKeyFile)
	}
	if flags.TLSClientCAFile != "/etc/ca.pem" {
		t.Errorf("TLSClientCAFile = %q, want /etc/ca.pem", flags.TLSClientCAFile)
	}
	if !flags.TLSMTLS {
		t.Error("TLSMTLS = false, want true")
	}
	if flags.TLSMinVersion != "TLS1.3" {
		t.Errorf("TLSMinVersion = %q, want TLS1.3", flags.TLSMinVersion)
	}
	if flags.TLSExpirationWarningDays != 14 {
		t.Errorf("TLSExpirationWarningDays = %d, want 14", flags.TLSExpirationWarningDays)
	}
	if flags.AuthToken != "secret-token" {
		t.Errorf("AuthToken = %q, want secret-token", flags.AuthToken)
	}
	if flags.RateLimitEnabled == nil || *flags.RateLimitEnabled {
		t.Errorf("RateLimitEnabled = %v, want pointer to false", flags.RateLimitEnabled)
	}
	if flags.MaxConcurrentJobsPerClient != 3 {
		t.Errorf("MaxConcurrentJobsPerClient = %d, want 3", flags.MaxConcurrentJobsPerClient)
	}
	if flags.RedisAddr != "redis:6379" {
		t.Errorf("RedisAddr = %q, want redis:6379", flags.RedisAddr)
	}
	if flags.SharedFSRoots != "/mnt/a,/mnt/b" {
		t.Errorf("SharedFSRoots = %q, want /mnt/a,/mnt/b", flags.SharedFSRoots)
	}
}

func TestParseFlagsBusyTimeout__KeepsExplicitZeroAndRejectsNegative(t *testing.T) {
	t.Run("explicit zero", func(t *testing.T) {
		flags := parseServerFlags(t, "--busy-timeout-ms=0")
		if flags.BusyTimeoutMS == nil {
			t.Fatal("BusyTimeoutMS = nil, want pointer to 0")
		}
		if *flags.BusyTimeoutMS != 0 {
			t.Fatalf("BusyTimeoutMS = %d, want 0", *flags.BusyTimeoutMS)
		}
	})

	t.Run("negative", func(t *testing.T) {
		flags := parseServerFlags(t, "--busy-timeout-ms=-1")
		if flags.BusyTimeoutMS != nil {
			t.Fatalf("BusyTimeoutMS = %d, want nil (rejected)", *flags.BusyTimeoutMS)
		}
	})

	t.Run("non integer", func(t *testing.T) {
		flags := parseServerFlags(t, "--busy-timeout-ms=soon")
		if flags.BusyTimeoutMS != nil {
			t.Fatalf("BusyTimeoutMS = %d, want nil (rejected)", *flags.BusyTimeoutMS)
		}
	})
}

func TestParseFlagsRetryBudgets__KeepExplicitZeroAndRejectInvalidValues(t *testing.T) {
	t.Run("zero retries", func(t *testing.T) {
		flags := parseServerFlags(t, "--max-timeout-retries=0", "--max-retry-count=0")
		if flags.MaxTimeoutRetries == nil || *flags.MaxTimeoutRetries != 0 {
			t.Errorf("MaxTimeoutRetries = %v, want pointer to 0", flags.MaxTimeoutRetries)
		}
		if flags.MaxRetryCount == nil || *flags.MaxRetryCount != 0 {
			t.Errorf("MaxRetryCount = %v, want pointer to 0", flags.MaxRetryCount)
		}
	})

	t.Run("negative max-retry-count", func(t *testing.T) {
		flags := parseServerFlags(t, "--max-retry-count=-1")
		if flags.MaxRetryCount != nil {
			t.Fatalf("MaxRetryCount = %d, want nil (rejected)", *flags.MaxRetryCount)
		}
	})

	t.Run("non integer max-retry-count", func(t *testing.T) {
		flags := parseServerFlags(t, "--max-retry-count=three")
		if flags.MaxRetryCount != nil {
			t.Fatalf("MaxRetryCount = %d, want nil (rejected)", *flags.MaxRetryCount)
		}
	})

	t.Run("negative max-timeout-retries", func(t *testing.T) {
		flags := parseServerFlags(t, "--max-timeout-retries=-2")
		if flags.MaxTimeoutRetries != nil {
			t.Fatalf("MaxTimeoutRetries = %d, want nil (rejected)", *flags.MaxTimeoutRetries)
		}
	})
}

func TestParseFlagsRateLimitEnabled__DistinguishesUnsetBareTrueAndExplicitFalse(t *testing.T) {
	t.Run("unset", func(t *testing.T) {
		flags := parseServerFlags(t)
		if flags.RateLimitEnabled != nil {
			t.Fatalf("RateLimitEnabled = %v, want nil (flag not given)", *flags.RateLimitEnabled)
		}
	})

	t.Run("bare form enables", func(t *testing.T) {
		flags := parseServerFlags(t, "--rate-limit-enabled")
		if flags.RateLimitEnabled == nil || !*flags.RateLimitEnabled {
			t.Fatalf("RateLimitEnabled = %v, want pointer to true", flags.RateLimitEnabled)
		}
	})

	t.Run("explicit false disables", func(t *testing.T) {
		flags := parseServerFlags(t, "--rate-limit-enabled=false")
		if flags.RateLimitEnabled == nil || *flags.RateLimitEnabled {
			t.Fatalf("RateLimitEnabled = %v, want pointer to false", flags.RateLimitEnabled)
		}
	})
}

func TestOptionalBoolFlagString__RendersUnsetAsEmptyAndExplicitBool(t *testing.T) {
	var target *bool
	f := optionalBoolFlag{target: &target}
	if got := f.String(); got != "" {
		t.Fatalf("String() = %q, want empty for unset target", got)
	}
	if got := (optionalBoolFlag{}).String(); got != "" {
		t.Fatalf("String() = %q, want empty for nil target", got)
	}

	if err := f.Set("true"); err != nil {
		t.Fatalf("Set(true): %v", err)
	}
	if got := f.String(); got != "true" {
		t.Fatalf("String() = %q, want true", got)
	}

	if err := f.Set("false"); err != nil {
		t.Fatalf("Set(false): %v", err)
	}
	if got := f.String(); got != "false" {
		t.Fatalf("String() = %q, want false", got)
	}
}

func TestOptionalBoolFlagSet__StoresParsedValueAndRejectsInvalidInput(t *testing.T) {
	var target *bool
	f := optionalBoolFlag{target: &target}

	if err := f.Set("true"); err != nil {
		t.Fatalf("Set(true): %v", err)
	}
	if target == nil || !*target {
		t.Fatalf("target = %v, want pointer to true", target)
	}

	if err := f.Set("false"); err != nil {
		t.Fatalf("Set(false): %v", err)
	}
	if target == nil || *target {
		t.Fatalf("target = %v, want pointer to false", target)
	}

	if err := f.Set("maybe"); err == nil {
		t.Fatal("Set(maybe) = nil error, want parse error")
	}
	if target == nil || *target {
		t.Fatalf("target changed by rejected value: %v", target)
	}
}

func TestOptionalBoolFlagIsBoolFlag__AcceptsBareForm(t *testing.T) {
	if !(optionalBoolFlag{}).IsBoolFlag() {
		t.Fatal("IsBoolFlag() = false, want true so the bare form parses")
	}
}

func TestLoadConfigFile__ConfigFileOutranksEnvironment(t *testing.T) {
	clearServerEnv(t)
	path := writeServerConfig(t, `{
		"port": "7000",
		"data_dir": "/file/data",
		"version": "2.0.0",
		"auth_token": "file-token"
	}`)
	t.Setenv("PORT", "7100")
	t.Setenv("DATA_DIR", "/env/data")
	t.Setenv("VERSION", "env-version")
	t.Setenv("RFFMPEG_SERVER_TOKEN", "env-token")

	cfg, err := loadConfig(&config.Flags{Config: path})
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if cfg.Port != "7000" {
		t.Errorf("Port = %q, want 7000 from the config file", cfg.Port)
	}
	if cfg.DataDir != "/file/data" {
		t.Errorf("DataDir = %q, want /file/data from the config file", cfg.DataDir)
	}
	if cfg.Version != "2.0.0" {
		t.Errorf("Version = %q, want 2.0.0 from the config file", cfg.Version)
	}
	if cfg.AuthToken != "file-token" {
		t.Errorf("AuthToken = %q, want file-token from the config file", cfg.AuthToken)
	}
}

func TestLoadConfigFile__FlagsOutrankConfigFile(t *testing.T) {
	clearServerEnv(t)
	path := writeServerConfig(t, `{
		"port": "7000",
		"version": "2.0.0",
		"rate_limit_enabled": true
	}`)
	t.Setenv("PORT", "7100")

	cfg, err := loadConfig(&config.Flags{
		Config:           path,
		Port:             "7200",
		DataDir:          "/flag/data",
		RateLimitEnabled: boolPtr(false),
	})
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if cfg.Port != "7200" {
		t.Errorf("Port = %q, want 7200 from the flag", cfg.Port)
	}
	if cfg.DataDir != "/flag/data" {
		t.Errorf("DataDir = %q, want /flag/data from the flag", cfg.DataDir)
	}
	if cfg.Version != "2.0.0" {
		t.Errorf("Version = %q, want 2.0.0 from the config file", cfg.Version)
	}
	if cfg.RateLimitEnabled {
		t.Error("RateLimitEnabled = true, want explicit --rate-limit-enabled=false to win")
	}
}

func TestLoadConfigFile__EmptyFieldsTakeServerDefaults(t *testing.T) {
	clearServerEnv(t)
	path := writeServerConfig(t, `{"port": "", "data_dir": "", "version": ""}`)

	cfg, err := loadConfig(&config.Flags{Config: path})
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if cfg.Port != "8080" {
		t.Errorf("Port = %q, want 8080 default", cfg.Port)
	}
	if cfg.DataDir != "./data" {
		t.Errorf("DataDir = %q, want ./data default", cfg.DataDir)
	}
	if cfg.Version != "1.0.0" {
		t.Errorf("Version = %q, want 1.0.0 default", cfg.Version)
	}
}

func TestLoadConfigEnvironment__FlagsMergeOntoEnvironmentValues(t *testing.T) {
	clearServerEnv(t)
	t.Setenv("PORT", "7777")
	t.Setenv("DATA_DIR", "/env/data")

	cfg, err := loadConfig(&config.Flags{Version: "3.0.0"})
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if cfg.Port != "7777" {
		t.Errorf("Port = %q, want 7777 from the environment", cfg.Port)
	}
	if cfg.DataDir != "/env/data" {
		t.Errorf("DataDir = %q, want /env/data from the environment", cfg.DataDir)
	}
	if cfg.Version != "3.0.0" {
		t.Errorf("Version = %q, want 3.0.0 from the flag", cfg.Version)
	}
}

func TestLoadConfigMissingFile__ReturnsLoadError(t *testing.T) {
	clearServerEnv(t)
	missing := filepath.Join(t.TempDir(), "absent.json")

	cfg, err := loadConfig(&config.Flags{Config: missing})
	if err == nil {
		t.Fatal("loadConfig = nil error, want missing-config-file error")
	}
	if cfg != nil {
		t.Fatalf("loadConfig config = %+v, want nil", cfg)
	}
	if !strings.Contains(err.Error(), "failed to load config file") {
		t.Fatalf("error = %q, want it to name the config-file load failure", err)
	}
}
