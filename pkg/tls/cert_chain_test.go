package tls

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newTestCACertificate(t *testing.T, commonName string, validDays int) (certPEM, keyPEM []byte, cert *x509.Certificate, key *rsa.PrivateKey) {
	t.Helper()

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate CA key: %v", err)
	}

	template := x509.Certificate{
		SerialNumber:          big.NewInt(time.Now().UnixNano()),
		Subject:               pkix.Name{CommonName: commonName},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().AddDate(0, 0, validDays),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}

	der, err := x509.CreateCertificate(rand.Reader, &template, &template, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create CA certificate: %v", err)
	}

	cert, err = x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("parse CA certificate: %v", err)
	}

	certPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM = pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	return certPEM, keyPEM, cert, key
}

func newTestIssuedCertificate(t *testing.T, commonName string, validDays int, parent *x509.Certificate, parentKey *rsa.PrivateKey) (certPEM []byte, cert *x509.Certificate) {
	t.Helper()

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate leaf key: %v", err)
	}

	template := x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: commonName},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().AddDate(0, 0, validDays),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{commonName},
	}

	der, err := x509.CreateCertificate(rand.Reader, &template, parent, &key.PublicKey, parentKey)
	if err != nil {
		t.Fatalf("create issued certificate: %v", err)
	}

	cert, err = x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("parse issued certificate: %v", err)
	}

	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), cert
}

func newTestIntermediateCA(t *testing.T, commonName string, validDays int, parent *x509.Certificate, parentKey *rsa.PrivateKey) (certPEM []byte, cert *x509.Certificate, key *rsa.PrivateKey) {
	t.Helper()

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate intermediate key: %v", err)
	}

	template := x509.Certificate{
		SerialNumber:          big.NewInt(time.Now().UnixNano()),
		Subject:               pkix.Name{CommonName: commonName},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().AddDate(0, 0, validDays),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}

	der, err := x509.CreateCertificate(rand.Reader, &template, parent, &key.PublicKey, parentKey)
	if err != nil {
		t.Fatalf("create intermediate certificate: %v", err)
	}

	cert, err = x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("parse intermediate certificate: %v", err)
	}

	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), cert, key
}

func writeFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestLoadCertificatePairValidFiles__ReturnsMatchingCertificate(t *testing.T) {
	tmpDir := t.TempDir()
	certPath := filepath.Join(tmpDir, "cert.pem")
	keyPath := filepath.Join(tmpDir, "key.pem")
	generateTestCertificate(t, certPath, keyPath, 365)

	cert, err := LoadCertificatePair(certPath, keyPath)
	if err != nil {
		t.Fatalf("LoadCertificatePair with a matching pair returned %v", err)
	}
	if cert.PrivateKey == nil {
		t.Fatal("loaded pair should carry the private key")
	}
	if len(cert.Certificate) != 1 {
		t.Fatalf("loaded pair should carry one certificate, got %d", len(cert.Certificate))
	}

	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		t.Fatalf("parse loaded leaf: %v", err)
	}
	if leaf.Subject.CommonName != "test.example.com" {
		t.Errorf("leaf subject = %q, want test.example.com", leaf.Subject.CommonName)
	}
}

func TestLoadCertificatePairMissingKeyFile__ReturnsLoadError(t *testing.T) {
	tmpDir := t.TempDir()
	certPath := filepath.Join(tmpDir, "cert.pem")
	keyPath := filepath.Join(tmpDir, "key.pem")
	generateTestCertificate(t, certPath, keyPath, 365)

	_, err := LoadCertificatePair(certPath, filepath.Join(tmpDir, "absent-key.pem"))
	if err == nil {
		t.Fatal("LoadCertificatePair without a key file should fail")
	}
	if !strings.Contains(err.Error(), "failed to load certificate pair") {
		t.Errorf("error = %q, want failed to load certificate pair", err)
	}
}

func TestLoadCertificatePairMismatchedKeyFile__ReturnsLoadError(t *testing.T) {
	tmpDir := t.TempDir()
	certPath := filepath.Join(tmpDir, "cert.pem")
	keyPath := filepath.Join(tmpDir, "key.pem")
	otherCertPath := filepath.Join(tmpDir, "other-cert.pem")
	otherKeyPath := filepath.Join(tmpDir, "other-key.pem")
	generateTestCertificate(t, certPath, keyPath, 365)
	generateTestCertificate(t, otherCertPath, otherKeyPath, 365)

	_, err := LoadCertificatePair(certPath, otherKeyPath)
	if err == nil {
		t.Fatal("LoadCertificatePair with a mismatched key should fail")
	}
	if !strings.Contains(err.Error(), "failed to load certificate pair") {
		t.Errorf("error = %q, want failed to load certificate pair", err)
	}
}

