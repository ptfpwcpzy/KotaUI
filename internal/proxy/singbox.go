package proxy

import (
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/ptfpwcpzy/KotaUI/internal/config"
)

func Write(state config.State, runtime config.Runtime) error {
	if err := os.MkdirAll(filepath.Dir(runtime.SingBoxConfig), 0700); err != nil {
		return err
	}
	inbounds := make([]map[string]any, 0, len(state.Inbounds))
	active := activeClients(state.Clients)
	for _, inbound := range state.Inbounds {
		if !inbound.Enabled {
			continue
		}
		switch inbound.Type {
		case "reality":
			users := []map[string]any{}
			for _, client := range active {
				if secret := client.Credentials[inbound.ID]; secret != "" && clientBoundTo(client, inbound.ID) {
					users = append(users, map[string]any{"name": client.Username, "uuid": secret, "flow": "xtls-rprx-vision"})
				}
			}
			inbounds = append(inbounds, map[string]any{"type": "vless", "tag": inbound.ID, "listen": inbound.Listen, "listen_port": inbound.Port, "users": users, "tls": map[string]any{"enabled": true, "server_name": inbound.SNI, "reality": map[string]any{"enabled": true, "handshake": map[string]any{"server": inbound.HandshakeServer, "server_port": inbound.HandshakePort}, "private_key": inbound.PrivateKey, "short_id": []string{inbound.ShortID}}}})
		case "hysteria2":
			users := []map[string]any{}
			for _, client := range active {
				if secret := client.Credentials[inbound.ID]; secret != "" && clientBoundTo(client, inbound.ID) {
					users = append(users, map[string]any{"name": client.Username, "password": secret})
				}
			}
			certPath, keyPath, _, err := inboundTLS(inbound, runtime)
			if err != nil {
				return err
			}
			tls := map[string]any{"enabled": true, "certificate_path": certPath, "key_path": keyPath, "server_name": tlsServerName(inbound, runtime)}

			entry := map[string]any{"type": "hysteria2", "tag": inbound.ID, "listen": inbound.Listen, "listen_port": inbound.Port, "users": users, "tls": tls, "up_mbps": inbound.UpMbps, "down_mbps": inbound.DownMbps}
			if inbound.ObfsPassword != "" {
				entry["obfs"] = map[string]any{"type": "salamander", "password": inbound.ObfsPassword}
			}
			inbounds = append(inbounds, entry)
		case "tuic":
			users := []map[string]any{}
			for _, client := range active {
				if uuid, password := client.Credentials[inbound.ID], client.TUICPasswords[inbound.ID]; uuid != "" && password != "" && clientBoundTo(client, inbound.ID) {
					users = append(users, map[string]any{"name": client.Username, "uuid": uuid, "password": password})
				}
			}
			certPath, keyPath, _, err := inboundTLS(inbound, runtime)
			if err != nil {
				return err
			}
			tls := map[string]any{"enabled": true, "certificate_path": certPath, "key_path": keyPath, "server_name": tlsServerName(inbound, runtime), "alpn": []string{"h3"}}
			inbounds = append(inbounds, map[string]any{"type": "tuic", "tag": inbound.ID, "listen": inbound.Listen, "listen_port": inbound.Port, "users": users, "congestion_control": "cubic", "auth_timeout": "3s", "zero_rtt_handshake": false, "heartbeat": "10s", "tls": tls})
		case "shadowsocks2022":
			users := []map[string]any{}
			for _, client := range active {
				if secret := client.Credentials[inbound.ID]; secret != "" && clientBoundTo(client, inbound.ID) {
					users = append(users, map[string]any{"name": client.Username, "password": secret})
				}
			}
			inbounds = append(inbounds, map[string]any{"type": "shadowsocks", "tag": inbound.ID, "listen": inbound.Listen, "listen_port": inbound.Port, "method": "2022-blake3-aes-256-gcm", "password": inbound.ServerPassword, "users": users})
		}
	}
	relay := state.Settings.Relay
	statsUsers := make([]string, 0, len(state.Clients))
	for _, client := range state.Clients {
		if client.Username != "" {
			statsUsers = append(statsUsers, client.Username)
		}
	}
	// 落地机的中转入站专用账号也要计入统计用户，否则中转流量统计不到。
	if relay.Enabled && relay.Role == "landing" && relay.Username != "" {
		statsUsers = append(statsUsers, relay.Username)
	}
	sort.Strings(statsUsers)
	if relay.Enabled && relay.Role == "landing" {
		// 注意：sing-box 的 socks 入站没有 version 字段（写了会校验失败），
		// socks 出站才有 version 字段，不要把两者混淆。
		inbounds = append(inbounds, map[string]any{"type": "socks", "tag": "relay-in", "listen": "0.0.0.0", "listen_port": relay.Port, "users": []map[string]any{{"username": relay.Username, "password": relay.Password}}})
	}
	directOutbound := map[string]any{"type": "direct", "tag": "direct"}
	if strategy := state.Settings.OutboundStrategy; strategy != "" && strategy != "auto" {
		directOutbound["domain_strategy"] = strategy
	}
	// 指定网站走 IPv6：专用出站固定 prefer_ipv6，与全局策略无关；
	// 中转全部流量时不生效（与中转优先一致），不生成出站和规则。
	ipv6 := state.Settings.IPv6
	ipv6Active := ipv6.Enabled && (len(ipv6.Categories) > 0 || len(ipv6.Domains) > 0) &&
		!(relay.Enabled && relay.Role == "transit" && relay.Mode == "all")
	outbounds := []map[string]any{directOutbound}
	if ipv6Active {
		outbounds = append(outbounds, map[string]any{"type": "direct", "tag": "direct-ipv6", "domain_strategy": "prefer_ipv6"})
	}
	if relay.Enabled && relay.Role == "transit" {
		relayOutbound := map[string]any{"type": "socks", "tag": "relay", "server": relay.Host, "server_port": relay.Port, "version": "5"}
		if relay.Username != "" {
			relayOutbound["username"] = relay.Username
		}
		if relay.Password != "" {
			relayOutbound["password"] = relay.Password
		}
		if relay.Mode == "all" {
			outbounds = []map[string]any{relayOutbound, directOutbound}
		} else {
			outbounds = append(outbounds, relayOutbound)
		}
	}
	dataDir := runtime.DataDir
	if dataDir == "" {
		dataDir = filepath.Dir(runtime.SingBoxConfig)
	}
	clashSecret, err := EnsureClashSecret(dataDir)
	if err != nil {
		return err
	}
	experimental := map[string]any{
		"v2ray_api": map[string]any{
			"listen": fmt.Sprintf("127.0.0.1:%d", runtime.StatsPort),
			"stats":  map[string]any{"enabled": true, "users": statsUsers},
		},
		// clash_api 供两处用：仪表盘实时流量预览轮询活动连接，
		// site_log_path 让打过补丁的核心在连接关闭时写一条记录，
		// 面板据此做分用户、分网站的历史排行。
		"clash_api": map[string]any{
			"external_controller": fmt.Sprintf("127.0.0.1:%d", ClashPort(runtime.StatsPort)),
			"secret":              clashSecret,
			"site_log_path":       SiteRecordsPath(dataDir),
		},
	}
	root := map[string]any{
		// 只记录 error 级别且输出到 stderr：由 systemd-journald / OpenRC 统一收集并轮转，
		// 避免在小磁盘 VPS 上因 info 级 access 日志无限增长写满磁盘。面板日志页读取的
		// 正是服务 stdout/stderr（journalctl / /var/log/kotaui-singbox.log），不受影响。
		"log": map[string]any{"level": "error", "timestamp": true},
		// 内置 NTP 校时：SS2022/TLS 按校准时间校验，系统时钟跑偏
		// （容器宿主机时钟不准）也不会断连；detour 直连不走中转。
		"ntp":          map[string]any{"enabled": true, "server": "pool.ntp.org", "server_port": 123, "interval": "30m", "detour": "direct"},
		"inbounds":     inbounds,
		"outbounds":    outbounds,
		"experimental": experimental,
	}
	categoryRules := relayCategoryRules(relay)
	ipv6CategoryRules := []map[string]any{}
	if ipv6Active {
		ipv6CategoryRules = categoryRulesFor(ipv6.Categories, "direct-ipv6")
	}
	// 规则集文件与中转共用：kota-autoupdate 每 7 天拉取全部
	// sing-geosite .srs 到 rule-sets/，没开中转也一样；文件缺失时
	// 跳过引用，内置域名规则兜底，核心不会因缺文件起不来。
	ruleSets, ruleSetRules, ipv6RuleSetRules := categoryRuleSets(relay, ipv6, ipv6Active, runtime)
	route := map[string]any{}
	if relay.Enabled && relay.Role == "transit" {
		if relay.Mode == "all" {
			route["final"] = "relay"
		} else {
			route["final"] = "direct"
		}
	} else if ipv6Active {
		route["final"] = "direct"
	}
	if len(state.Settings.BlockedDomains) > 0 || state.Settings.BlockBitTorrent || len(categoryRules) > 0 || len(ruleSetRules) > 0 || len(ipv6CategoryRules) > 0 || len(ipv6RuleSetRules) > 0 || (ipv6Active && len(ipv6.Domains) > 0) {
		rules := []map[string]any{{"action": "sniff", "timeout": "300ms"}}
		if len(state.Settings.BlockedDomains) > 0 {
			rules = append(rules, map[string]any{"domain_suffix": state.Settings.BlockedDomains, "action": "reject"})
		}
		if state.Settings.BlockBitTorrent {
			rules = append(rules, map[string]any{"protocol": []string{"bittorrent"}, "action": "reject"})
		}
		// 优先级：拒绝规则最先，中转分类其次（同服务勾了中转就走
		// 中转），IPv6 指定最后，其余走 final。
		rules = append(rules, categoryRules...)
		rules = append(rules, ruleSetRules...)
		if ipv6Active && len(ipv6.Domains) > 0 {
			rules = append(rules, map[string]any{"domain_suffix": ipv6.Domains, "outbound": "direct-ipv6"})
		}
		rules = append(rules, ipv6CategoryRules...)
		rules = append(rules, ipv6RuleSetRules...)
		route["rules"] = rules
	}
	if len(ruleSets) > 0 {
		route["rule_set"] = ruleSets
	}
	if len(route) > 0 {
		root["route"] = route
	}
	body, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return err
	}
	tmp := runtime.SingBoxConfig + ".tmp"
	if err := os.WriteFile(tmp, body, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, runtime.SingBoxConfig)
}

