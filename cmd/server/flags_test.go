package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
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

// unsetServerEnv removes keys for the duration of the test; the t.Setenv call
// keeps the cleanup that restores the outer environment.
func unsetServerEnv(t *testing.T, keys ...string) {
	t.Helper()
	for _, key := range keys {
		t.Setenv(key, "")
		if err := os.Unsetenv(key); err != nil {
			t.Fatalf("unset %s: %v", key, err)
		}
	}
}

type portDataDirField struct {
	name       string
	jsonKey    string
	flagName   string
	envKey     string
	defaultVal string
	otherPairs string
	value      func(*config.ServerConfig) string
}

func portDataDirFields() []portDataDirField {
	return []portDataDirField{
		{
			name:       "port",
			jsonKey:    "port",
			flagName:   "--port",
			envKey:     "PORT",
			defaultVal: "8080",
			otherPairs: `"data_dir":"/file/data","tls":{"enabled":false,"min_version":772}`,
			value:      func(cfg *config.ServerConfig) string { return cfg.Port },
		},
		{
			name:       "data_dir",
			jsonKey:    "data_dir",
			flagName:   "--data-dir",
			envKey:     "DATA_DIR",
			defaultVal: "./data",
			otherPairs: `"port":"7000","tls":{"enabled":false,"min_version":772}`,
			value:      func(cfg *config.ServerConfig) string { return cfg.DataDir },
		},
	}
}

