package app

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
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
	"github.com/ptfpwcpzy/KotaUI/internal/proxy"
)

// 入站 PATCH 没传 SS2022 服务端密钥、混淆密码、监听地址、网络类型时保留原值。
func TestInboundPatchPreservesUnsetFields(t *testing.T) {
	a := testApp(t)
	h, cookie := a.Handler(), login(t, a)
	w := request(t, h, http.MethodPost, "/api/inbounds", map[string]any{
		"name": "ss", "type": "shadowsocks2022", "port": 24443,
		"listen": "127.0.0.1", "network": "tcp",
	}, cookie)
	if w.Code != http.StatusCreated {
		t.Fatalf("create ss: %d %s", w.Code, w.Body.String())
	}
	var ss config.Inbound
	_ = json.Unmarshal(w.Body.Bytes(), &ss)
	// 服务端密钥后端生成保存，响应不下发。
	ss.ServerPassword = a.store.Snapshot().Inbounds[0].ServerPassword
	if ss.ServerPassword == "" || strings.Contains(w.Body.String(), ss.ServerPassword) {
		t.Fatal("ss server password must be generated and hidden from response")
	}
	w = request(t, h, http.MethodPatch, "/api/inbounds/"+ss.ID, map[string]any{
		"name": "ss-renamed", "type": "shadowsocks2022", "port": 24444,
	}, cookie)
	if w.Code != http.StatusOK {
		t.Fatalf("patch ss: %d %s", w.Code, w.Body.String())
	}
	saved := a.store.Snapshot().Inbounds[0]
	if saved.ServerPassword != ss.ServerPassword || saved.Listen != "127.0.0.1" || saved.Network != "tcp" {
		t.Fatalf("patch must preserve unset fields: %#v", saved)
	}

	w = request(t, h, http.MethodPost, "/api/inbounds", map[string]any{
		"name": "hy2", "type": "hysteria2", "port": 24445, "sni": "example.test",
		"obfsPassword": "obfs-secret", "listen": "127.0.0.1", "network": "udp",
	}, cookie)
	if w.Code != http.StatusCreated {
		t.Fatalf("create hy2: %d %s", w.Code, w.Body.String())
	}
	var hy2 config.Inbound
	_ = json.Unmarshal(w.Body.Bytes(), &hy2)
	w = request(t, h, http.MethodPatch, "/api/inbounds/"+hy2.ID, map[string]any{
		"name": "hy2-renamed", "type": "hysteria2", "port": 24446, "sni": "example.test",
	}, cookie)
	if w.Code != http.StatusOK {
		t.Fatalf("patch hy2: %d %s", w.Code, w.Body.String())
	}
	saved = a.store.Snapshot().Inbounds[1]
	if saved.ObfsPassword != "obfs-secret" || saved.Listen != "127.0.0.1" || saved.Network != "udp" {
		t.Fatalf("patch must preserve obfs/listen/network: %#v", saved)
	}
}

