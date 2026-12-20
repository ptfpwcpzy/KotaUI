package proxy

import (
	"encoding/json"
	"net/url"
	"strconv"
	"strings"

	"github.com/ptfpwcpzy/KotaUI/internal/config"
)

// 带规则的客户端配置：节点参数与订阅链接逐项一致，只多分流规则。
// 规则集用核心官方维护源：Clash/mihomo 用 MetaCubeX/meta-rules-dat
// （mihomo 官方默认 geo 数据源），sing-box 用 SagerNet/sing-geosite
// 与 sing-geoip（sing-box 官方 rule-set 仓库）。都是公开仓库、
// HTTPS 拉取、客户端本地匹配，不经过第三方转换服务。

type clientNode struct {
	Name     string
	Scheme   string
	Server   string
	Port     int
	Username string
	Password string
	Query    url.Values
}

func parseClientNodes(links string) []clientNode {
	nodes := []clientNode{}
	for _, line := range strings.Split(strings.TrimSpace(links), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parsed, err := url.Parse(line)
		if err != nil || parsed.Host == "" {
			continue
		}
		port, _ := strconv.Atoi(parsed.Port())
		name := parsed.Fragment
		if name == "" {
			name = parsed.Scheme
		}
		node := clientNode{Name: name, Scheme: parsed.Scheme, Server: parsed.Hostname(), Port: port, Query: parsed.Query()}
		if parsed.User != nil {
			node.Username = parsed.User.Username()
			node.Password, _ = parsed.User.Password()
		}
		nodes = append(nodes, node)
	}
	return nodes
}

func yamlString(value string) string {
	encoded, _ := json.Marshal(value)
	return string(encoded)
}

// 常用应用分组只留几个，规则数据库用完整的：Clash 拉官方
// geosite.dat/geoip.dat 全库，sing-box 拉官方 cn 与
// geolocation-!cn 全量 rule-set，分组分类只是其中几项。
var appGroups = []struct {
	Name string
	Cats []string
}{
	{"AI 服务", []string{"openai", "anthropic", "google-gemini"}},
	{"YouTube", []string{"youtube"}},
	{"流媒体", []string{"netflix", "disney", "tiktok", "spotify", "twitch", "category-entertainment"}},
	{"Telegram", []string{"telegram"}},
	{"Google", []string{"google"}},
	{"社交媒体", []string{"twitter", "facebook", "instagram", "discord"}},
	{"游戏", []string{"category-games"}},
}

