package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	tlspkg "github.com/tsic404/rffmpeg/pkg/tls"
)

// ServerConfig holds the complete server configuration
type ServerConfig struct {
	// Server settings
	Port    string `json:"port" yaml:"port"`
	DataDir string `json:"data_dir" yaml:"data_dir"`
	// MultipartTmpDir is where multipart upload bodies spill once they exceed
	// the in-memory parse threshold. Empty defers to the data directory's
	// filesystem at startup; the OS temp dir (/tmp) is often a small tmpfs
	// that drops large worker outputs.
	MultipartTmpDir string `json:"multipart_tmp_dir" yaml:"multipart_tmp_dir"`
	Version         string `json:"version" yaml:"version"`

	// BusyTimeoutMS is how long a SQLite writer waits for a held write lock
	// before failing with SQLITE_BUSY. The default absorbs a concurrent
	// submission burst; 0 disables the wait, which surfaces that contention as
	// a retryable 429 (submit_conflict) — the setting E2E tests use to reach
	// the path without the 5s lock queue.
	BusyTimeoutMS int `json:"busy_timeout_ms" yaml:"busy_timeout_ms"`

	// Authentication settings
	AuthToken string `json:"auth_token" yaml:"auth_token"` // PSK token for authentication

	// Worker management settings
	WorkerHeartbeatTimeout    time.Duration `json:"worker_heartbeat_timeout" yaml:"worker_heartbeat_timeout"`
	WorkerOfflineThreshold    time.Duration `json:"worker_offline_threshold" yaml:"worker_offline_threshold"`
	WorkerHealthCheckInterval time.Duration `json:"worker_health_check_interval" yaml:"worker_health_check_interval"`
	// MaxRetryCount bounds how many times the health monitor may migrate a
	// job from a failed worker before failing it. 0 disables migration.
	MaxRetryCount int `json:"max_retry_count" yaml:"max_retry_count"`
	// ThroughputScale is a fault-injection switch for the slow-worker eviction
	// path: heartbeats from the listed workers report scaled throughput, so an
	// E2E run can cross the eviction threshold without a genuinely slow worker.
	// Syntax: "<worker>=<factor>[@<window>][,<worker>=<factor>...]" — see
	// workerhealth.ParseThroughputScale. Empty disables injection.
	ThroughputScale string `json:"throughput_scale" yaml:"throughput_scale"`

	// Input file persistence settings. Uploaded input blobs are
	// content-addressed and would otherwise accumulate without bound; a
	// background sweeper removes blobs unused for InputFileTTL (0 disables).
	InputFileTTL             time.Duration `json:"input_file_ttl" yaml:"input_file_ttl"`
	InputFileCleanupInterval time.Duration `json:"input_file_cleanup_interval" yaml:"input_file_cleanup_interval"`

	// SharedFSRoots declares the shared filesystem path space this deployment
	// serves: a comma-separated list of root paths. The same declaration must be
	// given to the workers. Empty declares nothing, and the pass-through mode
	// then has no legal path at all — it never falls back to "any absolute
	// path".
	SharedFSRoots string `json:"shared_fs_roots" yaml:"shared_fs_roots"`

	// WebSocket settings
	AllowedOrigins []string `json:"allowed_origins" yaml:"allowed_origins"`

	// Scheduler settings
	JobTimeout           time.Duration `json:"job_timeout" yaml:"job_timeout"`
	ScheduleInterval     time.Duration `json:"schedule_interval" yaml:"schedule_interval"`
	TimeoutCheckInterval time.Duration `json:"timeout_check_interval" yaml:"timeout_check_interval"`
	MaxJobsPerWorker     int           `json:"max_jobs_per_worker" yaml:"max_jobs_per_worker"`
	// NoWorkerJobTimeout fails pending jobs waiting longer than this with no
	// schedulable worker (all offline/evicted) as NO_WORKER_AVAILABLE.
	// 0 disables the check.
	NoWorkerJobTimeout time.Duration `json:"no_worker_job_timeout" yaml:"no_worker_job_timeout"`
	// MaxTimeoutRetries bounds how many times the scheduler may requeue a
	// timed-out job before failing it as TIMEOUT. 0 fails on first timeout.
	MaxTimeoutRetries int `json:"max_timeout_retries" yaml:"max_timeout_retries"`

	// Rate limit settings (per-client)
	RateLimitEnabled           bool `json:"rate_limit_enabled" yaml:"rate_limit_enabled"`
	MaxConcurrentJobsPerClient int  `json:"max_concurrent_jobs_per_client" yaml:"max_concurrent_jobs_per_client"`

	// Redis settings for distributed rate limiting (optional)
	RedisAddr     string `json:"redis_addr" yaml:"redis_addr"`
	RedisPassword string `json:"redis_password" yaml:"redis_password"`
	RedisDB       int    `json:"redis_db" yaml:"redis_db"`

	// TLS configuration
	TLS *tlspkg.Config `json:"tls" yaml:"tls"`
}

