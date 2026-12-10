package tls

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type recordedAlert struct {
	info    *CertificateInfo
	message string
}

func newAlertRecorder() (AlertHandler, func() []recordedAlert) {
	var mu sync.Mutex
	var calls []recordedAlert
	handler := func(info *CertificateInfo, message string) {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, recordedAlert{info: info, message: message})
	}
	return handler, func() []recordedAlert {
		mu.Lock()
		defer mu.Unlock()
		return append([]recordedAlert(nil), calls...)
	}
}

// TestCertMonitorStopBeforeStart__LeavesMonitorIdle pins the no-op: Stop on a
// monitor that was never started must not panic or consume the stop channel.
// Start/Stop are not exercised here: Stop replaces m.stopCh while monitorLoop
// reads it, which the race detector reports (product defect, tracked
// separately); the check paths below call checkCertificates directly.
func TestCertMonitorStopBeforeStart__LeavesMonitorIdle(t *testing.T) {
	m := NewCertMonitor(&Config{Enabled: false, ExpirationCheckInterval: time.Hour}, nil)

	m.Stop()

	if m.running {
		t.Fatal("Stop before Start should leave the monitor not running")
	}
}

func TestCertMonitorCheckNowTlsDisabled__ReportsNoAlert(t *testing.T) {
	handler, calls := newAlertRecorder()
	m := NewCertMonitor(&Config{Enabled: false, CertFile: "/nonexistent/cert.pem"}, handler)

	if err := m.CheckNow(); err != nil {
		t.Fatalf("CheckNow with TLS disabled should succeed, got %v", err)
	}
	if got := calls(); len(got) != 0 {
		t.Fatalf("TLS disabled should not alert, got %d alerts", len(got))
	}
}

func TestCertMonitorCheckNowValidCertificate__ReportsNoAlert(t *testing.T) {
	tmpDir := t.TempDir()
	certPath := filepath.Join(tmpDir, "cert.pem")
	keyPath := filepath.Join(tmpDir, "key.pem")
	generateTestCertificate(t, certPath, keyPath, 365)

	handler, calls := newAlertRecorder()
	m := NewCertMonitor(&Config{
		Enabled:               true,
		CertFile:              certPath,
		ExpirationWarningDays: 30,
	}, handler)

	if err := m.CheckNow(); err != nil {
		t.Fatalf("CheckNow with a valid certificate should succeed, got %v", err)
	}
	if got := calls(); len(got) != 0 {
		t.Fatalf("valid certificate should not alert, got %d alerts", len(got))
	}
}

func TestCertMonitorCheckNowExpiringCertificate__AlertsWithFileAndDays(t *testing.T) {
	tmpDir := t.TempDir()
	certPath := filepath.Join(tmpDir, "cert.pem")
	keyPath := filepath.Join(tmpDir, "key.pem")
	generateTestCertificate(t, certPath, keyPath, 10)

	handler, calls := newAlertRecorder()
	m := NewCertMonitor(&Config{
		Enabled:               true,
		CertFile:              certPath,
		ExpirationWarningDays: 30,
	}, handler)

	if err := m.CheckNow(); err != nil {
		t.Fatalf("CheckNow should return nil when only alerting, got %v", err)
	}

	got := calls()
	if len(got) != 1 {
		t.Fatalf("expiring certificate should produce exactly one alert, got %d", len(got))
	}
	if got[0].info == nil {
		t.Fatal("alert should carry certificate info")
	}
	if got[0].info.FilePath != certPath {
		t.Errorf("alert FilePath = %q, want %q", got[0].info.FilePath, certPath)
	}
	if got[0].info.DaysUntilExpiration < 0 || got[0].info.DaysUntilExpiration > 10 {
		t.Errorf("alert DaysUntilExpiration = %d, want between 0 and 10", got[0].info.DaysUntilExpiration)
	}
	if !strings.HasPrefix(got[0].message, "certificate will expire in ") {
		t.Errorf("alert message = %q, want expiring-certificate message", got[0].message)
	}
}

func TestCertMonitorCheckNowExpiredCertificate__AlertsWithExpiredMessage(t *testing.T) {
	tmpDir := t.TempDir()
	certPath := filepath.Join(tmpDir, "cert.pem")
	keyPath := filepath.Join(tmpDir, "key.pem")
	generateTestCertificate(t, certPath, keyPath, -1)

	handler, calls := newAlertRecorder()
	m := NewCertMonitor(&Config{
		Enabled:               true,
		CertFile:              certPath,
		ExpirationWarningDays: 30,
	}, handler)

	if err := m.CheckNow(); err != nil {
		t.Fatalf("CheckNow should return nil when only alerting, got %v", err)
	}

	got := calls()
	if len(got) != 1 {
		t.Fatalf("expired certificate should produce exactly one alert, got %d", len(got))
	}
	if got[0].info == nil || !got[0].info.IsExpired {
		t.Fatal("alert should carry an expired certificate info")
	}
	if !strings.HasPrefix(got[0].message, "certificate has expired on ") {
		t.Errorf("alert message = %q, want expired-certificate message", got[0].message)
	}
}