// ClashSubscription 生成带分流规则的 Clash/mihomo 配置。
func ClashSubscription(state config.State, runtime config.Runtime, username string) (string, bool) {
	links, ok := Subscription(state, runtime, username)
	if !ok {
		return "", false
	}
	nodes := parseClientNodes(links)
	if len(nodes) == 0 {
		return "", false
	}
	var b strings.Builder
	b.WriteString("mixed-port: 7890\nallow-lan: false\nmode: rule\nlog-level: info\nipv6: true\ngeodata-mode: true\ngeo-auto-update: true\ngeo-update-interval: 24\ngeox-url:\n  geoip: https://github.com/MetaCubeX/meta-rules-dat/releases/download/latest/geoip.dat\n  geosite: https://github.com/MetaCubeX/meta-rules-dat/releases/download/latest/geosite.dat\n  mmdb: https://github.com/MetaCubeX/meta-rules-dat/releases/download/latest/country.mmdb\n")
	b.WriteString("dns:\n  enable: true\n  enhanced-mode: fake-ip\n  fake-ip-range: 198.18.0.1/16\n  nameserver:\n    - 223.5.5.5\n    - 119.29.29.29\n  fallback:\n    - https://dns.google/dns-query\n    - https://cloudflare-dns.com/dns-query\n")
	b.WriteString("proxies:\n")
	for _, node := range nodes {
		b.WriteString("  - name: " + yamlString(node.Name) + "\n")
		switch node.Scheme {
		case "vless":
			b.WriteString("    type: vless\n    server: " + yamlString(node.Server) + "\n    port: " + strconv.Itoa(node.Port) + "\n    uuid: " + yamlString(node.Username) + "\n    network: tcp\n    tls: true\n    udp: true\n")
			if flow := node.Query.Get("flow"); flow != "" {
				b.WriteString("    flow: " + yamlString(flow) + "\n")
			}
			b.WriteString("    servername: " + yamlString(node.Query.Get("sni")) + "\n    client-fingerprint: chrome\n    reality-opts:\n      public-key: " + yamlString(node.Query.Get("pbk")) + "\n      short-id: " + yamlString(node.Query.Get("sid")) + "\n")
		case "hy2", "hysteria2":
			b.WriteString("    type: hysteria2\n    server: " + yamlString(node.Server) + "\n    port: " + strconv.Itoa(node.Port) + "\n    password: " + yamlString(node.Username) + "\n    sni: " + yamlString(node.Query.Get("sni")) + "\n    skip-cert-verify: " + strconv.FormatBool(node.Query.Get("insecure") == "1") + "\n")
			if node.Query.Get("obfs") != "" {
				b.WriteString("    obfs: " + yamlString(node.Query.Get("obfs")) + "\n    obfs-password: " + yamlString(node.Query.Get("obfs-password")) + "\n")
			}
		case "tuic":
			b.WriteString("    type: tuic\n    server: " + yamlString(node.Server) + "\n    port: " + strconv.Itoa(node.Port) + "\n    uuid: " + yamlString(node.Username) + "\n    password: " + yamlString(node.Password) + "\n    sni: " + yamlString(node.Query.Get("sni")) + "\n    alpn: [h3]\n    congestion-controller: " + yamlString(node.Query.Get("congestion_control")) + "\n    udp-relay-mode: " + yamlString(node.Query.Get("udp_relay_mode")) + "\n    skip-cert-verify: " + strconv.FormatBool(node.Query.Get("allow_insecure") == "1") + "\n")
		case "ss":
			method, _ := url.QueryUnescape(node.Username)
			password, _ := url.QueryUnescape(node.Password)
			b.WriteString("    type: ss\n    server: " + yamlString(node.Server) + "\n    port: " + strconv.Itoa(node.Port) + "\n    cipher: " + yamlString(method) + "\n    password: " + yamlString(password) + "\n    udp: true\n")
		}
	}
	names := make([]string, len(nodes))
	for i, node := range nodes {
		names[i] = yamlString(node.Name)
	}
	joined := strings.Join(names, ", ")
	b.WriteString("proxy-groups:\n  - name: 节点选择\n    type: select\n    proxies: [自动选择, DIRECT, " + joined + "]\n  - name: 自动选择\n    type: url-test\n    url: https://www.gstatic.com/generate_204\n    interval: 300\n    proxies: [" + joined + "]\n")
	for _, group := range appGroups {
		b.WriteString("  - name: " + group.Name + "\n    type: select\n    proxies: [节点选择, DIRECT, " + joined + "]\n")
	}
	b.WriteString("rule-providers:\n")
	for _, group := range appGroups {
		for _, cat := range group.Cats {
			b.WriteString("  geosite-" + cat + ":\n    type: http\n    behavior: domain\n    format: mrs\n    interval: 86400\n    path: ./ruleset/geosite-" + cat + ".mrs\n    url: \"https://raw.githubusercontent.com/MetaCubeX/meta-rules-dat/meta/geo/geosite/" + cat + ".mrs\"\n")
		}
	}
	b.WriteString("rules:\n  - GEOSITE,private,DIRECT\n")
	for _, group := range appGroups {
		for _, cat := range group.Cats {
			b.WriteString("  - RULE-SET,geosite-" + cat + "," + group.Name + "\n")
		}
	}
	b.WriteString("  - GEOSITE,cn,DIRECT\n  - GEOIP,cn,DIRECT,no-resolve\n  - GEOSITE,geolocation-!cn,节点选择\n  - MATCH,节点选择\n")
	return b.String(), true
}

