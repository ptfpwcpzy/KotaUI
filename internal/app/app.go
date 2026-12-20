package app

import (
	"compress/gzip"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ptfpwcpzy/KotaUI/internal/config"
	"github.com/ptfpwcpzy/KotaUI/internal/proxy"
	"github.com/ptfpwcpzy/KotaUI/internal/store"
)

//go:embed web/*
var files embed.FS

type App struct {
	runtime             config.Runtime
	store               *store.Store
	key                 []byte
	mu                  sync.Mutex
	mutateMu            sync.Mutex // 串行化 mutate 全程（提交+重启+回滚）
	coreReloadMu        sync.Mutex
	trafficMu           sync.Mutex
	lastTrafficSync     time.Time
	lastTrafficSave     time.Time
	trafficDirty        bool // 内存流量比磁盘新（批量落盘未刷）
	trafficSyncInterval time.Duration
	updateMu            sync.Mutex
	updateRunning       bool
	updateRunID         string
	updateMessage       string
	settingsApplyMu     sync.Mutex
	settingsApplying    bool
	settingsApplyErr    string
	certificateRenewMu  sync.Mutex
	certificateRenewing bool
	pings               *pingManager
	backgroundOnce      sync.Once
	pingRunning         atomic.Bool
	shaperMu            sync.Mutex
	shaper              *trafficShaper
	shaperLastErr       string
	terminalMu          sync.Mutex
	terminalCount       int
	startedAt           time.Time
	sniProbe            sniProbeFunc
	loginMu             sync.Mutex
	loginFails          map[string]loginAttempt
	loginInflight       int // 全局在途登录校验数（防分布式 PBKDF2 耗 CPU）
	subMu               sync.Mutex
	subHits             map[string]*subscriptionHit
	sessionMu           sync.Mutex
	revokedSessions     map[string]int64 // 失效会话的哈希 -> 原到期时间（unix）
	restartCore         func() error     // 测试注入用；nil 时走真实核心重启
}

func New(runtime config.Runtime) (*App, error) {
	if runtime.PanelPath == "" {
		runtime.PanelPath = "/ptf"
	}
	runtime.PanelPath = config.NormalizePath(runtime.PanelPath)
	if runtime.SubscriptionPort == 0 {
		runtime.SubscriptionPort = 1109
	}
	if runtime.StatsPort == 0 {
		runtime.StatsPort = 9090
	}
	if runtime.SingBoxBin == "" {
		runtime.SingBoxBin = "/usr/local/bin/sing-box"
	}
	if runtime.SingBoxConfig == "" {
		runtime.SingBoxConfig = path.Join(runtime.DataDir, "sing-box", "config.json")
	}
	if err := validateRuntimePorts(runtime); err != nil {
		return nil, err
	}
	if err := validatePanelPath(runtime.PanelPath, ""); err != nil {
		return nil, err
	}
	s, err := store.Open(runtime.DataDir, runtime.Domain)
	if err != nil {
		return nil, err
	}
	// Settings.Domain 与 runtime.Domain（安装时绑定）同步：域名/IP 变更后
	// 旧 state 里的值会让站点排行排除、证书校验等判断错位。
	// 订阅路径非法（与系统路由/面板路径冲突等）时回落默认并落盘，
	// 免得 Handler 注册重复 pattern panic、面板起不来。
	settings := s.Snapshot().Settings
	subscriptionPath := config.NormalizePath(settings.SubscriptionPath)
	if !validSubscriptionPath(subscriptionPath, runtime.PanelPath) {
		log.Printf("订阅路径 %q 无效，回落默认 /kota-sub", settings.SubscriptionPath)
		subscriptionPath = "/kota-sub"
	}
	if settings.Domain != runtime.Domain || settings.SubscriptionPath != subscriptionPath {
		if err := s.Update(func(state *config.State) error {
			state.Settings.Domain = runtime.Domain
			state.Settings.SubscriptionPath = subscriptionPath
			return nil
		}); err != nil {
			return nil, err
		}
	}
	if err := validatePanelPath(runtime.PanelPath, subscriptionPath); err != nil {
		return nil, err
	}
	if err := normalizeProtocolSecrets(s, runtime.SingBoxBin); err != nil {
		return nil, err
	}
	if err := writeAndValidateConfig(s.Snapshot(), runtime); err != nil {
		return nil, err
	}
	key, err := sessionKey(runtime)
	if err != nil {
		return nil, err
	}
	revokedSessions, err := loadRevokedSessions(runtime.DataDir)
	if err != nil {
		return nil, err
	}
	// Keep the monotonic clock reading from time.Now(); converting to UTC strips
	// it, which would make panel uptime jump when the system wall clock changes.
	now := time.Now()
	return &App{runtime: runtime, store: s, key: key, trafficSyncInterval: 15 * time.Second, pings: newPingManager(runtime.DataDir), startedAt: now, sniProbe: probeSNI, loginFails: map[string]loginAttempt{}, subHits: map[string]*subscriptionHit{}, revokedSessions: revokedSessions, shaper: newTrafficShaper()}, nil
}

