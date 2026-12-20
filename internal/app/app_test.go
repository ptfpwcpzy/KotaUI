package app

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ptfpwcpzy/KotaUI/internal/config"
	"github.com/ptfpwcpzy/KotaUI/internal/store"
)

const (
	testRealityPrivateKey = "UuMBgl7MXTPx9inmQp2UC7Jcnwc6XYbwDNebonM-FCc"
	testRealityPublicKey  = "jNXHt1yRo0vDuchQlIP6Z0ZvjT3KtzVI-T4E7RoLJS0"
)

func testApp(t *testing.T) *App {
	t.Helper()
	dir := t.TempDir()
	runtime := config.Runtime{DataDir: dir, Listen: "127.0.0.1:0", PanelPath: "/ptf", SubscriptionPort: 1109, Domain: "example.test", AdminUser: "admin", AdminPassword: "test-password", SingBoxConfig: filepath.Join(dir, "sing-box", "config.json"), StatsPort: 9090}
	application, err := New(runtime)
	if err != nil {
		t.Fatal(err)
	}
	application.trafficSyncInterval = 0
	return application
}

func TestPanelUptimeStartRetainsMonotonicClock(t *testing.T) {
	a := testApp(t)
	if a.startedAt == a.startedAt.Round(0) {
		t.Fatal("panel start time has no monotonic clock reading")
	}
}

func fakeRealityKeypairBinary(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sing-box")
	body := "#!/bin/sh\nprintf 'PrivateKey: " + testRealityPrivateKey + "\\nPublicKey: " + testRealityPublicKey + "\\n'\n"
	if err := os.WriteFile(path, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	return path
}

func request(t *testing.T, h http.Handler, method, path string, body any, cookie *http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	var reader *bytes.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		reader = bytes.NewReader(b)
	} else {
		reader = bytes.NewReader(nil)
	}
	r := httptest.NewRequest(method, path, reader)
	r.Header.Set("content-type", "application/json")
	if cookie != nil {
		r.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}
func login(t *testing.T, a *App) *http.Cookie {
	w := request(t, a.Handler(), http.MethodPost, "/api/login", map[string]string{"username": "admin", "password": "test-password"}, nil)
	if w.Code != 200 {
		t.Fatalf("login %d: %s", w.Code, w.Body.String())
	}
	return w.Result().Cookies()[0]
}

func TestAuthenticationProtectsState(t *testing.T) {
	a := testApp(t)
	w := request(t, a.Handler(), http.MethodGet, "/api/state", nil, nil)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("got %d", w.Code)
	}
	w = request(t, a.Handler(), http.MethodGet, "/api/state", nil, login(t, a))
	if w.Code != http.StatusOK {
		t.Fatalf("got %d", w.Code)
	}
}
func TestInboundClientAndSubscription(t *testing.T) {
	a := testApp(t)
	h := a.Handler()
	c := login(t, a)
	inbound := map[string]any{"name": "hy2", "type": "hysteria2", "listen": "0.0.0.0", "port": 24443, "sni": "example.test", "upMbps": 50, "downMbps": 200}
	w := request(t, h, http.MethodPost, "/api/inbounds", inbound, c)
	if w.Code != http.StatusCreated {
		t.Fatalf("inbound: %d %s", w.Code, w.Body.String())
	}
	var created config.Inbound
	_ = json.Unmarshal(w.Body.Bytes(), &created)
	client := map[string]any{"username": "alice", "inboundIds": []string{created.ID}, "totalLimitBytes": 1024, "monthlyLimitBytes": 512, "maxOnlineIps": 1}
	w = request(t, h, http.MethodPost, "/api/clients", client, c)
	if w.Code != http.StatusCreated {
		t.Fatalf("client: %d %s", w.Code, w.Body.String())
	}
	state := a.store.Snapshot()
	saved := state.Clients[0]
	if len(saved.SubscriptionSuffix) != 8 || strings.Trim(saved.SubscriptionSuffix, "abcdefghijklmnopqrstuvwxyz") != "" {
		t.Fatalf("unexpected subscription suffix: %q", saved.SubscriptionSuffix)
	}
	if !strings.HasPrefix(clientSubscriptionID(saved), saved.SubscriptionSuffix+"/") {
		t.Fatalf("subscription address must use suffix-first path: %q", clientSubscriptionID(saved))
	}
	if w = request(t, h, http.MethodGet, "/kota-sub/alice", nil, nil); w.Code != http.StatusNotFound {
		t.Fatalf("predictable subscription path should not work: %d", w.Code)
	}
	w = request(t, h, http.MethodGet, "/kota-sub/"+clientSubscriptionID(saved), nil, nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "hy2://") {
		t.Fatalf("subscription: %d %s", w.Code, w.Body.String())
	}
	if got := w.Header().Get("Profile-Web-Page-Url"); !strings.HasSuffix(got, "/kota-sub/"+clientSubscriptionID(saved)) {
		t.Fatalf("subscription web page URL must use slash-separated identifier: %q", got)
	}
	w = request(t, h, http.MethodGet, "/kota-sub/"+saved.Username+saved.SubscriptionSuffix, nil, nil)
	if w.Code != http.StatusNotFound {
		t.Fatalf("legacy subscription path should not work: %d", w.Code)
	}
	w = request(t, h, http.MethodGet, "/kota-sub/"+saved.Username+"="+saved.SubscriptionSuffix, nil, nil)
	if w.Code != http.StatusNotFound {
		t.Fatalf("equals subscription path should not work: %d", w.Code)
	}
	directClient := map[string]any{"username": "bob", "subscriptionSuffix": "forced", "randomSubscriptionSuffix": false, "inboundIds": []string{created.ID}}
	w = request(t, h, http.MethodPost, "/api/clients", directClient, c)
	if w.Code != http.StatusCreated {
		t.Fatalf("direct subscription client: %d %s", w.Code, w.Body.String())
	}
	directSaved := a.store.Snapshot().Clients[1]
	if directSaved.SubscriptionSuffix != "" {
		t.Fatalf("subscription suffix should be disabled, got %q", directSaved.SubscriptionSuffix)
	}
	if w = request(t, h, http.MethodGet, "/kota-sub/bob", nil, nil); w.Code != http.StatusOK {
		t.Fatalf("direct subscription path: %d", w.Code)
	}
	w = request(t, h, http.MethodPost, "/api/clients/"+saved.ID+"/pause", nil, c)
	if w.Code != http.StatusOK {
		t.Fatalf("pause: %d", w.Code)
	}
	w = request(t, h, http.MethodGet, "/kota-sub/"+clientSubscriptionID(saved), nil, nil)
	if w.Code != http.StatusNotFound {
		t.Fatalf("paused subscription: %d", w.Code)
	}
	if _, err := os.Stat(a.runtime.SingBoxConfig); err != nil {
		t.Fatal(err)
	}
}
func TestTUICInboundCreatesRandomClientCredentials(t *testing.T) {
	a := testApp(t)
	h, cookie := a.Handler(), login(t, a)
	w := request(t, h, http.MethodPost, "/api/inbounds", map[string]any{"name": "tuic", "type": "tuic", "port": 24443}, cookie)
	if w.Code != http.StatusCreated {
		t.Fatalf("create TUIC inbound: %d %s", w.Code, w.Body.String())
	}
	var inbound config.Inbound
	_ = json.Unmarshal(w.Body.Bytes(), &inbound)
	w = request(t, h, http.MethodPost, "/api/clients", map[string]any{"username": "tuic-user", "inboundIds": []string{inbound.ID}}, cookie)
	if w.Code != http.StatusCreated {
		t.Fatalf("create TUIC client: %d %s", w.Code, w.Body.String())
	}
	client := a.store.Snapshot().Clients[0]
	if !config.ValidUUID(client.Credentials[inbound.ID]) || client.TUICPasswords[inbound.ID] == "" {
		t.Fatalf("invalid TUIC credentials: %#v", client)
	}
	w = request(t, h, http.MethodGet, "/kota-sub/"+clientSubscriptionID(client), nil, nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "tuic://") {
		t.Fatalf("TUIC subscription: %d %s", w.Code, w.Body.String())
	}
}