// Flags holds command-line flag values for merging into ServerConfig
type Flags struct {
	Port            string
	DataDir         string
	MultipartTmpDir string
	Version         string
	// BusyTimeoutMS is a *int like the retry budgets below: nil means "flag
	// not set", so 0 (disable the SQLite busy wait) stays expressible.
	BusyTimeoutMS             *int
	Config                    string
	AuthToken                 string
	WorkerHeartbeatTimeout    string
	WorkerOfflineThreshold    string
	WorkerHealthCheckInterval string
	InputFileTTL              string
	InputFileCleanupInterval  string
	JobTimeout                string
	ScheduleInterval          string
	TimeoutCheckInterval      string
	MaxJobsPerWorker          int
	NoWorkerJobTimeout        string
	// Retry budgets use pointers: nil means "flag not set", so 0 stays an
	// expressible value (disable retries/migration) unlike MaxJobsPerWorker,
	// where 0 already means unset.
	MaxTimeoutRetries        *int
	MaxRetryCount            *int
	TLSEnabled               bool
	TLSCertFile              string
	TLSKeyFile               string
	TLSClientCAFile          string
	TLSMTLS                  bool
	TLSMinVersion            string
	TLSExpirationWarningDays int
	AllowedOrigins           []string
	// RateLimitEnabled is tri-state for the same reason as the retry budgets:
	// nil means "flag not set" so a config file or environment value of false
	// survives Merge, while an explicit --rate-limit-enabled=false still
	// overrides it.
	RateLimitEnabled           *bool
	MaxConcurrentJobsPerClient int
	RedisAddr                  string
	// SharedFSRoots declares the shared filesystem path space (C-107).
	SharedFSRoots string
}

// DefaultServerConfig returns a ServerConfig with sensible defaults
func DefaultServerConfig() *ServerConfig {
	return &ServerConfig{
		Port:                       "8080",
		DataDir:                    "./data",
		Version:                    "1.0.0",
		BusyTimeoutMS:              5000,             // SQLite busy timeout: 5s absorbs a submission burst
		WorkerHeartbeatTimeout:     90 * time.Second, // Mark offline after 90s without heartbeat
		WorkerOfflineThreshold:     10 * time.Minute, // Remove from pool after 10 min offline
		WorkerHealthCheckInterval:  30 * time.Second, // Check worker health every 30s
		InputFileTTL:               24 * time.Hour,   // Evict input blobs unused for 24h
		InputFileCleanupInterval:   10 * time.Minute, // Sweep input blobs every 10m
		JobTimeout:                 30 * time.Minute, // Job timeout after 30 minutes
		ScheduleInterval:           5 * time.Second,  // Schedule jobs every 5 seconds
		TimeoutCheckInterval:       30 * time.Second, // Check for timeouts every 30 seconds
		MaxJobsPerWorker:           1,                // One job at a time per worker by default
		NoWorkerJobTimeout:         2 * time.Minute,  // Fail jobs pending >2m with no schedulable worker
		MaxTimeoutRetries:          2,                // Requeue a timed-out job at most twice before failing
		MaxRetryCount:              3,                // Migrate a job at most 3 times before failing
		RateLimitEnabled:           true,             // Enable per-client rate limiting by default
		MaxConcurrentJobsPerClient: 10,               // Max 10 concurrent jobs per client
		TLS:                        tlspkg.DefaultConfig(),
	}
}