func TestCertMonitorCheckNowUnreadableCertificate__AlertsWithConfiguredFilePath(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "absent.pem")
	handler, calls := newAlertRecorder()
	m := NewCertMonitor(&Config{
		Enabled:               true,
		CertFile:              missing,
		ExpirationWarningDays: 30,
	}, handler)

	if err := m.CheckNow(); err != nil {
		t.Fatalf("CheckNow should return nil when only alerting, got %v", err)
	}

	got := calls()
	if len(got) != 1 {
		t.Fatalf("unreadable certificate should produce exactly one alert, got %d", len(got))
	}
	if got[0].info == nil {
		t.Fatal("alert should synthesize certificate info when loading fails")
	}
	if got[0].info.FilePath != missing {
		t.Errorf("synthesized FilePath = %q, want %q", got[0].info.FilePath, missing)
	}
	if !strings.Contains(got[0].message, "failed to read certificate file") {
		t.Errorf("alert message = %q, want read failure", got[0].message)
	}
}

func TestCertMonitorCheckNowExpiringCertificateWithoutHandler__ReportsNoPanic(t *testing.T) {
	tmpDir := t.TempDir()
	certPath := filepath.Join(tmpDir, "cert.pem")
	keyPath := filepath.Join(tmpDir, "key.pem")
	generateTestCertificate(t, certPath, keyPath, 5)

	m := NewCertMonitor(&Config{
		Enabled:               true,
		CertFile:              certPath,
		ExpirationWarningDays: 30,
	}, nil)

	if err := m.CheckNow(); err != nil {
		t.Fatalf("CheckNow without a handler should succeed, got %v", err)
	}
}

func TestCertMonitorCheckNowMtlsClientCaExpiring__PrefixesAlertWithClientCa(t *testing.T) {
	tmpDir := t.TempDir()
	certPath := filepath.Join(tmpDir, "cert.pem")
	keyPath := filepath.Join(tmpDir, "key.pem")
	generateTestCertificate(t, certPath, keyPath, 365)

	caPath := filepath.Join(tmpDir, "ca.pem")
	caKeyPath := filepath.Join(tmpDir, "ca-key.pem")
	generateTestCertificate(t, caPath, caKeyPath, 5)

	handler, calls := newAlertRecorder()
	m := NewCertMonitor(&Config{
		Enabled:               true,
		CertFile:              certPath,
		MTLS:                  true,
		ClientCAFile:          caPath,
		ExpirationWarningDays: 30,
	}, handler)

	if err := m.CheckNow(); err != nil {
		t.Fatalf("CheckNow should return nil when only alerting, got %v", err)
	}

	got := calls()
	if len(got) != 1 {
		t.Fatalf("expiring client CA should produce exactly one alert, got %d", len(got))
	}
	if got[0].info == nil || got[0].info.FilePath != caPath {
		t.Fatalf("alert FilePath = %v, want %q", got[0].info, caPath)
	}
	if !strings.HasPrefix(got[0].message, "Client CA: ") {
		t.Errorf("alert message = %q, want Client CA prefix", got[0].message)
	}
	if !strings.Contains(got[0].message, "certificate will expire in ") {
		t.Errorf("alert message = %q, want expiration detail", got[0].message)
	}
}

func TestCertMonitorCheckNowUnreadableClientCa__PrefixesAlertWithClientCa(t *testing.T) {
	tmpDir := t.TempDir()
	certPath := filepath.Join(tmpDir, "cert.pem")
	keyPath := filepath.Join(tmpDir, "key.pem")
	generateTestCertificate(t, certPath, keyPath, 365)

	missingCA := filepath.Join(tmpDir, "absent-ca.pem")

	handler, calls := newAlertRecorder()
	m := NewCertMonitor(&Config{
		Enabled:               true,
		CertFile:              certPath,
		MTLS:                  true,
		ClientCAFile:          missingCA,
		ExpirationWarningDays: 30,
	}, handler)

	if err := m.CheckNow(); err != nil {
		t.Fatalf("CheckNow should return nil when only alerting, got %v", err)
	}

	got := calls()
	if len(got) != 1 {
		t.Fatalf("unreadable client CA should produce exactly one alert, got %d", len(got))
	}
	if got[0].info == nil || got[0].info.FilePath != missingCA {
		t.Fatalf("synthesized FilePath = %v, want %q", got[0].info, missingCA)
	}
	if !strings.HasPrefix(got[0].message, "Client CA: failed to read certificate file") {
		t.Errorf("alert message = %q, want Client CA read failure", got[0].message)
	}
}

