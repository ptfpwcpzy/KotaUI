package proxy

import (
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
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
	return dedupeNodeNames(nodes)
}

// reservedNodeNames 是各格式里已被分组/内置出站占用的名字，
// 节点同名会让配置无效或引用错位，去重时一并避开。
var reservedNodeNames = map[string]bool{
	"DIRECT": true, "direct": true, "节点选择": true, "自动选择": true,
	"tun-in": true, "mixed-in": true,
}

func init() {
	for _, group := range appGroups {
		reservedNodeNames[group.Name] = true
	}
}

// dedupeNodeNames 给同名节点自动加 -2、-3 后缀（同名入站生成带
// 规则配置时节点名/tag 必须唯一，否则 Clash/sing-box/Surge 都会
// 拒绝或互相覆盖）。第一个保持原名，订阅链接本身不受影响。
func dedupeNodeNames(nodes []clientNode) []clientNode {
	used := map[string]bool{}
	for name := range reservedNodeNames {
		used[name] = true
	}
	for i := range nodes {
		name := nodes[i].Name
		if name == "" {
			name = nodes[i].Scheme
		}
		if used[name] {
			for n := 2; ; n++ {
				candidate := name + "-" + strconv.Itoa(n)
				if !used[candidate] {
					name = candidate
					break
				}
			}
		}
		nodes[i].Name = name
		used[name] = true
	}
	return nodes
}

// nodePinSHA256 取链接里的自签证书指纹（hy2 pinSHA256 / TUIC pcs）。
func nodePinSHA256(node clientNode) string {
	if pin := node.Query.Get("pinSHA256"); pin != "" {
		return pin
	}
	return node.Query.Get("pcs")
}