// SingBoxSubscription 生成带分流规则的 sing-box 配置。
func SingBoxSubscription(state config.State, runtime config.Runtime, username string) (string, bool) {
	links, ok := Subscription(state, runtime, username)
	if !ok {
		return "", false
	}
	nodes := parseClientNodes(links)
	if len(nodes) == 0 {
		return "", false
	}
	outbounds := []map[string]any{}
	names := []string{}
	for _, node := range nodes {
		names = append(names, node.Name)
		switch node.Scheme {
		case "vless":
			outbounds = append(outbounds, map[string]any{
				"type": "vless", "tag": node.Name, "server": node.Server, "server_port": node.Port,
				"uuid": node.Username, "flow": node.Query.Get("flow"),
				"tls": map[string]any{"enabled": true, "server_name": node.Query.Get("sni"),
					"utls":    map[string]any{"enabled": true, "fingerprint": "chrome"},
					"reality": map[string]any{"enabled": true, "public_key": node.Query.Get("pbk"), "short_id": node.Query.Get("sid")}},
			})
		case "hy2", "hysteria2":
			outbound := map[string]any{
				"type": "hysteria2", "tag": node.Name, "server": node.Server, "server_port": node.Port,
				"password": node.Username,
				"tls":      map[string]any{"enabled": true, "server_name": node.Query.Get("sni"), "insecure": node.Query.Get("insecure") == "1"},
			}
			if node.Query.Get("obfs") != "" {
				outbound["obfs"] = map[string]any{"type": node.Query.Get("obfs"), "password": node.Query.Get("obfs-password")}
			}
			outbounds = append(outbounds, outbound)
		case "tuic":
			outbounds = append(outbounds, map[string]any{
				"type": "tuic", "tag": node.Name, "server": node.Server, "server_port": node.Port,
				"uuid": node.Username, "password": node.Password,
				"congestion_control": node.Query.Get("congestion_control"),
				"udp_relay_mode":     node.Query.Get("udp_relay_mode"),
				"tls":                map[string]any{"enabled": true, "server_name": node.Query.Get("sni"), "alpn": []string{"h3"}, "insecure": node.Query.Get("allow_insecure") == "1"},
			})
		case "ss":
			method, _ := url.QueryUnescape(node.Username)
			password, _ := url.QueryUnescape(node.Password)
			outbounds = append(outbounds, map[string]any{
				"type": "shadowsocks", "tag": node.Name, "server": node.Server, "server_port": node.Port,
				"method": method, "password": password,
			})
		}
	}
	selector := append([]string{"自动选择", "direct"}, names...)
	allOutbounds := []map[string]any{
		{"type": "selector", "tag": "节点选择", "outbounds": selector, "default": "自动选择"},
		{"type": "urltest", "tag": "自动选择", "outbounds": names, "url": "https://www.gstatic.com/generate_204", "interval": "5m"},
		{"type": "direct", "tag": "direct"},
	}
	for _, group := range appGroups {
		allOutbounds = append(allOutbounds, map[string]any{"type": "selector", "tag": group.Name, "outbounds": append([]string{"节点选择", "direct"}, names...), "default": "节点选择"})
	}
	allOutbounds = append(allOutbounds, outbounds...)
	ruleSets := []map[string]any{
		{"type": "remote", "tag": "geosite-cn", "format": "binary", "url": "https://raw.githubusercontent.com/SagerNet/sing-geosite/rule-set/geosite-cn.srs", "download_detour": "节点选择"},
		{"type": "remote", "tag": "geoip-cn", "format": "binary", "url": "https://raw.githubusercontent.com/SagerNet/sing-geoip/rule-set/geoip-cn.srs", "download_detour": "节点选择"},
		{"type": "remote", "tag": "geosite-geolocation-!cn", "format": "binary", "url": "https://raw.githubusercontent.com/SagerNet/sing-geosite/rule-set/geosite-geolocation-!cn.srs", "download_detour": "节点选择"},
	}
	routeRules := []map[string]any{
		{"action": "sniff"},
		{"protocol": "dns", "action": "hijack-dns"},
		{"ip_is_private": true, "action": "route", "outbound": "direct"},
	}
	for _, group := range appGroups {
		tags := []string{}
		for _, cat := range group.Cats {
			tag := "geosite-" + cat
			tags = append(tags, tag)
			ruleSets = append(ruleSets, map[string]any{"type": "remote", "tag": tag, "format": "binary", "url": "https://raw.githubusercontent.com/SagerNet/sing-geosite/rule-set/" + tag + ".srs", "download_detour": "节点选择"})
		}
		routeRules = append(routeRules, map[string]any{"rule_set": tags, "action": "route", "outbound": group.Name})
	}
	routeRules = append(routeRules, map[string]any{"rule_set": []string{"geosite-cn", "geoip-cn"}, "action": "route", "outbound": "direct"})
	routeRules = append(routeRules, map[string]any{"rule_set": []string{"geosite-geolocation-!cn"}, "action": "route", "outbound": "节点选择"})
	configJSON := map[string]any{
		"log": map[string]any{"level": "info"},
		"dns": map[string]any{
			"servers": []map[string]any{
				{"type": "https", "tag": "remote", "server": "dns.google", "detour": "节点选择"},
				{"type": "udp", "tag": "local", "server": "223.5.5.5"},
			},
			"rules": []map[string]any{{"rule_set": []string{"geosite-cn"}, "server": "local"}},
			"final": "remote",
		},
		"inbounds": []map[string]any{
			{"type": "tun", "tag": "tun-in", "address": []string{"172.19.0.1/30"}, "auto_route": true, "strict_route": true},
			{"type": "mixed", "tag": "mixed-in", "listen": "127.0.0.1", "listen_port": 2080},
		},
		"outbounds": allOutbounds,
		"route": map[string]any{
			"rule_set":                ruleSets,
			"rules":                   routeRules,
			"final":                   "节点选择",
			"auto_detect_interface":   true,
			"default_domain_resolver": "local",
		},
		"experimental": map[string]any{"cache_file": map[string]any{"enabled": true}},
	}
	encoded, err := json.MarshalIndent(configJSON, "", "  ")
	if err != nil {
		return "", false
	}
	return string(encoded) + "\n", true
}

