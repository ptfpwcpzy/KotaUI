package proxy

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ptfpwcpzy/KotaUI/internal/config"
)

func TestClientConfigsCarryNodesAndAppGroups(t *testing.T) {
	state := config.DefaultState("example.test")
	state.Inbounds = []config.Inbound{
		{ID: "reality", Name: "reality", Type: "reality", Enabled: true, Port: 443, SNI: "www.microsoft.com", PublicKey: "pubkey", ShortID: "abcd"},
		{ID: "hy2", Name: "hy2", Type: "hysteria2", Enabled: true, Port: 24443, ObfsPassword: "obfs-secret"},
		{ID: "tuic", Name: "tuic", Type: "tuic", Enabled: true, Port: 34443},
		{ID: "ss", Name: "ss", Type: "shadowsocks2022", Enabled: true, Port: 44443, ServerPassword: "server-key"},
	}
	state.Clients = []config.Client{{
		Username: "alice", InboundIDs: []string{"reality", "hy2", "tuic", "ss"},
		Credentials:   map[string]string{"reality": "uuid-1", "hy2": "hy2-pass", "tuic": "uuid-2", "ss": "user-key"},
		TUICPasswords: map[string]string{"tuic": "tuic-pass"},
	}}
	runtime := config.Runtime{Domain: "example.test"}

	clash, ok := ClashSubscription(state, runtime, "alice")
	if !ok {
		t.Fatal("clash config not generated")
	}
	for _, text := range []string{
		"type: vless", "reality-opts", "public-key: \"pubkey\"",
		"type: hysteria2", "obfs-password: \"obfs-secret\"",
		"type: tuic", "password: \"tuic-pass\"",
		"type: ss", "2022-blake3-aes-256-gcm",
		"meta-rules-dat/releases/download/latest/geosite.dat",
		"meta-rules-dat/releases/download/latest/geoip.dat",
		"name: AI 服务", "name: YouTube", "name: 流媒体", "name: Telegram",
		"name: Google", "name: 社交媒体", "name: 游戏",
		"RULE-SET,geosite-youtube,YouTube", "GEOSITE,cn,DIRECT",
		"GEOIP,cn,DIRECT,no-resolve", "GEOSITE,geolocation-!cn,节点选择",
		"MATCH,节点选择",
	} {
		if !strings.Contains(clash, text) {
			t.Fatalf("clash config missing %q", text)
		}
	}

	singbox, ok := SingBoxSubscription(state, runtime, "alice")
	if !ok {
		t.Fatal("sing-box config not generated")
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(singbox), &decoded); err != nil {
		t.Fatalf("sing-box config is not JSON: %v", err)
	}
	for _, text := range []string{
		"SagerNet/sing-geosite/rule-set/geosite-cn.srs",
		"SagerNet/sing-geoip/rule-set/geoip-cn.srs",
		"SagerNet/sing-geosite/rule-set/geosite-youtube.srs",
		"SagerNet/sing-geosite/rule-set/geosite-geolocation-!cn.srs",
		`"tag": "AI 服务"`, `"tag": "YouTube"`, `"tag": "流媒体"`,
		`"public_key": "pubkey"`, `"password": "tuic-pass"`,
	} {
		if !strings.Contains(singbox, text) {
			t.Fatalf("sing-box config missing %q", text)
		}
	}

	surge, ok := SurgeSubscription(state, runtime, "alice")
	if !ok {
		t.Fatal("surge config not generated")
	}
	for _, text := range []string{
		"[Proxy]", "vless, example.test, 443", "reality-public-key=pubkey",
		"hysteria2, example.test, 24443", "tuic, example.test, 34443",
		"encrypt-method=2022-blake3-aes-256-gcm",
		"GEOIP,CN,DIRECT", "FINAL,节点选择",
	} {
		if !strings.Contains(surge, text) {
			t.Fatalf("surge config missing %q", text)
		}
	}
}