// relayCategories 是中转“指定分类”里每个分类对应的主域名（后缀匹配，始终生效兜底）
// 与第三方规则集（sing-geosite 的 geosite-*.srs 文件名后缀，自动更新后生效）。
type relayCategory struct {
	id      string
	domains []string
	sets    []string
}

var relayCategories = []relayCategory{
	{"netflix", []string{"netflix.com", "nflxext.com", "nflximg.net", "nflxvideo.net"}, []string{"netflix"}},
	{"disney", []string{"disneyplus.com", "disney-plus.net"}, []string{"disney"}},
	{"youtube", []string{"youtube.com", "googlevideo.com", "ytimg.com"}, []string{"youtube"}},
	{"ai", []string{"openai.com", "chatgpt.com", "claude.ai", "anthropic.com", "deepseek.com", "grok.com"}, []string{"openai", "anthropic", "deepseek"}},
	{"game", []string{"steampowered.com", "steamcommunity.com", "epicgames.com", "playstation.com", "xbox.com"}, []string{"steam", "epicgames", "playstation", "xbox"}},
	{"social", []string{"x.com", "twitter.com", "instagram.com", "facebook.com", "fbcdn.net"}, []string{"twitter", "instagram", "facebook"}},
	{"hbo", []string{"max.com", "hbomax.com"}, []string{"hbo"}},
	{"prime", []string{"primevideo.com", "amazonvideo.com"}, []string{"primevideo"}},
	{"appletv", []string{"tv.apple.com"}, []string{"apple"}},
	{"tiktok", []string{"tiktok.com", "tiktokcdn.com"}, []string{"tiktok"}},
	{"twitch", []string{"twitch.tv", "twitchcdn.net"}, []string{"twitch"}},
	{"spotify", []string{"spotify.com", "scdn.co"}, []string{"spotify"}},
	{"telegram", []string{"telegram.org", "t.me"}, []string{"telegram"}},
	{"cloud", []string{"dropbox.com", "drive.google.com", "onedrive.live.com", "box.com"}, []string{"dropbox", "onedrive"}},
	{"microsoft", []string{"microsoft.com", "office.com", "outlook.com", "live.com"}, []string{"microsoft"}},
	{"apple", []string{"apple.com", "icloud.com"}, []string{"apple"}},
	{"google", []string{"google.com", "gmail.com", "googleapis.com", "gstatic.com"}, []string{"google"}},
}

