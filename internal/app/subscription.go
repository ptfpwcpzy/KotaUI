package app

import (
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/ptfpwcpzy/KotaUI/internal/config"
	"github.com/ptfpwcpzy/KotaUI/internal/proxy"
)

func (a *App) ServeSubscription() error {
	server := &http.Server{Addr: fmt.Sprintf("0.0.0.0:%d", a.runtime.SubscriptionPort), Handler: a.subscriptionHandler(), ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 20 * time.Second, IdleTimeout: 60 * time.Second}
	return serveTLS(server, a.runtime)
}

func serveTLS(server *http.Server, runtime config.Runtime) error {
	if runtime.TLSCert == "" || runtime.TLSKey == "" {
		return server.ListenAndServe()
	}
	if _, err := os.Stat(runtime.TLSCert); err != nil {
		return fmt.Errorf("TLS 证书不可用：%w", err)
	}
	if _, err := os.Stat(runtime.TLSKey); err != nil {
		return fmt.Errorf("TLS 私钥不可用：%w", err)
	}
	ensureTLSMinVersion(server)
	return server.ListenAndServeTLS(runtime.TLSCert, runtime.TLSKey)
}

// ensureTLSMinVersion 把 TLS 最低版本抬到 1.2（面板与订阅共用）。
func ensureTLSMinVersion(server *http.Server) {
	if server.TLSConfig == nil {
		server.TLSConfig = &tls.Config{}
	}
	if server.TLSConfig.MinVersion < tls.VersionTLS12 {
		server.TLSConfig.MinVersion = tls.VersionTLS12
	}
}

func (a *App) subscriptionHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc(a.store.Snapshot().Settings.SubscriptionPath+"/", a.subscription)
	mux.HandleFunc("/assets/kotaui-logo.png", embeddedAsset("web/kotaui-logo.png", "image/png"))
	mux.HandleFunc("/favicon.ico", embeddedAsset("web/kotaui-logo.png", "image/png"))
	return mux
}

func subscriptionBrandLogo(page string) string {
	const icon = "/assets/kotaui-logo.png"
	const favicon = "/favicon.ico?v=china-map-v2"
	page = strings.Replace(page, "</title>", `</title><link rel="icon" href="`+favicon+`" type="image/png">`, 1)
	page = strings.Replace(page, "</style>", `.logo{background:#fff!important;border:1px solid #e4ebf4;padding:2px}.logo:after,.logo svg{display:none!important}.logo img{display:block;width:100%;height:100%;object-fit:contain;transform:scale(1.32)}</style>`, 1)
	return strings.Replace(page, `<div class="logo">`, `<div class="logo"><img src="`+icon+`" alt="KotaUI">`, 1)
}

// subscription 只读：月翻转、流量同步和到期翻转都由后台 15 秒循环
// 处理（syncTraffic 内含月/日清零与到期重载），订阅请求不再触发
// 写盘或核心重启，避免未鉴权请求放大成写操作。
// subscriptionHit 是单个来源 IP 的订阅请求计数：总量限速防刷，
// 失败（随机串猜测）单独计数，超限封禁一段时间。
type subscriptionHit struct {
	windowStart  time.Time
	count        int
	failWindow   time.Time
	failures     int
	blockedUntil time.Time
	lastSeen     time.Time
}

const (
	subscriptionMaxPerMinute = 90
	subscriptionMaxFailures  = 30
	subscriptionFailWindow   = 10 * time.Minute
	subscriptionBlockFor     = 10 * time.Minute
	subscriptionHitMapCap    = 4096
)

// allowSubscriptionRequest 做总量限速与失败封禁检查，返回是否放行。
func (a *App) allowSubscriptionRequest(r *http.Request) bool {
	a.subMu.Lock()
	defer a.subMu.Unlock()
	if a.subHits == nil {
		a.subHits = map[string]*subscriptionHit{}
	}
	now := time.Now()
	key := loginClientKey(r)
	hit := a.subHits[key]
	if hit == nil {
		hit = &subscriptionHit{windowStart: now, failWindow: now}
		a.subHits[key] = hit
	}
	hit.lastSeen = now
	if now.Before(hit.blockedUntil) {
		return false
	}
	if now.Sub(hit.windowStart) >= time.Minute {
		hit.windowStart = now
		hit.count = 0
	}
	hit.count++
	if len(a.subHits) > subscriptionHitMapCap {
		for k, v := range a.subHits {
			if k != key && now.Sub(v.lastSeen) > subscriptionFailWindow && now.After(v.blockedUntil) {
				delete(a.subHits, k)
			}
		}
	}
	return hit.count <= subscriptionMaxPerMinute
}