func TestRealityClientUsesUUIDCredentials(t *testing.T) {
	a := testApp(t)
	h, cookie := a.Handler(), login(t, a)
	inbound := map[string]any{"name": "reality", "type": "reality", "port": 24443, "handshakeServer": "www.cloudflare.com", "sni": "www.cloudflare.com", "privateKey": testRealityPrivateKey, "publicKey": testRealityPublicKey, "shortId": "1234abcd"}
	w := request(t, h, http.MethodPost, "/api/inbounds", inbound, cookie)
	if w.Code != http.StatusCreated {
		t.Fatalf("create reality inbound: %d %s", w.Code, w.Body.String())
	}
	var created config.Inbound
	_ = json.Unmarshal(w.Body.Bytes(), &created)
	w = request(t, h, http.MethodPost, "/api/clients", map[string]any{"username": "reality-user", "inboundIds": []string{created.ID}}, cookie)
	if w.Code != http.StatusCreated {
		t.Fatalf("create reality client: %d %s", w.Code, w.Body.String())
	}
	client := a.store.Snapshot().Clients[0]
	if !config.ValidUUID(client.Credentials[created.ID]) {
		t.Fatalf("REALITY credential must be UUID, got %q", client.Credentials[created.ID])
	}
	w = request(t, h, http.MethodGet, "/kota-sub/"+clientSubscriptionID(client), nil, nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "vless://"+client.Credentials[created.ID]+"@") {
		t.Fatalf("REALITY subscription: %d %s", w.Code, w.Body.String())
	}
}

func TestAllowsLegacyConcatenationAsNewSubscriptionID(t *testing.T) {
	a := testApp(t)
	h, cookie := a.Handler(), login(t, a)
	w := request(t, h, http.MethodPost, "/api/inbounds", map[string]any{"name": "hy2", "type": "hysteria2", "port": 24443, "sni": "example.test", "upMbps": 50, "downMbps": 200}, cookie)
	if w.Code != http.StatusCreated {
		t.Fatalf("create inbound: %d %s", w.Code, w.Body.String())
	}
	var inbound config.Inbound
	_ = json.Unmarshal(w.Body.Bytes(), &inbound)
	w = request(t, h, http.MethodPost, "/api/clients", map[string]any{"username": "alice", "inboundIds": []string{inbound.ID}}, cookie)
	if w.Code != http.StatusCreated {
		t.Fatalf("create first client: %d %s", w.Code, w.Body.String())
	}
	first := a.store.Snapshot().Clients[0]
	w = request(t, h, http.MethodPost, "/api/clients", map[string]any{"username": first.Username + first.SubscriptionSuffix, "randomSubscriptionSuffix": false, "inboundIds": []string{inbound.ID}}, cookie)
	if w.Code != http.StatusCreated {
		t.Fatalf("legacy concatenation should be available as a new ID: %d %s", w.Code, w.Body.String())
	}
}
func TestNormalizeRealityCandidates(t *testing.T) {
	candidates, err := normalizeRealityCandidates([]config.RealityCandidate{
		{Host: "WWW.Cloudflare.COM.", Port: 8443},
		{Host: "www.cloudflare.com", Port: 443},
		{Host: "www.microsoft.com", Port: 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 2 || candidates[0].Host != "www.cloudflare.com" || candidates[0].Port != 443 || candidates[1].Port != 443 {
		t.Fatalf("unexpected candidates: %#v", candidates)
	}
	if _, err := normalizeRealityCandidates([]config.RealityCandidate{{Host: "invalid"}}); err == nil {
		t.Fatal("expected invalid candidate to fail")
	}
}

func TestSubscriptionPageShowsUsageRemainingAndExpiry(t *testing.T) {
	a := testApp(t)
	page := a.subscriptionPage(config.Client{Username: "alice", UsedBytes: 5 * 1024 * 1024, TotalLimitBytes: 100 * 1024 * 1024, MonthlyUsedBytes: 2 * 1024 * 1024, MonthlyLimitBytes: 10 * 1024 * 1024, ExpiresAt: "2027-01-01"}, "vless://u@h:443#alice-reality\nhy2://p@h:443#alice-hy2", "https://example.test/sub/alice")
	for _, text := range []string{"已用流量", "剩余流量", "本月流量", "今日流量", "到期日", "2027-01-01", "一键导入", "shadowrocket://add/sub://", "clashmeta://install-config?url=", "v2rayng://install-sub?url=", "nekobox://install-sub?url=", "hako://install-config?rules=original", "stash://install-config?url=", "surge:///install-config?url=", "quantumult-x:///add-resource?remote-resource=", "loon://import?nodelist=", "sing-box://import-remote-profile?url=", "节点列表", "VLESS Reality", "Hysteria2", "复制订阅地址"} {
		if !strings.Contains(page, text) {
			t.Fatalf("subscription page missing %q", text)
		}
	}
	for _, text := range []string{"每月限额", "本月使用", "累计使用", "总配额", "有效期"} {
		if strings.Contains(page, text) {
			t.Fatalf("subscription page should not contain %q", text)
		}
	}
}

func TestPanelClientSubscriptionScriptUsesSlashSeparatedIdentifier(t *testing.T) {
	a := testApp(t)
	panel := request(t, a.Handler(), http.MethodGet, a.runtime.PanelPath, nil, nil)
	if panel.Code != http.StatusOK || !strings.Contains(panel.Body.String(), `client-subscription.js`) || strings.Contains(panel.Body.String(), `client-subscription.js?`) {
		t.Fatalf("panel must load the single subscription script without a query suffix: %d", panel.Code)
	}
	script := request(t, a.Handler(), http.MethodGet, "/assets/client-subscription.js", nil, nil)
	if script.Code != http.StatusOK || !strings.Contains(script.Body.String(), "if (!client.subscriptionSuffix) return username;") || !strings.Contains(script.Body.String(), "return `${encodeURIComponent(client.subscriptionSuffix)}/${username}`;") || !strings.Contains(script.Body.String(), "item.username === username") {
		t.Fatalf("client subscription script does not use the suffix-first identifier: %d %s", script.Code, script.Body.String())
	}
}

func TestCertificateStatusShowsExpiry(t *testing.T) {
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	expiresAt := time.Now().Add(9 * 24 * time.Hour).UTC()
	certificate, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "example.test"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: expiresAt}, &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "example.test"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: expiresAt}, publicKey, privateKey)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "certificate.pem")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certificate}), 0600); err != nil {
		t.Fatal(err)
	}
	status := certificateStatus(path)
	if !status.Valid || status.ExpiresAt != expiresAt.In(config.PanelLocation).Format("2006-01-02") || status.Days < 8 {
		t.Fatalf("unexpected certificate status: %#v", status)
	}
}