// 创建客户端清零带入的用量/状态；改客户端要保存限速速度；
// 创建和改名都不能与中转账号重名。
func TestClientCreateClearsUsageAndUpdateSavesSpeedLimit(t *testing.T) {
	a := testApp(t)
	h, cookie := a.Handler(), login(t, a)
	if err := a.store.Update(func(s *config.State) error {
		s.Settings.Relay.Username = "relay-abc123"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	w := request(t, h, http.MethodPost, "/api/inbounds", map[string]any{"name": "hy2", "type": "hysteria2", "port": 24443, "sni": "example.test"}, cookie)
	var inbound config.Inbound
	_ = json.Unmarshal(w.Body.Bytes(), &inbound)

	w = request(t, h, http.MethodPost, "/api/clients", map[string]any{
		"username": "relay-abc123", "inboundIds": []string{inbound.ID},
	}, cookie)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("client named as relay account must be rejected: %d", w.Code)
	}

	w = request(t, h, http.MethodPost, "/api/clients", map[string]any{
		"username": "alice", "inboundIds": []string{inbound.ID},
		"usedBytes": 999, "uploadBytes": 1, "downloadBytes": 2,
		"monthlyUsedBytes": 3, "monthlyDownloadBytes": 4, "dailyUsedBytes": 5,
		"paused": true, "relay": true,
		"dailyHistory": []map[string]any{{"date": "2026-01-01", "bytes": 7}},
		"lastActiveAt": "2026-01-01T00:00:00Z",
	}, cookie)
	if w.Code != http.StatusCreated {
		t.Fatalf("create client: %d %s", w.Code, w.Body.String())
	}
	var client config.Client
	_ = json.Unmarshal(w.Body.Bytes(), &client)
	if client.UsedBytes != 0 || client.UploadBytes != 0 || client.DownloadBytes != 0 ||
		client.MonthlyUsedBytes != 0 || client.MonthlyDownloadBytes != 0 || client.DailyUsedBytes != 0 ||
		client.Paused || client.Relay || len(client.DailyHistory) != 0 || !client.LastActiveAt.IsZero() {
		t.Fatalf("new client must start from zero: %#v", client)
	}
	if client.Month != time.Now().In(config.PanelLocation).Format("2006-01") {
		t.Fatalf("client month must use panel timezone: %q", client.Month)
	}

	w = request(t, h, http.MethodPatch, "/api/clients/"+client.ID, map[string]any{
		"username": "relay-abc123", "inboundIds": []string{inbound.ID},
	}, cookie)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("rename to relay account must be rejected: %d", w.Code)
	}

	w = request(t, h, http.MethodPatch, "/api/clients/"+client.ID, map[string]any{
		"username": "alice", "inboundIds": []string{inbound.ID},
		"speedLimitEnabled": true, "speedLimitKBps": 256,
	}, cookie)
	if w.Code != http.StatusOK {
		t.Fatalf("patch client: %d %s", w.Code, w.Body.String())
	}
	if got := a.store.Snapshot().Clients[0]; !got.SpeedLimitEnabled || got.SpeedLimitKBps != 256 {
		t.Fatalf("speed limit not saved: %#v", got)
	}
}

// 核心重启分支的设置保存不能丢掉 SiteDetailEnabled。
func TestSettingsCoreBranchSavesSiteDetail(t *testing.T) {
	a := testApp(t)
	h, cookie := a.Handler(), login(t, a)
	w := request(t, h, http.MethodPut, "/api/settings", map[string]any{
		"outboundStrategy": "prefer_ipv4", "siteDetailEnabled": true,
	}, cookie)
	if w.Code != http.StatusAccepted {
		t.Fatalf("settings put: %d %s", w.Code, w.Body.String())
	}
	if got := a.store.Snapshot().Settings; !got.SiteDetailEnabled || got.OutboundStrategy != "prefer_ipv4" {
		t.Fatalf("core-branch settings lost fields: %#v", got)
	}
}

func TestValidateClientAndInboundLimits(t *testing.T) {
	if err := validateClientInput(config.Client{Username: "alice", InboundIDs: []string{"x"}, DailyLimitBytes: -1}); err == nil {
		t.Fatal("negative daily limit must be rejected")
	}
	badListen := config.Inbound{Name: "hy2", Type: "hysteria2", Port: 24443, Listen: "not-an-ip"}
	if err := validateInbound(&badListen); err == nil {
		t.Fatal("invalid listen IP must be rejected")
	}
	badPort := config.Inbound{Name: "reality", Type: "reality", Port: 24443, HandshakeServer: "www.cloudflare.com", HandshakePort: 70000, SNI: "www.cloudflare.com", PrivateKey: testRealityPrivateKey, PublicKey: testRealityPublicKey}
	if err := validateInbound(&badPort); err == nil {
		t.Fatal("handshake port out of range must be rejected")
	}
}

