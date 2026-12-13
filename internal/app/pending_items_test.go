package app

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/ptfpwcpzy/KotaUI/internal/config"
)

// 固定 state fixture：四种入站 + 随机串/用户名两种订阅 + 中转密码。
// 用来证明 /api/state 收敛与编辑保存不改变订阅链接和节点参数。
func seedSubscriptionFixture(t *testing.T, a *App) {
	t.Helper()
	ssServerKey := base64.StdEncoding.EncodeToString(make([]byte, 32))
	ssUserKey := base64.StdEncoding.EncodeToString([]byte("01234567890123456789012345678901"))
	err := a.store.Update(func(s *config.State) error {
		s.Settings.Relay = config.RelaySettings{Enabled: true, Role: "transit", Host: "203.0.113.10", Port: 41234, Username: "relay-abc", Password: "relay-password-secret", Mode: "all"}
		s.Inbounds = []config.Inbound{
			{ID: "in-reality", Name: "reality", Type: "reality", Listen: "0.0.0.0", Port: 24441, Enabled: true, HandshakeServer: "www.cloudflare.com", HandshakePort: 443, SNI: "www.cloudflare.com", PrivateKey: testRealityPrivateKey, PublicKey: testRealityPublicKey, ShortID: "1234abcd"},
			{ID: "in-hy2", Name: "hy2", Type: "hysteria2", Listen: "0.0.0.0", Port: 24442, Enabled: true, SNI: "example.test", UpMbps: 500, DownMbps: 500, ObfsPassword: "obfs-secret-value"},
			{ID: "in-ss", Name: "ss", Type: "shadowsocks2022", Listen: "0.0.0.0", Port: 24443, Enabled: true, ServerPassword: ssServerKey},
			{ID: "in-tuic", Name: "tuic", Type: "tuic", Listen: "0.0.0.0", Port: 24444, Enabled: true},
		}
		s.Clients = []config.Client{
			{
				ID: "client-alice", Username: "alice", SubscriptionSuffix: "abcdwxyz",
				InboundIDs: []string{"in-reality", "in-hy2", "in-ss", "in-tuic"},
				Credentials: map[string]string{
					"in-reality": "11111111-1111-4111-8111-111111111111",
					"in-hy2":     "hy2-credential-secret",
					"in-ss":      ssUserKey,
					"in-tuic":    "22222222-2222-4222-8222-222222222222",
				},
				TUICPasswords: map[string]string{"in-tuic": "tuic-password-secret"},
			},
			{
				ID: "client-bob", Username: "bob",
				InboundIDs:  []string{"in-hy2"},
				Credentials: map[string]string{"in-hy2": "bob-hy2-secret"},
			},
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func subscriptionBody(t *testing.T, h http.Handler, path string) string {
	t.Helper()
	w := request(t, h, http.MethodGet, path, nil, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("subscription %s: %d %s", path, w.Code, w.Body.String())
	}
	return w.Body.String()
}

func TestPublicStateHidesSecretsAndSubscriptionUnchanged(t *testing.T) {
	a := testApp(t)
	seedSubscriptionFixture(t, a)
	h, cookie := a.Handler(), login(t, a)

	aliceBefore := subscriptionBody(t, h, "/kota-sub/abcdwxyz/alice")
	bobBefore := subscriptionBody(t, h, "/kota-sub/bob")
	for _, want := range []string{"vless://", "hy2://", "ss://", "tuic://", "obfs-password=obfs-secret-value"} {
		if !strings.Contains(aliceBefore, want) {
			t.Fatalf("fixture subscription missing %q:\n%s", want, aliceBefore)
		}
	}

	secrets := []string{
		testRealityPrivateKey, testRealityPublicKey, "1234abcd",
		"obfs-secret-value", "hy2-credential-secret", "bob-hy2-secret",
		"tuic-password-secret", "relay-password-secret",
		"11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222",
		base64.StdEncoding.EncodeToString(make([]byte, 32)),
		`"privateKey"`, `"obfsPassword"`, `"serverPassword"`, `"credentials"`, `"tuicPasswords"`,
	}
	for _, path := range []string{"/api/state", "/api/settings", "/api/inbounds", "/api/clients"} {
		w := request(t, h, http.MethodGet, path, nil, cookie)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
		}
		for _, secret := range secrets {
			if strings.Contains(w.Body.String(), secret) {
				t.Fatalf("%s leaks %q:\n%s", path, secret, w.Body.String())
			}
		}
	}

	w := request(t, h, http.MethodGet, "/api/state", nil, cookie)
	for _, want := range []string{`"obfsEnabled":true`, `"passwordSet":true`, `"subscriptionSuffix":"abcdwxyz"`, `"username":"alice"`} {
		if !strings.Contains(w.Body.String(), want) {
			t.Fatalf("/api/state missing %q:\n%s", want, w.Body.String())
		}
	}

	// 中转密码只能经单独端点按需取，且必须登录。
	if w := request(t, h, http.MethodPost, "/api/settings/relay-password", nil, nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("relay-password without login: %d", w.Code)
	}
	w = request(t, h, http.MethodPost, "/api/settings/relay-password", nil, cookie)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "relay-password-secret") {
		t.Fatalf("relay-password: %d %s", w.Code, w.Body.String())
	}

	// 按新前端方式编辑 hy2 入站（只传 obfsEnabled）：密码保留，订阅不变。
	w = request(t, h, http.MethodPatch, "/api/inbounds/in-hy2", map[string]any{
		"name": "hy2", "type": "hysteria2", "port": 24442, "listen": "0.0.0.0",
		"useIPv6": false, "sni": "example.test", "upMbps": 500, "downMbps": 500,
		"obfsEnabled": true,
	}, cookie)
	if w.Code != http.StatusOK {
		t.Fatalf("patch hy2: %d %s", w.Code, w.Body.String())
	}
	if got := a.store.Snapshot().Inbounds[1].ObfsPassword; got != "obfs-secret-value" {
		t.Fatalf("obfs password rotated on edit: %q", got)
	}

	// 其余三种入站按前端字段原样编辑：密钥/服务端密码保留。
	for id, payload := range map[string]map[string]any{
		"in-reality": {"name": "reality", "type": "reality", "port": 24441, "listen": "0.0.0.0", "useIPv6": false, "handshakeServer": "www.cloudflare.com", "handshakePort": 443, "sni": "www.cloudflare.com", "obfsEnabled": false},
		"in-ss":      {"name": "ss", "type": "shadowsocks2022", "port": 24443, "listen": "0.0.0.0", "useIPv6": false, "obfsEnabled": false},
		"in-tuic":    {"name": "tuic", "type": "tuic", "port": 24444, "listen": "0.0.0.0", "useIPv6": false, "selfSignedCert": false, "obfsEnabled": false},
	} {
		w = request(t, h, http.MethodPatch, "/api/inbounds/"+id, payload, cookie)
		if w.Code != http.StatusOK {
			t.Fatalf("patch %s: %d %s", id, w.Code, w.Body.String())
		}
	}

	// 编辑客户端（原样保存）：凭据与订阅标识保留，订阅不变。
	w = request(t, h, http.MethodPatch, "/api/clients/client-alice", map[string]any{
		"username": "alice", "inboundIds": []string{"in-reality", "in-hy2", "in-ss", "in-tuic"},
		"expiryUnit": "none", "randomSubscriptionSuffix": true,
	}, cookie)
	if w.Code != http.StatusOK {
		t.Fatalf("patch client: %d %s", w.Code, w.Body.String())
	}

	// 保存中转设置且密码框留空：保留已存密码，响应不带明文，订阅不变。
	w = request(t, h, http.MethodPut, "/api/settings", map[string]any{
		"relay": map[string]any{"enabled": true, "role": "transit", "host": "203.0.113.10", "port": 41234, "username": "relay-abc", "password": "", "mode": "all", "categories": []string{}},
	}, cookie)
	if w.Code != http.StatusOK {
		t.Fatalf("put settings: %d %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "relay-password-secret") || !strings.Contains(w.Body.String(), `"passwordSet":true`) {
		t.Fatalf("settings response must hide relay password: %s", w.Body.String())
	}
	if got := a.store.Snapshot().Settings.Relay.Password; got != "relay-password-secret" {
		t.Fatalf("relay password changed on blank save: %q", got)
	}

	if got := subscriptionBody(t, h, "/kota-sub/abcdwxyz/alice"); got != aliceBefore {
		t.Fatalf("alice subscription changed:\nbefore:\n%s\nafter:\n%s", aliceBefore, got)
	}
	if got := subscriptionBody(t, h, "/kota-sub/bob"); got != bobBefore {
		t.Fatalf("bob subscription changed:\nbefore:\n%s\nafter:\n%s", bobBefore, got)
	}
}

func TestObfsToggleGeneratesOnceAndPreserves(t *testing.T) {
	a := testApp(t)
	seedSubscriptionFixture(t, a)
	h, cookie := a.Handler(), login(t, a)
	patch := func(enabled bool) {
		t.Helper()
		w := request(t, h, http.MethodPatch, "/api/inbounds/in-hy2", map[string]any{
			"name": "hy2", "type": "hysteria2", "port": 24442, "listen": "0.0.0.0",
			"useIPv6": false, "sni": "example.test", "upMbps": 500, "downMbps": 500,
			"obfsEnabled": enabled,
		}, cookie)
		if w.Code != http.StatusOK {
			t.Fatalf("patch obfsEnabled=%v: %d %s", enabled, w.Code, w.Body.String())
		}
	}
	patch(false)
	if got := a.store.Snapshot().Inbounds[1].ObfsPassword; got != "" {
		t.Fatalf("obfs off must clear password, got %q", got)
	}
	patch(true)
	generated := a.store.Snapshot().Inbounds[1].ObfsPassword
	if len(generated) != 32 {
		t.Fatalf("backend must generate obfs password, got %q", generated)
	}
	patch(true)
	if got := a.store.Snapshot().Inbounds[1].ObfsPassword; got != generated {
		t.Fatalf("re-saving with obfs on rotated password: %q -> %q", generated, got)
	}
	if body := subscriptionBody(t, h, "/kota-sub/bob"); !strings.Contains(body, "obfs-password="+generated) {
		t.Fatalf("subscription must carry generated obfs password:\n%s", body)
	}

	// 新建 hy2 只传开关：后端生成，响应不带密码。
	w := request(t, h, http.MethodPost, "/api/inbounds", map[string]any{
		"name": "hy2-new", "type": "hysteria2", "port": 24445, "obfsEnabled": true,
	}, cookie)
	if w.Code != http.StatusCreated {
		t.Fatalf("create hy2: %d %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "obfsPassword") || !strings.Contains(w.Body.String(), `"obfsEnabled":true`) {
		t.Fatalf("create response leaks obfs password: %s", w.Body.String())
	}
	var created struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &created)
	found := false
	for _, inbound := range a.store.Snapshot().Inbounds {
		if inbound.ID == created.ID {
			found = inbound.ObfsPassword != ""
		}
	}
	if !found {
		t.Fatal("created hy2 inbound has no backend-generated obfs password")
	}
}

func TestLogoutRevokesOnlyCurrentSessionAndSurvivesRestart(t *testing.T) {
	a := testApp(t)
	h := a.Handler()
	first, second := login(t, a), login(t, a)
	if first.Value == second.Value {
		t.Fatal("each login must get its own session id")
	}
	for _, cookie := range []*http.Cookie{first, second} {
		if w := request(t, h, http.MethodGet, "/api/state", nil, cookie); w.Code != http.StatusOK {
			t.Fatalf("state before logout: %d", w.Code)
		}
	}
	if w := request(t, h, http.MethodPost, "/api/logout", nil, first); w.Code != http.StatusOK {
		t.Fatalf("logout: %d %s", w.Code, w.Body.String())
	}
	if w := request(t, h, http.MethodGet, "/api/state", nil, first); w.Code != http.StatusUnauthorized {
		t.Fatalf("revoked cookie still works: %d", w.Code)
	}
	if w := request(t, h, http.MethodGet, "/api/state", nil, second); w.Code != http.StatusOK {
		t.Fatalf("other device session must survive logout: %d", w.Code)
	}

	// 面板重启（同数据目录新建 App）后失效状态保持。
	restarted, err := New(a.runtime)
	if err != nil {
		t.Fatal(err)
	}
	rh := restarted.Handler()
	if w := request(t, rh, http.MethodGet, "/api/state", nil, first); w.Code != http.StatusUnauthorized {
		t.Fatalf("revoked cookie works after restart: %d", w.Code)
	}
	if w := request(t, rh, http.MethodGet, "/api/state", nil, second); w.Code != http.StatusOK {
		t.Fatalf("other session invalid after restart: %d", w.Code)
	}
}

func TestLogoutRevokesLegacySessionCookie(t *testing.T) {
	a := testApp(t)
	h := a.Handler()
	// 旧格式 cookie：只有到期时间 + 签名。
	payload := strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10)
	mac := hmac.New(sha256.New, a.key)
	_, _ = mac.Write([]byte(payload))
	legacy := &http.Cookie{Name: "kotaui_session", Value: base64.RawURLEncoding.EncodeToString([]byte(payload + ":" + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))))}
	if w := request(t, h, http.MethodGet, "/api/state", nil, legacy); w.Code != http.StatusOK {
		t.Fatalf("legacy cookie must keep working after upgrade: %d", w.Code)
	}
	if w := request(t, h, http.MethodPost, "/api/logout", nil, legacy); w.Code != http.StatusOK {
		t.Fatalf("legacy logout: %d", w.Code)
	}
	if w := request(t, h, http.MethodGet, "/api/state", nil, legacy); w.Code != http.StatusUnauthorized {
		t.Fatalf("legacy cookie still works after logout: %d", w.Code)
	}
}

