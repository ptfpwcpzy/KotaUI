package proxy

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ptfpwcpzy/KotaUI/internal/config"
)

// 7：私钥损坏/不配对/证书未生效时重新生成；并发同一指纹。
func TestEnsureSelfSignedCertRegeneratesBadKey(t *testing.T) {
	dir := t.TempDir()
	_, keyPath, fingerprint, err := EnsureSelfSignedCert(dir, "example.test")
	if err != nil {
		t.Fatal(err)
	}
	// 私钥换成另一把（不配对）：必须重新生成，核心才能用。
	other, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalECPrivateKey(other)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der}), 0600); err != nil {
		t.Fatal(err)
	}
	certPath, _, regenerated, err := EnsureSelfSignedCert(dir, "example.test")
	if err != nil {
		t.Fatal(err)
	}
	if regenerated == fingerprint {
		t.Fatal("mismatched key must regenerate certificate")
	}
	if _, err := loadSelfSignedCert(certPath, keyPath); err != nil {
		t.Fatalf("regenerated pair must load: %v", err)
	}
	// 私钥文件损坏：同样重新生成。
	if err := os.WriteFile(keyPath, []byte("not a key"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, again, err := EnsureSelfSignedCert(dir, "example.test"); err != nil || again == regenerated {
		t.Fatalf("corrupt key must regenerate: %q %v", again, err)
	}
}

func TestEnsureSelfSignedCertNotYetValidRegenerates(t *testing.T) {
	dir := t.TempDir()
	certPath, keyPath, err := selfSignedPaths(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(certPath), 0700); err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "example.test"},
		DNSNames:  []string{"example.test"},
		NotBefore: time.Now().Add(24 * time.Hour), NotAfter: time.Now().Add(48 * time.Hour),
	}
	certDER, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER}), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0600); err != nil {
		t.Fatal(err)
	}
	_, _, fingerprint, err := EnsureSelfSignedCert(dir, "example.test")
	if err != nil {
		t.Fatal(err)
	}
	cert, err := loadSelfSignedCert(certPath, keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if !certCurrentlyValid(cert) || fingerprint != certFingerprint(cert) {
		t.Fatal("not-yet-valid cert must be regenerated")
	}
}

func TestEnsureSelfSignedCertConcurrentSameFingerprint(t *testing.T) {
	dir := t.TempDir()
	var group sync.WaitGroup
	fingerprints := make([]string, 8)
	for i := range fingerprints {
		group.Add(1)
		go func(i int) {
			defer group.Done()
			_, _, fingerprint, err := EnsureSelfSignedCert(dir, "example.test")
			if err != nil {
				t.Error(err)
				return
			}
			fingerprints[i] = fingerprint
		}(i)
	}
	group.Wait()
	for _, fingerprint := range fingerprints {
		if fingerprint == "" || fingerprint != fingerprints[0] {
			t.Fatalf("concurrent fingerprints differ: %v", fingerprints)
		}
	}
}

// 7：clash secret 并发同一值；读错误不覆盖。
func TestEnsureClashSecretConcurrentAndReadError(t *testing.T) {
	dir := t.TempDir()
	var group sync.WaitGroup
	secrets := make([]string, 8)
	for i := range secrets {
		group.Add(1)
		go func(i int) {
			defer group.Done()
			secret, err := EnsureClashSecret(dir)
			if err != nil {
				t.Error(err)
				return
			}
			secrets[i] = secret
		}(i)
	}
	group.Wait()
	for _, secret := range secrets {
		if secret == "" || secret != secrets[0] {
			t.Fatalf("concurrent secrets differ: %v", secrets)
		}
	}
	// secret 路径是目录（读错误非 NotExist）：报错且不覆盖。
	dir2 := t.TempDir()
	if err := os.MkdirAll(ClashSecretFile(dir2), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureClashSecret(dir2); err == nil {
		t.Fatal("read error must not regenerate over existing path")
	}
	if info, err := os.Stat(ClashSecretFile(dir2)); err != nil || !info.IsDir() {
		t.Fatal("existing path must be untouched on read error")
	}
}

// 13：已解绑凭据不写进核心配置。19：IPv6 域名链接加括号。
func TestWriteFiltersUnboundCredentialsAndIPv6Host(t *testing.T) {
	dir := t.TempDir()
	state := config.DefaultState("2001:db8::1")
	state.Inbounds = []config.Inbound{{ID: "hy2", Name: "hy2", Type: "hysteria2", Listen: "0.0.0.0", Port: 24443, Enabled: true, UpMbps: 500, DownMbps: 500}}
	state.Clients = []config.Client{
		{ID: "c1", Username: "alice", InboundIDs: []string{}, Credentials: map[string]string{"hy2": "unbound-secret"}},
		{ID: "c2", Username: "bob", InboundIDs: []string{"hy2"}, Credentials: map[string]string{"hy2": "bound-secret"}},
	}
	runtime := config.Runtime{Domain: "2001:db8::1", DataDir: dir, TLSCert: filepath.Join(dir, "c.pem"), TLSKey: filepath.Join(dir, "k.pem"), SingBoxConfig: filepath.Join(dir, "config.json"), StatsPort: 19090}
	if err := Write(state, runtime); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(runtime.SingBoxConfig)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), "unbound-secret") {
		t.Fatal("unbound credential leaked into core config")
	}
	if !strings.Contains(string(body), "bound-secret") {
		t.Fatal("bound credential missing from core config")
	}
	links, ok := Subscription(state, runtime, "bob")
	if !ok || !strings.Contains(links, "@[2001:db8::1]:24443") {
		t.Fatalf("IPv6 subscription link = %q ok=%v", links, ok)
	}
	if got := URLHost("example.test"); got != "example.test" {
		t.Fatalf("URLHost domain = %q", got)
	}
}
