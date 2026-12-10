package tls

import (
	"crypto/tls"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolvePathsRelativeFiles__JoinsBaseDirectory(t *testing.T) {
	cfg := &Config{
		CertFile:     "cert.pem",
		KeyFile:      "keys/key.pem",
		ClientCAFile: "ca.pem",
	}

	if err := cfg.ResolvePaths("/etc/rffmpeg/tls"); err != nil {
		t.Fatalf("ResolvePaths returned %v", err)
	}

	if want := "/etc/rffmpeg/tls/cert.pem"; cfg.CertFile != want {
		t.Errorf("CertFile = %q, want %q", cfg.CertFile, want)
	}
	if want := "/etc/rffmpeg/tls/keys/key.pem"; cfg.KeyFile != want {
		t.Errorf("KeyFile = %q, want %q", cfg.KeyFile, want)
	}
	if want := "/etc/rffmpeg/tls/ca.pem"; cfg.ClientCAFile != want {
		t.Errorf("ClientCAFile = %q, want %q", cfg.ClientCAFile, want)
	}
}

func TestResolvePathsAbsoluteFiles__LeavesPathsUnchanged(t *testing.T) {
	cfg := &Config{
		CertFile:     "/abs/cert.pem",
		KeyFile:      "/abs/key.pem",
		ClientCAFile: "/abs/ca.pem",
	}

	if err := cfg.ResolvePaths("/base"); err != nil {
		t.Fatalf("ResolvePaths returned %v", err)
	}

	if cfg.CertFile != "/abs/cert.pem" {
		t.Errorf("CertFile = %q, want /abs/cert.pem", cfg.CertFile)
	}
	if cfg.KeyFile != "/abs/key.pem" {
		t.Errorf("KeyFile = %q, want /abs/key.pem", cfg.KeyFile)
	}
	if cfg.ClientCAFile != "/abs/ca.pem" {
		t.Errorf("ClientCAFile = %q, want /abs/ca.pem", cfg.ClientCAFile)
	}
}

func TestResolvePathsEmptyFiles__LeavesPathsEmpty(t *testing.T) {
	cfg := &Config{}

	if err := cfg.ResolvePaths("/base"); err != nil {
		t.Fatalf("ResolvePaths returned %v", err)
	}

	if cfg.CertFile != "" || cfg.KeyFile != "" || cfg.ClientCAFile != "" {
		t.Fatalf("empty paths should stay empty, got %q %q %q", cfg.CertFile, cfg.KeyFile, cfg.ClientCAFile)
	}
}

func TestValidateDisabledConfig__ReturnsNil(t *testing.T) {
	cfg := &Config{Enabled: false, CertFile: "cert.pem", MinVersion: 0}

	if err := cfg.Validate(); err != nil {
		t.Fatalf("disabled config should validate, got %v", err)
	}
}

func TestValidateEnabledWithoutCertFile__ReturnsCertFileRequiredError(t *testing.T) {
	cfg := &Config{Enabled: true, KeyFile: "key.pem", MinVersion: tls.VersionTLS12}

	err := cfg.Validate()
	if err == nil {
		t.Fatal("enabled config without cert_file should fail")
	}
	if err.Error() != "cert_file is required when TLS is enabled" {
		t.Errorf("error = %q, want cert_file required", err)
	}
}

func TestValidateEnabledWithoutKeyFile__ReturnsKeyFileRequiredError(t *testing.T) {
	tmpDir := t.TempDir()
	certPath := filepath.Join(tmpDir, "cert.pem")
	keyPath := filepath.Join(tmpDir, "key.pem")
	generateTestCertificate(t, certPath, keyPath, 365)

	cfg := &Config{Enabled: true, CertFile: certPath, MinVersion: tls.VersionTLS12}

	err := cfg.Validate()
	if err == nil {
		t.Fatal("enabled config without key_file should fail")
	}
	if err.Error() != "key_file is required when TLS is enabled" {
		t.Errorf("error = %q, want key_file required", err)
	}
}

func TestValidateEnabledWithMissingCertFile__ReturnsNotFoundError(t *testing.T) {
	tmpDir := t.TempDir()
	keyPath := filepath.Join(tmpDir, "key.pem")
	certPath := filepath.Join(tmpDir, "cert.pem")
	generateTestCertificate(t, certPath, keyPath, 365)

	missingCert := filepath.Join(tmpDir, "absent-cert.pem")
	cfg := &Config{
		Enabled:    true,
		CertFile:   missingCert,
		KeyFile:    keyPath,
		MinVersion: tls.VersionTLS12,
	}

	err := cfg.Validate()
	if err == nil {
		t.Fatal("missing certificate file should fail validation")
	}
	if err.Error() != "certificate file not found: "+missingCert {
		t.Errorf("error = %q, want certificate file not found", err)
	}
}

func TestValidateEnabledWithMissingKeyFile__ReturnsNotFoundError(t *testing.T) {
	tmpDir := t.TempDir()
	certPath := filepath.Join(tmpDir, "cert.pem")
	keyPath := filepath.Join(tmpDir, "key.pem")
	generateTestCertificate(t, certPath, keyPath, 365)

	missingKey := filepath.Join(tmpDir, "absent-key.pem")
	cfg := &Config{
		Enabled:    true,
		CertFile:   certPath,
		KeyFile:    missingKey,
		MinVersion: tls.VersionTLS12,
	}

	err := cfg.Validate()
	if err == nil {
		t.Fatal("missing key file should fail validation")
	}
	if err.Error() != "key file not found: "+missingKey {
		t.Errorf("error = %q, want key file not found", err)
	}
}

func TestValidateMtlsWithoutClientCaFile__ReturnsClientCaRequiredError(t *testing.T) {
	tmpDir := t.TempDir()
	certPath := filepath.Join(tmpDir, "cert.pem")
	keyPath := filepath.Join(tmpDir, "key.pem")
	generateTestCertificate(t, certPath, keyPath, 365)

	cfg := &Config{
		Enabled:    true,
		CertFile:   certPath,
		KeyFile:    keyPath,
		MTLS:       true,
		MinVersion: tls.VersionTLS12,
	}

	err := cfg.Validate()
	if err == nil {
		t.Fatal("mTLS without client_ca_file should fail validation")
	}
	if err.Error() != "client_ca_file is required when mTLS is enabled" {
		t.Errorf("error = %q, want client_ca_file required", err)
	}
}

func TestValidateMtlsWithMissingClientCaFile__ReturnsNotFoundError(t *testing.T) {
	tmpDir := t.TempDir()
	certPath := filepath.Join(tmpDir, "cert.pem")
	keyPath := filepath.Join(tmpDir, "key.pem")
	generateTestCertificate(t, certPath, keyPath, 365)

	missingCA := filepath.Join(tmpDir, "absent-ca.pem")
	cfg := &Config{
		Enabled:      true,
		CertFile:     certPath,
		KeyFile:      keyPath,
		MTLS:         true,
		ClientCAFile: missingCA,
		MinVersion:   tls.VersionTLS12,
	}

	err := cfg.Validate()
	if err == nil {
		t.Fatal("missing client CA file should fail validation")
	}
	if err.Error() != "client CA file not found: "+missingCA {
		t.Errorf("error = %q, want client CA file not found", err)
	}
}

func TestValidateUnsupportedMinVersion__ReturnsInvalidVersionError(t *testing.T) {
	tmpDir := t.TempDir()
	certPath := filepath.Join(tmpDir, "cert.pem")
	keyPath := filepath.Join(tmpDir, "key.pem")
	generateTestCertificate(t, certPath, keyPath, 365)

	cfg := &Config{
		Enabled:    true,
		CertFile:   certPath,
		KeyFile:    keyPath,
		MinVersion: 0x0300,
	}

	err := cfg.Validate()
	if err == nil {
		t.Fatal("unsupported minimum TLS version should fail validation")
	}
	if err.Error() != "invalid TLS version: 768" {
		t.Errorf("error = %q, want invalid TLS version: 768", err)
	}
}

func TestValidateCompleteMtlsConfig__ReturnsNil(t *testing.T) {
	tmpDir := t.TempDir()
	certPath := filepath.Join(tmpDir, "cert.pem")
	keyPath := filepath.Join(tmpDir, "key.pem")
	caPath := filepath.Join(tmpDir, "ca.pem")
	generateTestCertificate(t, certPath, keyPath, 365)
	generateTestCACertificate(t, caPath)

	cfg := &Config{
		Enabled:      true,
		CertFile:     certPath,
		KeyFile:      keyPath,
		MTLS:         true,
		ClientCAFile: caPath,
		MinVersion:   tls.VersionTLS13,
	}

	if err := cfg.Validate(); err != nil {
		t.Fatalf("complete mTLS config should validate, got %v", err)
	}
}

func TestLoadCertificateEmptyPaths__ReturnsRequiredError(t *testing.T) {
	_, err := (&Config{}).LoadCertificate()
	if err == nil {
		t.Fatal("LoadCertificate without paths should fail")
	}
	if !strings.Contains(err.Error(), "certificate file and key file are required") {
		t.Errorf("error = %q, want required paths error", err)
	}
}

func TestLoadCertificateWithUnreadableKeyFile__ReturnsLoadError(t *testing.T) {
	tmpDir := t.TempDir()
	certPath := filepath.Join(tmpDir, "cert.pem")
	keyPath := filepath.Join(tmpDir, "key.pem")
	generateTestCertificate(t, certPath, keyPath, 365)

	cfg := &Config{
		CertFile: certPath,
		KeyFile:  filepath.Join(tmpDir, "absent-key.pem"),
	}

	_, err := cfg.LoadCertificate()
	if err == nil {
		t.Fatal("LoadCertificate with an unreadable key should fail")
	}
	if !strings.Contains(err.Error(), "failed to load certificate") {
		t.Errorf("error = %q, want failed to load certificate", err)
	}
}

func TestLoadClientCAEmptyPath__ReturnsRequiredError(t *testing.T) {
	_, err := (&Config{}).LoadClientCA()
	if err == nil {
		t.Fatal("LoadClientCA without a path should fail")
	}
	if err.Error() != "client CA file is required for mTLS" {
		t.Errorf("error = %q, want client CA required", err)
	}
}

func TestLoadClientCAUnreadableFile__ReturnsReadError(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "absent-ca.pem")

	_, err := (&Config{ClientCAFile: missing}).LoadClientCA()
	if err == nil {
		t.Fatal("LoadClientCA on a missing file should fail")
	}
	if !strings.Contains(err.Error(), "failed to read client CA file") {
		t.Errorf("error = %q, want failed to read client CA file", err)
	}
}

