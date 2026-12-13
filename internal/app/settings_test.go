package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ptfpwcpzy/KotaUI/internal/config"
	"github.com/ptfpwcpzy/KotaUI/internal/proxy"
)

func seedRelay(t *testing.T, a *App, relay config.RelaySettings) {
	t.Helper()
	if err := a.store.Update(func(s *config.State) error {
		s.Settings.Relay = relay
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestNormalizeRelayDisablePreservesConfig(t *testing.T) {
	a := testApp(t)
	stored := config.RelaySettings{Enabled: true, Role: "transit", Host: "203.0.113.10", Port: 41234, Username: "relay-abc", Password: "secret", Mode: "categories", Categories: []string{"netflix", "youtube"}}
	seedRelay(t, a, stored)
	got, err := a.normalizeRelay(config.RelaySettings{Enabled: false, Role: "transit", Host: "203.0.113.10", Port: 41234, Username: "relay-abc", Password: "secret", Mode: "categories", Categories: []string{"netflix", "youtube"}})
	if err != nil {
		t.Fatal(err)
	}
	want := stored
	want.Enabled = false
	if got.Host != want.Host || got.Port != want.Port || got.Username != want.Username || got.Password != want.Password || got.Role != want.Role || got.Mode != want.Mode || strings.Join(got.Categories, ",") != strings.Join(want.Categories, ",") || got.Enabled {
		t.Fatalf("disable did not preserve config: got %#v want %#v", got, want)
	}
}

// 前端关闭时可能发空 host、role=transit 等回显值，绝不能覆盖已存配置。
func TestNormalizeRelayDisableEmptyFieldsDoNotOverwrite(t *testing.T) {
	a := testApp(t)
	stored := config.RelaySettings{Enabled: true, Role: "landing", Port: 41234, Username: "relay-abc123", Password: "secret", Mode: "all"}
	seedRelay(t, a, stored)
	got, err := a.normalizeRelay(config.RelaySettings{Enabled: false, Role: "transit"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Enabled || got.Role != "landing" || got.Port != 41234 || got.Username != "relay-abc123" || got.Password != "secret" || got.Mode != "all" {
		t.Fatalf("empty disable overwrote stored config: %#v", got)
	}
}

func TestNormalizeRelayDisableFiltersCategoriesAndFallsBack(t *testing.T) {
	a := testApp(t)
	stored := config.RelaySettings{Enabled: true, Role: "transit", Host: "203.0.113.10", Port: 41234, Mode: "categories", Categories: []string{"netflix"}}
	seedRelay(t, a, stored)
	// 未知分类过滤，非法 mode 回落已存。
	got, err := a.normalizeRelay(config.RelaySettings{Enabled: false, Mode: "bogus", Categories: []string{"youtube", "no-such-category"}})
	if err != nil {
		t.Fatal(err)
	}
	if got.Mode != "categories" || strings.Join(got.Categories, ",") != "youtube" {
		t.Fatalf("unexpected filtered relay: %#v", got)
	}
	// incoming 分类为空保留已存。
	got, err = a.normalizeRelay(config.RelaySettings{Enabled: false})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got.Categories, ",") != "netflix" {
		t.Fatalf("empty categories overwrote stored: %#v", got)
	}
	// 从未配置过时关闭：非法 role/mode 回落默认，不报错。
	seedRelay(t, a, config.RelaySettings{})
	got, err = a.normalizeRelay(config.RelaySettings{Enabled: false, Role: "bogus", Mode: "bogus"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Enabled || got.Role != "transit" || got.Mode != "all" {
		t.Fatalf("unexpected defaults: %#v", got)
	}
}

// 落地机关了再开，端口和账号原样保留，不重新随机。
func TestNormalizeRelayLandingReenableKeepsCredentials(t *testing.T) {
	a := testApp(t)
	stored := config.RelaySettings{Enabled: false, Role: "landing", Port: 41234, Username: "relay-abc123", Password: "secret", Mode: "all"}
	seedRelay(t, a, stored)
	got, err := a.normalizeRelay(config.RelaySettings{Enabled: true, Role: "landing", Mode: "all"})
	if err != nil {
		t.Fatal(err)
	}
	if !got.Enabled || got.Port != 41234 || got.Username != "relay-abc123" || got.Password != "secret" {
		t.Fatalf("landing credentials changed on re-enable: %#v", got)
	}
	// 首次开启（无已存凭据）才生成。
	seedRelay(t, a, config.RelaySettings{})
	got, err = a.normalizeRelay(config.RelaySettings{Enabled: true, Role: "landing", Mode: "all"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Port < 1 || got.Port > 65535 || got.Username == "" || got.Password == "" {
		t.Fatalf("landing credentials not generated: %#v", got)
	}
}

// 关闭保留配置后，核心配置里不能有中转入站/出站。
func TestDisabledRelayNotInCoreConfig(t *testing.T) {
	for _, relay := range []config.RelaySettings{
		{Enabled: false, Role: "landing", Port: 41234, Username: "relay-abc123", Password: "secret", Mode: "all"},
		{Enabled: false, Role: "transit", Host: "203.0.113.10", Port: 41234, Username: "relay-abc", Password: "secret", Mode: "all"},
	} {
		dir := t.TempDir()
		runtime := config.Runtime{DataDir: dir, SingBoxConfig: filepath.Join(dir, "sing-box", "config.json"), StatsPort: 9090}
		state := config.State{Settings: config.Settings{Relay: relay}}
		if err := proxy.Write(state, runtime); err != nil {
			t.Fatal(err)
		}
		body, err := os.ReadFile(runtime.SingBoxConfig)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(body), "relay-in") || strings.Contains(string(body), `"tag": "relay"`) {
			t.Fatalf("disabled relay leaked into core config (%s): %s", relay.Role, body)
		}
	}
}

func TestNormalizeIPv6(t *testing.T) {
	got, err := normalizeIPv6(config.IPv6Settings{Enabled: true, Categories: []string{"youtube", "youtube", "netflix"}, Domains: []string{"Example.COM", "example.com", "sub.example.org"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Categories) != 2 || len(got.Domains) != 2 || got.Domains[0] != "example.com" {
		t.Fatalf("normalized = %#v", got)
	}
	if _, err := normalizeIPv6(config.IPv6Settings{Enabled: true, Categories: []string{"bogus"}}); err == nil {
		t.Fatal("unknown category must be rejected")
	}
	if _, err := normalizeIPv6(config.IPv6Settings{Enabled: true, Domains: []string{"not a domain!"}}); err == nil {
		t.Fatal("invalid domain must be rejected")
	}
	// 关闭时保留勾选，重新打开不用重填。
	off, err := normalizeIPv6(config.IPv6Settings{Enabled: false, Categories: []string{"youtube"}})
	if err != nil || off.Enabled || len(off.Categories) != 1 {
		t.Fatalf("disabled normalize = %#v, %v", off, err)
	}
}

// 旧 state 没有 ipv6 字段时默认关闭，变更比对不误报。
func TestIPv6OldStateDefaultsOff(t *testing.T) {
	var state config.State
	if err := json.Unmarshal([]byte(`{"settings":{"domain":"example.test","outboundStrategy":"auto"}}`), &state); err != nil {
		t.Fatal(err)
	}
	if state.Settings.IPv6.Enabled || len(state.Settings.IPv6.Categories) != 0 {
		t.Fatalf("old state IPv6 = %#v", state.Settings.IPv6)
	}
	current := normalizeIPv6Current(state.Settings.IPv6)
	if current.Categories == nil || current.Domains == nil {
		t.Fatalf("current must normalize nil slices: %#v", current)
	}
}