// REALITY 密钥修复失败只告警，不阻塞启动，其它修复照常进行。
func TestNormalizeProtocolSecretsRealityFailureDoesNotBlock(t *testing.T) {
	a := testApp(t)
	if err := a.store.Update(func(state *config.State) error {
		state.Inbounds = append(state.Inbounds,
			config.Inbound{ID: "bad-reality", Name: "bad", Type: "reality", PrivateKey: "junk", PublicKey: "junk"},
			config.Inbound{ID: "legacy-ss", Name: "ss", Type: "shadowsocks2022", ServerPassword: "junk"},
		)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := normalizeProtocolSecrets(a.store, "/nonexistent/sing-box"); err != nil {
		t.Fatalf("reality repair failure must not block: %v", err)
	}
	state := a.store.Snapshot()
	if state.Inbounds[0].PrivateKey != "junk" {
		t.Fatalf("unrepairable reality keys must be left alone: %#v", state.Inbounds[0])
	}
	if !validSS2022Key(state.Inbounds[1].ServerPassword) {
		t.Fatal("ss2022 repair must still happen")
	}
}

func TestDashboardHintsToleratesMissingServiceName(t *testing.T) {
	hints := dashboardHints(config.State{}, certificateInfo{Valid: true, Days: 30},
		[]map[string]any{{"running": false}, {"running": "yes", "name": 42}})
	if len(hints) != 2 {
		t.Fatalf("hints = %#v", hints)
	}
}

func writeTestCertificate(t *testing.T, notBefore, notAfter time.Time) string {
	t.Helper()
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "example.test"}, NotBefore: notBefore, NotAfter: notAfter}
	der, err := x509.CreateCertificate(rand.Reader, template, template, publicKey, privateKey)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "certificate.pem")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCertificateStatusValidityWindow(t *testing.T) {
	now := time.Now()
	expired := certificateStatus(writeTestCertificate(t, now.Add(-48*time.Hour), now.Add(-time.Hour)))
	if expired.Valid || !strings.Contains(expired.Message, "过期") {
		t.Fatalf("expired cert: %#v", expired)
	}
	notYet := certificateStatus(writeTestCertificate(t, now.Add(time.Hour), now.Add(48*time.Hour)))
	if notYet.Valid || !strings.Contains(notYet.Message, "尚未生效") {
		t.Fatalf("not-yet-valid cert: %#v", notYet)
	}
	// 刚过期不到一天：天数截断为 0 也必须判过期，不能靠 days<0。
	justExpired := certificateStatus(writeTestCertificate(t, now.Add(-48*time.Hour), now.Add(-time.Minute)))
	if justExpired.Valid {
		t.Fatalf("just-expired cert must be invalid: %#v", justExpired)
	}
}

func TestRouteCachePruneAndCap(t *testing.T) {
	routeCacheMu.Lock()
	routeCache = map[string]routeCacheEntry{}
	routeCacheMu.Unlock()
	now := time.Now()
	putRouteCache("old", map[string]any{"x": 1}, now.Add(-routeCacheTTL-time.Second))
	putRouteCache("fresh", map[string]any{"x": 2}, now)
	routeCacheMu.Lock()
	_, hasOld := routeCache["old"]
	routeCacheMu.Unlock()
	if hasOld {
		t.Fatal("expired route cache entry must be pruned on write")
	}
	for i := 0; i < routeCacheMaxEntries+10; i++ {
		putRouteCache(fmt.Sprintf("10.0.0.%d", i), map[string]any{"x": i}, now.Add(time.Duration(i)*time.Second))
	}
	routeCacheMu.Lock()
	size := len(routeCache)
	routeCacheMu.Unlock()
	if size > routeCacheMaxEntries {
		t.Fatalf("route cache size %d exceeds cap %d", size, routeCacheMaxEntries)
	}
}

func TestGeoByQueryPairsByQueryField(t *testing.T) {
	got := geoByQuery([]ipGeo{
		{Query: "203.0.113.2", City: "B"},
		{Query: "203.0.113.1", City: "A"},
		{City: "no-query"},
	})
	if got["203.0.113.1"].City != "A" || got["203.0.113.2"].City != "B" || len(got) != 2 {
		t.Fatalf("geo pairing wrong: %#v", got)
	}
}