// RelayCategoryKnown 报告分类 id 是否在中转分类表里。
func RelayCategoryKnown(id string) bool {
	for _, category := range relayCategories {
		if category.id == id {
			return true
		}
	}
	return false
}

func relayCategoryRules(relay config.RelaySettings) []map[string]any {
	if !relay.Enabled || relay.Role != "transit" || relay.Mode != "categories" {
		return nil
	}
	return categoryRulesFor(relay.Categories, "relay")
}

// categoryRulesFor 把分类的内置域名后缀指到指定出站，中转与 IPv6 共用同一张分类表。
func categoryRulesFor(categories []string, outbound string) []map[string]any {
	rules := []map[string]any{}
	for _, id := range categories {
		for _, category := range relayCategories {
			if category.id == id {
				rules = append(rules, map[string]any{"domain_suffix": category.domains, "outbound": outbound})
			}
		}
	}
	return rules
}

// categoryRuleSets 返回分类对应的本地第三方规则集与引用规则（中转、IPv6 各一份，
// 规则集定义去重共用）：只有磁盘上已存在的文件才引用，缺失自动跳过（内置域名
// 规则兜底），核心启动绝不因为规则集缺失而失败。文件由 kota-autoupdate 每 7 天
// 从 sing-geosite 拉取到数据目录的 rule-sets/ 下（首次/缺失时立即拉）。
func categoryRuleSets(relay config.RelaySettings, ipv6 config.IPv6Settings, ipv6Active bool, runtime config.Runtime) ([]map[string]any, []map[string]any, []map[string]any) {
	if runtime.DataDir == "" {
		return nil, nil, nil
	}
	seen := map[string]bool{}
	ruleSets := []map[string]any{}
	collect := func(categories []string, outbound string) []map[string]any {
		rules := []map[string]any{}
		for _, id := range categories {
			for _, category := range relayCategories {
				if category.id != id {
					continue
				}
				tags := []string{}
				for _, set := range category.sets {
					path := filepath.Join(runtime.DataDir, "rule-sets", "geosite-"+set+".srs")
					if _, err := os.Stat(path); err != nil {
						continue
					}
					tag := "geosite-" + set
					if !seen[tag] {
						seen[tag] = true
						ruleSets = append(ruleSets, map[string]any{"type": "local", "tag": tag, "format": "binary", "path": path})
					}
					tags = append(tags, tag)
				}
				if len(tags) > 0 {
					rules = append(rules, map[string]any{"rule_set": tags, "outbound": outbound})
				}
			}
		}
		return rules
	}
	var relayRules, ipv6Rules []map[string]any
	if relay.Enabled && relay.Role == "transit" && relay.Mode == "categories" {
		relayRules = collect(relay.Categories, "relay")
	}
	if ipv6Active {
		ipv6Rules = collect(ipv6.Categories, "direct-ipv6")
	}
	return ruleSets, relayRules, ipv6Rules
}