func TestCertMonitorCheckNowValidClientCa__ReportsNoAlert(t *testing.T) {
	tmpDir := t.TempDir()
	certPath := filepath.Join(tmpDir, "cert.pem")
	keyPath := filepath.Join(tmpDir, "key.pem")
	generateTestCertificate(t, certPath, keyPath, 365)

	caPath := filepath.Join(tmpDir, "ca.pem")
	generateTestCACertificate(t, caPath)

	handler, calls := newAlertRecorder()
	m := NewCertMonitor(&Config{
		Enabled:               true,
		CertFile:              certPath,
		MTLS:                  true,
		ClientCAFile:          caPath,
		ExpirationWarningDays: 30,
	}, handler)

	if err := m.CheckNow(); err != nil {
		t.Fatalf("CheckNow with a valid client CA should succeed, got %v", err)
	}
	if got := calls(); len(got) != 0 {
		t.Fatalf("valid client CA should not alert, got %d alerts", len(got))
	}
}

func TestCertMonitorCheckNowMtlsWithoutClientCa__SkipsClientCaCheck(t *testing.T) {
	tmpDir := t.TempDir()
	certPath := filepath.Join(tmpDir, "cert.pem")
	keyPath := filepath.Join(tmpDir, "key.pem")
	generateTestCertificate(t, certPath, keyPath, 365)

	handler, calls := newAlertRecorder()
	m := NewCertMonitor(&Config{
		Enabled:               true,
		CertFile:              certPath,
		MTLS:                  true,
		ExpirationWarningDays: 30,
	}, handler)

	if err := m.CheckNow(); err != nil {
		t.Fatalf("CheckNow without ClientCAFile should succeed, got %v", err)
	}
	if got := calls(); len(got) != 0 {
		t.Fatalf("mTLS without ClientCAFile should not alert, got %d alerts", len(got))
	}
}

func TestRunExpirationCheckDisabled__ReturnsNil(t *testing.T) {
	if err := RunExpirationCheck(&Config{Enabled: false, CertFile: "/nonexistent/cert.pem"}); err != nil {
		t.Fatalf("disabled TLS should skip the check, got %v", err)
	}
}

func TestRunExpirationCheckValidCertificate__ReturnsNil(t *testing.T) {
	tmpDir := t.TempDir()
	certPath := filepath.Join(tmpDir, "cert.pem")
	keyPath := filepath.Join(tmpDir, "key.pem")
	generateTestCertificate(t, certPath, keyPath, 365)

	if err := RunExpirationCheck(&Config{
		Enabled:               true,
		CertFile:              certPath,
		ExpirationWarningDays: 30,
	}); err != nil {
		t.Fatalf("valid certificate should pass the check, got %v", err)
	}
}

func TestRunExpirationCheckExpiringCertificate__ReturnsExpirationError(t *testing.T) {
	tmpDir := t.TempDir()
	certPath := filepath.Join(tmpDir, "cert.pem")
	keyPath := filepath.Join(tmpDir, "key.pem")
	generateTestCertificate(t, certPath, keyPath, 10)

	err := RunExpirationCheck(&Config{
		Enabled:               true,
		CertFile:              certPath,
		ExpirationWarningDays: 30,
	})
	if err == nil {
		t.Fatal("expiring certificate should fail the check")
	}
	if !strings.Contains(err.Error(), "certificate will expire in ") {
		t.Errorf("error = %q, want expiration detail", err)
	}
}

func TestRunExpirationCheckExpiredCertificate__ReturnsExpiredError(t *testing.T) {
	tmpDir := t.TempDir()
	certPath := filepath.Join(tmpDir, "cert.pem")
	keyPath := filepath.Join(tmpDir, "key.pem")
	generateTestCertificate(t, certPath, keyPath, -1)

	err := RunExpirationCheck(&Config{
		Enabled:               true,
		CertFile:              certPath,
		ExpirationWarningDays: 30,
	})
	if err == nil {
		t.Fatal("expired certificate should fail the check")
	}
	if !strings.Contains(err.Error(), "certificate has expired on ") {
		t.Errorf("error = %q, want expiration detail", err)
	}
}