func configJSONField(field portDataDirField, include bool, value string) string {
	parts := []string{field.otherPairs}
	if include {
		parts = append([]string{fmt.Sprintf("%q:%q", field.jsonKey, value)}, parts...)
	}
	return "{" + strings.Join(parts, ",") + "}"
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

func TestLoadConfigFile__PortAndDataDirFieldResolution(t *testing.T) {
	inputs := []struct {
		name        string
		include     bool
		value       string
		wantDefault bool
		wantValid   bool
	}{
		{name: "omitted field takes default", include: false, wantDefault: true, wantValid: true},
		{name: "explicit empty string stays empty", include: true, value: "", wantValid: false},
		{name: "non-empty value is kept", include: true, value: "7100", wantValid: true},
	}

	for _, field := range portDataDirFields() {
		field := field
		for _, input := range inputs {
			input := input
			for _, override := range []string{"no startup option", "empty startup option", "non-empty env var"} {
				override := override
				t.Run(field.name+"/"+input.name+"/"+override, func(t *testing.T) {
					clearServerEnv(t)
					body := configJSONField(field, input.include, input.value)
					path := writeServerConfig(t, body)

					flags := &config.Flags{Config: path}
					switch override {
					case "empty startup option":
						flags = parseServerFlags(t, "--config="+path, field.flagName+"=")
					case "non-empty env var":
						t.Setenv(field.envKey, "7101")
					}

					cfg, err := loadConfig(flags)
					if err != nil {
						t.Fatalf("loadConfig: %v", err)
					}
					want := input.value
					if input.wantDefault {
						want = field.defaultVal
					}
					if got := field.value(cfg); got != want {
						t.Errorf("%s = %q, want %q", field.name, got, want)
					}
					validateErr := cfg.Validate()
					if input.wantValid {
						if validateErr != nil {
							t.Fatalf("Validate() = %v, want nil", validateErr)
						}
						return
					}
					if validateErr == nil || !strings.Contains(validateErr.Error(), field.jsonKey) {
						t.Fatalf("Validate() = %v, want error naming %s", validateErr, field.jsonKey)
					}
					after, readErr := os.ReadFile(path)
					if readErr != nil {
						t.Fatalf("read config after rejected load: %v", readErr)
					}
					if string(after) != body {
						t.Errorf("config file changed after rejected load: got %q, want %q", after, body)
					}
				})
			}
		}
	}
}

func TestLoadConfigFile__NonEmptyStartupOptionOverridesFileValues(t *testing.T) {
	clearServerEnv(t)
	path := writeServerConfig(t, `{"port":"7000","data_dir":"/file/data"}`)
	flags := parseServerFlags(t, "--config="+path, "--port=7200", "--data-dir=/flag/data")

	cfg, err := loadConfig(flags)
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if cfg.Port != "7200" {
		t.Errorf("Port = %q, want 7200 from the flag", cfg.Port)
	}
	if cfg.DataDir != "/flag/data" {
		t.Errorf("DataDir = %q, want /flag/data from the flag", cfg.DataDir)
	}
	if err := cfg.Validate(); err != nil {
		t.Errorf("Validate() = %v, want nil", err)
	}
}

func TestLoadConfigFile__RepeatedOptionWithEmptyLastValueCancelsOverride(t *testing.T) {
	for _, field := range portDataDirFields() {
		field := field
		for _, input := range []struct {
			name      string
			include   bool
			value     string
			wantValid bool
		}{
			{name: "omitted field takes default", include: false, wantValid: true},
			{name: "non-empty field keeps file value", include: true, value: "7100", wantValid: true},
			{name: "explicit empty field stays empty", include: true, value: "", wantValid: false},
		} {
			input := input
			t.Run(field.name+"/"+input.name, func(t *testing.T) {
				clearServerEnv(t)
				path := writeServerConfig(t, configJSONField(field, input.include, input.value))
				flags := parseServerFlags(t, "--config="+path, field.flagName+"=9001", field.flagName+"=")

				cfg, err := loadConfig(flags)
				if err != nil {
					t.Fatalf("loadConfig: %v", err)
				}
				want := input.value
				if !input.include {
					want = field.defaultVal
				}
				if got := field.value(cfg); got != want {
					t.Errorf("%s = %q, want %q", field.name, got, want)
				}
				validateErr := cfg.Validate()
				if input.wantValid {
					if validateErr != nil {
						t.Fatalf("Validate() = %v, want nil", validateErr)
					}
					return
				}
				if validateErr == nil || !strings.Contains(validateErr.Error(), field.jsonKey) {
					t.Fatalf("Validate() = %v, want error naming %s", validateErr, field.jsonKey)
				}
			})
		}
	}
}

func TestLoadConfigEnvironment__PortAndDataDirResolution(t *testing.T) {
	for _, field := range portDataDirFields() {
		field := field
		tests := []struct {
			name     string
			envSet   bool
			envValue string
			args     []string
			want     string
		}{
			{name: "unset env takes default", envSet: false, want: field.defaultVal},
			{name: "empty env takes default", envSet: true, envValue: "", want: field.defaultVal},
			{name: "non-empty env is used", envSet: true, envValue: "7100", want: "7100"},
			{name: "non-empty option overrides non-empty env", envSet: true, envValue: "7100", args: []string{field.flagName + "=7200"}, want: "7200"},
			{name: "empty option does not override non-empty env", envSet: true, envValue: "7100", args: []string{field.flagName + "="}, want: "7100"},
			{name: "empty option with unset env takes default", envSet: false, args: []string{field.flagName + "="}, want: field.defaultVal},
			{name: "repeated option last non-empty wins", envSet: true, envValue: "7100", args: []string{field.flagName + "=7200", field.flagName + "=7300"}, want: "7300"},
			{name: "repeated option last empty returns to env value", envSet: true, envValue: "7100", args: []string{field.flagName + "=9001", field.flagName + "="}, want: "7100"},
			{name: "repeated option last empty returns to default", envSet: false, args: []string{field.flagName + "=9001", field.flagName + "="}, want: field.defaultVal},
		}
		for _, tt := range tests {
			tt := tt
			t.Run(field.name+"/"+tt.name, func(t *testing.T) {
				clearServerEnv(t)
				if tt.envSet {
					t.Setenv(field.envKey, tt.envValue)
				} else {
					unsetServerEnv(t, field.envKey)
				}
				flags := parseServerFlags(t, tt.args...)

				cfg, err := loadConfig(flags)
				if err != nil {
					t.Fatalf("loadConfig: %v", err)
				}
				if got := field.value(cfg); got != tt.want {
					t.Errorf("%s = %q, want %q", field.name, got, tt.want)
				}
				if err := cfg.Validate(); err != nil {
					t.Errorf("Validate() = %v, want nil", err)
				}
			})
		}
	}
}

func TestLoadConfig__NegativeBusyTimeoutRejectedAndZeroAccepted(t *testing.T) {
	clearServerEnv(t)
	valid := writeServerConfig(t, `{"port":"7000","data_dir":"/data"}`)
	negativeFile := writeServerConfig(t, `{"port":"7000","data_dir":"/data","busy_timeout_ms":-1}`)
	zeroFile := writeServerConfig(t, `{"port":"7000","data_dir":"/data","busy_timeout_ms":0}`)
	negative := -1
	zero := 0

	tests := []struct {
		name      string
		flags     *config.Flags
		wantValid bool
	}{
		{name: "negative busy timeout from config file is rejected", flags: &config.Flags{Config: negativeFile}},
		{name: "zero busy timeout from config file is accepted", flags: &config.Flags{Config: zeroFile}, wantValid: true},
		{name: "negative busy timeout from option is rejected", flags: &config.Flags{Config: valid, BusyTimeoutMS: &negative}},
		{name: "zero busy timeout from option is accepted", flags: &config.Flags{Config: valid, BusyTimeoutMS: &zero}, wantValid: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := loadConfig(tt.flags)
			if err != nil {
				t.Fatalf("loadConfig: %v", err)
			}
			validateErr := cfg.Validate()
			if tt.wantValid {
				if validateErr != nil {
					t.Fatalf("Validate() = %v, want nil", validateErr)
				}
				return
			}
			if validateErr == nil || !strings.Contains(validateErr.Error(), "busy_timeout_ms") {
				t.Fatalf("Validate() = %v, want error naming busy_timeout_ms", validateErr)
			}
		})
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

func TestLoadConfig__UnknownTLSMinVersionReturnsError(t *testing.T) {
	clearServerEnv(t)
	content := `{"port":"7000","data_dir":"/data","tls":{"enabled":false,"min_version":772}}`
	path := writeServerConfig(t, content)
	tests := []struct {
		name       string
		input      string
		tlsEnabled bool
	}{
		{name: "TLS enabled", input: "TLS1.4", tlsEnabled: true},
		{name: "TLS disabled", input: "TLS1.4", tlsEnabled: false},
		{name: "padded spelling", input: " TLS1.3 ", tlsEnabled: true},
		{name: "pure whitespace", input: "   ", tlsEnabled: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := loadConfig(&config.Flags{
				Config:        path,
				TLSEnabled:    tt.tlsEnabled,
				TLSMinVersion: tt.input,
			})
			if err == nil {
				t.Fatal("loadConfig() error = nil, want unknown TLS version error")
			}
			if cfg != nil {
				t.Fatalf("loadConfig() config = %+v, want nil", cfg)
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
					t.Errorf("loadConfig() error = %q, want it to contain %q", err, want)
				}
			}
			after, readErr := os.ReadFile(path)
			if readErr != nil {
				t.Fatalf("read config after failed load: %v", readErr)
			}
			if string(after) != content {
				t.Errorf("config file changed after failed load: got %q, want %q", after, content)
			}
		})
	}
}