func TestMutateRollsBackOnCoreRestartFailure(t *testing.T) {
	a := testApp(t)
	configBefore, err := os.ReadFile(a.runtime.SingBoxConfig)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	a.restartCore = func() error {
		calls++
		if calls == 1 {
			return errors.New("core boom")
		}
		return nil
	}
	err = a.mutate(func(s *config.State) error {
		s.Settings.OutboundStrategy = "prefer_ipv6"
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "已回滚") {
		t.Fatalf("mutate must report rollback, got %v", err)
	}
	if calls != 2 {
		t.Fatalf("rollback must restart core again, calls=%d", calls)
	}
	if got := a.store.Snapshot().Settings.OutboundStrategy; got != "auto" {
		t.Fatalf("state not rolled back: %q", got)
	}
	configAfter, err := os.ReadFile(a.runtime.SingBoxConfig)
	if err != nil {
		t.Fatal(err)
	}
	if string(configAfter) != string(configBefore) {
		t.Fatal("core config file not rolled back")
	}

	// 正常路径不受影响。
	a.restartCore = func() error { return nil }
	if err := a.mutate(func(s *config.State) error {
		s.Settings.OutboundStrategy = "prefer_ipv6"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := a.store.Snapshot().Settings.OutboundStrategy; got != "prefer_ipv6" {
		t.Fatalf("normal mutate not applied: %q", got)
	}
}

func TestSettingsApplyRollsBackOnCoreRestartFailure(t *testing.T) {
	a := testApp(t)
	h, cookie := a.Handler(), login(t, a)
	calls := 0
	a.restartCore = func() error {
		calls++
		if calls == 1 {
			return errors.New("core boom")
		}
		return nil
	}
	w := request(t, h, http.MethodPut, "/api/settings", map[string]any{"outboundStrategy": "prefer_ipv4"}, cookie)
	if w.Code != http.StatusAccepted {
		t.Fatalf("put settings: %d %s", w.Code, w.Body.String())
	}
	deadline := time.Now().Add(10 * time.Second)
	var status struct {
		Applying bool   `json:"applying"`
		Error    string `json:"error"`
	}
	for {
		w = request(t, h, http.MethodGet, "/api/settings/apply-status", nil, cookie)
		_ = json.Unmarshal(w.Body.Bytes(), &status)
		if !status.Applying {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("settings apply never finished")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !strings.Contains(status.Error, "已回滚") {
		t.Fatalf("apply-status must report rollback: %q", status.Error)
	}
	if got := a.store.Snapshot().Settings.OutboundStrategy; got != "auto" {
		t.Fatalf("settings not rolled back: %q", got)
	}
}

func TestNormalizeRelayCategoriesValidation(t *testing.T) {
	a := testApp(t)
	transit := config.RelaySettings{Enabled: true, Role: "transit", Host: "203.0.113.10", Port: 41234, Username: "relay-abc", Password: "secret", Mode: "categories"}
	if _, err := a.normalizeRelay(transit); err == nil {
		t.Fatal("enabled categories mode with no category must be rejected")
	}
	unknown := transit
	unknown.Categories = []string{"youtube", "no-such-category"}
	if _, err := a.normalizeRelay(unknown); err == nil {
		t.Fatal("unknown relay category must be rejected")
	}
	valid := transit
	valid.Categories = []string{"youtube", "youtube", "netflix"}
	got, err := a.normalizeRelay(valid)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got.Categories, ",") != "youtube,netflix" {
		t.Fatalf("categories not deduped: %#v", got.Categories)
	}
	// 落地机不按分类中转，分类为空不挡开启。
	landing := config.RelaySettings{Enabled: true, Role: "landing", Mode: "categories"}
	if _, err := a.normalizeRelay(landing); err != nil {
		t.Fatalf("landing with empty categories must pass: %v", err)
	}
	// 关闭状态不校验、保留配置（现有行为）。
	seedRelay(t, a, config.RelaySettings{Enabled: true, Role: "transit", Host: "203.0.113.10", Port: 41234, Username: "relay-abc", Password: "secret", Mode: "categories", Categories: []string{"netflix"}})
	got, err = a.normalizeRelay(config.RelaySettings{Enabled: false, Mode: "categories", Categories: []string{"no-such-category"}})
	if err != nil {
		t.Fatalf("disabled relay must not be validated: %v", err)
	}
	if strings.Join(got.Categories, ",") != "netflix" {
		t.Fatalf("disabled relay config not preserved: %#v", got)
	}
}

func TestTerminalLineBlocked(t *testing.T) {
	blocked := []string{
		"kota", "kota update", "/usr/local/bin/kota", "sudo kota update",
		"env FOO=1 kota", "FOO=bar kota update", "echo hi; kota update",
		"cd /tmp && kota", "bash -c 'kota update'", "sh /usr/local/bin/kota",
		"kota-autoupdate", "/usr/local/lib/kotaui/kotaui-update-run",
		"systemctl restart kotaui", "systemctl stop kota-update.service",
		"rc-service kotaui restart", "service kotaui stop", "killall kotaui",
	}
	for _, line := range blocked {
		if !terminalLineBlocked(line) {
			t.Errorf("must block %q", line)
		}
	}
	allowed := []string{
		"ls -la", "echo kota update", `echo "kota update"`, "grep kota /var/log/x",
		"systemctl restart kotaui-singbox", "systemctl status kotaui",
		"rc-service kotaui-singbox restart", "kotafoo", "vim kota.txt",
		"systemctl restart nginx", "",
	}
	for _, line := range allowed {
		if terminalLineBlocked(line) {
			t.Errorf("must allow %q", line)
		}
	}
}

func TestTerminalLineTracker(t *testing.T) {
	feed := func(tracker *terminalLineTracker, input string) terminalEnter {
		result := terminalEnterNone
		for _, r := range input {
			if tracker.feed(r) == terminalEnterBlocked {
				result = terminalEnterBlocked
			}
		}
		return result
	}
	if got := feed(&terminalLineTracker{}, "kota update\x7f\x7f\x7f\x7f\x7f\x7f\r"); got != terminalEnterBlocked {
		t.Fatal("backspaced kota line must be blocked")
	}
	if got := feed(&terminalLineTracker{}, "kota update\x15ls\r"); got == terminalEnterBlocked {
		t.Fatal("Ctrl-U cleared line must be allowed")
	}
	if got := feed(&terminalLineTracker{}, "kota update\x03ls\r"); got == terminalEnterBlocked {
		t.Fatal("Ctrl-C cleared line must be allowed")
	}
	if got := feed(&terminalLineTracker{}, "\x1b[A\r"); got == terminalEnterBlocked {
		t.Fatal("history recall must not be blocked blindly")
	}
}

func TestTerminalBlocksKotaCommand(t *testing.T) {
	a := testApp(t)
	srv := httptest.NewServer(a.Handler())
	defer srv.Close()
	header := http.Header{}
	c := login(t, a)
	header.Set("Cookie", c.Name+"="+c.Value)
	header.Set("Origin", srv.URL)
	conn, _, err := websocket.DefaultDialer.Dial(terminalWSURL(srv), header)
	if err != nil {
		t.Fatalf("dial terminal: %v", err)
	}
	defer conn.Close()
	if err := conn.WriteMessage(websocket.TextMessage, []byte("kota update\n")); err != nil {
		t.Fatal(err)
	}
	readUntil := func(marker string) string {
		var got strings.Builder
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
			_, msg, err := conn.ReadMessage()
			if err != nil {
				t.Fatalf("read: %v (got %q)", err, got.String())
			}
			got.Write(msg)
			if strings.Contains(got.String(), marker) {
				return got.String()
			}
		}
		t.Fatalf("marker %q not in %q", marker, got.String())
		return ""
	}
	readUntil("面板终端已拦截")
	// 拦截后 shell 还活着，正常命令照常执行。
	if err := conn.WriteMessage(websocket.TextMessage, []byte("echo TERMINAL_OK_$((6*7))\n")); err != nil {
		t.Fatal(err)
	}
	readUntil("TERMINAL_OK_42")
}