// LoadFromFile loads configuration from a JSON file
func LoadFromFile(path string) (*ServerConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("failed to read config file: %w", err)
	}

	config := DefaultServerConfig()
	data = normalizeJSONDurations(data)
	if err := json.Unmarshal(data, config); err != nil {
		return nil, fmt.Errorf("failed to parse config file: %w", err)
	}

	// Ensure TLS is never nil (handles "tls": null in config file)
	if config.TLS == nil {
		config.TLS = tlspkg.DefaultConfig()
	}

	return config, nil
}

// normalizeJSONDurations rewrites human-readable duration strings in a config
// file into the integer nanoseconds encoding/json expects for time.Duration.
// Env and flag paths already accept values like "30s", and a config file that
// rejected them would force operators to hand-convert units. Invalid or
// negative strings log and keep the default, matching parseDurationOrLog.
// Non-object input is returned unchanged so the final Unmarshal reports the
// usual syntax/type error.
func normalizeJSONDurations(data []byte) []byte {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return data
	}

	defaults := DefaultServerConfig()
	durationFields := map[string]time.Duration{
		"worker_heartbeat_timeout":     defaults.WorkerHeartbeatTimeout,
		"worker_offline_threshold":     defaults.WorkerOfflineThreshold,
		"worker_health_check_interval": defaults.WorkerHealthCheckInterval,
		"input_file_ttl":               defaults.InputFileTTL,
		"input_file_cleanup_interval":  defaults.InputFileCleanupInterval,
		"job_timeout":                  defaults.JobTimeout,
		"schedule_interval":            defaults.ScheduleInterval,
		"timeout_check_interval":       defaults.TimeoutCheckInterval,
		"no_worker_job_timeout":        defaults.NoWorkerJobTimeout,
	}

	changed := false
	for key, fallback := range durationFields {
		value, ok := raw[key]
		if !ok {
			continue
		}
		if normalized, ok := normalizeJSONDuration(key, value, fallback); ok {
			raw[key] = normalized
			changed = true
		}
	}

	if tlsValue, ok := raw["tls"]; ok {
		var tlsFields map[string]json.RawMessage
		if err := json.Unmarshal(tlsValue, &tlsFields); err == nil {
			if value, ok := tlsFields["expiration_check_interval"]; ok {
				fallback := tlspkg.DefaultConfig().ExpirationCheckInterval
				if normalized, ok := normalizeJSONDuration("tls.expiration_check_interval", value, fallback); ok {
					tlsFields["expiration_check_interval"] = normalized
					if encoded, err := json.Marshal(tlsFields); err == nil {
						raw["tls"] = encoded
						changed = true
					}
				}
			}
		}
	}

	if !changed {
		return data
	}
	normalized, err := json.Marshal(raw)
	if err != nil {
		return data
	}
	return normalized
}

func normalizeJSONDuration(name string, value json.RawMessage, fallback time.Duration) (json.RawMessage, bool) {
	trimmed := bytes.TrimSpace(value)
	if len(trimmed) == 0 || trimmed[0] != '"' {
		return nil, false
	}
	var text string
	if err := json.Unmarshal(trimmed, &text); err != nil {
		return nil, false
	}
	d := parseDurationOrLog(name, text, fallback)
	return json.RawMessage(strconv.FormatInt(int64(d), 10)), true
}

// LoadFromEnv loads configuration from environment variables

// parseDurationOrLog parses a duration env var / flag value. On failure it
// logs and returns fallback instead of silently ignoring the setting:
// a typo like "30 mintes" must be visible to the operator.
func parseDurationOrLog(name, value string, fallback time.Duration) time.Duration {
	d, err := time.ParseDuration(value)
	if err != nil {
		log.Printf("Config: invalid duration for %s=%q (%v); keeping default %s", name, value, err, fallback)
		return fallback
	}
	if d < 0 {
		log.Printf("Config: negative duration for %s=%q is not supported; keeping default %s", name, value, fallback)
		return fallback
	}
	return d
}

// parseIntOrLog parses a non-negative integer env var. On failure it logs and
// returns fallback instead of silently ignoring the setting: a typo like
// BUSY_TIMEOUT_MS=abc must be visible to the operator.
func parseIntOrLog(name, value string, fallback int) int {
	n, err := strconv.Atoi(value)
	if err != nil {
		log.Printf("Config: invalid integer for %s=%q (%v); keeping default %d", name, value, err, fallback)
		return fallback
	}
	if n < 0 {
		log.Printf("Config: negative integer for %s=%q is not supported; keeping default %d", name, value, fallback)
		return fallback
	}
	return n
}

