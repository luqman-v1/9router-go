package mitm

import (
	"encoding/pem"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestAllDomains(t *testing.T) {
	domains := AllDomains()
	if len(domains) == 0 {
		t.Fatal("expected at least one intercepted domain")
	}
	found := false
	for _, d := range domains {
		if d == "cloudcode-pa.googleapis.com" {
			found = true
			break
		}
	}
	if !found {
		t.Error("expected cloudcode-pa.googleapis.com in domains")
	}
}

func TestGetHandler_stripsPort(t *testing.T) {
	h := getHandler("cloudcode-pa.googleapis.com:443")
	if h == nil {
		t.Error("expected handler even with :443 port suffix")
	}
}

func TestCertToPEM(t *testing.T) {
	caCert, _, err := generateRootCA()
	if err != nil {
		t.Fatalf("generateRootCA: %v", err)
	}
	pemBytes := certToPEM(caCert)
	if len(pemBytes) == 0 {
		t.Fatal("expected non-empty PEM")
	}
	block, _ := pem.Decode(pemBytes)
	if block == nil {
		t.Fatal("expected valid PEM block")
	}
	if block.Type != "CERTIFICATE" {
		t.Errorf("expected CERTIFICATE block, got %s", block.Type)
	}
}

func TestGenerateLeafCert(t *testing.T) {
	caCert, caKey, err := generateRootCA()
	if err != nil {
		t.Fatalf("generateRootCA: %v", err)
	}

	leafCert, leafKey, err := GenerateLeafCert("test.example.com", caCert, caKey)
	if err != nil {
		t.Fatalf("GenerateLeafCert: %v", err)
	}
	if leafCert == nil || leafKey == nil {
		t.Fatal("expected non-nil cert and key")
	}

	if len(leafCert.DNSNames) != 1 || leafCert.DNSNames[0] != "test.example.com" {
		t.Errorf("expected DNSNames [test.example.com], got %v", leafCert.DNSNames)
	}

	if err := leafCert.CheckSignatureFrom(caCert); err != nil {
		t.Errorf("leaf cert signature not valid: %v", err)
	}
}

func TestPrivateKeyToPEM(t *testing.T) {
	_, caKey, err := generateRootCA()
	if err != nil {
		t.Fatalf("generateRootCA: %v", err)
	}
	pemBytes := privateKeyToPEM(caKey)
	if len(pemBytes) == 0 {
		t.Fatal("expected non-empty PEM")
	}
	block, _ := pem.Decode(pemBytes)
	if block == nil {
		t.Fatal("expected valid PEM block")
	}
	if block.Type != "PRIVATE KEY" {
		t.Errorf("expected PRIVATE KEY block, got %s", block.Type)
	}
}

func TestRootCASaveAndLoad(t *testing.T) {
	dir := t.TempDir()
	certPath := filepath.Join(dir, "testCA.pem")
	keyPath := filepath.Join(dir, "testCA-key.pem")

	caCert, caKey, err := generateRootCA()
	if err != nil {
		t.Fatalf("generateRootCA: %v", err)
	}

	if err := saveRootCA(certPath, keyPath, caCert, caKey); err != nil {
		t.Fatalf("saveRootCA: %v", err)
	}

	loadedCert, loadedKey, err := loadRootCA(certPath, keyPath)
	if err != nil {
		t.Fatalf("loadRootCA: %v", err)
	}

	if !loadedCert.IsCA {
		t.Error("loaded cert should be CA")
	}
	if loadedKey == nil {
		t.Error("loaded key should not be nil")
	}
}

func TestHostsEntries(t *testing.T) {
	entries := hostsEntries()
	if !strings.Contains(entries, "cloudcode-pa.googleapis.com") {
		t.Error("expected antigravity domain in entries")
	}
	if !strings.Contains(entries, "chatgpt.com") {
		t.Error("expected codex domain in entries")
	}
	if !strings.Contains(entries, "# 9router-mitm") {
		t.Error("expected marker comment")
	}
}

func TestEnsureRootCA(t *testing.T) {
	dir := t.TempDir()

	cert, key, err := EnsureRootCA(dir)
	if err != nil {
		t.Fatalf("EnsureRootCA: %v", err)
	}
	if cert == nil || key == nil {
		t.Fatal("expected non-nil cert and key")
	}

	cert2, key2, err := EnsureRootCA(dir)
	if err != nil {
		t.Fatalf("EnsureRootCA second call: %v", err)
	}
	if !cert.Equal(cert2) {
		t.Error("second call should return cached cert")
	}
	_ = key2
}

func TestMITMDir(t *testing.T) {
	dir := MITMDir("/tmp/test")
	want := filepath.FromSlash("/tmp/test/mitm")
	if !strings.HasSuffix(dir, want) {
		t.Errorf("expected suffix %s, got %s", want, dir)
	}
}

func TestCertDir(t *testing.T) {
	dir := CertDir("/tmp/test")
	want := filepath.FromSlash("/tmp/test/mitm/certs")
	if !strings.HasSuffix(dir, want) {
		t.Errorf("expected suffix %s, got %s", want, dir)
	}
}

func TestGetOrCreateLeafCert(t *testing.T) {
	dir := t.TempDir()
	caCert, caKey, err := EnsureRootCA(dir)
	if err != nil {
		t.Fatalf("EnsureRootCA: %v", err)
	}

	cert1, key1, err := GetOrCreateLeafCert(dir, "test.example.com", caCert, caKey)
	if err != nil {
		t.Fatalf("GetOrCreateLeafCert: %v", err)
	}

	cert2, key2, err := GetOrCreateLeafCert(dir, "test.example.com", caCert, caKey)
	if err != nil {
		t.Fatalf("GetOrCreateLeafCert second call: %v", err)
	}

	if !cert1.Equal(cert2) {
		t.Error("second call should return cached cert")
	}
	_ = key1
	_ = key2
}

func TestManagerStatus_noInit(t *testing.T) {
	dir := t.TempDir()
	mgr := NewManager(dir)
	status := mgr.Status()
	if running, _ := status["running"].(bool); running {
		t.Error("expected not running before Enable")
	}
}

func TestNewServer_noCA(t *testing.T) {
	dir := t.TempDir()
	os.RemoveAll(dir)

	srv, err := NewServer(dir)
	if err != nil {
		t.Fatalf("NewServer should create CA: %v", err)
	}
	if srv == nil {
		t.Fatal("expected non-nil server")
	}
}

// TestHostsEntries_tagged pins the #2913 contract: every line hostsEntries
// emits must carry the 9router-mitm tag (or be blank), and every redirect line
// must carry the exact '# 9router-mitm' tag, so the removal sed sweeps them
// all. Bare '127.0.0.1 <domain>' lines are the bug.
func TestHostsEntries_tagged(t *testing.T) {
	for _, line := range strings.Split(hostsEntries(), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if !strings.Contains(line, "9router-mitm") {
			t.Errorf("hostsEntries emitted line no marker-based sed can sweep: %q", line)
		}
		if strings.HasPrefix(line, "127.0.0.1 ") && !strings.HasSuffix(line, "# 9router-mitm") {
			t.Errorf("redirect line without '# 9router-mitm' tag: %q", line)
		}
	}
}

// TestRemoveHostsEntries_sweepsLegacyBlock is the integration-shaped #2913
// test: a legacy untagged block plus a duplicated current block in a temp
// hosts file must all be gone after the removal pass.
func TestRemoveHostsEntries_sweepsLegacyBlock(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows MITM not supported")
	}
	dir := t.TempDir()
	hosts := filepath.Join(dir, "hosts")
	legacy := "\n# 9router-mitm\n127.0.0.1 chatgpt.com\n127.0.0.1 api.githubcopilot.com\n# end 9router-mitm\n"
	if err := os.WriteFile(hosts, []byte(legacy), 0644); err != nil {
		t.Fatalf("write temp hosts: %v", err)
	}
	// Simulate an Enable cycle duplicating the current block.
	f, err := os.OpenFile(hosts, os.O_APPEND|os.O_WRONLY, 0644)
	if err != nil {
		t.Fatalf("open temp hosts: %v", err)
	}
	if _, err := f.WriteString(hostsEntries()); err != nil {
		t.Fatalf("append current block: %v", err)
	}
	f.Close()

	if err := removeHostsEntriesFromFile(hosts, false); err != nil {
		t.Fatalf("removeHostsEntriesFromFile: %v", err)
	}
	after, err := os.ReadFile(hosts)
	if err != nil {
		t.Fatalf("read temp hosts: %v", err)
	}
	if strings.Contains(string(after), "127.0.0.1 ") {
		t.Errorf("redirect lines survived removal:\n%s", after)
	}
	if strings.Contains(string(after), "9router-mitm") {
		t.Errorf("marker lines survived removal:\n%s", after)
	}
}