// selfSignedCertPEM 按指纹核对后返回共用自签证书 PEM 行，供 sing-box
// 配置内嵌为信任锚（sing-box 没有证书 DER 指纹字段，只有公钥指纹
// 与内嵌证书两种钉法；内嵌证书与链接 pinSHA256 指向同一张证书）。
// 指纹对不上或证书读不到时返回 nil，调用方回落 insecure 并在报告注明。
func selfSignedCertPEM(runtime config.Runtime, pin string) []string {
	dataDir := runtime.DataDir
	if dataDir == "" && runtime.SingBoxConfig != "" {
		dataDir = filepath.Dir(runtime.SingBoxConfig)
	}
	if dataDir == "" || pin == "" {
		return nil
	}
	certPath, _, err := selfSignedPaths(dataDir)
	if err != nil {
		return nil
	}
	body, err := os.ReadFile(certPath)
	if err != nil {
		return nil
	}
	cert, err := parseCertPEM(body)
	if err != nil || !strings.EqualFold(certFingerprint(cert), pin) {
		return nil
	}
	lines := []string{}
	for _, line := range strings.Split(strings.TrimSpace(string(body)), "\n") {
		lines = append(lines, strings.TrimSpace(line))
	}
	return lines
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
			if pin := nodePinSHA256(node); pin != "" {
				b.WriteString("    fingerprint: " + yamlString(pin) + "\n")
			}
			if node.Query.Get("obfs") != "" {
				b.WriteString("    obfs: " + yamlString(node.Query.Get("obfs")) + "\n    obfs-password: " + yamlString(node.Query.Get("obfs-password")) + "\n")
			}
		case "tuic":
			b.WriteString("    type: tuic\n    server: " + yamlString(node.Server) + "\n    port: " + strconv.Itoa(node.Port) + "\n    uuid: " + yamlString(node.Username) + "\n    password: " + yamlString(node.Password) + "\n    sni: " + yamlString(node.Query.Get("sni")) + "\n    alpn: [h3]\n    congestion-controller: " + yamlString(node.Query.Get("congestion_control")) + "\n    udp-relay-mode: " + yamlString(node.Query.Get("udp_relay_mode")) + "\n    skip-cert-verify: " + strconv.FormatBool(node.Query.Get("allow_insecure") == "1") + "\n")
			if pin := nodePinSHA256(node); pin != "" {
				b.WriteString("    fingerprint: " + yamlString(pin) + "\n")
			}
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
			tls := map[string]any{"enabled": true, "server_name": node.Query.Get("sni"), "insecure": node.Query.Get("insecure") == "1"}
			if pemLines := selfSignedCertPEM(runtime, nodePinSHA256(node)); pemLines != nil {
				// 内嵌自签证书作信任锚并关 insecure：等价于 pin 校验。
				tls["certificate"] = pemLines
				tls["insecure"] = false
			}
			outbound := map[string]any{
				"type": "hysteria2", "tag": node.Name, "server": node.Server, "server_port": node.Port,
				"password": node.Username,
				"tls":      tls,
			}
			if node.Query.Get("obfs") != "" {
				outbound["obfs"] = map[string]any{"type": node.Query.Get("obfs"), "password": node.Query.Get("obfs-password")}
			}
			outbounds = append(outbounds, outbound)
		case "tuic":
			tls := map[string]any{"enabled": true, "server_name": node.Query.Get("sni"), "alpn": []string{"h3"}, "insecure": node.Query.Get("allow_insecure") == "1"}
			if pemLines := selfSignedCertPEM(runtime, nodePinSHA256(node)); pemLines != nil {
				tls["certificate"] = pemLines
				tls["insecure"] = false
			}
			outbounds = append(outbounds, map[string]any{
				"type": "tuic", "tag": node.Name, "server": node.Server, "server_port": node.Port,
				"uuid": node.Username, "password": node.Password,
				"congestion_control": node.Query.Get("congestion_control"),
				"udp_relay_mode":     node.Query.Get("udp_relay_mode"),
				"tls":                tls,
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
	// Surge 是逗号分隔的键值格式：入站名/凭据里的逗号、等号、换行
	// 能注入额外参数甚至整行新代理，全部替换掉；替换后可能撞名，
	// 再去重一次。
	for i := range nodes {
		nodes[i].Name = surgeSafe(nodes[i].Name)
	}
	nodes = dedupeNodeNames(nodes)
	var b strings.Builder
	b.WriteString("[General]\nloglevel = notify\nipv6 = true\ndns-server = 223.5.5.5, 119.29.29.29\n\n[Proxy]\nDIRECT = direct\n")
	names := []string{}
	for _, node := range nodes {
		names = append(names, node.Name)
		port := strconv.Itoa(node.Port)
		switch node.Scheme {
		case "vless":
			b.WriteString(node.Name + " = vless, " + surgeSafe(node.Server) + ", " + port + ", username=" + surgeSafe(node.Username) + ", tls=true, sni=" + surgeSafe(node.Query.Get("sni")) + ", reality-public-key=" + surgeSafe(node.Query.Get("pbk")) + ", reality-short-id=" + surgeSafe(node.Query.Get("sid")))
			if flow := node.Query.Get("flow"); flow != "" {
				b.WriteString(", flow=" + surgeSafe(flow))
			}
			b.WriteString("\n")
		case "hy2", "hysteria2":
			b.WriteString(node.Name + " = hysteria2, " + surgeSafe(node.Server) + ", " + port + ", password=" + surgeSafe(node.Username) + ", sni=" + surgeSafe(node.Query.Get("sni")) + ", skip-cert-verify=" + strconv.FormatBool(node.Query.Get("insecure") == "1"))
			if node.Query.Get("obfs") == "salamander" {
				b.WriteString(", salamander-password=" + surgeSafe(node.Query.Get("obfs-password")))
			}
			b.WriteString(surgePinParam(node) + "\n")
		case "tuic":
			b.WriteString(node.Name + " = tuic, " + surgeSafe(node.Server) + ", " + port + ", username=" + surgeSafe(node.Username) + ", password=" + surgeSafe(node.Password) + ", sni=" + surgeSafe(node.Query.Get("sni")) + ", skip-cert-verify=" + strconv.FormatBool(node.Query.Get("allow_insecure") == "1") + surgePinParam(node) + "\n")
		case "ss":
			method, _ := url.QueryUnescape(node.Username)
			password, _ := url.QueryUnescape(node.Password)
			b.WriteString(node.Name + " = ss, " + surgeSafe(node.Server) + ", " + port + ", encrypt-method=" + surgeSafe(method) + ", password=" + surgeSafe(password) + ", udp-relay=true\n")
		}
	}
	joined := strings.Join(names, ", ")
	b.WriteString("\n[Proxy Group]\n节点选择 = select, 自动选择, DIRECT, " + joined + "\n自动选择 = url-test, " + joined + ", url=http://www.gstatic.com/generate_204, interval=300\n")
	b.WriteString("\n[Rule]\nGEOIP,CN,DIRECT\nFINAL,节点选择\n")
	return b.String(), true
}

// surgeSafe 把 Surge 配置里不能出现的分隔符替换为连字符，防入站名
// 或凭据注入额外参数/新行。正常生成的名字和凭据不含这些字符，
// 不受影响。
func surgeSafe(value string) string {
	return strings.NewReplacer(",", "-", "=", "-", "\r", "-", "\n", "-").Replace(strings.TrimSpace(value))
}

// surgePinParam 返回 Surge 的证书指纹参数（无 pin 时为空）。
func surgePinParam(node clientNode) string {
	pin := nodePinSHA256(node)
	if pin == "" {
		return ""
	}
	return ", server-cert-fingerprint-sha256=" + surgeSafe(pin)
}