// noteSubscriptionFailure 记录一次订阅标识未命中：窗口内失败过多
// 判定为猜随机串，封禁该来源一段时间。
func (a *App) noteSubscriptionFailure(r *http.Request) {
	a.subMu.Lock()
	defer a.subMu.Unlock()
	if a.subHits == nil {
		a.subHits = map[string]*subscriptionHit{}
	}
	now := time.Now()
	key := loginClientKey(r)
	hit := a.subHits[key]
	if hit == nil {
		hit = &subscriptionHit{windowStart: now, failWindow: now}
		a.subHits[key] = hit
	}
	if now.Sub(hit.failWindow) >= subscriptionFailWindow {
		hit.failWindow = now
		hit.failures = 0
	}
	hit.failures++
	hit.lastSeen = now
	if hit.failures >= subscriptionMaxFailures {
		hit.blockedUntil = now.Add(subscriptionBlockFor)
		hit.failures = 0
		hit.failWindow = now
	}
}

func setSubscriptionSecurityHeaders(w http.ResponseWriter) {
	// 订阅内容含全部节点凭据：禁止任何缓存与嗅探、禁止被嵌套引用。
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Frame-Options", "DENY")
}

func (a *App) subscription(w http.ResponseWriter, r *http.Request) {
	setSubscriptionSecurityHeaders(w)
	if !a.allowSubscriptionRequest(r) {
		w.Header().Set("Retry-After", "60")
		http.Error(w, "请求过于频繁，请稍后再试", http.StatusTooManyRequests)
		return
	}
	state := a.store.Snapshot()
	prefix := config.NormalizePath(state.Settings.SubscriptionPath) + "/"
	subscriptionID := strings.TrimPrefix(r.URL.Path, prefix)
	var client config.Client
	found := false
	wantHash := sha256.Sum256([]byte(subscriptionID))
	for _, value := range state.Clients {
		idHash := sha256.Sum256([]byte(clientSubscriptionID(value)))
		if subtle.ConstantTimeCompare(idHash[:], wantHash[:]) == 1 {
			client = value
			found = true
			break
		}
	}
	if !found {
		a.noteSubscriptionFailure(r)
		http.NotFound(w, r)
		return
	}
	links, ok := proxy.Subscription(state, a.runtime, client.Username)
	if !ok {
		http.NotFound(w, r)
		return
	}
	subscriptionURL := a.subscriptionBaseURL(state.Settings.SubscriptionPath) + "/" + clientSubscriptionID(client)
	a.setSubscriptionHeaders(w, client, subscriptionURL)
	switch r.URL.Query().Get("format") {
	case "clash":
		if content, ok := proxy.ClashSubscription(state, a.runtime, client.Username); ok {
			w.Header().Set("content-type", "text/yaml; charset=utf-8")
			_, _ = io.WriteString(w, content)
			return
		}
	case "surge":
		if content, ok := proxy.SurgeSubscription(state, a.runtime, client.Username); ok {
			w.Header().Set("content-type", "text/plain; charset=utf-8")
			_, _ = io.WriteString(w, content)
			return
		}
	case "singbox":
		if content, ok := proxy.SingBoxSubscription(state, a.runtime, client.Username); ok {
			w.Header().Set("content-type", "application/json; charset=utf-8")
			_, _ = io.WriteString(w, content)
			return
		}
	}
	if strings.Contains(strings.ToLower(r.Header.Get("user-agent")), "mozilla") {
		w.Header().Set("content-type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, subscriptionBrandLogo(a.subscriptionPage(client, links, subscriptionURL)))
		return
	}
	w.Header().Set("content-type", "text/plain; charset=utf-8")
	_, _ = io.WriteString(w, links)
}

func subscriptionNodeCount(links string) int {
	if strings.TrimSpace(links) == "" {
		return 0
	}
	return strings.Count(links, "\n") + 1
}

func (a *App) setSubscriptionHeaders(w http.ResponseWriter, client config.Client, subscriptionURL string) {
	fields := []string{"upload=" + strconv.FormatInt(client.UploadBytes, 10), "download=" + strconv.FormatInt(client.DownloadBytes, 10)}
	if client.TotalLimitBytes > 0 {
		fields = append(fields, "total="+strconv.FormatInt(client.TotalLimitBytes, 10))
	}
	if client.ExpiresAt != "" {
		if expires, err := time.ParseInLocation("2006-01-02", client.ExpiresAt, config.PanelLocation); err == nil {
			expires = expires.AddDate(0, 0, 1).Add(-time.Second)
			fields = append(fields, "expire="+strconv.FormatInt(expires.Unix(), 10))
		}
	}
	w.Header().Set("Subscription-Userinfo", strings.Join(fields, "; "))
	w.Header().Set("Profile-Title", client.Username)
	w.Header().Set("profile-title", client.Username)
	w.Header().Set("Profile-Update-Interval", "12")
	w.Header().Set("Profile-Web-Page-Url", subscriptionURL)
}

func (a *App) subscriptionPage(client config.Client, links string, subscriptionURL string) string {
	remaining := "无限制"
	percent := 0.0
	usageLine := "已用流量 " + formatBytes(client.UsedBytes)
	if client.TotalLimitBytes > 0 {
		left := client.TotalLimitBytes - client.UsedBytes
		if left < 0 {
			left = 0
		}
		remaining = formatBytes(left)
		percent = float64(client.UsedBytes) / float64(client.TotalLimitBytes) * 100
		if percent > 100 {
			percent = 100
		}
		usageLine += " / 总量 " + formatBytes(client.TotalLimitBytes)
	}
	expires := client.ExpiresAt
	expireLine := "无到期日"
	if expires != "" {
		expireLine = expires
		if date, err := time.ParseInLocation("2006-01-02", expires, config.PanelLocation); err == nil {
			days := int(time.Until(date.AddDate(0, 0, 1)).Hours() / 24)
			if days >= 0 {
				expireLine += " · 剩余 " + strconv.Itoa(days) + " 天"
			}
		}
	}
	status, badgeClass := "正常", ""
	if client.Paused {
		status, badgeClass = "已暂停", " paused"
	}
	nodeLines := []string{}
	for _, line := range strings.Split(strings.TrimSpace(links), "\n") {
		if strings.TrimSpace(line) != "" {
			nodeLines = append(nodeLines, strings.TrimSpace(line))
		}
	}
	protocolNames := map[string]string{"vless": "VLESS Reality", "hy2": "Hysteria2", "hysteria2": "Hysteria2", "tuic": "TUIC", "ss": "Shadowsocks"}
	var nodes strings.Builder
	for _, line := range nodeLines {
		scheme, _, _ := strings.Cut(line, "://")
		name := protocolNames[scheme]
		if name == "" {
			name = scheme
		}
		label := name
		if _, fragment, ok := strings.Cut(line, "#"); ok && fragment != "" {
			if decoded, err := url.QueryUnescape(fragment); err == nil && decoded != "" {
				label = decoded
			}
		}
		nodes.WriteString(`<div class="node"><div class="node-main"><b>` + htmlEscape(label) + `</b><span>` + htmlEscape(name) + `</span></div><button class="node-copy" data-link="` + htmlEscape(line) + `" onclick="copyText(this,this.dataset.link)">复制</button></div>`)
	}
	encoded := url.QueryEscape(subscriptionURL)
	name := url.QueryEscape(client.Username)
	shadowrocket := "shadowrocket://add/sub://" + base64.RawURLEncoding.EncodeToString([]byte(subscriptionURL)) + "?remark=" + name
	clashURL := url.QueryEscape(subscriptionURL + "?format=clash")
	surgeURL := url.QueryEscape(subscriptionURL + "?format=surge")
	singboxURL := url.QueryEscape(subscriptionURL + "?format=singbox")
	quanxJSON := url.QueryEscape(`{"server_remote":["` + subscriptionURL + `, tag=` + client.Username + `"]}`)
	imports := `<div class="imports"><span class="platform">iOS</span><a class="import-main" href="` + htmlEscape(shadowrocket) + `">导入 Shadowrocket</a><div class="import-row"><a href="hako://install-config?rules=original&amp;url=` + clashURL + `">Clash Mi</a><a href="stash://install-config?url=` + clashURL + `">Stash</a><a href="surge:///install-config?url=` + surgeURL + `">Surge</a><a href="quantumult-x:///add-resource?remote-resource=` + quanxJSON + `">Quantumult X</a><a href="loon://import?nodelist=` + encoded + `">Loon</a><a href="sing-box://import-remote-profile?url=` + singboxURL + `#` + name + `">sing-box</a></div><span class="platform">安卓</span><div class="import-row"><a href="clashmeta://install-config?url=` + clashURL + `&amp;name=` + name + `">Clash Meta</a><a href="v2rayng://install-sub?url=` + encoded + `&amp;name=` + name + `">v2rayNG</a><a href="nekobox://install-sub?url=` + encoded + `&amp;name=` + name + `">NekoBox</a></div></div>`
	return `<!doctype html><html lang="zh-CN"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1,viewport-fit=cover"><title>` + htmlEscape(client.Username) + `</title><style>*{box-sizing:border-box}body{margin:0;background:radial-gradient(110% 40% at 50% -6%,#fdf8ec 0%,#f4f1ea 55%);color:#1d1a16;font-family:-apple-system,"PingFang SC","Microsoft YaHei",sans-serif;font-variant-numeric:tabular-nums;min-height:100dvh}.wrap{max-width:560px;margin:0 auto;padding:22px 16px 46px}.brand{display:flex;align-items:center;gap:10px;margin:2px 2px 16px}.logo{width:38px;height:38px;border-radius:12px;background:#fffdf8;border:1px solid rgba(60,50,30,.09);display:grid;place-items:center;overflow:hidden}.brand b{font-size:18px;font-weight:720;letter-spacing:.08em}.card{background:#fffdf8;border:1px solid rgba(60,50,30,.09);border-radius:26px;box-shadow:0 18px 40px rgba(90,70,30,.12);padding:20px;animation:rise .6s cubic-bezier(.22,1,.36,1) both}@keyframes rise{from{opacity:0;transform:translateY(14px)}to{opacity:1;transform:none}}.head{display:flex;justify-content:space-between;align-items:center;gap:10px;margin-bottom:16px}.head b{font-size:20px;font-weight:740;overflow-wrap:anywhere}.badge{display:inline-flex;align-items:center;gap:6px;padding:5px 11px;border-radius:99px;background:#e9f6ef;color:#2e9e6b;font-size:12px;font-weight:700;white-space:nowrap}.badge.paused{background:#fdecea;color:#d64541}.badge i{width:7px;height:7px;border-radius:50%;background:currentColor;animation:blink 2.2s ease-in-out infinite}@keyframes blink{0%,100%{opacity:1}50%{opacity:.35}}.usage{background:linear-gradient(160deg,#fdf3e3,#faf5ea);border-radius:18px;padding:20px 18px;text-align:center}.usage small{color:#a39a89;font-size:12px;letter-spacing:.14em}.usage .left{display:block;font-size:42px;font-weight:760;letter-spacing:-.02em;margin:5px 0 2px}.usage .expire{color:#e85d3d;font-size:14px;font-weight:700}.bar{height:8px;border-radius:99px;background:rgba(60,50,30,.1);margin:16px 0 9px;overflow:hidden}.bar i{display:block;height:100%;border-radius:99px;background:linear-gradient(90deg,#f0916f,#e85d3d);transition:width .8s cubic-bezier(.22,1,.36,1)}.usage .used{color:#7a7264;font-size:13px}.grid{display:grid;grid-template-columns:repeat(4,1fr);gap:8px;margin-top:8px}.grid>div{background:#faf5ea;border-radius:14px;padding:11px 4px;text-align:center;min-width:0}.grid span{font-size:11px;color:#a39a89;display:block;white-space:nowrap}.grid b{font-size:14px;font-weight:700;display:block;margin-top:3px;white-space:nowrap}.section{margin-top:20px}.section h2{font-size:14px;font-weight:730;margin:0 2px 10px}.imports{display:grid;gap:8px}.import-main{display:block;text-align:center;text-decoration:none;border-radius:99px;padding:14px;background:#e85d3d;color:#fff;font-size:15px;font-weight:720;box-shadow:0 10px 22px rgba(232,93,61,.32);transition:transform .15s}.import-main:active{transform:scale(.98)}.platform{font-size:12px;font-weight:700;color:#a39a89;letter-spacing:.1em;margin:2px 2px 0}.import-row{display:grid;grid-template-columns:repeat(3,1fr);gap:8px}.import-row a{text-align:center;text-decoration:none;border-radius:14px;padding:12px 4px;background:#faf5ea;color:#1d1a16;font-size:13.5px;font-weight:680;border:1px solid rgba(60,50,30,.07);transition:transform .15s;white-space:nowrap}.import-row a:active{transform:scale(.97)}.import-hint{margin-top:10px;background:#fdf3e3;border:1px solid rgba(232,93,61,.25);border-radius:14px;padding:11px 13px;font-size:13px;line-height:1.5;color:#7a4a2b}.sub{margin-top:14px;background:#faf5ea;border-radius:16px;padding:14px}.sub label{display:block;color:#a39a89;font-size:12px;margin-bottom:7px}.url{font-size:13px;word-break:break-all;line-height:1.6}.copy{margin-top:12px;width:100%;border:0;border-radius:99px;padding:13px;background:#1d1a16;color:#fff;font-size:15px;font-weight:720;cursor:pointer;font-family:inherit;transition:transform .15s}.copy:active{transform:scale(.98)}.node{display:flex;align-items:center;gap:10px;padding:11px 2px;border-top:1px solid rgba(60,50,30,.08)}.node:first-of-type{border-top:0}.node-main{flex:1;min-width:0}.node-main b{display:block;font-size:14.5px;font-weight:680;overflow-wrap:anywhere}.node-main span{font-size:12px;color:#a39a89}.node-copy{border:1px solid rgba(60,50,30,.1);background:#faf5ea;border-radius:99px;padding:7px 14px;font-size:13px;font-weight:680;cursor:pointer;font-family:inherit;color:#1d1a16;transition:transform .15s}.node-copy:active{transform:scale(.95)}@media(max-width:430px){.grid{grid-template-columns:repeat(2,1fr)}.usage .left{font-size:38px}}@media(prefers-reduced-motion:reduce){*{animation:none!important;transition:none!important}}</style><body><main class="wrap"><header class="brand"><div class="logo"></div><b>KotaUI</b></header><section class="card"><div class="head"><b>` + htmlEscape(client.Username) + `</b><span class="badge` + badgeClass + `"><i></i>` + status + ` · ` + strconv.Itoa(len(nodeLines)) + ` 个节点</span></div><div class="usage"><small>剩余流量</small><b class="left">` + remaining + `</b><div class="expire">到期日 ` + htmlEscape(expireLine) + `</div><div class="bar"><i style="width:` + strconv.FormatFloat(percent, 'f', 1, 64) + `%"></i></div><span class="used">` + usageLine + `</span></div><div class="grid"><div><span>本月流量</span><b>` + formatBytes(client.MonthlyUsedBytes) + `</b></div><div><span>今日流量</span><b>` + formatBytes(client.DailyUsedBytes) + `</b></div><div><span>累计上传</span><b>` + formatBytes(client.UploadBytes) + `</b></div><div><span>累计下载</span><b>` + formatBytes(client.DownloadBytes) + `</b></div></div><div class="section"><h2>一键导入</h2>` + imports + `<div class="import-hint" id="importHint" hidden>没打开？请先安装对应 App，或复制订阅链接手动导入</div><div class="sub"><label>订阅地址</label><div class="url" id="url">` + htmlEscape(subscriptionURL) + `</div><button class="copy" onclick="copyText(this,document.querySelector('#url').textContent)">复制订阅地址</button></div></div><div class="section"><h2>节点列表</h2>` + nodes.String() + `</div></section></main><script>var importTimer=0;document.querySelectorAll('.imports a').forEach(function(a){a.addEventListener('click',function(){var hint=document.querySelector('#importHint');if(hint)hint.hidden=true;clearTimeout(importTimer);importTimer=setTimeout(function(){if(document.visibilityState==='visible'&&hint)hint.hidden=false},2000)})});function copyText(button,text){var done=function(){var old=button.textContent;button.textContent='已复制';setTimeout(function(){button.textContent=old},1600)};if(navigator.clipboard&&navigator.clipboard.writeText){navigator.clipboard.writeText(text).then(done).catch(function(){button.textContent='请手动复制'})}else{var area=document.createElement('textarea');area.value=text;document.body.appendChild(area);area.select();try{document.execCommand('copy');done()}catch(e){button.textContent='请手动复制'}area.remove()}}</script></body></html>`
}

func (a *App) panelURL() string {
	scheme := "http"
	if filePresent(a.runtime.TLSCert) {
		scheme = "https"
	}
	return fmt.Sprintf("%s://%s%s", scheme, proxy.URLHost(a.runtime.Domain), a.runtime.PanelPath)
}

func (a *App) subscriptionBaseURL(subscriptionPath string) string {
	scheme := "http"
	if filePresent(a.runtime.TLSCert) {
		scheme = "https"
	}
	host := strings.TrimPrefix(strings.TrimSuffix(strings.TrimSpace(a.runtime.Domain), "]"), "[")
	return fmt.Sprintf("%s://%s%s", scheme, net.JoinHostPort(host, strconv.Itoa(a.runtime.SubscriptionPort)), config.NormalizePath(subscriptionPath))
}
