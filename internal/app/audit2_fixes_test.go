package app

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ptfpwcpzy/KotaUI/internal/config"
)

// 1/3/4：中转落地端口冲突、账号重名、transit 空账号/坏地址都拒绝。
func TestNormalizeRelayConflicts(t *testing.T) {
	a := testApp(t)
	if err := a.store.Update(func(s *config.State) error {
		s.Inbounds = []config.Inbound{{ID: "hy2", Name: "hy2", Type: "hysteria2", Port: 24443, Enabled: true}}
		s.Clients = []config.Client{{ID: "c1", Username: "alice", InboundIDs: []string{"hy2"}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	landing := config.RelaySettings{Enabled: true, Role: "landing", Port: 24443, Username: "relay-x", Password: "pw"}
	if _, err := a.normalizeRelay(landing); err == nil {
		t.Fatal("landing port colliding with inbound must fail")
	}
	landing.Port = a.runtime.SubscriptionPort
	if _, err := a.normalizeRelay(landing); err == nil {
		t.Fatal("landing port colliding with subscription must fail")
	}
	landing.Port = 30000
	landing.Username = "alice"
	if _, err := a.normalizeRelay(landing); err == nil {
		t.Fatal("landing username colliding with client must fail")
	}
	transit := config.RelaySettings{Enabled: true, Role: "transit", Host: "203.0.113.5", Port: 30000}
	if _, err := a.normalizeRelay(transit); err == nil {
		t.Fatal("transit with empty account must fail")
	}
	transit.Username, transit.Password = "relay-x", "pw"
	transit.Host = "bad host!"
	if _, err := a.normalizeRelay(transit); err == nil {
		t.Fatal("transit with invalid host must fail")
	}
	transit.Host = "[2001:db8::1]"
	got, err := a.normalizeRelay(transit)
	if err != nil || got.Host != "2001:db8::1" {
		t.Fatalf("IPv6 transit host = %q err = %v", got.Host, err)
	}
	// 入站不能占用已启用落地端口。
	if err := validateReservedPortForState(30000, a.runtime, config.State{Settings: config.Settings{Relay: config.RelaySettings{Enabled: true, Role: "landing", Port: 30000}}}); err == nil {
		t.Fatal("inbound must not use relay landing port")
	}
}

// 2/18/20：clash 端口冲突、保留面板路径、Domain 同步、订阅路径回落。
func TestStartupValidationAndSync(t *testing.T) {
	runtime := config.Runtime{Listen: "0.0.0.0:1989", SubscriptionPort: 1109, StatsPort: 1988}
	if err := validateRuntimePorts(runtime); err == nil {
		t.Fatal("clash port (stats+1) colliding with panel must fail")
	}
	if err := validatePanelPath("/api", ""); err == nil {
		t.Fatal("reserved panel path must fail")
	}
	if err := validatePanelPath("/health", ""); err == nil {
		t.Fatal("health panel path must fail")
	}
	dir := t.TempDir()
	rt := config.Runtime{DataDir: dir, Listen: "127.0.0.1:0", PanelPath: "/ptf", SubscriptionPort: 1109, Domain: "old.test", AdminUser: "admin", AdminPassword: "test-password", SingBoxConfig: filepath.Join(dir, "sing-box", "config.json"), StatsPort: 9090}
	first, err := New(rt)
	if err != nil {
		t.Fatal(err)
	}
	if err := first.store.Update(func(s *config.State) error {
		s.Settings.SubscriptionPath = "/api"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	rt.Domain = "new.test"
	second, err := New(rt)
	if err != nil {
		t.Fatal(err)
	}
	settings := second.store.Snapshot().Settings
	if settings.Domain != "new.test" {
		t.Fatalf("Settings.Domain = %q, want synced new.test", settings.Domain)
	}
	if settings.SubscriptionPath != "/kota-sub" {
		t.Fatalf("SubscriptionPath = %q, want fallback", settings.SubscriptionPath)
	}
	_ = second.Handler() // 不 panic
}

// 5：host 带端口/尾随点归一化；截断前 size 变了不截断。
func TestSiteLedgerHostNormalizeAndTruncateGuard(t *testing.T) {
	if key, _ := mapSiteHost("WWW.YouTube.COM.:443"); key != "youtube" {
		t.Fatalf("mapSiteHost with port/dot = %q", key)
	}
	if !isOwnDomain("panel.example.com:1989", "example.com.") {
		t.Fatal("own domain with port must match")
	}
	dataDir := t.TempDir()
	records := filepath.Join(dataDir, "site-records.jsonl")
	if err := os.WriteFile(records, []byte("unconsumed\n"), 0600); err != nil {
		t.Fatal(err)
	}
	// size 是聚合开始时的旧值，文件实际已变：不能截断。
	if err := advanceSiteOffset(dataDir, records, siteRecordsMaxBytes+100, siteRecordsMaxBytes+100); err != nil {
		t.Fatal(err)
	}
	body, _ := os.ReadFile(records)
	if string(body) != "unconsumed\n" {
		t.Fatalf("records truncated despite size change: %q", body)
	}
}

// 8：登录预占限并发，sweep 不淘汰封禁条目。
func TestLoginReserveAndSweepKeepsBanned(t *testing.T) {
	a := testApp(t)
	req := httptest.NewRequest(http.MethodPost, "/api/login", nil)
	req.RemoteAddr = "198.51.100.9:1234"
	for i := 0; i < loginMaxAttempts; i++ {
		if !a.reserveLoginAttempt(req) {
			t.Fatalf("reserve %d must succeed", i)
		}
	}
	if a.reserveLoginAttempt(req) {
		t.Fatal("reserve beyond max must fail while inflight")
	}
	a.noteLoginFailure(req)
	if a.reserveLoginAttempt(req) {
		t.Fatal("failures plus inflight still at max, reserve must fail")
	}
	for i := 1; i < loginMaxAttempts; i++ {
		a.noteLoginFailure(req)
	}
	if !a.loginBlocked(req) {
		t.Fatal("expected ban after all reserved attempts fail")
	}
	// sweep：封禁条目最旧也不能被淘汰。
	a.loginMu.Lock()
	a.loginFails["banned"] = loginAttempt{windowStart: time.Now().Add(-time.Hour), blockedUntil: time.Now().Add(time.Hour), bans: 3}
	for i := 0; i < loginFailMapCap+10; i++ {
		a.loginFails[fmt.Sprintf("10.0.%d.%d", i/256, i%256)] = loginAttempt{windowStart: time.Now()}
	}
	a.sweepLoginFailsLocked(time.Now())
	_, kept := a.loginFails["banned"]
	a.loginMu.Unlock()
	if !kept {
		t.Fatal("sweep evicted a banned entry")
	}
}

// 10：流量停了后超间隔强制落盘。
func TestTrafficDirtyPersistAfterStop(t *testing.T) {
	a := testApp(t)
	if err := a.store.UpdateNoSave(func(s *config.State) error {
		s.DailyAnchor = 777001
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	a.trafficDirty = true
	a.lastTrafficSave = time.Now().Add(-2 * trafficSaveInterval)
	a.syncTraffic() // 无客户端也应刷盘
	body, err := os.ReadFile(filepath.Join(a.runtime.DataDir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "777001") {
		t.Fatal("dirty traffic state not persisted after interval")
	}
	if a.trafficDirty {
		t.Fatal("trafficDirty must clear after persist")
	}
}

// 9：reset 强制同步并清日用量。
func TestClientResetForcesSyncAndClearsDaily(t *testing.T) {
	port, server, closeServer := startStatsTestServer(t)
	defer closeServer()
	a := testApp(t)
	a.runtime.StatsPort = port
	a.trafficSyncInterval = time.Hour
	a.lastTrafficSync = time.Now()
	if err := a.store.Update(func(s *config.State) error {
		s.Inbounds = []config.Inbound{{ID: "ss", Name: "ss", Type: "shadowsocks2022", Enabled: true, Port: 24444, ServerPassword: "x"}}
		s.Clients = []config.Client{{ID: "c1", Username: "alice", InboundIDs: []string{"ss"}, Credentials: map[string]string{"ss": "k"}, UsedBytes: 100, DailyUsedBytes: 100, Month: time.Now().In(config.PanelLocation).Format("2006-01"), DailyDate: time.Now().In(config.PanelLocation).Format("2006-01-02")}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	server.set(&statsCounter{Name: "user>>>alice>>>traffic>>>uplink", Value: 500}, &statsCounter{Name: "user>>>alice>>>traffic>>>downlink", Value: 500})
	w := request(t, a.Handler(), http.MethodPost, "/api/clients/c1/reset", nil, login(t, a))
	if w.Code != http.StatusOK {
		t.Fatalf("reset = %d %s", w.Code, w.Body.String())
	}
	snap := a.store.Snapshot()
	if snap.Clients[0].UsedBytes != 0 || snap.Clients[0].DailyUsedBytes != 0 {
		t.Fatalf("reset must clear total and daily: %#v", snap.Clients[0])
	}
	if snap.TrafficCounters["alice"].Upload != 500 {
		t.Fatalf("reset must force sync counters first: %#v", snap.TrafficCounters)
	}
}

// 11：类 ID 避开 30；teardown 失败不更新 applied。
func TestShaperClassIDSkipsDefaultAndTeardownRetry(t *testing.T) {
	runner := &fakeRunner{routeOut: "default via 10.0.0.1 dev eth0", qdiscOut: "qdisc noqueue 0: root"}
	shaper := &trafficShaper{run: runner.run, applied: map[string]int{}}
	desired := map[string]int{}
	for i := 0; i < 25; i++ {
		desired[fmt.Sprintf("198.51.100.%d", i+1)] = 100
	}
	if err := shaper.Sync(desired); err != nil {
		t.Fatal(err)
	}
	ipClass30 := 0
	for _, call := range runner.calls {
		if strings.Contains(call, "class add") && strings.Contains(call, "classid 1:30 ") {
			ipClass30++
		}
	}
	if ipClass30 != 1 { // 只有默认类一棵（出口）；IFB 同理各一棵时为 2
		if ipClass30 > 2 {
			t.Fatalf("IP class collided with default class 30: %d calls", ipClass30)
		}
	}
	if !runner.has("classid 1:31") {
		t.Fatal("21st IP must get class 31, skipping 30")
	}
	// teardown 失败：applied 保留以便重试。
	runner.fail = map[string]error{"tc qdisc del dev eth0 root": errors.New("boom")}
	if err := shaper.Sync(map[string]int{}); err == nil {
		t.Fatal("teardown failure must return error")
	}
	if len(shaper.applied) != 25 {
		t.Fatalf("applied must stay for retry, got %d", len(shaper.applied))
	}
}

// 14：超额 IP 连接选择（先来的 IP 保留）。
func TestExcessConnectionIDs(t *testing.T) {
	mk := func(id, user, ip, start string) liveConnection {
		var c liveConnection
		c.ID, c.Start = id, start
		c.Metadata.User, c.Metadata.SourceIP = user, ip
		return c
	}
	connections := []liveConnection{
		mk("1", "alice", "198.51.100.1", "2026-01-01T00:00:00Z"),
		mk("2", "alice", "198.51.100.2", "2026-01-01T00:01:00Z"),
		mk("3", "alice", "198.51.100.3", "2026-01-01T00:02:00Z"),
		mk("4", "alice", "198.51.100.3", "2026-01-01T00:03:00Z"),
		mk("5", "bob", "198.51.100.9", "2026-01-01T00:00:00Z"),
	}
	got := excessConnectionIDs(connections, map[string]int{"alice": 2})
	if len(got) != 2 || got[0] != "3" || got[1] != "4" {
		t.Fatalf("excess = %v, want [3 4]", got)
	}
	if got := excessConnectionIDs(connections, map[string]int{"alice": 3}); len(got) != 0 {
		t.Fatalf("within limit excess = %v", got)
	}
}

// 15：启动无标记、运行中首次出现触发重启。
func TestRelayRuleSetMarkerFirstAppearance(t *testing.T) {
	if _, changed := nextRelayRuleSetMarker(relayRuleSetMarkerAbsent, "1700000000"); !changed {
		t.Fatal("first appearance during runtime must restart")
	}
	a := testApp(t)
	if got := a.initialRelayRuleSetMarker(); got != relayRuleSetMarkerAbsent {
		t.Fatalf("initial marker without file = %q", got)
	}
	dir := filepath.Join(a.runtime.DataDir, "rule-sets")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".updated"), []byte("1700000000\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := a.initialRelayRuleSetMarker(); got != "1700000000" {
		t.Fatalf("initial marker = %q", got)
	}
}

// 16：状态 GET 不写文件。
func TestStatusGetDoesNotWriteFile(t *testing.T) {
	a := testApp(t)
	if err := a.writeCertificateRenewProgress("running", "x"); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(a.certificateRenewStatusPath(), old, old); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(a.certificateRenewStatusPath())
	w := request(t, a.Handler(), http.MethodGet, "/api/certificate/status", nil, login(t, a))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	after, _ := os.ReadFile(a.certificateRenewStatusPath())
	if string(before) != string(after) {
		t.Fatal("certificate status GET rewrote the state file")
	}
}

// 19：IPv6 字面量域名 URL 加括号。
func TestIPv6LiteralURLs(t *testing.T) {
	a := testApp(t)
	a.runtime.Domain = "2001:db8::1"
	if got := a.panelURL(); !strings.Contains(got, "://[2001:db8::1]/") {
		t.Fatalf("panelURL = %q", got)
	}
	if got := a.subscriptionBaseURL("/kota-sub"); !strings.Contains(got, "://[2001:db8::1]:1109/") {
		t.Fatalf("subscriptionBaseURL = %q", got)
	}
}

// 21：严格 JSON 未知字段/尾随数据拒绝，前端旧字段兼容。
func TestDecodeJSONStrict(t *testing.T) {
	mk := func(body string) *http.Request {
		return httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	}
	var target struct {
		Name string `json:"name"`
	}
	if err := decodeJSON(mk(`{"name":"x","bogus":1}`), &target); err == nil {
		t.Fatal("unknown field must fail")
	}
	if err := decodeJSON(mk(`{"name":"x"} {"name":"y"}`), &target); err == nil {
		t.Fatal("trailing data must fail")
	}
	if err := decodeJSON(mk(`{"name":"x"}`), &target); err != nil {
		t.Fatal(err)
	}
}

// 23：到期年数封顶。
func TestResolveClientExpiryCap(t *testing.T) {
	now := time.Now()
	if _, err := resolveClientExpiry("", "", "year", 101, now); err == nil {
		t.Fatal("101 years must fail")
	}
	if _, err := resolveClientExpiry("", "", "year", 9999, now); err == nil {
		t.Fatal("9999 years must fail")
	}
	got, err := resolveClientExpiry("", "", "year", 100, now)
	if err != nil || len(got) != 10 {
		t.Fatalf("100 years = %q err = %v", got, err)
	}
}

// 24：PATCH 传空 obfs 关混淆、传 false 关 IPv6；未传保留。
func TestInboundPatchExplicitEmptyAndFalse(t *testing.T) {
	a := testApp(t)
	if err := a.store.Update(func(s *config.State) error {
		s.Inbounds = []config.Inbound{{ID: "hy2", Name: "hy2", Type: "hysteria2", Port: 24443, Enabled: true, Listen: "::", UseIPv6: true, ObfsPassword: "secret-obfs", UpMbps: 500, DownMbps: 500}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	cookie := login(t, a)
	// 未传 obfsPassword：保留。
	w := request(t, a.Handler(), http.MethodPatch, "/api/inbounds/hy2", map[string]any{"name": "hy2", "type": "hysteria2", "port": 24443, "listen": "0.0.0.0", "useIPv6": false}, cookie)
	if w.Code != http.StatusOK {
		t.Fatalf("patch keep = %d %s", w.Code, w.Body.String())
	}
	if got := a.store.Snapshot().Inbounds[0].ObfsPassword; got != "secret-obfs" {
		t.Fatalf("omitted obfsPassword must be preserved, got %q", got)
	}
	if a.store.Snapshot().Inbounds[0].UseIPv6 {
		t.Fatal("explicit useIPv6=false must turn IPv6 share off")
	}
	// 传空：关闭混淆。
	w = request(t, a.Handler(), http.MethodPatch, "/api/inbounds/hy2", map[string]any{"name": "hy2", "type": "hysteria2", "port": 24443, "listen": "0.0.0.0", "useIPv6": false, "obfsPassword": ""}, cookie)
	if w.Code != http.StatusOK {
		t.Fatalf("patch clear = %d %s", w.Code, w.Body.String())
	}
	if got := a.store.Snapshot().Inbounds[0].ObfsPassword; got != "" {
		t.Fatalf("explicit empty obfsPassword must clear, got %q", got)
	}
}

// 27：证书 SAN 不匹配判无效；未托管 singbox 操作如实返回。
func TestCertificateSANAndUnmanagedService(t *testing.T) {
	a := testApp(t)
	// 用自签证书文件冒充面板证书：SAN 是 example.test。
	dir := a.runtime.DataDir
	certPath := filepath.Join(dir, "cert.pem")
	keyPath := filepath.Join(dir, "key.pem")
	_ = keyPath
	// 直接生成一张 SAN=other.test 的证书写到 certPath。
	writeTestCert(t, certPath, "other.test")
	if info := certificateStatusForHost(certPath, "example.test"); info.Valid {
		t.Fatalf("SAN mismatch must be invalid: %#v", info)
	}
	if info := certificateStatusForHost(certPath, "other.test"); !info.Valid {
		t.Fatalf("matching SAN must be valid: %#v", info)
	}
	a.runtime.ManageSingBox = false
	w := request(t, a.Handler(), http.MethodPost, "/api/services/singbox/restart", nil, login(t, a))
	if !strings.Contains(w.Body.String(), `"ok":false`) {
		t.Fatalf("unmanaged singbox must report failure: %s", w.Body.String())
	}
}

func writeTestCert(t *testing.T, path, dnsName string) {
	t.Helper()
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: dnsName}, DNSNames: []string{dnsName}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(48 * time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, template, template, publicKey, privateKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600); err != nil {
		t.Fatal(err)
	}
}

// 28：gzip q=0、终端 env、哈希盐长度。
func TestGzipQZeroTerminalEnvHashLimits(t *testing.T) {
	if acceptsGzip("gzip;q=0") {
		t.Fatal("gzip;q=0 must not accept gzip")
	}
	if acceptsGzip("br, gzip;q=0.0") {
		t.Fatal("gzip;q=0.0 must not accept gzip")
	}
	if !acceptsGzip("gzip") || !acceptsGzip("*;q=0.5") || acceptsGzip("*;q=0") {
		t.Fatal("gzip negotiation wrong")
	}
	t.Setenv("KOTAUI_ADMIN_PASSWORD", "should-not-leak")
	t.Setenv("KOTAUI_ADMIN_PASSWORD_HASH", "should-not-leak")
	for _, entry := range terminalEnv() {
		if strings.Contains(entry, "should-not-leak") {
			t.Fatalf("terminal env leaks admin password: %q", entry)
		}
	}
	longSalt := base64.StdEncoding.EncodeToString(make([]byte, 100))
	longKey := base64.StdEncoding.EncodeToString(make([]byte, 32))
	if IsAdminPasswordHash("pbkdf2-sha256$600000$" + longSalt + "$" + longKey) {
		t.Fatal("oversized salt must not parse as hash")
	}
}

// 29：更新期间后台任务不写 state/不同步限速/不重启规则集。
func TestBackgroundTasksSkipDuringUpdate(t *testing.T) {
	a := testApp(t)
	oldMonth := time.Now().In(config.PanelLocation).AddDate(0, -1, 0).Format("2006-01")
	if err := a.store.Update(func(s *config.State) error {
		s.Clients = []config.Client{{ID: "c1", Username: "alice", Month: oldMonth, MonthlyUsedBytes: 5}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	a.updateMu.Lock()
	a.updateRunning = true
	a.updateMu.Unlock()
	a.syncTraffic()
	if got := a.store.Snapshot().Clients[0].Month; got != oldMonth {
		t.Fatalf("syncTraffic wrote state during update: month %q", got)
	}
	if _, _, err := a.syncSpeedLimits(); err == nil {
		t.Fatal("syncSpeedLimits must skip during update")
	}
	if got := a.relayRuleSetWatchStep("applied-marker"); got != "applied-marker" {
		t.Fatalf("relay watch must not advance during update: %q", got)
	}
}