func TestGetCertificateChainSingleCertificate__ReturnsOneCertificate(t *testing.T) {
	tmpDir := t.TempDir()
	certPath := filepath.Join(tmpDir, "cert.pem")
	keyPath := filepath.Join(tmpDir, "key.pem")
	generateTestCertificate(t, certPath, keyPath, 365)

	certs, err := GetCertificateChain(certPath)
	if err != nil {
		t.Fatalf("GetCertificateChain returned %v", err)
	}
	if len(certs) != 1 {
		t.Fatalf("chain length = %d, want 1", len(certs))
	}
	if certs[0].Subject.CommonName != "test.example.com" {
		t.Errorf("subject = %q, want test.example.com", certs[0].Subject.CommonName)
	}
}

func TestGetCertificateChainConcatenatedPem__ReturnsAllCertificatesInOrder(t *testing.T) {
	rootPEM, rootKeyPEM, _, _ := newTestCACertificate(t, "Root CA", 365)
	intermediatePEM, _, _, _ := newTestCACertificate(t, "Intermediate CA", 30)

	chainPath := filepath.Join(t.TempDir(), "chain.pem")
	// A non-CERTIFICATE block between the two certificates must be ignored.
	writeFile(t, chainPath, append(append(append([]byte{}, rootPEM...), rootKeyPEM...), intermediatePEM...))

	certs, err := GetCertificateChain(chainPath)
	if err != nil {
		t.Fatalf("GetCertificateChain returned %v", err)
	}
	if len(certs) != 2 {
		t.Fatalf("chain length = %d, want 2", len(certs))
	}
	if certs[0].Subject.CommonName != "Root CA" {
		t.Errorf("first subject = %q, want Root CA", certs[0].Subject.CommonName)
	}
	if certs[1].Subject.CommonName != "Intermediate CA" {
		t.Errorf("second subject = %q, want Intermediate CA", certs[1].Subject.CommonName)
	}
}

func TestGetCertificateChainMissingFile__ReturnsReadError(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "absent.pem")

	_, err := GetCertificateChain(missing)
	if err == nil {
		t.Fatal("GetCertificateChain on a missing file should fail")
	}
	if !strings.Contains(err.Error(), "failed to read certificate file") {
		t.Errorf("error = %q, want failed to read certificate file", err)
	}
}

func TestGetCertificateChainPemWithoutCertificateBlock__ReturnsNoCertificatesError(t *testing.T) {
	tmpDir := t.TempDir()
	certPath := filepath.Join(tmpDir, "cert.pem")
	keyPath := filepath.Join(tmpDir, "key.pem")
	generateTestCertificate(t, certPath, keyPath, 365)

	keyPEM, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatalf("read key file: %v", err)
	}

	_, err = GetCertificateChain(keyPath)
	if err == nil {
		t.Fatal("a PEM file without CERTIFICATE blocks should fail")
	}
	if !strings.Contains(err.Error(), "no certificates found in file") {
		t.Errorf("error = %q, want no certificates found in file", err)
	}
	if len(keyPEM) == 0 {
		t.Fatal("generated key file is empty")
	}
}

func TestGetCertificateChainInvalidCertificateDer__ReturnsParseError(t *testing.T) {
	certPath := filepath.Join(t.TempDir(), "garbage.pem")
	writeFile(t, certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("not a certificate")}))

	_, err := GetCertificateChain(certPath)
	if err == nil {
		t.Fatal("an invalid certificate body should fail")
	}
	if !strings.Contains(err.Error(), "failed to parse certificate") {
		t.Errorf("error = %q, want failed to parse certificate", err)
	}
}

func TestLoadCertificateInfoNonPemFile__ReturnsDecodeError(t *testing.T) {
	certPath := filepath.Join(t.TempDir(), "plain.pem")
	writeFile(t, certPath, []byte("this is not pem data"))

	_, err := LoadCertificateInfo(certPath)
	if err == nil {
		t.Fatal("a file without PEM data should fail")
	}
	if !strings.Contains(err.Error(), "failed to decode PEM block") {
		t.Errorf("error = %q, want failed to decode PEM block", err)
	}
}

func TestLoadCertificateInfoInvalidCertificateDer__ReturnsParseError(t *testing.T) {
	certPath := filepath.Join(t.TempDir(), "garbage.pem")
	writeFile(t, certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("not a certificate")}))

	_, err := LoadCertificateInfo(certPath)
	if err == nil {
		t.Fatal("an invalid certificate body should fail")
	}
	if !strings.Contains(err.Error(), "failed to parse certificate") {
		t.Errorf("error = %q, want failed to parse certificate", err)
	}
}

func TestLoadCertificateInfoWithIpAddresses__ListsIpStrings(t *testing.T) {
	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}

	template := x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: "ip.example.com"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().AddDate(0, 0, 365),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")},
	}

	der, err := x509.CreateCertificate(rand.Reader, &template, &template, &privateKey.PublicKey, privateKey)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}

	certPath := filepath.Join(t.TempDir(), "cert.pem")
	writeFile(t, certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))

	info, err := LoadCertificateInfo(certPath)
	if err != nil {
		t.Fatalf("LoadCertificateInfo returned %v", err)
	}
	if len(info.IPAddresses) != 2 {
		t.Fatalf("IPAddresses = %v, want two entries", info.IPAddresses)
	}
	if info.IPAddresses[0] != "127.0.0.1" || info.IPAddresses[1] != "::1" {
		t.Errorf("IPAddresses = %v, want [127.0.0.1 ::1]", info.IPAddresses)
	}
}