func TestLoadConfig__TLSMinVersionOverridesAndDuplicates(t *testing.T) {
	clearServerEnv(t)
	noTLS := writeServerConfig(t, `{"port":"7000","data_dir":"/data"}`)
	disabled := writeServerConfig(t, `{"port":"7000","data_dir":"/data","tls":{"enabled":false,"min_version":772}}`)
	enabled := writeServerConfig(t, `{"port":"7000","data_dir":"/data","tls":{"enabled":true,"min_version":772}}`)

	tests := []struct {
		name        string
		configPath  string
		args        []string
		wantMin     uint16
		wantEnabled bool
		wantErr     bool
	}{
		{name: "no lower layer defaults to TLS 1.2", configPath: noTLS, wantMin: 0x0303},
		{name: "empty flag keeps no-lower default", configPath: noTLS, args: []string{"--tls-min-version="}, wantMin: 0x0303},
		{name: "unset keeps lower TLS 1.3", configPath: disabled, wantMin: 0x0304},
		{name: "empty flag keeps lower TLS 1.3", configPath: disabled, args: []string{"--tls-min-version="}, wantMin: 0x0304},
		{name: "valid flag overrides lower TLS 1.3", configPath: disabled, args: []string{"--tls-min-version=TLS1.2"}, wantMin: 0x0303},
		{name: "case-insensitive flag overrides lower", configPath: disabled, args: []string{"--tls-min-version=tls13"}, wantMin: 0x0304},
		{name: "numeric spelling overrides lower", configPath: disabled, args: []string{"--tls-min-version=1.2"}, wantMin: 0x0303},
		{name: "valid flag keeps TLS enabled", configPath: enabled, args: []string{"--tls-min-version=TLS1.2"}, wantMin: 0x0303, wantEnabled: true},
		{name: "last valid wins over earlier unknown", configPath: disabled, args: []string{"--tls-min-version=TLS1.4", "--tls-min-version=TLS1.2"}, wantMin: 0x0303},
		{name: "last empty wins over earlier valid", configPath: disabled, args: []string{"--tls-min-version=TLS1.2", "--tls-min-version="}, wantMin: 0x0304},
		{name: "last unknown wins over earlier valid", configPath: disabled, args: []string{"--tls-min-version=TLS1.3", "--tls-min-version=TLS1.4"}, wantErr: true},
		{name: "last whitespace wins over earlier valid", configPath: disabled, args: []string{"--tls-min-version=TLS1.3", "--tls-min-version= TLS1.3 "}, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			args := append([]string{"--config=" + tt.configPath}, tt.args...)
			flags := parseServerFlags(t, args...)
			cfg, err := loadConfig(flags)
			if tt.wantErr {
				if err == nil {
					t.Fatal("loadConfig() error = nil, want unknown TLS version error")
				}
				if cfg != nil {
					t.Fatalf("loadConfig() config = %+v, want nil", cfg)
				}
				for _, want := range []string{"--tls-min-version", "TLS1.0", "TLS1.1", "TLS1.2", "TLS1.3"} {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("loadConfig() error = %q, want it to contain %q", err, want)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("loadConfig() error = %v", err)
			}
			if cfg.TLS == nil {
				t.Fatal("loadConfig() TLS = nil, want config")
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