// parseBoolEnv reads a symmetric boolean env var: accepts 1/true/yes/on and
// 0/false/no/off (case-insensitive). Unrecognized values are logged and the
// current value kept.
func parseBoolEnv(name, value string, current bool) bool {
	switch strings.ToLower(value) {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		log.Printf("Config: invalid boolean for %s=%q; keeping current value %v", name, value, current)
		return current
	}
}

func LoadFromEnv() *ServerConfig {
	config := DefaultServerConfig()

	if port := os.Getenv("PORT"); port != "" {
		config.Port = port
	}
	if dataDir := os.Getenv("DATA_DIR"); dataDir != "" {
		config.DataDir = dataDir
	}
	if multipartTmpDir := os.Getenv("MULTIPART_TMP_DIR"); multipartTmpDir != "" {
		config.MultipartTmpDir = multipartTmpDir
	}
	if version := os.Getenv("VERSION"); version != "" {
		config.Version = version
	}
	if busyTimeout := os.Getenv("BUSY_TIMEOUT_MS"); busyTimeout != "" {
		config.BusyTimeoutMS = parseIntOrLog("BUSY_TIMEOUT_MS", busyTimeout, config.BusyTimeoutMS)
	}

	// Authentication token
	if authToken := os.Getenv("RFFMPEG_SERVER_TOKEN"); authToken != "" {
		config.AuthToken = authToken
	}
	// Worker management durations — parse errors are logged, not swallowed.
	if v := os.Getenv("WORKER_HEARTBEAT_TIMEOUT"); v != "" {
		config.WorkerHeartbeatTimeout = parseDurationOrLog("WORKER_HEARTBEAT_TIMEOUT", v, config.WorkerHeartbeatTimeout)
	}
	if v := os.Getenv("WORKER_OFFLINE_THRESHOLD"); v != "" {
		config.WorkerOfflineThreshold = parseDurationOrLog("WORKER_OFFLINE_THRESHOLD", v, config.WorkerOfflineThreshold)
	}
	if v := os.Getenv("WORKER_HEALTH_CHECK_INTERVAL"); v != "" {
		config.WorkerHealthCheckInterval = parseDurationOrLog("WORKER_HEALTH_CHECK_INTERVAL", v, config.WorkerHealthCheckInterval)
	}
	if v := os.Getenv("INPUT_FILE_TTL"); v != "" {
		config.InputFileTTL = parseDurationOrLog("INPUT_FILE_TTL", v, config.InputFileTTL)
	}
	if v := os.Getenv("INPUT_FILE_CLEANUP_INTERVAL"); v != "" {
		config.InputFileCleanupInterval = parseDurationOrLog("INPUT_FILE_CLEANUP_INTERVAL", v, config.InputFileCleanupInterval)
	}
	if v := os.Getenv("JOB_TIMEOUT"); v != "" {
		config.JobTimeout = parseDurationOrLog("JOB_TIMEOUT", v, config.JobTimeout)
	}
	if v := os.Getenv("SCHEDULE_INTERVAL"); v != "" {
		config.ScheduleInterval = parseDurationOrLog("SCHEDULE_INTERVAL", v, config.ScheduleInterval)
	}
	if v := os.Getenv("TIMEOUT_CHECK_INTERVAL"); v != "" {
		config.TimeoutCheckInterval = parseDurationOrLog("TIMEOUT_CHECK_INTERVAL", v, config.TimeoutCheckInterval)
	}
	if v := os.Getenv("NO_WORKER_JOB_TIMEOUT"); v != "" {
		config.NoWorkerJobTimeout = parseDurationOrLog("NO_WORKER_JOB_TIMEOUT", v, config.NoWorkerJobTimeout)
	}
	if maxJobs := os.Getenv("MAX_JOBS_PER_WORKER"); maxJobs != "" {
		if n, err := strconv.Atoi(maxJobs); err == nil && n > 0 {
			config.MaxJobsPerWorker = n
		}
	}
	// Retry budgets — 0 is a valid value (disables the respective retry),
	// so these are parsed as non-negative ints, not >0 like the count above.
	if v := os.Getenv("MAX_TIMEOUT_RETRIES"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			config.MaxTimeoutRetries = n
		}
	}
	if v := os.Getenv("MAX_RETRY_COUNT"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			config.MaxRetryCount = n
		}
	}
	// Slow-node eviction fault injection; the value is parsed at startup so a
	// typo aborts the server instead of silently disabling the injection.
	if v := os.Getenv("RFFMPEG_THROUGHPUT_SCALE"); v != "" {
		config.ThroughputScale = v
	}

	// Rate limit environment variables — symmetric boolean
	if v := os.Getenv("RATE_LIMIT_ENABLED"); v != "" {
		config.RateLimitEnabled = parseBoolEnv("RATE_LIMIT_ENABLED", v, config.RateLimitEnabled)
	}
	if maxPerClient := os.Getenv("MAX_CONCURRENT_JOBS_PER_CLIENT"); maxPerClient != "" {
		if n, err := strconv.Atoi(maxPerClient); err == nil && n > 0 {
			config.MaxConcurrentJobsPerClient = n
		}
	}

	// Redis environment variables (optional, for distributed rate limiting)
	if redisAddr := os.Getenv("REDIS_ADDR"); redisAddr != "" {
		config.RedisAddr = redisAddr
	}
	if redisPassword := os.Getenv("REDIS_PASSWORD"); redisPassword != "" {
		config.RedisPassword = redisPassword
	}
	if redisDB := os.Getenv("REDIS_DB"); redisDB != "" {
		if n, err := strconv.Atoi(redisDB); err == nil {
			config.RedisDB = n
		}
	}
	// TLS environment variables — symmetric boolean
	if v := os.Getenv("TLS_ENABLED"); v != "" {
		config.TLS.Enabled = parseBoolEnv("TLS_ENABLED", v, config.TLS.Enabled)
	}

	// TLS environment variables (ENABLED handled above as a symmetric boolean)
	if certFile := os.Getenv("TLS_CERT_FILE"); certFile != "" {
		config.TLS.CertFile = certFile
	}
	if keyFile := os.Getenv("TLS_KEY_FILE"); keyFile != "" {
		config.TLS.KeyFile = keyFile
	}
	if clientCAFile := os.Getenv("TLS_CLIENT_CA_FILE"); clientCAFile != "" {
		config.TLS.ClientCAFile = clientCAFile
	}
	if mtls := os.Getenv("TLS_MTLS"); mtls == "true" || mtls == "1" {
		config.TLS.MTLS = true
	}

	// Shared filesystem path space declaration. The same value must be given to
	// every worker; an empty value leaves the pass-through mode with no legal
	// path (fail-closed).
	if roots := os.Getenv("RFFMPEG_SHARED_FS_ROOTS"); roots != "" {
		config.SharedFSRoots = roots
	}

	// WebSocket allowed origins (comma-separated)
	if origins := os.Getenv("ALLOWED_ORIGINS"); origins != "" {
		config.AllowedOrigins = strings.Split(origins, ",")
	}

	return config
}