func TestLoadClientCAUnparsableFile__ReturnsParseError(t *testing.T) {
	caPath := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(caPath, []byte("not a certificate"), 0o600); err != nil {
		t.Fatalf("write ca file: %v", err)
	}

	_, err := (&Config{ClientCAFile: caPath}).LoadClientCA()
	if err == nil {
		t.Fatal("LoadClientCA on an unparsable file should fail")
	}
	if err.Error() != "failed to parse client CA certificate" {
		t.Errorf("error = %q, want failed to parse client CA certificate", err)
	}
}

func TestToTLSConfigMissingKeyFile__ReturnsError(t *testing.T) {
	tmpDir := t.TempDir()
	certPath := filepath.Join(tmpDir, "cert.pem")
	keyPath := filepath.Join(tmpDir, "key.pem")
	generateTestCertificate(t, certPath, keyPath, 365)

	cfg := &Config{
		Enabled:  true,
		CertFile: certPath,
		KeyFile:  filepath.Join(tmpDir, "absent-key.pem"),
	}

	tlsConfig, err := cfg.ToTLSConfig()
	if err == nil {
		t.Fatal("ToTLSConfig with a missing key should fail")
	}
	if tlsConfig != nil {
		t.Error("ToTLSConfig should not return a config on error")
	}
	if !strings.Contains(err.Error(), "failed to load certificate") {
		t.Errorf("error = %q, want failed to load certificate", err)
	}
}

func TestToTLSConfigMtlsWithoutClientCa__ReturnsError(t *testing.T) {
	tmpDir := t.TempDir()
	certPath := filepath.Join(tmpDir, "cert.pem")
	keyPath := filepath.Join(tmpDir, "key.pem")
	generateTestCertificate(t, certPath, keyPath, 365)

	cfg := &Config{
		Enabled:  true,
		CertFile: certPath,
		KeyFile:  keyPath,
		MTLS:     true,
	}

	tlsConfig, err := cfg.ToTLSConfig()
	if err == nil {
		t.Fatal("ToTLSConfig with mTLS but no client CA should fail")
	}
	if tlsConfig != nil {
		t.Error("ToTLSConfig should not return a config on error")
	}
	if err.Error() != "client CA file is required for mTLS" {
		t.Errorf("error = %q, want client CA required", err)
	}
}
