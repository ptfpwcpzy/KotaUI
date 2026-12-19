package app

import (
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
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
func (a *App) subscription(w http.ResponseWriter, r *http.Request) {
	state := a.store.Snapshot()
	prefix := config.NormalizePath(state.Settings.SubscriptionPath) + "/"
	subscriptionID := strings.TrimPrefix(r.URL.Path, prefix)
	var client config.Client
	found := false
	for _, value := range state.Clients {
		if clientSubscriptionID(value) == subscriptionID {
			client = value
			found = true
			break
		}
	}
	if !found {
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
	if strings.Contains(strings.ToLower(r.Header.Get("user-agent")), "mozilla") {
		w.Header().Set("content-type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, subscriptionBrandLogo(a.subscriptionPage(client, subscriptionNodeCount(links), subscriptionURL)))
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

func (a *App) subscriptionPage(client config.Client, linkCount int, subscriptionURL string) string {
	remainingTotal := "无限制"
	if client.TotalLimitBytes > 0 {
		remaining := client.TotalLimitBytes - client.UsedBytes
		if remaining < 0 {
			remaining = 0
		}
		remainingTotal = formatBytes(remaining)
	}
	expires := client.ExpiresAt
	if expires == "" {
		expires = "无到期日"
	}
	return `<!doctype html><html lang="zh-CN"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1,viewport-fit=cover"><title>` + htmlEscape(client.Username) + `</title><style>*{box-sizing:border-box}body{margin:0;background:radial-gradient(110% 40% at 50% -6%,#fdf8ec 0%,#f4f1ea 55%);color:#1d1a16;font-family:-apple-system,"PingFang SC","Microsoft YaHei",sans-serif;font-variant-numeric:tabular-nums;min-height:100dvh}.wrap{max-width:430px;margin:0 auto;padding:22px 16px 46px}.brand{display:flex;align-items:center;gap:10px;margin:2px 2px 16px}.logo{width:38px;height:38px;border-radius:12px;background:#fffdf8;border:1px solid rgba(60,50,30,.09);display:grid;place-items:center;overflow:hidden}.brand b{font-size:18px;font-weight:720;letter-spacing:.08em}.card{background:#fffdf8;border:1px solid rgba(60,50,30,.09);border-radius:26px;box-shadow:0 18px 40px rgba(90,70,30,.12);padding:20px;animation:rise .6s cubic-bezier(.22,1,.36,1) both}@keyframes rise{from{opacity:0;transform:translateY(14px)}to{opacity:1;transform:none}}.head{display:flex;justify-content:space-between;align-items:center;margin-bottom:16px}.head b{font-size:20px;font-weight:740}.badge{display:inline-flex;align-items:center;gap:6px;padding:5px 11px;border-radius:99px;background:#e9f6ef;color:#2e9e6b;font-size:12px;font-weight:700}.badge i{width:7px;height:7px;border-radius:50%;background:currentColor;animation:blink 2.2s ease-in-out infinite}@keyframes blink{0%,100%{opacity:1}50%{opacity:.35}}.usage{background:#faf5ea;border-radius:18px;padding:18px;text-align:center}.usage small{color:#a39a89;font-size:12px}.usage b{display:block;font-size:38px;font-weight:740;letter-spacing:-.02em;margin:4px 0}.usage span{color:#7a7264;font-size:13px}.grid{display:grid;grid-template-columns:1fr 1fr;gap:8px;margin-top:8px}.grid>div{background:#faf5ea;border-radius:14px;padding:11px 6px;text-align:center;min-width:0}.grid span{font-size:11px;color:#a39a89;display:block}.grid b{font-size:15px;font-weight:700;display:block;margin-top:3px;white-space:nowrap}.table{margin-top:14px}.row{display:grid;grid-template-columns:92px 1fr;border-top:1px solid rgba(60,50,30,.08);padding:12px 0;gap:10px}.row span{color:#a39a89;font-size:13px}.row strong{font-weight:650;overflow-wrap:anywhere}.sub{margin-top:14px;background:#faf5ea;border-radius:16px;padding:14px}.sub label{display:block;color:#a39a89;font-size:12px;margin-bottom:7px}.url{font-size:13px;word-break:break-all;line-height:1.6}.copy{margin-top:12px;width:100%;border:0;border-radius:99px;padding:13px;background:#e85d3d;color:#fff;font-size:15px;font-weight:720;box-shadow:0 10px 22px rgba(232,93,61,.32);cursor:pointer;font-family:inherit}@media(prefers-reduced-motion:reduce){*{animation:none!important}}</style><body><main class="wrap"><header class="brand"><div class="logo"></div><b>KotaUI</b></header><section class="card"><div class="head"><b>` + htmlEscape(client.Username) + `</b><span class="badge"><i></i>正常 · ` + strconv.Itoa(linkCount) + ` 个节点</span></div><div class="usage"><small>已用流量</small><b>` + formatBytes(client.UsedBytes) + `</b><span>剩余 ` + remainingTotal + `</span></div><div class="grid"><div><span>本月流量</span><b>` + formatBytes(client.MonthlyUsedBytes) + `</b></div><div><span>今日流量</span><b>` + formatBytes(client.DailyUsedBytes) + `</b></div></div><div class="table"><div class="row"><span>到期日</span><strong>` + htmlEscape(expires) + `</strong></div></div><div class="sub"><label>订阅地址</label><div class="url" id="url">` + htmlEscape(subscriptionURL) + `</div><button class="copy" onclick="navigator.clipboard.writeText(document.querySelector('#url').textContent).then(()=>this.textContent='已复制').catch(()=>this.textContent='请手动复制')">复制订阅地址</button></div></section></main></body></html>`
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