// Merge merges command-line flags into the configuration. Invalid flag values
// that cannot be safely defaulted (an unknown TLS version) return an error
// before any flags are applied.
func (c *ServerConfig) Merge(flags *Flags) error {
	var tlsMinVersion uint16
	if flags.TLSMinVersion != "" {
		version, err := parseTLSVersion(flags.TLSMinVersion)
		if err != nil {
			return err
		}
		tlsMinVersion = version
	}

	if flags.Port != "" {
		c.Port = flags.Port
	}
	if flags.DataDir != "" {
		c.DataDir = flags.DataDir
	}
	if flags.MultipartTmpDir != "" {
		c.MultipartTmpDir = flags.MultipartTmpDir
	}
	if flags.Version != "" {
		c.Version = flags.Version
	}
	if flags.BusyTimeoutMS != nil {
		c.BusyTimeoutMS = *flags.BusyTimeoutMS
	}
	if flags.AuthToken != "" {
		c.AuthToken = flags.AuthToken
	}

	// Worker management flags — parse errors are logged, not swallowed
	if flags.WorkerHeartbeatTimeout != "" {
		c.WorkerHeartbeatTimeout = parseDurationOrLog("worker-heartbeat-timeout", flags.WorkerHeartbeatTimeout, c.WorkerHeartbeatTimeout)
	}
	if flags.WorkerOfflineThreshold != "" {
		c.WorkerOfflineThreshold = parseDurationOrLog("worker-offline-threshold", flags.WorkerOfflineThreshold, c.WorkerOfflineThreshold)
	}
	if flags.WorkerHealthCheckInterval != "" {
		c.WorkerHealthCheckInterval = parseDurationOrLog("worker-health-check-interval", flags.WorkerHealthCheckInterval, c.WorkerHealthCheckInterval)
	}
	if flags.InputFileTTL != "" {
		c.InputFileTTL = parseDurationOrLog("input-file-ttl", flags.InputFileTTL, c.InputFileTTL)
	}
	if flags.InputFileCleanupInterval != "" {
		c.InputFileCleanupInterval = parseDurationOrLog("input-file-cleanup-interval", flags.InputFileCleanupInterval, c.InputFileCleanupInterval)
	}

	// Scheduler flags
	if flags.JobTimeout != "" {
		c.JobTimeout = parseDurationOrLog("job-timeout", flags.JobTimeout, c.JobTimeout)
	}
	if flags.ScheduleInterval != "" {
		c.ScheduleInterval = parseDurationOrLog("schedule-interval", flags.ScheduleInterval, c.ScheduleInterval)
	}
	if flags.TimeoutCheckInterval != "" {
		c.TimeoutCheckInterval = parseDurationOrLog("timeout-check-interval", flags.TimeoutCheckInterval, c.TimeoutCheckInterval)
	}
	if flags.NoWorkerJobTimeout != "" {
		c.NoWorkerJobTimeout = parseDurationOrLog("no-worker-job-timeout", flags.NoWorkerJobTimeout, c.NoWorkerJobTimeout)
	}
	if flags.MaxJobsPerWorker > 0 {
		c.MaxJobsPerWorker = flags.MaxJobsPerWorker
	}

	// Retry budgets — nil means "flag not set", so 0 stays expressible.
	if flags.MaxTimeoutRetries != nil {
		c.MaxTimeoutRetries = *flags.MaxTimeoutRetries
	}
	if flags.MaxRetryCount != nil {
		c.MaxRetryCount = *flags.MaxRetryCount
	}

	// Rate limit flags
	if flags.RateLimitEnabled != nil {
		c.RateLimitEnabled = *flags.RateLimitEnabled
	}
	if flags.MaxConcurrentJobsPerClient > 0 {
		c.MaxConcurrentJobsPerClient = flags.MaxConcurrentJobsPerClient
	}
	if flags.RedisAddr != "" {
		c.RedisAddr = flags.RedisAddr
	}
	if flags.SharedFSRoots != "" {
		c.SharedFSRoots = flags.SharedFSRoots
	}

	// TLS flags - ensure TLS config exists
	if c.TLS == nil {
		c.TLS = tlspkg.DefaultConfig()
	}

	if flags.TLSEnabled {
		c.TLS.Enabled = true
	}
	if flags.TLSCertFile != "" {
		c.TLS.CertFile = flags.TLSCertFile
	}
	if flags.TLSKeyFile != "" {
		c.TLS.KeyFile = flags.TLSKeyFile
	}
	if flags.TLSClientCAFile != "" {
		c.TLS.ClientCAFile = flags.TLSClientCAFile
	}
	if flags.TLSMTLS {
		c.TLS.MTLS = true
	}
	if flags.TLSMinVersion != "" {
		c.TLS.MinVersion = tlsMinVersion
	}
	if flags.TLSExpirationWarningDays > 0 {
		c.TLS.ExpirationWarningDays = flags.TLSExpirationWarningDays
	}

	return nil
}