func TestVerifyCertificateChainMissingCertificateFile__ReturnsReadError(t *testing.T) {
	missingCert := filepath.Join(t.TempDir(), "absent-cert.pem")

	err := VerifyCertificateChain(missingCert, missingCert)
	if err == nil {
		t.Fatal("a missing certificate file should fail verification")
	}
	if !strings.Contains(err.Error(), "failed to read certificate file") {
		t.Errorf("error = %q, want failed to read certificate file", err)
	}
}

func TestVerifyCertificateChainSelfSignedCertificateAsCa__ReturnsNil(t *testing.T) {
	certPEM, _, _, _ := newTestCACertificate(t, "Self Signed Root", 365)

	tmpDir := t.TempDir()
	certPath := filepath.Join(tmpDir, "cert.pem")
	caPath := filepath.Join(tmpDir, "ca.pem")
	writeFile(t, certPath, certPEM)
	writeFile(t, caPath, certPEM)

	if err := VerifyCertificateChain(certPath, caPath); err != nil {
		t.Fatalf("self-signed certificate verified against itself returned %v, want nil", err)
	}
}

func TestVerifyCertificateChainIssuedByDifferentCa__ReturnsVerificationError(t *testing.T) {
	_, _, rootCert, rootKey := newTestCACertificate(t, "Trusted Root", 365)
	leafPEM, _ := newTestIssuedCertificate(t, "leaf.example.com", 30, rootCert, rootKey)
	otherRootPEM, _, _, _ := newTestCACertificate(t, "Other Root", 365)

	tmpDir := t.TempDir()
	certPath := filepath.Join(tmpDir, "cert.pem")
	caPath := filepath.Join(tmpDir, "ca.pem")
	writeFile(t, certPath, leafPEM)
	writeFile(t, caPath, otherRootPEM)

	err := VerifyCertificateChain(certPath, caPath)
	if err == nil {
		t.Fatal("a certificate issued by another CA should not verify")
	}
	if !strings.Contains(err.Error(), "certificate chain verification failed") {
		t.Errorf("error = %q, want certificate chain verification failed", err)
	}
}

func TestVerifyCertificateChainMissingCaFile__ReturnsReadError(t *testing.T) {
	tmpDir := t.TempDir()
	certPath := filepath.Join(tmpDir, "cert.pem")
	keyPath := filepath.Join(tmpDir, "key.pem")
	generateTestCertificate(t, certPath, keyPath, 365)

	err := VerifyCertificateChain(certPath, filepath.Join(tmpDir, "absent-ca.pem"))
	if err == nil {
		t.Fatal("a missing CA file should fail verification")
	}
	if !strings.Contains(err.Error(), "failed to read CA file") {
		t.Errorf("error = %q, want failed to read CA file", err)
	}
}

func TestVerifyCertificateChainUnparsableCaFile__ReturnsParseError(t *testing.T) {
	tmpDir := t.TempDir()
	certPath := filepath.Join(tmpDir, "cert.pem")
	keyPath := filepath.Join(tmpDir, "key.pem")
	generateTestCertificate(t, certPath, keyPath, 365)

	caPath := filepath.Join(tmpDir, "ca.pem")
	writeFile(t, caPath, []byte("not a certificate"))

	err := VerifyCertificateChain(certPath, caPath)
	if err == nil {
		t.Fatal("an unparsable CA file should fail verification")
	}
	if !strings.Contains(err.Error(), "failed to parse CA certificate") {
		t.Errorf("error = %q, want failed to parse CA certificate", err)
	}
}

func TestVerifyCertificateChainWithIntermediate__ReturnsNil(t *testing.T) {
	rootPEM, _, rootCert, rootKey := newTestCACertificate(t, "Root CA", 365)
	intermediatePEM, intermediateCert, intermediateKey := newTestIntermediateCA(t, "Intermediate CA", 300, rootCert, rootKey)

	leafPEM, leaf := newTestIssuedCertificate(t, "chain.example.com", 30, intermediateCert, intermediateKey)
	if leaf.Subject.CommonName != "chain.example.com" {
		t.Fatalf("leaf subject = %q, want chain.example.com", leaf.Subject.CommonName)
	}

	tmpDir := t.TempDir()
	chainPath := filepath.Join(tmpDir, "chain.pem")
	leafOnlyPath := filepath.Join(tmpDir, "leaf.pem")
	caPath := filepath.Join(tmpDir, "ca.pem")
	writeFile(t, chainPath, append(append([]byte{}, leafPEM...), intermediatePEM...))
	writeFile(t, leafOnlyPath, leafPEM)
	writeFile(t, caPath, rootPEM)

	if err := VerifyCertificateChain(chainPath, caPath); err != nil {
		t.Fatalf("chain with intermediate returned %v, want nil", err)
	}

	if err := VerifyCertificateChain(leafOnlyPath, caPath); err == nil {
		t.Fatal("leaf without its intermediate should not verify")
	}
}
