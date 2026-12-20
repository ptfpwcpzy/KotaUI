package proxy

import (
	"strings"
	"testing"

	"github.com/ptfpwcpzy/KotaUI/internal/config"
)

func fix3State() config.State {
	state := config.DefaultState("example.test")
	state.Inbounds = []config.Inbound{
		{ID: "hy2-a", Name: "node", Type: "hysteria2", Enabled: true, Port: 24441},
		{ID: "hy2-b", Name: "node", Type: "hysteria2", Enabled: true, Port: 24442},
		{ID: "tuic-a", Name: "node", Type: "tuic", Enabled: true, Port: 24443},
	}
	state.Clients = []config.Client{{
		Username: "alice", InboundIDs: []string{"hy2-a", "hy2-b", "tuic-a"},
		Credentials:   map[string]string{"hy2-a": "pass-a", "hy2-b": "pass-b", "tuic-a": "11111111-1111-4111-8111-111111111111"},
		TUICPasswords: map[string]string{"tuic-a": "tuic-pass"},
	}}
	return state
}

// 同名入站带规则配置：节点名/tag 自动去重，三种格式一致。
func TestClientConfigsDedupeNodeNames(t *testing.T) {
	state := fix3State()
	runtime := config.Runtime{Domain: "example.test"}
	clash, ok := ClashSubscription(state, runtime, "alice")
	if !ok {
		t.Fatal("clash not generated")
	}
	for _, want := range []string{`name: "node-alice"`, `name: "node-alice-2"`, `name: "node-alice-3"`} {
		if !strings.Contains(clash, want) {
			t.Fatalf("clash missing deduped %q:\n%s", want, clash)
		}
	}
	singbox, ok := SingBoxSubscription(state, runtime, "alice")
	if !ok {
		t.Fatal("sing-box not generated")
	}
	for _, want := range []string{`"tag": "node-alice"`, `"tag": "node-alice-2"`, `"tag": "node-alice-3"`} {
		if !strings.Contains(singbox, want) {
			t.Fatalf("sing-box missing deduped %q:\n%s", want, singbox)
		}
	}
	surge, ok := SurgeSubscription(state, runtime, "alice")
	if !ok {
		t.Fatal("surge not generated")
	}
	for _, want := range []string{"node-alice = hysteria2", "node-alice-2 = hysteria2", "node-alice-3 = tuic"} {
		if !strings.Contains(surge, want) {
			t.Fatalf("surge missing deduped %q:\n%s", want, surge)
		}
	}
}

// Surge 入站名注入：逗号/等号/换行不能注入参数或新行。
func TestSurgeNameInjectionSanitized(t *testing.T) {
	state := fix3State()
	state.Inbounds[0].Name = "evil, skip-cert-verify=true\nInjected = direct"
	state.Inbounds = state.Inbounds[:1]
	state.Clients[0].InboundIDs = []string{"hy2-a"}
	surge, ok := SurgeSubscription(state, config.Runtime{Domain: "example.test"}, "alice")
	if !ok {
		t.Fatal("surge not generated")
	}
	if strings.Contains(surge, "\nInjected = direct") {
		t.Fatalf("surge name injection succeeded:\n%s", surge)
	}
	proxySection := strings.Split(surge, "[Proxy Group]")[0]
	if strings.Count(proxySection, "hysteria2, example.test") != 1 {
		t.Fatalf("expected exactly one hysteria2 proxy line:\n%s", surge)
	}
}

// 自签指纹补进 Clash/Surge，sing-box 内嵌证书并关 insecure。
func TestClientConfigsCarrySelfSignedPin(t *testing.T) {
	dir := t.TempDir()
	state := fix3State()
	state.Inbounds[0].SelfSignedCert = true
	state.Inbounds[2].SelfSignedCert = true
	runtime := config.Runtime{Domain: "example.test", DataDir: dir}
	_, _, fingerprint, err := EnsureSelfSignedCert(dir, "example.test")
	if err != nil {
		t.Fatal(err)
	}
	clash, ok := ClashSubscription(state, runtime, "alice")
	if !ok {
		t.Fatal("clash not generated")
	}
	if !strings.Contains(clash, `fingerprint: "`+fingerprint+`"`) {
		t.Fatalf("clash missing fingerprint pin:\n%s", clash)
	}
	surge, ok := SurgeSubscription(state, runtime, "alice")
	if !ok {
		t.Fatal("surge not generated")
	}
	if !strings.Contains(surge, "server-cert-fingerprint-sha256="+fingerprint) {
		t.Fatalf("surge missing fingerprint pin:\n%s", surge)
	}
	singbox, ok := SingBoxSubscription(state, runtime, "alice")
	if !ok {
		t.Fatal("sing-box not generated")
	}
	if !strings.Contains(singbox, "BEGIN CERTIFICATE") {
		t.Fatalf("sing-box missing embedded self-signed certificate:\n%s", singbox)
	}
	if strings.Contains(singbox, `"insecure": true`) {
		t.Fatalf("sing-box pinned nodes must not stay insecure:\n%s", singbox)
	}
}