func TestRunExpirationCheckUnreadableCertificate__ReturnsReadError(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "absent.pem")

	err := RunExpirationCheck(&Config{
		Enabled:               true,
		CertFile:              missing,
		ExpirationWarningDays: 30,
	})
	if err == nil {
		t.Fatal("unreadable certificate should fail the check")
	}
	if !strings.Contains(err.Error(), "failed to read certificate file") {
		t.Errorf("error = %q, want read failure", err)
	}
}

func TestRunExpirationCheckMtlsExpiringClientCa__ReturnsExpirationError(t *testing.T) {
	tmpDir := t.TempDir()
	certPath := filepath.Join(tmpDir, "cert.pem")
	keyPath := filepath.Join(tmpDir, "key.pem")
	generateTestCertificate(t, certPath, keyPath, 365)

	caPath := filepath.Join(tmpDir, "ca.pem")
	caKeyPath := filepath.Join(tmpDir, "ca-key.pem")
	generateTestCertificate(t, caPath, caKeyPath, 5)

	err := RunExpirationCheck(&Config{
		Enabled:               true,
		CertFile:              certPath,
		MTLS:                  true,
		ClientCAFile:          caPath,
		ExpirationWarningDays: 30,
	})
	if err == nil {
		t.Fatal("expiring client CA should fail the check")
	}
	if !strings.Contains(err.Error(), "certificate will expire in ") {
		t.Errorf("error = %q, want expiration detail", err)
	}
}

func TestRunExpirationCheckMtlsUnreadableClientCa__ReturnsReadError(t *testing.T) {
	tmpDir := t.TempDir()
	certPath := filepath.Join(tmpDir, "cert.pem")
	keyPath := filepath.Join(tmpDir, "key.pem")
	generateTestCertificate(t, certPath, keyPath, 365)

	err := RunExpirationCheck(&Config{
		Enabled:               true,
		CertFile:              certPath,
		MTLS:                  true,
		ClientCAFile:          filepath.Join(tmpDir, "absent-ca.pem"),
		ExpirationWarningDays: 30,
	})
	if err == nil {
		t.Fatal("unreadable client CA should fail the check")
	}
	if !strings.Contains(err.Error(), "failed to read certificate file") {
		t.Errorf("error = %q, want read failure", err)
	}
}

func TestRunExpirationCheckMtlsValidClientCa__ReturnsNil(t *testing.T) {
	tmpDir := t.TempDir()
	certPath := filepath.Join(tmpDir, "cert.pem")
	keyPath := filepath.Join(tmpDir, "key.pem")
	generateTestCertificate(t, certPath, keyPath, 365)

	caPath := filepath.Join(tmpDir, "ca.pem")
	generateTestCACertificate(t, caPath)

	if err := RunExpirationCheck(&Config{
		Enabled:               true,
		CertFile:              certPath,
		MTLS:                  true,
		ClientCAFile:          caPath,
		ExpirationWarningDays: 30,
	}); err != nil {
		t.Fatalf("valid client CA should pass the check, got %v", err)
	}
}

func TestCertMonitorCheckContextCancelled__ReturnsContextError(t *testing.T) {
	tmpDir := t.TempDir()
	certPath := filepath.Join(tmpDir, "cert.pem")
	keyPath := filepath.Join(tmpDir, "key.pem")
	generateTestCertificate(t, certPath, keyPath, 5)

	handler, calls := newAlertRecorder()
	m := NewCertMonitor(&Config{
		Enabled:               true,
		CertFile:              certPath,
		ExpirationWarningDays: 30,
	}, handler)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := m.CheckContext(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("CheckContext with cancelled context returned %v, want context.Canceled", err)
	}
	if got := calls(); len(got) != 0 {
		t.Fatalf("cancelled context should not run the check, got %d alerts", len(got))
	}
}

func TestCertMonitorCheckContextActive__RunsCertificateCheck(t *testing.T) {
	tmpDir := t.TempDir()
	certPath := filepath.Join(tmpDir, "cert.pem")
	keyPath := filepath.Join(tmpDir, "key.pem")
	generateTestCertificate(t, certPath, keyPath, 5)

	handler, calls := newAlertRecorder()
	m := NewCertMonitor(&Config{
		Enabled:               true,
		CertFile:              certPath,
		ExpirationWarningDays: 30,
	}, handler)

	if err := m.CheckContext(context.Background()); err != nil {
		t.Fatalf("CheckContext with a live context returned %v, want nil", err)
	}

	got := calls()
	if len(got) != 1 {
		t.Fatalf("live context should run the check, got %d alerts", len(got))
	}
	if got[0].info == nil || got[0].info.FilePath != certPath {
		t.Fatalf("alert FilePath = %v, want %q", got[0].info, certPath)
	}
}