// Validate validates the server configuration
func (c *ServerConfig) Validate() error {
	if c.Port == "" {
		return fmt.Errorf("port is required")
	}
	if c.DataDir == "" {
		return fmt.Errorf("data directory is required")
	}
	// 0 is meaningful (disable the SQLite busy wait) but a negative value
	// cannot be honored; reject it loudly rather than let it fall back to the
	// default silently, the way a mistyped env var would.
	if c.BusyTimeoutMS < 0 {
		return fmt.Errorf("busy_timeout_ms must not be negative (got %d)", c.BusyTimeoutMS)
	}

	// Validate TLS config if enabled
	if c.TLS != nil {
		if err := c.TLS.Validate(); err != nil {
			return fmt.Errorf("TLS configuration error: %w", err)
		}
	}

	return nil
}

// ResolvePaths resolves relative paths to absolute paths based on a base directory
func (c *ServerConfig) ResolvePaths(baseDir string) error {
	var err error

	c.DataDir, err = resolvePath(c.DataDir, baseDir)
	if err != nil {
		return err
	}

	if c.MultipartTmpDir != "" {
		c.MultipartTmpDir, err = resolvePath(c.MultipartTmpDir, baseDir)
		if err != nil {
			return err
		}
	}

	if c.TLS != nil {
		if c.TLS.CertFile != "" {
			c.TLS.CertFile, err = resolvePath(c.TLS.CertFile, baseDir)
			if err != nil {
				return err
			}
		}
		if c.TLS.KeyFile != "" {
			c.TLS.KeyFile, err = resolvePath(c.TLS.KeyFile, baseDir)
			if err != nil {
				return err
			}
		}
		if c.TLS.ClientCAFile != "" {
			c.TLS.ClientCAFile, err = resolvePath(c.TLS.ClientCAFile, baseDir)
			if err != nil {
				return err
			}
		}
	}

	return nil
}