// validateRuntimePorts 校验面板/订阅/统计/clash 四个端口互不冲突：
// clash 端口是 stats+1（stats=65535 时回落 19091），撞上谁核心都起不来。
func validateRuntimePorts(runtime config.Runtime) error {
	ports := map[int]string{}
	add := func(port int, name string) error {
		if port < 1 || port > 65535 {
			return fmt.Errorf("%s端口 %d 无效", name, port)
		}
		if other, exists := ports[port]; exists {
			return fmt.Errorf("%s端口 %d 与%s端口冲突", name, port, other)
		}
		ports[port] = name
		return nil
	}
	if _, portText, err := net.SplitHostPort(runtime.Listen); err == nil {
		if port, convErr := strconv.Atoi(portText); convErr == nil && port != 0 {
			if err := add(port, "面板"); err != nil {
				return err
			}
		}
	}
	if err := add(runtime.SubscriptionPort, "订阅"); err != nil {
		return err
	}
	if err := add(runtime.StatsPort, "流量统计"); err != nil {
		return err
	}
	return add(proxy.ClashPort(runtime.StatsPort), "实时流量预览")
}

func (a *App) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/health", a.health)
	mux.HandleFunc(a.store.Snapshot().Settings.SubscriptionPath+"/", a.subscription)
	mux.HandleFunc("/api/login", a.login)
	mux.HandleFunc("/api/logout", a.logout)
	mux.HandleFunc("/api/state", a.auth(a.state))
	mux.HandleFunc("/api/overview", a.auth(a.dashboard))
	mux.HandleFunc("/api/dashboard", a.auth(a.dashboard))
	mux.HandleFunc("/api/route", a.auth(a.routeTrace))
	mux.HandleFunc("/api/inbounds", a.auth(a.inbounds))
	mux.HandleFunc("/api/inbounds/", a.auth(a.inboundAction))
	mux.HandleFunc("/api/clients", a.auth(a.clients))
	mux.HandleFunc("/api/clients/", a.auth(a.clientAction))
	mux.HandleFunc("/api/site-traffic", a.auth(a.siteTraffic))
	mux.HandleFunc("/api/settings", a.auth(a.settings))
	mux.HandleFunc("/api/settings/apply-status", a.auth(a.settingsApplyStatusHandler))
	mux.HandleFunc("/api/settings/relay-password", a.auth(a.relayPassword))
	mux.HandleFunc("/api/settings/relay-password/rotate", a.auth(a.rotateRelayPassword))
	mux.HandleFunc("/api/reality/test", a.auth(a.sniTest))
	mux.HandleFunc("/api/reality/test-all", a.auth(a.sniTestAll))
	mux.HandleFunc("/api/services/", a.auth(a.serviceAction))
	mux.HandleFunc("/api/update", a.auth(a.updatePanel))
	mux.HandleFunc("/api/update/status", a.auth(a.updateStatus))
	mux.HandleFunc("/api/certificate/renew", a.auth(a.renewCertificate))
	mux.HandleFunc("/api/certificate/status", a.auth(a.certificateRenewStatus))
	mux.HandleFunc("/api/network-quality", a.auth(a.networkQuality))
	mux.HandleFunc("/api/network-quality/targets", a.auth(a.addPingTarget))
	mux.HandleFunc("/api/network-quality/targets/", a.auth(a.pingTargetAction))
	mux.HandleFunc("/api/logs/", a.auth(a.logs))
	mux.HandleFunc("/api/terminal", a.auth(a.terminal))
	mux.HandleFunc("/assets/overview.js", embeddedAsset("web/overview.js", "application/javascript; charset=utf-8"))
	mux.HandleFunc("/assets/world-land.js", embeddedAsset("web/world-land.js", "application/javascript; charset=utf-8"))
	mux.HandleFunc("/assets/client-subscription.js", embeddedAsset("web/client-subscription.js", "application/javascript; charset=utf-8"))
	mux.HandleFunc("/assets/tuic.js", embeddedAsset("web/tuic.js", "application/javascript; charset=utf-8"))
	mux.HandleFunc("/assets/xterm.js", embeddedAsset("web/xterm.js", "application/javascript; charset=utf-8"))
	mux.HandleFunc("/assets/xterm.css", embeddedAsset("web/xterm.css", "text/css; charset=utf-8"))
	mux.HandleFunc("/assets/xterm-addon-fit.js", embeddedAsset("web/xterm-addon-fit.js", "application/javascript; charset=utf-8"))
	mux.HandleFunc("/assets/kotaui-logo.png", embeddedAsset("web/kotaui-logo.png", "image/png"))
	mux.HandleFunc("/favicon.ico", embeddedAsset("web/kotaui-logo.png", "image/png"))
	mux.HandleFunc(a.runtime.PanelPath, a.panel)
	mux.HandleFunc(a.runtime.PanelPath+"/", a.panel)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, a.runtime.PanelPath, http.StatusFound)
	})
	return withSecurityHeaders(gzipAPIMiddleware(mux))
}