func activeClients(clients []config.Client) []config.Client {
	now := time.Now()
	currentMonth := now.In(config.PanelLocation).Format("2006-01")
	out := []config.Client{}
	for _, client := range clients {
		if client.Month != currentMonth {
			client.MonthlyUsedBytes = 0
		}
		if client.Active(now) {
			out = append(out, client)
		}
	}
	return out
}

func Subscription(state config.State, runtime config.Runtime, username string) (string, bool) {
	var client *config.Client
	for i := range state.Clients {
		if state.Clients[i].Username == username {
			client = &state.Clients[i]
			break
		}
	}
	if client == nil || !client.Active(time.Now()) {
		return "", false
	}
	links := []string{}
	for _, id := range client.InboundIDs {
		for _, inbound := range state.Inbounds {
			if inbound.ID != id || !inbound.Enabled {
				continue
			}
			secret := client.Credentials[id]
			if secret == "" {
				continue
			}
			label := urlLabel(inbound.Name, client.Username)
			switch inbound.Type {
			case "reality":
				host := shareHost(inbound, runtime)
				query := url.Values{}

				query.Set("encryption", "none")
				query.Set("security", "reality")
				query.Set("flow", "xtls-rprx-vision")
				query.Set("sni", inbound.SNI)
				query.Set("fp", "chrome")
				query.Set("pbk", inbound.PublicKey)
				query.Set("sid", inbound.ShortID)
				query.Set("type", "tcp")
				query.Set("headerType", "none")
				links = append(links, fmt.Sprintf("vless://%s@%s:%d?%s#%s", url.PathEscape(secret), host, inbound.Port, query.Encode(), url.QueryEscape(label)))
			case "hysteria2":
				query := url.Values{"sni": []string{tlsServerName(inbound, runtime)}, "insecure": []string{"0"}}
				if inbound.SelfSignedCert {
					_, _, fingerprint, err := inboundTLS(inbound, runtime)
					if err != nil {
						continue
					}
					query.Set("insecure", "1")
					query.Set("pinSHA256", fingerprint)
				}
				if inbound.ObfsPassword != "" {
					query.Set("obfs", "salamander")
					query.Set("obfs-password", inbound.ObfsPassword)
				}
				// NekoBox recognizes the official short Hysteria2 scheme, hy2://.
				links = append(links, fmt.Sprintf("hy2://%s@%s:%d/?%s#%s", url.PathEscape(secret), shareHost(inbound, runtime), inbound.Port, query.Encode(), url.QueryEscape(label)))
			case "tuic":
				password := client.TUICPasswords[id]
				if password == "" {
					continue
				}
				query := url.Values{"alpn": []string{"h3"}, "congestion_control": []string{"cubic"}, "udp_relay_mode": []string{"native"}, "sni": []string{tlsServerName(inbound, runtime)}, "allow_insecure": []string{"0"}}
				if inbound.SelfSignedCert {
					_, _, fingerprint, err := inboundTLS(inbound, runtime)
					if err != nil {
						continue
					}
					query.Set("allow_insecure", "1")
					query.Set("pinSHA256", fingerprint)
					query.Set("pcs", fingerprint)
				}
				links = append(links, fmt.Sprintf("tuic://%s:%s@%s:%d?%s#%s", url.PathEscape(secret), url.PathEscape(password), shareHost(inbound, runtime), inbound.Port, query.Encode(), url.QueryEscape(label)))
			case "shadowsocks2022":
				// SIP022 / SS2022 userinfo is literal method:server-key:user-key, not legacy Base64 userinfo.
				userInfo := strings.Join([]string{
					url.QueryEscape("2022-blake3-aes-256-gcm"),
					url.QueryEscape(inbound.ServerPassword),
					url.QueryEscape(secret),
				}, ":")
				links = append(links, fmt.Sprintf("ss://%s@%s:%d#%s", userInfo, shareHost(inbound, runtime), inbound.Port, url.QueryEscape(label)))

			}
		}
	}
	if len(links) == 0 {
		return "", false
	}
	return strings.Join(links, "\n"), true
}

