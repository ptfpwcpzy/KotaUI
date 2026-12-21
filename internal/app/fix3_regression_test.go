package app

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ptfpwcpzy/KotaUI/internal/config"
)

// 轮换凭据同时换订阅随机串：旧链接失效，新链接仍是随机串/用户名。
func TestRotateChangesSubscriptionSuffix(t *testing.T) {
	a := testApp(t)
	seedSubscriptionFixture(t, a)
	h, cookie := a.Handler(), login(t, a)
	before := subscriptionBody(t, h, "/kota-sub/abcdwxyz/alice")

	w := request(t, h, http.MethodPost, "/api/clients/client-alice/rotate", nil, cookie)
	if w.Code != http.StatusOK {
		t.Fatalf("rotate: %d %s", w.Code, w.Body.String())
	}
	var alice config.Client
	for _, c := range a.store.Snapshot().Clients {
		if c.Username == "alice" {
			alice = c
		}
	}
	if alice.SubscriptionSuffix == "" || alice.SubscriptionSuffix == "abcdwxyz" {
		t.Fatalf("suffix not rotated: %q", alice.SubscriptionSuffix)
	}
	if w := request(t, h, http.MethodGet, "/kota-sub/abcdwxyz/alice", nil, nil); w.Code != http.StatusNotFound {
		t.Fatalf("old subscription link still works: %d", w.Code)
	}
	after := subscriptionBody(t, h, "/kota-sub/"+alice.SubscriptionSuffix+"/alice")
	if after == before {
		t.Fatal("subscription content unchanged after rotate")
	}
	// 原来没开随机串的 bob 轮换后也补上，旧的纯用户名链接失效。
	w = request(t, h, http.MethodPost, "/api/clients/client-bob/rotate", nil, cookie)
	if w.Code != http.StatusOK {
		t.Fatalf("rotate bob: %d %s", w.Code, w.Body.String())
	}
	if w := request(t, h, http.MethodGet, "/kota-sub/bob", nil, nil); w.Code != http.StatusNotFound {
		t.Fatalf("bob old link still works after rotate: %d", w.Code)
	}
}

// 订阅响应安全头 + 失败限速封禁 + Shadowrocket base64url。
func TestSubscriptionHeadersRateLimitAndShadowrocket(t *testing.T) {
	a := testApp(t)
	seedSubscriptionFixture(t, a)
	h := a.Handler()

	w := request(t, h, http.MethodGet, "/kota-sub/abcdwxyz/alice", nil, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("subscription: %d", w.Code)
	}
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
	if got := w.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q", got)
	}

	// 浏览器页里的 Shadowrocket 导入必须是 base64url（无 +/=）。
	req := httptest.NewRequest(http.MethodGet, "/kota-sub/abcdwxyz/alice", nil)
	req.Header.Set("User-Agent", "Mozilla/5.0")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	body := rec.Body.String()
	const marker = "shadowrocket://add/sub://"
	idx := strings.Index(body, marker)
	if idx < 0 {
		t.Fatalf("shadowrocket import missing:\n%s", body)
	}
	encoded := body[idx+len(marker):]
	encoded = encoded[:strings.Index(encoded, "?")]
	if strings.ContainsAny(encoded, "+/=") {
		t.Fatalf("shadowrocket payload is not base64url: %q", encoded)
	}
	decoded, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil || !strings.Contains(string(decoded), "/kota-sub/abcdwxyz/alice") {
		t.Fatalf("shadowrocket payload decodes to %q, err %v", decoded, err)
	}

	// 猜随机串：失败达上限后封禁（429）。
	for i := 0; i < subscriptionMaxFailures; i++ {
		w := request(t, h, http.MethodGet, "/kota-sub/guess"+strings.Repeat("x", i%3)+"/alice", nil, nil)
		if w.Code != http.StatusNotFound {
			t.Fatalf("guess %d: %d", i, w.Code)
		}
	}
	if w := request(t, h, http.MethodGet, "/kota-sub/abcdwxyz/alice", nil, nil); w.Code != http.StatusTooManyRequests {
		t.Fatalf("after %d failures want 429, got %d", subscriptionMaxFailures, w.Code)
	}
}