// SurgeSubscription 生成 Surge 配置：节点 + 国内直连、国外代理兜底。
// Surge 不支持的应用分组规则不硬凑，分组在 Clash/sing-box 里。
func SurgeSubscription(state config.State, runtime config.Runtime, username string) (string, bool) {
	links, ok := Subscription(state, runtime, username)
	if !ok {
		return "", false
	}
	nodes := parseClientNodes(links)
	if len(nodes) == 0 {
		return "", false
	}
	var b strings.Builder
	b.WriteString("[General]\nloglevel = notify\nipv6 = true\ndns-server = 223.5.5.5, 119.29.29.29\n\n[Proxy]\nDIRECT = direct\n")
	names := []string{}
	for _, node := range nodes {
		names = append(names, node.Name)
		port := strconv.Itoa(node.Port)
		switch node.Scheme {
		case "vless":
			b.WriteString(node.Name + " = vless, " + node.Server + ", " + port + ", username=" + node.Username + ", tls=true, sni=" + node.Query.Get("sni") + ", reality-public-key=" + node.Query.Get("pbk") + ", reality-short-id=" + node.Query.Get("sid"))
			if flow := node.Query.Get("flow"); flow != "" {
				b.WriteString(", flow=" + flow)
			}
			b.WriteString("\n")
		case "hy2", "hysteria2":
			b.WriteString(node.Name + " = hysteria2, " + node.Server + ", " + port + ", password=" + node.Username + ", sni=" + node.Query.Get("sni") + ", skip-cert-verify=" + strconv.FormatBool(node.Query.Get("insecure") == "1"))
			if node.Query.Get("obfs") == "salamander" {
				b.WriteString(", salamander-password=" + node.Query.Get("obfs-password"))
			}
			b.WriteString("\n")
		case "tuic":
			b.WriteString(node.Name + " = tuic, " + node.Server + ", " + port + ", username=" + node.Username + ", password=" + node.Password + ", sni=" + node.Query.Get("sni") + ", skip-cert-verify=" + strconv.FormatBool(node.Query.Get("allow_insecure") == "1") + "\n")
		case "ss":
			method, _ := url.QueryUnescape(node.Username)
			password, _ := url.QueryUnescape(node.Password)
			b.WriteString(node.Name + " = ss, " + node.Server + ", " + port + ", encrypt-method=" + method + ", password=" + password + ", udp-relay=true\n")
		}
	}
	joined := strings.Join(names, ", ")
	b.WriteString("\n[Proxy Group]\n节点选择 = select, 自动选择, DIRECT, " + joined + "\n自动选择 = url-test, " + joined + ", url=http://www.gstatic.com/generate_204, interval=300\n")
	b.WriteString("\n[Rule]\nGEOIP,CN,DIRECT\nFINAL,节点选择\n")
	return b.String(), true
}