// clientBoundTo 报告客户端是否绑定了该入站：已解绑但凭据残留时
// 不能再写进核心配置，否则解绑不生效。
func clientBoundTo(client config.Client, inboundID string) bool {
	for _, id := range client.InboundIDs {
		if id == inboundID {
			return true
		}
	}
	return false
}

// URLHost 把主机写成 URL 形式：IPv6 字面量加方括号，域名/IPv4 原样。
func URLHost(host string) string {
	host = strings.TrimSpace(host)
	host = strings.TrimPrefix(strings.TrimSuffix(host, "]"), "[")
	if ip := net.ParseIP(host); ip != nil && ip.To4() == nil {
		return "[" + host + "]"
	}
	return host
}

func shareHost(inbound config.Inbound, runtime config.Runtime) string {
	if !inbound.UseIPv6 {
		return URLHost(runtime.Domain)
	}
	if ip := publicIPv6(); ip != "" {
		return "[" + ip + "]"
	}
	return URLHost(runtime.Domain)
}

func publicIPv6() string {
	interfaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	for _, iface := range interfaces {
		addresses, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, address := range addresses {
			var ip net.IP
			switch value := address.(type) {
			case *net.IPNet:
				ip = value.IP
			case *net.IPAddr:
				ip = value.IP
			}
			if ip != nil && ip.To4() == nil && ip.IsGlobalUnicast() && !ip.IsPrivate() && !ip.IsLinkLocalUnicast() {
				return ip.String()
			}
		}
	}
	return ""
}

func urlLabel(parts ...string) string {
	return strings.NewReplacer(" ", "-", "#", "", "?", "").Replace(strings.Join(parts, "-"))
}