func TestRecentOnlineUsers(t *testing.T) {
	now := time.Now().UTC()
	clients := []config.Client{
		{Username: "fresh", LastActiveAt: now.Add(-5 * time.Second)},
		{Username: "older", LastActiveAt: now.Add(-15 * time.Second)},
		{Username: "stale", LastActiveAt: now.Add(-onlineActivityWindow - time.Second)},
		{Username: "paused", Paused: true, LastActiveAt: now.Add(-time.Second)},
	}
	users := recentOnlineUsers(clients, now)
	if len(users) != 2 || users[0]["username"] != "fresh" || users[1]["username"] != "older" {
		t.Fatalf("unexpected recent users: %#v", users)
	}
	stamp := filepath.Join(t.TempDir(), "core.started")
	if err := os.WriteFile(stamp, []byte(strconv.FormatInt(now.Add(-90*time.Second).Unix(), 10)), 0600); err != nil {
		t.Fatal(err)
	}
	if got := recordedUptime(stamp, now); got < 89 || got > 91 {
		t.Fatalf("uptime = %d", got)
	}
}

func TestProcessUptimeUsesOnlyManagedPID(t *testing.T) {
	procRoot := t.TempDir()
	writeProcess := func(pid int, command string, startTicks int64) {
		t.Helper()
		processDir := filepath.Join(procRoot, strconv.Itoa(pid))
		if err := os.MkdirAll(processDir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(processDir, "cmdline"), []byte(command), 0600); err != nil {
			t.Fatal(err)
		}
		fields := make([]string, 20)
		for index := range fields {
			fields[index] = "0"
		}
		fields[0] = "S"
		fields[19] = strconv.FormatInt(startTicks, 10)
		stat := strconv.Itoa(pid) + " (sing-box (managed)) " + strings.Join(fields, " ")
		if err := os.WriteFile(filepath.Join(processDir, "stat"), []byte(stat), 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeProcess(101, "/opt/kotaui/sing-box-v2ray\x00run\x00-c\x00/config.json", 259000)
	writeProcess(202, "/usr/local/bin/sing-box\x00run\x00-c\x00/other/config.json", 10000)
	writeProcess(303, "/usr/bin/other-service\x00run\x00/config.json", 1000)
	writeProcess(404, "/opt/kotaui/kotaui\x00", 259000)

	coreUptime := singBoxProcessUptimeFromProc(procRoot, 101, 3600)
	panelUptime := processUptimeFromProc(procRoot, 404, 3600)
	if coreUptime != 1010 || panelUptime != coreUptime {
		t.Fatalf("same-start uptimes differ: core=%d panel=%d, want both 1010", coreUptime, panelUptime)
	}
	if got := singBoxProcessUptimeFromProc(procRoot, 303, 3600); got != 0 {
		t.Fatalf("unrelated process uptime = %d, want 0", got)
	}
}

func TestParseProcessID(t *testing.T) {
	for _, test := range []struct {
		input string
		want  int
	}{{"1234\n", 1234}, {"0", 0}, {"not-a-pid", 0}} {
		if got := parseProcessID([]byte(test.input)); got != test.want {
			t.Fatalf("parseProcessID(%q) = %d, want %d", test.input, got, test.want)
		}
	}
}

func TestSingBoxServicePIDUsesSystemdMainPID(t *testing.T) {
	binDir := t.TempDir()
	systemctl := filepath.Join(binDir, "systemctl")
	if err := os.WriteFile(systemctl, []byte("#!/bin/sh\nprintf '4321\\n'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	previous := systemdAvailable
	systemdAvailable = func() bool { return true }
	t.Cleanup(func() { systemdAvailable = previous })
	t.Setenv("PATH", binDir)

	if got := singBoxServicePID(); got != 4321 {
		t.Fatalf("sing-box service PID = %d, want 4321", got)
	}
}

func TestDashboardAndSNITest(t *testing.T) {
	a := testApp(t)
	h := a.Handler()
	cookie := login(t, a)
	dashboard := request(t, h, http.MethodGet, "/api/dashboard", nil, cookie)
	if dashboard.Code != http.StatusOK {
		t.Fatalf("dashboard status %d", dashboard.Code)
	}
	if asset := request(t, h, http.MethodGet, "/assets/overview.js", nil, nil); asset.Code != http.StatusOK || !strings.Contains(asset.Body.String(), "viewDashboard") {
		t.Fatalf("overview script asset %d: %s", asset.Code, asset.Body.String())
	}
	a.sniProbe = func(_ context.Context, host string, port int) (sniTestResult, error) {
		if host != "www.example.com" || port != 443 {
			t.Fatalf("unexpected target %s:%d", host, port)
		}
		return sniTestResult{Address: "203.0.113.20", LatencyMS: 43, TLSVersion: "TLS 1.3"}, nil
	}
	if got := request(t, h, http.MethodPost, "/api/reality/test", map[string]any{"host": "www.example.com", "port": 443}, nil).Code; got != http.StatusUnauthorized {
		t.Fatalf("SNI auth status %d", got)
	}
	w := request(t, h, http.MethodPost, "/api/reality/test", map[string]any{"host": "www.example.com", "port": 443}, cookie)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"ok":true`) {
		t.Fatalf("SNI response %d: %s", w.Code, w.Body.String())
	}
	if got := request(t, h, http.MethodPost, "/api/reality/test", map[string]any{"host": "127.0.0.1", "port": 443}, cookie).Code; got != http.StatusBadRequest {
		t.Fatalf("IP SNI status %d", got)
	}
}

func TestRealityKeysAreGeneratedAutomatically(t *testing.T) {
	a := testApp(t)
	a.runtime.SingBoxBin = fakeRealityKeypairBinary(t)
	w := request(t, a.Handler(), http.MethodPost, "/api/inbounds", map[string]any{"name": "auto", "type": "reality", "port": 24444, "handshakeServer": "www.cloudflare.com"}, login(t, a))
	if w.Code != http.StatusCreated {
		t.Fatalf("auto key creation %d: %s", w.Code, w.Body.String())
	}
	var created config.Inbound
	_ = json.Unmarshal(w.Body.Bytes(), &created)
	// 密钥在后端生成并保存，但不下发到页面。
	saved := a.store.Snapshot().Inbounds[0]
	if saved.PrivateKey != testRealityPrivateKey || saved.PublicKey != testRealityPublicKey || saved.ShortID == "" || saved.SNI != "www.cloudflare.com" {
		t.Fatalf("unexpected generated inbound %#v", saved)
	}
	if created.PrivateKey != "" || created.PublicKey != "" || strings.Contains(w.Body.String(), testRealityPrivateKey) {
		t.Fatalf("create response must not carry reality keys: %s", w.Body.String())
	}
}

func TestInvalidRealityKeysAreRegenerated(t *testing.T) {
	a := testApp(t)
	a.runtime.SingBoxBin = fakeRealityKeypairBinary(t)
	inbound := config.Inbound{Type: "reality", HandshakeServer: "www.cloudflare.com", PrivateKey: "legacy-private", PublicKey: "legacy-public"}
	if err := a.prepareRealityInbound(&inbound); err != nil {
		t.Fatalf("regenerate reality keys: %v", err)
	}
	if inbound.PrivateKey != testRealityPrivateKey || inbound.PublicKey != testRealityPublicKey || !validRealityKeyPair(inbound.PrivateKey, inbound.PublicKey) {
		t.Fatalf("invalid regenerated keypair: %#v", inbound)
	}
}

func TestNewRepairsInvalidRealityKeys(t *testing.T) {
	dir := t.TempDir()
	seed, err := store.Open(dir, "example.test")
	if err != nil {
		t.Fatal(err)
	}
	if err := seed.Update(func(state *config.State) error {
		state.Inbounds = append(state.Inbounds, config.Inbound{ID: "legacy", Name: "legacy reality", Type: "reality", Listen: "0.0.0.0", Port: 24444, Enabled: true, HandshakeServer: "www.cloudflare.com", HandshakePort: 443, SNI: "www.cloudflare.com", PrivateKey: "legacy-private", PublicKey: "legacy-public", ShortID: "abcdef12"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	runtime := config.Runtime{DataDir: dir, Listen: "127.0.0.1:0", PanelPath: "/ptf", Domain: "example.test", AdminUser: "admin", AdminPassword: "test-password", SingBoxBin: fakeRealityKeypairBinary(t), SingBoxConfig: filepath.Join(dir, "sing-box", "config.json")}
	a, err := New(runtime)
	if err != nil {
		t.Fatalf("start with legacy reality state: %v", err)
	}
	repaired := a.store.Snapshot().Inbounds[0]
	if repaired.PrivateKey != testRealityPrivateKey || repaired.PublicKey != testRealityPublicKey || !validRealityKeyPair(repaired.PrivateKey, repaired.PublicKey) {
		t.Fatalf("legacy state was not repaired: %#v", repaired)
	}
}

func TestInboundEditPreservesRealityKeys(t *testing.T) {
	a := testApp(t)
	h, cookie := a.Handler(), login(t, a)
	original := map[string]any{"name": "reality", "type": "reality", "port": 24444, "handshakeServer": "www.cloudflare.com", "sni": "www.cloudflare.com", "privateKey": testRealityPrivateKey, "publicKey": testRealityPublicKey, "shortId": "abcdef12"}
	w := request(t, h, http.MethodPost, "/api/inbounds", original, cookie)
	if w.Code != http.StatusCreated {
		t.Fatalf("create status %d", w.Code)
	}
	var created config.Inbound
	_ = json.Unmarshal(w.Body.Bytes(), &created)
	updated := map[string]any{"name": "renamed", "type": "reality", "port": 24445, "handshakeServer": "www.cloudflare.com", "sni": "www.cloudflare.com"}
	w = request(t, h, http.MethodPatch, "/api/inbounds/"+created.ID, updated, cookie)
	if w.Code != http.StatusOK {
		t.Fatalf("update status %d: %s", w.Code, w.Body.String())
	}
	saved := a.store.Snapshot().Inbounds[0]
	if saved.PrivateKey != testRealityPrivateKey || saved.PublicKey != testRealityPublicKey || saved.ShortID != "abcdef12" {
		t.Fatalf("keys were rotated: %#v", saved)
	}
}

func TestInboundToggle(t *testing.T) {
	a := testApp(t)
	h, cookie := a.Handler(), login(t, a)
	inbound := map[string]any{"name": "reality", "type": "reality", "port": 24444, "handshakeServer": "www.cloudflare.com", "sni": "www.cloudflare.com", "privateKey": testRealityPrivateKey, "publicKey": testRealityPublicKey}
	w := request(t, h, http.MethodPost, "/api/inbounds", inbound, cookie)
	if w.Code != http.StatusCreated {
		t.Fatalf("create status %d: %s", w.Code, w.Body.String())
	}
	var created config.Inbound
	_ = json.Unmarshal(w.Body.Bytes(), &created)
	w = request(t, h, http.MethodPost, "/api/inbounds/"+created.ID+"/toggle", nil, cookie)
	if w.Code != http.StatusOK || a.store.Snapshot().Inbounds[0].Enabled {
		t.Fatalf("toggle failed: %d", w.Code)
	}
}

func TestSupportedInboundValidation(t *testing.T) {
	a := testApp(t)
	h := a.Handler()
	c := login(t, a)
	bad := map[string]any{"name": "bad", "type": "vmess", "port": 24443}
	if got := request(t, h, http.MethodPost, "/api/inbounds", bad, c).Code; got != http.StatusBadRequest {
		t.Fatalf("unsupported type %d", got)
	}
	reality := map[string]any{"name": "reality", "type": "reality", "port": 24444, "handshakeServer": "www.cloudflare.com", "sni": "www.cloudflare.com", "privateKey": testRealityPrivateKey, "publicKey": testRealityPublicKey}
	if got := request(t, h, http.MethodPost, "/api/inbounds", reality, c).Code; got != http.StatusCreated {
		t.Fatalf("reality %d", got)
	}
}

func TestProtocolLinksAndClientEdit(t *testing.T) {
	a := testApp(t)
	h, cookie := a.Handler(), login(t, a)
	inbounds := []map[string]any{
		{"name": "reality", "type": "reality", "port": 24444, "handshakeServer": "www.cloudflare.com", "sni": "www.cloudflare.com", "privateKey": testRealityPrivateKey, "publicKey": testRealityPublicKey, "shortId": "abcdef12"},
		{"name": "hy2", "type": "hysteria2", "port": 24445, "sni": "example.test"},
		{"name": "ss", "type": "shadowsocks2022", "port": 24446},
	}
	ids := make([]string, 0, len(inbounds))
	for _, input := range inbounds {
		w := request(t, h, http.MethodPost, "/api/inbounds", input, cookie)
		if w.Code != http.StatusCreated {
			t.Fatalf("inbound %v: %d %s", input["type"], w.Code, w.Body.String())
		}
		var inbound config.Inbound
		_ = json.Unmarshal(w.Body.Bytes(), &inbound)
		ids = append(ids, inbound.ID)
	}
	ss := a.store.Snapshot().Inbounds[2]
	if ss.ServerPassword == "" || !validSS2022Key(ss.ServerPassword) {
		t.Fatalf("invalid ss2022 server key: %q", ss.ServerPassword)
	}
	w := request(t, h, http.MethodPost, "/api/clients", map[string]any{"username": "alice", "inboundIds": ids}, cookie)
	if w.Code != http.StatusCreated {
		t.Fatalf("client create: %d %s", w.Code, w.Body.String())
	}
	var client config.Client
	_ = json.Unmarshal(w.Body.Bytes(), &client)
	w = request(t, h, http.MethodPatch, "/api/clients/"+client.ID, map[string]any{"username": "alice2", "inboundIds": ids[:2], "maxOnlineIps": 2}, cookie)
	if w.Code != http.StatusOK {
		t.Fatalf("client edit: %d %s", w.Code, w.Body.String())
	}
	if got := a.store.Snapshot().Clients[0]; got.Username != "alice2" || got.SubscriptionSuffix != client.SubscriptionSuffix || len(got.InboundIDs) != 2 {
		t.Fatalf("client edit not applied: %#v", got)
	}
	w = request(t, h, http.MethodGet, "/kota-sub/"+clientSubscriptionID(a.store.Snapshot().Clients[0]), nil, nil)
	raw := w.Body.String()
	if w.Code != http.StatusOK || !strings.Contains(raw, "vless://") || !strings.Contains(raw, "hy2://") || !strings.Contains(raw, "ss://") {
		t.Fatalf("raw subscription: %d %s", w.Code, raw)
	}
	for _, line := range strings.Split(raw, "\n") {
		if strings.HasPrefix(line, "ss://") {
			want := "ss://2022-blake3-aes-256-gcm:" + ss.ServerPassword + ":" + client.Credentials[ids[2]] + "@"
			if !strings.HasPrefix(line, want) {
				t.Fatalf("invalid SS2022 SIP022 URI: %s", line)
			}
		}
	}
	browser := httptest.NewRequest(http.MethodGet, "/kota-sub/"+clientSubscriptionID(a.store.Snapshot().Clients[0]), nil)
	browser.Header.Set("user-agent", "Mozilla/5.0")
	page := httptest.NewRecorder()
	h.ServeHTTP(page, browser)
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "KotaUI") || !strings.Contains(page.Body.String(), "个节点") || !strings.Contains(page.Body.String(), `kotaui-logo.png`) || !strings.Contains(page.Body.String(), "data-link=") {
		t.Fatalf("browser subscription page: %d %s", page.Code, page.Body.String())
	}
}

func TestIPv6ShareSwitchRequiresPublicAddress(t *testing.T) {
	a := testApp(t)
	h, cookie := a.Handler(), login(t, a)
	w := request(t, h, http.MethodPost, "/api/inbounds", map[string]any{"name": "v6", "type": "hysteria2", "port": 24447, "sni": "example.test", "useIPv6": true}, cookie)
	if w.Code == http.StatusCreated {
		t.Log("test environment has a public IPv6 address; IPv6 inbound created")
	}
	if w.Code != http.StatusBadRequest && w.Code != http.StatusCreated {
		t.Fatalf("unexpected IPv6 status: %d %s", w.Code, w.Body.String())
	}
}

func TestPanelUpdateRequiresAuthentication(t *testing.T) {
	a := testApp(t)
	w := request(t, a.Handler(), http.MethodPost, "/api/update", map[string]string{}, nil)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("update auth status %d", w.Code)
	}
	w = request(t, a.Handler(), http.MethodGet, "/api/update/status", nil, nil)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("update status auth %d", w.Code)
	}
	w = request(t, a.Handler(), http.MethodGet, "/api/logs/update", nil, nil)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("update logs auth %d", w.Code)
	}
}

func TestUpdateStatusReadsPersistentState(t *testing.T) {
	a := testApp(t)
	cookie := login(t, a)
	for state, wantRunning := range map[string]bool{"running": true, "success": false, "failed": false} {
		if err := a.writeUpdateProgressForRun("", state, ""); err != nil {
			t.Fatal(err)
		}
		w := request(t, a.Handler(), http.MethodGet, "/api/update/status", nil, cookie)
		if w.Code != http.StatusOK {
			t.Fatalf("status %s: %d %s", state, w.Code, w.Body.String())
		}
		var result map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if running, _ := result["running"].(bool); running != wantRunning {
			t.Fatalf("state %s running=%v", state, running)
		}
	}
}

func TestUpdateStatusReturnsPersistentProgressMessage(t *testing.T) {
	a := testApp(t)
	cookie := login(t, a)
	if err := a.writeUpdateProgressForRun("", "running", "正在构建 KotaUI 面板程序…"); err != nil {
		t.Fatal(err)
	}
	w := request(t, a.Handler(), http.MethodGet, "/api/update/status", nil, cookie)
	if w.Code != http.StatusOK {
		t.Fatalf("status: %d %s", w.Code, w.Body.String())
	}
	var result map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result["running"] != true || result["message"] != "正在构建 KotaUI 面板程序…" {
		t.Fatalf("unexpected progress: %#v", result)
	}
}

func TestUpdateStatusScopesResultToRequestedRun(t *testing.T) {
	a := testApp(t)
	cookie := login(t, a)
	if err := a.writeUpdateProgressForRun("200", "success", "更新完成，面板与核心已恢复。"); err != nil {
		t.Fatal(err)
	}
	w := request(t, a.Handler(), http.MethodGet, "/api/update/status?runId=100", nil, cookie)
	if w.Code != http.StatusOK {
		t.Fatalf("status: %d %s", w.Code, w.Body.String())
	}
	var result map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result["state"] != "superseded" || result["running"] != false {
		t.Fatalf("unexpected scoped result: %#v", result)
	}
}

func TestUpdateStatusReturnsStructuredRunMetadata(t *testing.T) {
	a := testApp(t)
	cookie := login(t, a)
	if err := a.writeUpdateProgressForRun("123456789", "running", "正在构建 KotaUI 面板程序…"); err != nil {
		t.Fatal(err)
	}
	w := request(t, a.Handler(), http.MethodGet, "/api/update/status?runId=123456789", nil, cookie)
	if w.Code != http.StatusOK {
		t.Fatalf("status: %d %s", w.Code, w.Body.String())
	}
	var result map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result["runId"] != "123456789" || result["state"] != "running" || result["updatedAt"] == nil {
		t.Fatalf("unexpected structured update result: %#v", result)
	}
}

func TestPanelRestartAcknowledgesBeforeServiceStop(t *testing.T) {
	a := testApp(t)
	h, cookie := a.Handler(), login(t, a)
	w := request(t, h, http.MethodPost, "/api/services/panel/restart", map[string]string{}, cookie)
	if w.Code != http.StatusAccepted {
		t.Fatalf("panel restart status %d: %s", w.Code, w.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || body["ok"] != true {
		t.Fatalf("panel restart response: %#v", body)
	}
}

func TestServiceActionsBlockedDuringPanelUpdate(t *testing.T) {
	a := testApp(t)
	a.updateRunning = true
	w := request(t, a.Handler(), http.MethodPost, "/api/services/singbox/restart", map[string]string{}, login(t, a))
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "更新正在执行") {
		t.Fatalf("service action during update: %d %s", w.Code, w.Body.String())
	}
}

func TestSubscriptionHeadersAndMaintenanceAuthentication(t *testing.T) {
	a := testApp(t)
	h, cookie := a.Handler(), login(t, a)
	inbound := map[string]any{"name": "hy2", "type": "hysteria2", "port": 24443, "sni": "example.test"}
	w := request(t, h, http.MethodPost, "/api/inbounds", inbound, cookie)
	if w.Code != http.StatusCreated {
		t.Fatalf("create inbound: %d %s", w.Code, w.Body.String())
	}
	var created config.Inbound
	_ = json.Unmarshal(w.Body.Bytes(), &created)
	client := map[string]any{"username": "headeruser", "inboundIds": []string{created.ID}, "totalLimitBytes": int64(1073741824), "expiresAt": "2030-01-02"}
	w = request(t, h, http.MethodPost, "/api/clients", client, cookie)
	if w.Code != http.StatusCreated {
		t.Fatalf("create client: %d %s", w.Code, w.Body.String())
	}
	if err := a.store.Update(func(state *config.State) error {
		for i := range state.Clients {
			if state.Clients[i].Username == "headeruser" {
				state.Clients[i].UploadBytes = 123
				state.Clients[i].DownloadBytes = 456
				state.Clients[i].UsedBytes = 579
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	headerClient := a.store.Snapshot().Clients[0]
	w = request(t, h, http.MethodGet, "/kota-sub/"+clientSubscriptionID(headerClient), nil, nil)
	if got := w.Header().Get("Subscription-Userinfo"); !strings.Contains(got, "upload=123") || !strings.Contains(got, "download=456") || !strings.Contains(got, "total=1073741824") || !strings.Contains(got, "expire=") {
		t.Fatalf("subscription userinfo header: %q", got)
	}
	if got := w.Header().Get("Profile-Title"); got != "headeruser" {
		t.Fatalf("profile title: %q", got)
	}
	if got := w.Header().Get("Content-Disposition"); got != "" {
		t.Fatalf("subscription must not force download: %q", got)
	}
	htmlReq := httptest.NewRequest(http.MethodGet, "/kota-sub/"+clientSubscriptionID(headerClient), nil)
	htmlReq.Header.Set("User-Agent", "Mozilla/5.0")
	htmlRec := httptest.NewRecorder()
	h.ServeHTTP(htmlRec, htmlReq)
	if htmlRec.Code != http.StatusOK || !strings.Contains(htmlRec.Body.String(), "<html") || htmlRec.Header().Get("Content-Disposition") != "" {
		t.Fatalf("browser subscription page: %d %q %s", htmlRec.Code, htmlRec.Header().Get("Content-Disposition"), htmlRec.Body.String())
	}
	for _, endpoint := range []string{"/api/logs/panel", "/api/certificate/renew"} {
		w = request(t, h, http.MethodPost, endpoint, nil, nil)
		if endpoint == "/api/logs/panel" {
			w = request(t, h, http.MethodGet, endpoint, nil, nil)
		}
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("%s auth status %d", endpoint, w.Code)
		}
	}
}

func TestHysteriaBandwidthCanBeConfigured(t *testing.T) {
	a := testApp(t)
	h, cookie := a.Handler(), login(t, a)
	w := request(t, h, http.MethodPost, "/api/inbounds", map[string]any{"name": "custom-hy2", "type": "hysteria2", "port": 24448, "sni": "example.test", "upMbps": 100, "downMbps": 200}, cookie)
	if w.Code != http.StatusCreated {
		t.Fatalf("create hysteria2: %d %s", w.Code, w.Body.String())
	}
	var custom config.Inbound
	_ = json.Unmarshal(w.Body.Bytes(), &custom)
	if custom.UpMbps != 100 || custom.DownMbps != 200 {
		t.Fatalf("custom hysteria2 bandwidth %d/%d", custom.UpMbps, custom.DownMbps)
	}
	w = request(t, h, http.MethodPost, "/api/inbounds", map[string]any{"name": "default-hy2", "type": "hysteria2", "port": 24449, "sni": "example.test"}, cookie)
	if w.Code != http.StatusCreated {
		t.Fatalf("create default hysteria2: %d %s", w.Code, w.Body.String())
	}
	var defaults config.Inbound
	_ = json.Unmarshal(w.Body.Bytes(), &defaults)
	if defaults.UpMbps != 500 || defaults.DownMbps != 500 {
		t.Fatalf("default hysteria2 bandwidth %d/%d", defaults.UpMbps, defaults.DownMbps)
	}
}

func TestShadowsocks2022UsesPaddedStandardBase64(t *testing.T) {
	key := make([]byte, 32)
	legacyRaw := base64.RawStdEncoding.EncodeToString(key)
	if validSS2022Key(legacyRaw) {
		t.Fatalf("legacy raw Base64 key must be regenerated: %q", legacyRaw)
	}
	standard := config.RandomBase64(32)
	if !strings.HasSuffix(standard, "=") || !validSS2022Key(standard) {
		t.Fatalf("invalid standard Base64 key: %q", standard)
	}
}

func TestNormalizeProtocolSecretsRepairsLegacyShadowsocksKey(t *testing.T) {
	a := testApp(t)
	legacy := base64.RawStdEncoding.EncodeToString(make([]byte, 32))
	if err := a.store.Update(func(state *config.State) error {
		state.Inbounds = append(state.Inbounds, config.Inbound{ID: "legacy-ss", Name: "legacy ss", Type: "shadowsocks2022", ServerPassword: legacy})
		state.Clients = append(state.Clients, config.Client{ID: "client", Credentials: map[string]string{"legacy-ss": legacy}})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := normalizeProtocolSecrets(a.store, a.runtime.SingBoxBin); err != nil {
		t.Fatal(err)
	}
	state := a.store.Snapshot()
	if !validSS2022Key(state.Inbounds[0].ServerPassword) || !validSS2022Key(state.Clients[0].Credentials["legacy-ss"]) {
		t.Fatalf("legacy SS2022 keys were not repaired: %#v", state)
	}
}

func TestNormalizeProtocolSecretsRepairsLegacyRealityCredential(t *testing.T) {
	a := testApp(t)
	if err := a.store.Update(func(state *config.State) error {
		state.Inbounds = append(state.Inbounds, config.Inbound{ID: "legacy-reality", Name: "legacy reality", Type: "reality", PrivateKey: testRealityPrivateKey, PublicKey: testRealityPublicKey})
		state.Clients = append(state.Clients, config.Client{ID: "client", Credentials: map[string]string{"legacy-reality": "0123456789abcdef0123456789abcdef"}})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := normalizeProtocolSecrets(a.store, a.runtime.SingBoxBin); err != nil {
		t.Fatal(err)
	}
	if credential := a.store.Snapshot().Clients[0].Credentials["legacy-reality"]; !config.ValidUUID(credential) {
		t.Fatalf("legacy REALITY credential was not repaired: %q", credential)
	}
}

func TestResolveClientExpiry(t *testing.T) {
	now := time.Date(2028, time.January, 31, 15, 0, 0, 0, time.FixedZone("test", 8*3600))
	for _, test := range []struct {
		name    string
		current string
		legacy  string
		unit    string
		amount  int
		want    string
		wantErr bool
	}{
		{name: "legacy date", legacy: "2030-01-02", want: "2030-01-02"},
		{name: "unlimited", current: "2030-01-02", unit: "none", want: ""},
		{name: "keep", current: "2030-01-02", unit: "keep", want: "2030-01-02"},
		{name: "days", unit: "day", amount: 1, want: "2028-02-01"},
		{name: "months clamp month end", unit: "month", amount: 1, want: "2028-02-29"},
		{name: "years", unit: "year", amount: 1, want: "2029-01-31"},
		{name: "invalid amount", unit: "day", amount: 0, wantErr: true},
		{name: "invalid unit", unit: "week", amount: 1, wantErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := resolveClientExpiry(test.current, test.legacy, test.unit, test.amount, now)
			if test.wantErr {
				if err == nil {
					t.Fatal("expected expiry error")
				}
				return
			}
			if err != nil || got != test.want {
				t.Fatalf("expiry = %q, %v; want %q", got, err, test.want)
			}
		})
	}
}

func TestClientCreateAcceptsDurationExpiry(t *testing.T) {
	a := testApp(t)
	h, cookie := a.Handler(), login(t, a)
	w := request(t, h, http.MethodPost, "/api/inbounds", map[string]any{"name": "expiry-hy2", "type": "hysteria2", "port": 24443, "sni": "example.test"}, cookie)
	if w.Code != http.StatusCreated {
		t.Fatalf("create inbound: %d %s", w.Code, w.Body.String())
	}
	var inbound config.Inbound
	_ = json.Unmarshal(w.Body.Bytes(), &inbound)
	w = request(t, h, http.MethodPost, "/api/clients", map[string]any{"username": "expiry-user", "inboundIds": []string{inbound.ID}, "expiryUnit": "day", "expiryAmount": 1}, cookie)
	if w.Code != http.StatusCreated {
		t.Fatalf("create duration client: %d %s", w.Code, w.Body.String())
	}
	want := time.Now().In(config.PanelLocation).AddDate(0, 0, 1).Format("2006-01-02")
	if got := a.store.Snapshot().Clients[0].ExpiresAt; got != want {
		t.Fatalf("duration expiry = %q, want %q", got, want)
	}
}

func TestInboundMutationUsesOpenRCServiceRestart(t *testing.T) {
	previous := systemdAvailable
	systemdAvailable = func() bool { return false }
	t.Cleanup(func() { systemdAvailable = previous })

	binDir := t.TempDir()
	logPath := filepath.Join(binDir, "rc-service.log")
	script := filepath.Join(binDir, "rc-service")
	body := "#!/bin/sh\nprintf '%s %s\\n' \"$1\" \"$2\" >> \"$KOTAUI_TEST_SERVICE_LOG\"\n[ \"$2\" = status ] && exit 0\nexit 0\n"
	if err := os.WriteFile(script, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)
	t.Setenv("KOTAUI_TEST_SERVICE_LOG", logPath)

	a := testApp(t)
	a.runtime.ManageSingBox = true
	a.runtime.SingBoxBin = fakeRealityKeypairBinary(t)
	w := request(t, a.Handler(), http.MethodPost, "/api/inbounds", map[string]any{
		"name": "alpine-hy2", "type": "hysteria2", "port": 24443, "sni": "example.test",
	}, login(t, a))
	if w.Code != http.StatusCreated {
		t.Fatalf("OpenRC inbound create: %d %s", w.Code, w.Body.String())
	}
	output, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(output); got != "kotaui-singbox restart\nkotaui-singbox status\n" {
		t.Fatalf("unexpected OpenRC command %q", got)
	}
}

func TestServiceCommandSelectsOpenRC(t *testing.T) {
	previous := systemdAvailable
	systemdAvailable = func() bool { return false }
	t.Cleanup(func() { systemdAvailable = previous })
	command := serviceCommand(context.Background(), "kotaui-singbox", "restart")
	if len(command.Args) != 3 || command.Args[0] != "rc-service" || command.Args[1] != "kotaui-singbox" || command.Args[2] != "restart" {
		t.Fatalf("unexpected OpenRC command %#v", command.Args)
	}
}

func TestSubscriptionBodyHasOnlyProtocolLinks(t *testing.T) {
	a := testApp(t)
	if err := a.store.Update(func(state *config.State) error {
		state.Inbounds = []config.Inbound{{ID: "hy2", Name: "hy2", Type: "hysteria2", Enabled: true, Port: 24443}}
		state.Clients = []config.Client{{Username: "alice", InboundIDs: []string{"hy2"}, Credentials: map[string]string{"hy2": "client-secret"}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	w := request(t, a.Handler(), http.MethodGet, "/kota-sub/alice", nil, nil)
	if w.Code != http.StatusOK || !strings.HasPrefix(strings.TrimSpace(w.Body.String()), "hy2://") || strings.Contains(w.Body.String(), "@127.0.0.1:1") {
		t.Fatalf("subscription body: %d %s", w.Code, w.Body.String())
	}
	if got := w.Header().Get("Profile-Title"); got != "alice" {
		t.Fatalf("profile title: %q", got)
	}
}

func TestInboundPortRejectsReservedServices(t *testing.T) {
	a := testApp(t)
	w := request(t, a.Handler(), http.MethodPost, "/api/inbounds", map[string]any{"name": "clash", "type": "hysteria2", "port": 1109, "sni": "example.test"}, login(t, a))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("reserved port should be rejected: %d %s", w.Code, w.Body.String())
	}
}

func TestDeleteInboundDetachesClients(t *testing.T) {
	a := testApp(t)
	h, cookie := a.Handler(), login(t, a)
	w := request(t, h, http.MethodPost, "/api/inbounds", map[string]any{"name": "hy2", "type": "hysteria2", "port": 24443, "sni": "example.test"}, cookie)
	if w.Code != http.StatusCreated {
		t.Fatalf("create inbound: %d %s", w.Code, w.Body.String())
	}
	var inbound config.Inbound
	_ = json.Unmarshal(w.Body.Bytes(), &inbound)
	w = request(t, h, http.MethodPost, "/api/clients", map[string]any{"username": "alice", "inboundIds": []string{inbound.ID}}, cookie)
	if w.Code != http.StatusCreated {
		t.Fatalf("create client: %d %s", w.Code, w.Body.String())
	}
	w = request(t, h, http.MethodDelete, "/api/inbounds/"+inbound.ID, nil, cookie)
	if w.Code != http.StatusOK {
		t.Fatalf("delete inbound: %d %s", w.Code, w.Body.String())
	}
	if len(a.store.Snapshot().Clients[0].InboundIDs) != 0 {
		t.Fatal("client still bound to deleted inbound")
	}
}

func loginTestRequest(ip string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/api/login", nil)
	req.RemoteAddr = ip + ":43120"
	return req
}

func TestLoginBanEscalates(t *testing.T) {
	a := testApp(t)
	req := loginTestRequest("198.51.100.7")
	for i := 0; i < loginMaxAttempts; i++ {
		if a.loginBlocked(req) {
			t.Fatalf("blocked before reaching %d failures (i=%d)", loginMaxAttempts, i)
		}
		a.noteLoginFailure(req)
	}
	if !a.loginBlocked(req) {
		t.Fatalf("expected ban after %d failures", loginMaxAttempts)
	}
	a.loginMu.Lock()
	first := a.loginFails["198.51.100.7"]
	a.loginMu.Unlock()
	if first.bans != 1 {
		t.Fatalf("expected 1 ban, got %d", first.bans)
	}
	if d := time.Until(first.blockedUntil); d <= 0 || d > 2*time.Minute {
		t.Fatalf("expected ~1m first ban, got %v", d)
	}
	// Expire the ban and fail again: the second ban must be longer.
	a.loginMu.Lock()
	first.blockedUntil = time.Now().Add(-time.Second)
	a.loginFails["198.51.100.7"] = first
	a.loginMu.Unlock()
	if a.loginBlocked(req) {
		t.Fatal("ban should have expired")
	}
	for i := 0; i < loginMaxAttempts; i++ {
		a.noteLoginFailure(req)
	}
	a.loginMu.Lock()
	second := a.loginFails["198.51.100.7"]
	a.loginMu.Unlock()
	if second.bans != 2 {
		t.Fatalf("expected 2 bans, got %d", second.bans)
	}
	if d := time.Until(second.blockedUntil); d <= time.Minute || d > 3*time.Minute {
		t.Fatalf("expected escalated ~2m ban, got %v", d)
	}
	if !a.loginBlocked(req) {
		t.Fatal("expected ban after second round of failures")
	}
}

func TestLoginFailureWindowResets(t *testing.T) {
	a := testApp(t)
	req := loginTestRequest("198.51.100.8")
	for i := 0; i < loginMaxAttempts-1; i++ {
		a.noteLoginFailure(req)
	}
	if a.loginBlocked(req) {
		t.Fatal("should not be blocked below the threshold")
	}
	// Age the window out: the next failure starts a fresh count.
	a.loginMu.Lock()
	attempt := a.loginFails["198.51.100.8"]
	attempt.windowStart = time.Now().Add(-loginAttemptWindow - time.Minute)
	a.loginFails["198.51.100.8"] = attempt
	a.loginMu.Unlock()
	a.noteLoginFailure(req)
	if a.loginBlocked(req) {
		t.Fatal("stale failures must not accumulate into a ban")
	}
}

func TestLoginFailMapStaysBounded(t *testing.T) {
	a := testApp(t)
	for i := 0; i < loginFailMapCap+500; i++ {
		ip := "10." + strconv.Itoa(i/65536) + "." + strconv.Itoa((i/256)%256) + "." + strconv.Itoa(i%256)
		a.noteLoginFailure(loginTestRequest(ip))
	}
	a.loginMu.Lock()
	n := len(a.loginFails)
	a.loginMu.Unlock()
	if n > loginFailMapCap {
		t.Fatalf("login fail map grew to %d, want <= %d", n, loginFailMapCap)
	}
}

func TestLoginBanDurationCaps(t *testing.T) {
	if got := loginBanDuration(1); got != time.Minute {
		t.Fatalf("first ban = %v, want 1m", got)
	}
	if got := loginBanDuration(100); got != loginMaxBan {
		t.Fatalf("ban 100 = %v, want cap %v", got, loginMaxBan)
	}
}

func TestRecordDailyUsageRollsOverWithoutCoreConfigChange(t *testing.T) {
	a := testApp(t)
	yesterday := time.Now().AddDate(0, 0, -1).In(config.PanelLocation).Format("2006-01-02")
	if err := a.store.Update(func(s *config.State) error {
		s.DailyDate = yesterday
		s.DailyAnchor = 100
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(a.runtime.SingBoxConfig)
	if err != nil {
		t.Fatal(err)
	}
	a.recordDailyUsage(250, time.Now())
	snap := a.store.Snapshot()
	today := time.Now().In(config.PanelLocation).Format("2006-01-02")
	if snap.DailyDate != today {
		t.Fatalf("DailyDate = %q, want %q", snap.DailyDate, today)
	}
	if snap.DailyAnchor != 250 {
		t.Fatalf("DailyAnchor = %d, want 250", snap.DailyAnchor)
	}
	if len(snap.DailyUsage) != 1 || snap.DailyUsage[0].Date != yesterday || snap.DailyUsage[0].Bytes != 150 {
		t.Fatalf("unexpected daily usage rows: %+v", snap.DailyUsage)
	}
	after, err := os.ReadFile(a.runtime.SingBoxConfig)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("daily rollover must not change the generated sing-box config")
	}
}