func (a *App) Serve() error {
	a.startBackgroundTasks()
	server := &http.Server{Addr: a.runtime.Listen, Handler: a.Handler(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second}
	return serveTLS(server, a.runtime)
}

// writeStaticBody 输出面板静态内容：浏览器接受 gzip 时压缩传输（图片
// 本身已压缩，不再压）；不接受 gzip 的客户端原样输出。只影响传输，
// 不改内容与缓存语义。
func writeStaticBody(w http.ResponseWriter, r *http.Request, body []byte, contentType string) {
	w.Header().Set("content-type", contentType)
	if r == nil || r.Method != http.MethodGet ||
		!acceptsGzip(r.Header.Get("Accept-Encoding")) ||
		strings.HasPrefix(contentType, "image/") {
		_, _ = w.Write(body)
		return
	}
	w.Header().Set("Vary", "Accept-Encoding")
	w.Header().Set("content-encoding", "gzip")
	gz := gzip.NewWriter(w)
	_, _ = gz.Write(body)
	_ = gz.Close()
}

func (a *App) panel(w http.ResponseWriter, r *http.Request) {
	if panelAsset != nil {
		serveAsset(w, r, panelAsset, "no-cache")
		return
	}
	body, _ := files.ReadFile("web/index.html")
	writeStaticBody(w, r, body, "text/html; charset=utf-8")
}

func embeddedAsset(name, contentType string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		asset := staticAssets[name]
		if asset == nil {
			body, err := files.ReadFile(name)
			if err != nil {
				http.NotFound(w, nil)
				return
			}
			asset = makeAsset(body, contentType)
		}
		// 带当前版本指纹的 URL 内容永不变，强缓存一年；无指纹或旧指纹
		// 走 ETag 协商，更新后不会拿到旧文件。
		if r.URL.Query().Get("v") == asset.version {
			serveAsset(w, r, asset, "public, max-age=31536000, immutable")
		} else {
			serveAsset(w, r, asset, "no-cache")
		}
	}
}

func (a *App) health(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "version": config.Version})
}

// decodeJSON 严格解码：未知字段与尾随数据都报错。前端多传的表单
// 原始字段已在各请求结构体里声明兼容（见 clientCreateRequest）。
func decodeJSON(r *http.Request, target any) error {
	defer r.Body.Close()
	decoder := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	if decoder.More() {
		return errors.New("请求体包含多余数据")
	}
	return nil
}

// acceptsGzip 解析 Accept-Encoding 的 q 值：gzip;q=0 表示明确不要，
// 不能只看子串。* 通配在没有显式 gzip 条目时生效。
func acceptsGzip(header string) bool {
	star := false
	for _, part := range strings.Split(header, ",") {
		fields := strings.Split(strings.TrimSpace(part), ";")
		name := strings.ToLower(strings.TrimSpace(fields[0]))
		q := 1.0
		for _, param := range fields[1:] {
			if value, ok := strings.CutPrefix(strings.TrimSpace(param), "q="); ok {
				if parsed, err := strconv.ParseFloat(value, 64); err == nil {
					q = parsed
				}
			}
		}
		switch name {
		case "gzip":
			return q > 0
		case "*":
			star = q > 0
		}
	}
	return star
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("content-type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func badRequest(w http.ResponseWriter, e error) { http.Error(w, e.Error(), http.StatusBadRequest) }

func serverError(w http.ResponseWriter, e error) {
	http.Error(w, "服务器错误："+e.Error(), http.StatusInternalServerError)
}

func methodNotAllowed(w http.ResponseWriter) {
	http.Error(w, "方法不允许", http.StatusMethodNotAllowed)
}

func filePresent(path string) bool {
	if path == "" {
		return false
	}
	_, e := os.Stat(path)
	return e == nil
}

func htmlEscape(v string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(v)
}

func withSecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		if r.TLS != nil {
			w.Header().Set("Strict-Transport-Security", "max-age=31536000")
		}
		next.ServeHTTP(w, r)
	})
}
