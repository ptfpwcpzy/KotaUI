package proxy

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ptfpwcpzy/KotaUI/internal/config"
)

func TestEnsureSelfSignedCertGeneratesAndReuses(t *testing.T) {
	dir := t.TempDir()
	certPath, keyPath, fingerprint, err := EnsureSelfSignedCert(dir, "in1", "203.0.113.10")
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(certPath)
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(body)
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	if len(cert.IPAddresses) != 1 || cert.IPAddresses[0].String() != "203.0.113.10" {
		t.Fatalf("IP SAN = %v", cert.IPAddresses)
	}
	sum := sha256.Sum256(cert.Raw)
	if fingerprint != hex.EncodeToString(sum[:]) {
		t.Fatalf("fingerprint = %q", fingerprint)
	}
	for _, path := range []string{certPath, keyPath} {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatalf("%s perm = %v err = %v", path, info.Mode().Perm(), err)
		}
	}
	_, _, again, err := EnsureSelfSignedCert(dir, "in1", "203.0.113.10")
	if err != nil || again != fingerprint {
		t.Fatalf("reuse fingerprint = %q err = %v", again, err)
	}
	RemoveSelfSignedCert(dir, "in1")
	if _, err := os.Stat(certPath); !os.IsNotExist(err) {
		t.Fatalf("cert not removed: %v", err)
	}
}

func TestSelfSignedInboundConfigAndLinks(t *testing.T) {
	dir := t.TempDir()
	// 面板证书缺失（路径不存在）时自签入站仍能生成配置。
	runtime := config.Runtime{Domain: "example.test", DataDir: dir, TLSCert: filepath.Join(dir, "missing.crt"), TLSKey: filepath.Join(dir, "missing.key"), SingBoxConfig: filepath.Join(dir, "config.json"), StatsPort: 19090}
	uuid := "2dd61d93-75d8-4da4-ac0e-6aece7eac365"
	state := config.DefaultState("example.test")
	state.Inbounds = []config.Inbound{
		{ID: "hy2", Name: "hy2", Type: "hysteria2", Enabled: true, Listen: "0.0.0.0", Port: 24443, UpMbps: 500, DownMbps: 500, SelfSignedCert: true},
		{ID: "tuic", Name: "tuic", Type: "tuic", Enabled: true, Listen: "0.0.0.0", Port: 24444, SelfSignedCert: true},
		{ID: "hy2plain", Name: "plain", Type: "hysteria2", Enabled: true, Listen: "0.0.0.0", Port: 24445, UpMbps: 500, DownMbps: 500},
	}
	state.Clients = []config.Client{{Username: "alice", InboundIDs: []string{"hy2", "tuic", "hy2plain"}, Credentials: map[string]string{"hy2": "secret", "tuic": uuid, "hy2plain": "secret2"}, TUICPasswords: map[string]string{"tuic": "password-secret"}}}
	if err := Write(state, runtime); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(runtime.SingBoxConfig)
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Inbounds []struct {
			Tag string `json:"tag"`
			TLS struct {
				CertificatePath string `json:"certificate_path"`
				KeyPath         string `json:"key_path"`
				ServerName      string `json:"server_name"`
			} `json:"tls"`
		} `json:"inbounds"`
	}
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatal(err)
	}
	byTag := map[string]int{}
	for i, inbound := range decoded.Inbounds {
		byTag[inbound.Tag] = i
	}
	for _, tag := range []string{"hy2", "tuic"} {
		tls := decoded.Inbounds[byTag[tag]].TLS
		if !strings.HasSuffix(tls.CertificatePath, filepath.Join("certs", "selfsigned", tag+".crt")) || tls.ServerName != "example.test" {
			t.Fatalf("%s tls = %#v", tag, tls)
		}
		if _, err := os.Stat(tls.CertificatePath); err != nil {
			t.Fatal(err)
		}
	}
	if tls := decoded.Inbounds[byTag["hy2plain"]].TLS; tls.CertificatePath != runtime.TLSCert {
		t.Fatalf("plain tls = %#v", tls)
	}

	links, ok := Subscription(state, runtime, "alice")
	if !ok {
		t.Fatal("subscription not ok")
	}
	_, _, hy2Fingerprint, err := EnsureSelfSignedCert(dir, "hy2", "example.test")
	if err != nil {
		t.Fatal(err)
	}
	_, _, tuicFingerprint, err := EnsureSelfSignedCert(dir, "tuic", "example.test")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(links, "\n") {
		parsed, err := url.Parse(line)
		if err != nil {
			t.Fatal(err)
		}
		query := parsed.Query()
		switch {
		case strings.HasPrefix(line, "hy2://") && parsed.Port() == "24443":
			if query.Get("insecure") != "1" || query.Get("pinSHA256") != hy2Fingerprint || query.Get("sni") != "example.test" {
				t.Fatalf("hy2 link = %q", line)
			}
		case strings.HasPrefix(line, "tuic://"):
			if query.Get("allow_insecure") != "1" || query.Get("pinSHA256") != tuicFingerprint || query.Get("pcs") != tuicFingerprint {
				t.Fatalf("tuic link = %q", line)
			}
		case strings.HasPrefix(line, "hy2://"):
			if query.Get("insecure") != "0" || query.Has("pinSHA256") {
				t.Fatalf("plain hy2 link = %q", line)
			}
		}
	}
}

func TestInboundSelfSignedCertDefaultsOff(t *testing.T) {
	var inbound config.Inbound
	if err := json.Unmarshal([]byte(`{"id":"a","type":"tuic"}`), &inbound); err != nil {
		t.Fatal(err)
	}
	if inbound.SelfSignedCert {
		t.Fatal("old state must default to panel certificate")
	}
}