// 流量计数缺失不重复计，明确 0 更新基线。
func TestTrafficMissingCounterNotDoubleCounted(t *testing.T) {
	port, server, closeServer := startStatsTestServer(t)
	defer closeServer()
	a := testApp(t)
	a.runtime.StatsPort = port
	if err := a.store.Update(func(state *config.State) error {
		state.Clients = []config.Client{{ID: "alice", Username: "alice", Credentials: map[string]string{}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	set := func(up, down int64) {
		server.set(
			&statsCounter{Name: "user>>>alice>>>traffic>>>uplink", Value: up},
			&statsCounter{Name: "user>>>alice>>>traffic>>>downlink", Value: down},
		)
	}
	set(12, 20)
	a.syncTraffic()
	if got := a.store.Snapshot().Clients[0].UsedBytes; got != 32 {
		t.Fatalf("first sync used = %d, want 32", got)
	}
	server.set() // 计数器缺失（不是 0）
	a.syncTraffic()
	set(12, 20) // 计数器回来，同一段流量不能再计
	a.syncTraffic()
	if got := a.store.Snapshot().Clients[0].UsedBytes; got != 32 {
		t.Fatalf("missing counter double-counted: used = %d, want 32", got)
	}
	set(0, 0) // 明确 0：核心重启归零
	a.syncTraffic()
	set(5, 6)
	a.syncTraffic()
	if got := a.store.Snapshot().Clients[0].UsedBytes; got != 43 {
		t.Fatalf("after explicit zero used = %d, want 43", got)
	}
}

// 登录全局并发上限：分布式来源也不能无限占 PBKDF2。
func TestLoginGlobalInflightCap(t *testing.T) {
	a := testApp(t)
	for i := 0; i < loginMaxInflight; i++ {
		req := loginTestRequest("198.51.100." + string(rune('1'+i)))
		if !a.reserveLoginAttempt(req) {
			t.Fatalf("reserve %d refused below cap", i)
		}
	}
	extra := loginTestRequest("203.0.113.9")
	if a.reserveLoginAttempt(extra) {
		t.Fatal("reserve above global cap must be refused")
	}
	a.noteLoginFailure(loginTestRequest("198.51.100.1"))
	if !a.reserveLoginAttempt(extra) {
		t.Fatal("reserve after one finishes must succeed")
	}
}

// 旧轮次更新回调不能覆盖新轮次。
func TestStaleUpdateRunDoesNotOverwrite(t *testing.T) {
	a := testApp(t)
	a.updateRunning = true
	a.updateRunID = "222"
	a.updateMessage = "new run"
	if err := a.writeUpdateProgressForRun("222", "running", "new run"); err != nil {
		t.Fatal(err)
	}
	a.finishUpdateForRun("111", "failed", "old run failed")
	a.setUpdateMessageForRun("111", "old message")
	a.updateMu.Lock()
	running, runID, message := a.updateRunning, a.updateRunID, a.updateMessage
	a.updateMu.Unlock()
	if !running || runID != "222" || message != "new run" {
		t.Fatalf("stale run overwrote current: running=%v runID=%q message=%q", running, runID, message)
	}
	if progress := a.readUpdateProgressDetail(); progress.RunID != "222" || progress.State != "running" {
		t.Fatalf("stale run overwrote progress file: %+v", progress)
	}
	if nextUpdateRunID() == nextUpdateRunID() {
		t.Fatal("runIDs must be unique")
	}
}

// 启动清理残留 tc：只拆我们自己的，别人的不动。
func TestShaperCleanupStale(t *testing.T) {
	fake := &fakeRunner{
		routeOut: "default via 10.0.0.1 dev eth0 proto dhcp\n",
		qdiscOut: "qdisc htb 1: root refcnt 9 r2q 10 default 0x1e\nqdisc ingress ffff: parent ffff:fff1 ----------------\n",
	}
	shaper := newTrafficShaper()
	shaper.run = fake.run
	if err := shaper.CleanupStale(); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"tc qdisc del dev eth0 root", "tc qdisc del dev eth0 ingress", "tc qdisc del dev ifb0 root"} {
		if !fake.has(want) {
			t.Fatalf("cleanup missing %q, calls: %v", want, fake.calls)
		}
	}

	foreign := &fakeRunner{
		routeOut: "default via 10.0.0.1 dev eth0 proto dhcp\n",
		qdiscOut: "qdisc fq_codel 0: root refcnt 2 limit 10240p flows 1024\n",
	}
	shaper2 := newTrafficShaper()
	shaper2.run = foreign.run
	if err := shaper2.CleanupStale(); err != nil {
		t.Fatal(err)
	}
	if foreign.has("qdisc del") {
		t.Fatalf("cleanup touched foreign qdisc: %v", foreign.calls)
	}
}

// 中转落地密码：新生成 16 字节、可轮换、中转机不能轮换。
func TestRelayPasswordLengthAndRotate(t *testing.T) {
	a := testApp(t)
	relay, err := a.normalizeRelay(config.RelaySettings{Enabled: true, Role: "landing", Mode: "all"})
	if err != nil {
		t.Fatal(err)
	}
	if len(relay.Password) != 32 {
		t.Fatalf("landing password length = %d, want 32 hex (16 bytes)", len(relay.Password))
	}

	seedSubscriptionFixture(t, a) // transit 角色
	h, cookie := a.Handler(), login(t, a)
	if w := request(t, h, http.MethodPost, "/api/settings/relay-password/rotate", nil, cookie); w.Code == http.StatusOK {
		t.Fatal("transit must not rotate relay password locally")
	}
	if err := a.store.Update(func(s *config.State) error {
		s.Settings.Relay = config.RelaySettings{Enabled: true, Role: "landing", Port: 41234, Username: "relay-abc", Password: "old-password", Mode: "all"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	w := request(t, h, http.MethodPost, "/api/settings/relay-password/rotate", nil, cookie)
	if w.Code != http.StatusOK {
		t.Fatalf("rotate relay password: %d %s", w.Code, w.Body.String())
	}
	var resp struct {
		Password string `json:"password"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Password) != 32 || resp.Password == "old-password" {
		t.Fatalf("rotated password = %q", resp.Password)
	}
	if got := a.store.Snapshot().Settings.Relay.Password; got != resp.Password {
		t.Fatalf("stored password %q != returned %q", got, resp.Password)
	}
}

// 新建入站端口 0：后端随机分配未占用端口。
func TestCreateInboundRandomPort(t *testing.T) {
	a := testApp(t)
	h, cookie := a.Handler(), login(t, a)
	ports := map[int]bool{}
	for i := 0; i < 3; i++ {
		w := request(t, h, http.MethodPost, "/api/inbounds", map[string]any{
			"name": "hy2", "type": "hysteria2", "port": 0,
		}, cookie)
		if w.Code != http.StatusCreated {
			t.Fatalf("create inbound port 0: %d %s", w.Code, w.Body.String())
		}
		var created struct {
			Port int `json:"port"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
			t.Fatal(err)
		}
		if created.Port < 20000 || created.Port > 54999 {
			t.Fatalf("random port out of range: %d", created.Port)
		}
		if ports[created.Port] {
			t.Fatalf("random port duplicated: %d", created.Port)
		}
		ports[created.Port] = true
	}
}

// Reality 公私钥配对校验。
func TestRealityKeyPairMustMatch(t *testing.T) {
	if !validRealityKeyPair(testRealityPrivateKey, testRealityPublicKey) {
		t.Fatal("fixture keypair must be a real pair")
	}
	other := base64.RawURLEncoding.EncodeToString(make([]byte, 32))
	if validRealityKeyPair(testRealityPrivateKey, other) {
		t.Fatal("mismatched public key accepted")
	}
}

// 配置变更串行化：mutate 重启未完成时 persistStateOnly 必须等，
// 两边改动最终都在，不互相覆盖。
func TestConfigMutationsSerialized(t *testing.T) {
	a := testApp(t)
	release := make(chan struct{})
	entered := make(chan struct{}, 1)
	a.restartCore = func() error {
		entered <- struct{}{}
		<-release
		return nil
	}
	mutateDone := make(chan error, 1)
	go func() {
		mutateDone <- a.mutate(func(s *config.State) error {
			s.Settings.OutboundStrategy = "prefer_ipv6"
			return nil
		})
	}()
	<-entered
	persistDone := make(chan error, 1)
	go func() {
		persistDone <- a.persistStateOnly(func(s *config.State) error {
			s.Settings.SiteDetailEnabled = true
			return nil
		})
	}()
	select {
	case err := <-persistDone:
		t.Fatalf("persistStateOnly ran during mutate restart: %v", err)
	case <-time.After(150 * time.Millisecond):
	}
	close(release)
	if err := <-mutateDone; err != nil {
		t.Fatal(err)
	}
	if err := <-persistDone; err != nil {
		t.Fatal(err)
	}
	settings := a.store.Snapshot().Settings
	if settings.OutboundStrategy != "prefer_ipv6" || !settings.SiteDetailEnabled {
		t.Fatalf("concurrent mutations overwrote each other: %+v", settings)
	}
}