// TestLeafCertificate_cached pins the #2945 contract: repeated GetCertificate
// calls for the same SNI must be served from the in-memory cache — same
// *tls.Certificate pointer — and must not re-read the on-disk leaf files.
func TestLeafCertificate_cached(t *testing.T) {
	dir := t.TempDir()
	srv, err := NewServer(dir)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	caCert, caKey, err := EnsureRootCA(dir)
	if err != nil {
		t.Fatalf("EnsureRootCA: %v", err)
	}

	domain := "chatgpt.com"
	c1, err := srv.leafCertificate(domain, caCert, caKey)
	if err != nil {
		t.Fatalf("first leafCertificate: %v", err)
	}
	c2, err := srv.leafCertificate(domain, caCert, caKey)
	if err != nil {
		t.Fatalf("second leafCertificate: %v", err)
	}
	if c1 != c2 {
		t.Error("second call returned a different *tls.Certificate pointer; leaf cache missed")
	}

	// Prove the disk is no longer on the hot path: with the on-disk leaf files
	// removed, a cached call must still return the same certificate.
	certPath := filepath.Join(CertDir(dir), domain+".pem")
	keyPath := filepath.Join(CertDir(dir), domain+"-key.pem")
	if err := os.Remove(certPath); err != nil {
		t.Fatalf("remove on-disk leaf cert: %v", err)
	}
	if err := os.Remove(keyPath); err != nil {
		t.Fatalf("remove on-disk leaf key: %v", err)
	}
	c3, err := srv.leafCertificate(domain, caCert, caKey)
	if err != nil {
		t.Fatalf("leafCertificate after on-disk removal: %v", err)
	}
	if c1 != c3 {
		t.Error("call after on-disk cert removal returned a new certificate; disk was re-read")
	}
}