func TestApplyRelayRuleSetMarkerRetriesAfterRestartFailure(t *testing.T) {
	fail := func() error { return errors.New("restart failed") }
	if got := applyRelayRuleSetMarker("v1", "v2", fail); got != "v1" {
		t.Fatalf("failed restart must keep old applied, got %q", got)
	}
	ok := func() error { return nil }
	if got := applyRelayRuleSetMarker("v1", "v2", ok); got != "v2" {
		t.Fatalf("successful restart must advance, got %q", got)
	}
	if got := applyRelayRuleSetMarker("", "v1", fail); got != "v1" {
		t.Fatalf("first marker is baseline only, got %q", got)
	}
}

// 订阅接口只读：不触发月重置，旧月份用量不清零也不挡订阅。
func TestSubscriptionIsReadOnly(t *testing.T) {
	a := testApp(t)
	oldMonth := time.Now().In(config.PanelLocation).AddDate(0, -1, 0).Format("2006-01")
	if err := a.store.Update(func(state *config.State) error {
		state.Inbounds = []config.Inbound{{ID: "hy2", Name: "hy2", Type: "hysteria2", Enabled: true, Port: 24443}}
		state.Clients = []config.Client{{
			Username: "alice", InboundIDs: []string{"hy2"},
			Credentials:       map[string]string{"hy2": "client-secret"},
			Month:             oldMonth,
			MonthlyLimitBytes: 100, MonthlyUsedBytes: 100,
			DailyDate: "2000-01-01", DailyLimitBytes: 100, DailyUsedBytes: 100,
		}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	w := request(t, a.Handler(), http.MethodGet, "/kota-sub/alice", nil, nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "hy2://") {
		t.Fatalf("subscription must work across month flip: %d %s", w.Code, w.Body.String())
	}
	got := a.store.Snapshot().Clients[0]
	if got.Month != oldMonth || got.MonthlyUsedBytes != 100 {
		t.Fatalf("subscription must not mutate state: %#v", got)
	}
}

func TestSubscriptionEmptyLinksUnavailable(t *testing.T) {
	if subscriptionNodeCount("") != 0 || subscriptionNodeCount("a\nb") != 2 {
		t.Fatal("node count must be 0 for empty links")
	}
	a := testApp(t)
	if err := a.store.Update(func(state *config.State) error {
		state.Inbounds = []config.Inbound{{ID: "hy2", Name: "hy2", Type: "hysteria2", Enabled: false, Port: 24443}}
		state.Clients = []config.Client{{Username: "alice", InboundIDs: []string{"hy2"}, Credentials: map[string]string{"hy2": "client-secret"}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	w := request(t, a.Handler(), http.MethodGet, "/kota-sub/alice", nil, nil)
	if w.Code != http.StatusNotFound {
		t.Fatalf("empty subscription must be unavailable, got %d", w.Code)
	}
}

func TestSecurityHeadersAndTLSMinVersion(t *testing.T) {
	handler := withSecurityHeaders(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.TLS = &tls.ConnectionState{}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if got := w.Header().Get("Strict-Transport-Security"); got != "max-age=31536000" {
		t.Fatalf("HSTS header = %q", got)
	}
	server := &http.Server{}
	ensureTLSMinVersion(server)
	if server.TLSConfig.MinVersion != tls.VersionTLS12 {
		t.Fatalf("TLS MinVersion = %x, want TLS1.2", server.TLSConfig.MinVersion)
	}
}

func writeSiteRecordLines(t *testing.T, dataDir string, lines []string) {
	t.Helper()
	path := proxy.SiteRecordsPath(dataDir)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
}

func siteRecordLine(user, host string, upload, download, start, end int64) string {
	body, _ := json.Marshal(siteRecord{User: user, Host: host, Upload: upload, Download: download, Start: start, End: end})
	return string(body)
}

// 负流量、结束时间异常的记录跳过；正常记录照常聚合。
func TestSiteLedgerSkipsInvalidRecords(t *testing.T) {
	dataDir := t.TempDir()
	now := time.Now()
	writeSiteRecordLines(t, dataDir, []string{
		siteRecordLine("alice", "youtube.com", 100, 200, now.Unix()-60, now.Unix()),
		siteRecordLine("alice", "youtube.com", -5, 200, now.Unix()-60, now.Unix()),
		siteRecordLine("alice", "youtube.com", 100, 200, now.Unix()-60, 0),
		siteRecordLine("alice", "youtube.com", 100, 200, now.Unix(), now.Unix()-60),
		siteRecordLine("alice", "youtube.com", 100, 200, now.Unix()-60, now.Unix()+7*86400),
	})
	if err := aggregateSiteRecordsOnce(dataDir, "", "", now, true); err != nil {
		t.Fatal(err)
	}
	day := now.In(config.PanelLocation).Format("2006-01-02")
	ledger, err := loadDaySiteLedger(dataDir, day)
	if err != nil {
		t.Fatal(err)
	}
	totals := ledger.Services["alice"]["youtube"]
	if totals == nil || totals.Upload != 100 || totals.Download != 200 {
		t.Fatalf("only the valid record must count: %#v", totals)
	}
}

// 超长毒行跳过并推进偏移，后面的正常记录照常聚合，不能卡死。
func TestSiteLedgerScannerErrorDoesNotAdvanceOffset(t *testing.T) {
	dataDir := t.TempDir()
	now := time.Now()
	huge := siteRecordLine("alice", strings.Repeat("a", 2<<20)+".example.com", 1, 1, now.Unix()-60, now.Unix())
	good := siteRecordLine("alice", "youtube.com", 100, 200, now.Unix()-60, now.Unix())
	writeSiteRecordLines(t, dataDir, []string{huge, good})
	if err := aggregateSiteRecordsOnce(dataDir, "", "", now, true); err != nil {
		t.Fatal(err)
	}
	offset, err := readSiteOffset(dataDir)
	if err != nil || offset == 0 {
		t.Fatalf("offset must advance past poison line: %d, %v", offset, err)
	}
	day := now.In(config.PanelLocation).Format("2006-01-02")
	ledger, err := loadDaySiteLedger(dataDir, day)
	if err != nil {
		t.Fatal(err)
	}
	totals := ledger.Services["alice"]["youtube"]
	if totals == nil || totals.Upload != 100 || totals.Download != 200 {
		t.Fatalf("record after poison line must count: %#v", totals)
	}
}

// 月翻转后旧用量清零、客户端恢复时必须重载核心配置，
// 即使上次同步已经在新月份（到期翻转检测看不到这次变化）。
func TestTrafficSyncMonthFlipReloadsCoreConfig(t *testing.T) {
	port, server, closeServer := startStatsTestServer(t)
	defer closeServer()
	a := testApp(t)
	a.runtime.StatsPort = port
	oldMonth := time.Now().In(config.PanelLocation).AddDate(0, -1, 0).Format("2006-01")
	if err := a.store.Update(func(state *config.State) error {
		state.Inbounds = []config.Inbound{{ID: "hy2", Name: "hy2", Type: "hysteria2", Enabled: true, Port: 24443}}
		state.Clients = []config.Client{{
			ID: "alice", Username: "alice", InboundIDs: []string{"hy2"},
			Credentials:       map[string]string{"hy2": "client-secret"},
			Month:             oldMonth,
			MonthlyLimitBytes: 100, MonthlyUsedBytes: 100,
		}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	a.lastTrafficSync = time.Now()
	server.set()
	a.syncTraffic()
	got := a.store.Snapshot().Clients[0]
	if got.Month == oldMonth || got.MonthlyUsedBytes != 0 {
		t.Fatalf("month must roll over: %#v", got)
	}
	body, err := os.ReadFile(a.runtime.SingBoxConfig)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "alice") {
		t.Fatal("core config must be regenerated with the unblocked client")
	}
}