// resolvePath resolves a path relative to baseDir if it's not absolute
func resolvePath(path, baseDir string) (string, error) {
	if filepath.IsAbs(path) {
		return path, nil
	}

	absBase, err := filepath.Abs(baseDir)
	if err != nil {
		return "", err
	}

	return filepath.Join(absBase, path), nil
}

// parseTLSVersion converts a string TLS version to its tls package constant.
// Unrecognized values are rejected: silently defaulting to TLS 1.2 hid
// operator typos and could weaken the configured minimum.
func parseTLSVersion(version string) (uint16, error) {
	switch strings.ToUpper(version) {
	case "TLS1.0", "TLS10", "1.0":
		return 0x0301, nil // tls.VersionTLS10
	case "TLS1.1", "TLS11", "1.1":
		return 0x0302, nil // tls.VersionTLS11
	case "TLS1.2", "TLS12", "1.2":
		return 0x0303, nil // tls.VersionTLS12
	case "TLS1.3", "TLS13", "1.3":
		return 0x0304, nil // tls.VersionTLS13
	default:
		return 0, fmt.Errorf("invalid --tls-min-version %q: expected one of TLS1.0, TLS1.1, TLS1.2, TLS1.3", version)
	}
}

// String returns a string representation of the config (for logging)
func (c *ServerConfig) String() string {
	tlsStatus := "disabled"
	if c.TLS != nil && c.TLS.Enabled {
		tlsStatus = "enabled"
		if c.TLS.MTLS {
			tlsStatus = "mTLS enabled"
		}
	}
	authStatus := "disabled"
	if c.AuthToken != "" {
		authStatus = "enabled"
	}
	return fmt.Sprintf("ServerConfig{port=%s, dataDir=%s, tls=%s, auth=%s, busyTimeoutMS=%d, workerHeartbeatTimeout=%s, workerOfflineThreshold=%s, workerHealthCheckInterval=%s, inputFileTTL=%s, inputFileCleanupInterval=%s, jobTimeout=%s, scheduleInterval=%s, timeoutCheckInterval=%s, maxJobsPerWorker=%d, maxTimeoutRetries=%d, maxRetryCount=%d, rateLimitEnabled=%v, maxConcurrentJobsPerClient=%d}",
		c.Port, c.DataDir, tlsStatus, authStatus, c.BusyTimeoutMS, c.WorkerHeartbeatTimeout, c.WorkerOfflineThreshold, c.WorkerHealthCheckInterval,
		c.InputFileTTL, c.InputFileCleanupInterval,
		c.JobTimeout, c.ScheduleInterval, c.TimeoutCheckInterval, c.MaxJobsPerWorker, c.MaxTimeoutRetries, c.MaxRetryCount, c.RateLimitEnabled, c.MaxConcurrentJobsPerClient)
}
