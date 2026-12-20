package app

import (
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"reflect"
	"sort"
	"strings"

	"github.com/ptfpwcpzy/KotaUI/internal/config"
	"github.com/ptfpwcpzy/KotaUI/internal/proxy"
)

func (a *App) settings(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		writeJSON(w, http.StatusOK, toPublicSettings(a.store.Snapshot().Settings))
		return
	}
	if r.Method != http.MethodPut {
		methodNotAllowed(w)
		return
	}
	var incoming settingsUpdateRequest
	if err := decodeJSON(r, &incoming); err != nil {
		badRequest(w, err)
		return
	}
	if incoming.RealityCandidates != nil {
		candidates, err := normalizeRealityCandidates(incoming.RealityCandidates)
		if err != nil {
			badRequest(w, err)
			return
		}
		incoming.RealityCandidates = candidates
	}
	if incoming.OutboundStrategy != "" {
		strategy, err := normalizeOutboundStrategy(incoming.OutboundStrategy)
		if err != nil {
			badRequest(w, err)
			return
		}
		incoming.OutboundStrategy = strategy
	}
	if incoming.BlockedDomains != nil {
		domains, err := normalizeBlockedDomains(incoming.BlockedDomains)
		if err != nil {
			badRequest(w, err)
			return
		}
		incoming.BlockedDomains = domains
	}
	if incoming.Relay != nil {
		relay, err := a.normalizeRelay(*incoming.Relay)
		if err != nil {
			badRequest(w, err)
			return
		}
		incoming.Relay = &relay
	}
	if incoming.IPv6 != nil {
		ipv6, err := normalizeIPv6(*incoming.IPv6)
		if err != nil {
			badRequest(w, err)
			return
		}
		incoming.IPv6 = &ipv6
	}
	current := a.store.Snapshot().Settings
	dashboardChanged := dashboardSettingsChanged(current, incoming)
	outboundChanged := incoming.OutboundStrategy != "" && incoming.OutboundStrategy != current.OutboundStrategy
	candidatesChanged := incoming.RealityCandidates != nil && !reflect.DeepEqual(incoming.RealityCandidates, current.RealityCandidates)
	blockedDomainsChanged := incoming.BlockedDomains != nil && !reflect.DeepEqual(incoming.BlockedDomains, current.BlockedDomains)
	blockBitTorrentChanged := incoming.BlockBitTorrent != nil && *incoming.BlockBitTorrent != current.BlockBitTorrent
	relayChanged := incoming.Relay != nil && !reflect.DeepEqual(normalizeRelayCurrent(*incoming.Relay), normalizeRelayCurrent(current.Relay))
	ipv6Changed := incoming.IPv6 != nil && !reflect.DeepEqual(*incoming.IPv6, normalizeIPv6Current(current.IPv6))
	siteDetailChanged := incoming.SiteDetailEnabled != nil && *incoming.SiteDetailEnabled != current.SiteDetailEnabled
	requiresCoreApply := outboundChanged || blockedDomainsChanged || blockBitTorrentChanged || relayChanged || ipv6Changed
	if !requiresCoreApply {
		if !candidatesChanged && !dashboardChanged && !siteDetailChanged {
			writeJSON(w, http.StatusOK, map[string]any{"settings": toPublicSettings(current), "applied": true, "message": "设置没有变化，当前配置已生效。"})
			return
		}
		if a.updateIsRunning() || a.settingsApplyInProgress() {
			serverError(w, errors.New("维护任务正在执行，暂不能保存设置"))
			return
		}
		a.mutateMu.Lock()
		err := a.store.Update(func(s *config.State) error {
			if incoming.RealityCandidates != nil {
				s.Settings.RealityCandidates = incoming.RealityCandidates
			}
			if incoming.SiteDetailEnabled != nil {
				s.Settings.SiteDetailEnabled = *incoming.SiteDetailEnabled
			}
			applyDashboardSettings(&s.Settings, incoming)
			return nil
		})
		a.mutateMu.Unlock()
		if err != nil {
			serverError(w, err)
			return
		}
		message := "仪表盘设置已保存。"
		if candidatesChanged {
			message = "设置已保存，不需要重启 sing-box 核心。"
		}
		writeJSON(w, http.StatusOK, map[string]any{"settings": toPublicSettings(a.store.Snapshot().Settings), "applied": true, "message": message})
		return
	}
	err := a.startSettingsApply(func(s *config.State) error {
		// 落盘时按最新 state 复查落地冲突，防 normalize 与提交之间
		// 有入站/客户端被改出冲突。
		if incoming.Relay != nil && incoming.Relay.Enabled && incoming.Relay.Role == "landing" {
			if err := a.validateRelayLanding(*incoming.Relay, *s); err != nil {
				return err
			}
		}
		if incoming.RealityCandidates != nil {
			s.Settings.RealityCandidates = incoming.RealityCandidates
		}
		if incoming.OutboundStrategy != "" {
			s.Settings.OutboundStrategy = incoming.OutboundStrategy
		}
		if incoming.BlockedDomains != nil {
			s.Settings.BlockedDomains = incoming.BlockedDomains
		}
		if incoming.BlockBitTorrent != nil {
			s.Settings.BlockBitTorrent = *incoming.BlockBitTorrent
		}
		if incoming.Relay != nil {
			s.Settings.Relay = *incoming.Relay
		}
		if incoming.IPv6 != nil {
			s.Settings.IPv6 = *incoming.IPv6
		}
		if incoming.SiteDetailEnabled != nil {
			s.Settings.SiteDetailEnabled = *incoming.SiteDetailEnabled
		}
		applyDashboardSettings(&s.Settings, incoming)
		return nil
	})
	if err != nil {
		serverError(w, err)
		return
	}
	settings := toPublicSettings(a.store.Snapshot().Settings)
	writeJSON(w, http.StatusAccepted, map[string]any{"settings": settings, "applied": false, "message": "访问控制设置已保存，正在重启 sing-box 核心并检查恢复。"})
}

// settingsApplyStatusHandler 供前端轮询设置应用任务：是否还在执行、最近一次是否失败。
func (a *App) settingsApplyStatusHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w)
		return
	}
	applying, applyErr := a.settingsApplyStatus()
	writeJSON(w, http.StatusOK, map[string]any{"applying": applying, "error": applyErr})
}

type settingsUpdateRequest struct {
	RealityCandidates []config.RealityCandidate `json:"realityCandidates"`
	OutboundStrategy  string                    `json:"outboundStrategy"`
	BlockedDomains    []string                  `json:"blockedDomains"`
	BlockBitTorrent   *bool                     `json:"blockBitTorrent"`
	SiteDetailEnabled *bool                     `json:"siteDetailEnabled"`
	MonthlyQuotaGB    *int                      `json:"monthlyQuotaGB"`
	BandwidthMbps     *int                      `json:"bandwidthMbps"`
	TrafficDirection  *string                   `json:"trafficDirection"`
	Relay             *config.RelaySettings     `json:"relay"`
	IPv6              *config.IPv6Settings      `json:"ipv6"`
}

func dashboardQuota(v int) int {
	if v < 1 {
		return 1000
	}
	if v > 1000000 {
		return 1000000
	}
	return v
}

func dashboardBandwidth(v int) int {
	if v < 1 {
		return 500
	}
	if v > 100000 {
		return 100000
	}
	return v
}

func dashboardDirection(v string) string {
	if strings.TrimSpace(v) == "down" {
		return "down"
	}
	return "both"
}

func applyDashboardSettings(s *config.Settings, incoming settingsUpdateRequest) {
	if incoming.MonthlyQuotaGB != nil {
		s.MonthlyQuotaGB = dashboardQuota(*incoming.MonthlyQuotaGB)
	}
	if incoming.BandwidthMbps != nil {
		s.BandwidthMbps = dashboardBandwidth(*incoming.BandwidthMbps)
	}
	if incoming.TrafficDirection != nil {
		s.TrafficDirection = dashboardDirection(*incoming.TrafficDirection)
	}
}

func dashboardSettingsChanged(current config.Settings, incoming settingsUpdateRequest) bool {
	if incoming.MonthlyQuotaGB != nil && dashboardQuota(*incoming.MonthlyQuotaGB) != dashboardQuota(current.MonthlyQuotaGB) {
		return true
	}
	if incoming.BandwidthMbps != nil && dashboardBandwidth(*incoming.BandwidthMbps) != dashboardBandwidth(current.BandwidthMbps) {
		return true
	}
	if incoming.TrafficDirection != nil && dashboardDirection(*incoming.TrafficDirection) != dashboardDirection(current.TrafficDirection) {
		return true
	}
	return false
}

func normalizeBlockedDomains(values []string) ([]string, error) {
	return normalizeDomainList(values, "黑名单域名")
}

func normalizeDomainList(values []string, label string) ([]string, error) {
	if len(values) > 256 {
		return nil, fmt.Errorf("%s最多 256 个", label)
	}
	seen := make(map[string]bool, len(values))
	domains := make([]string, 0, len(values))
	for _, value := range values {
		host, err := normalizeSNIHost(value)
		if err != nil {
			return nil, fmt.Errorf("%s无效：%w", label, err)
		}
		if seen[host] {
			continue
		}
		seen[host] = true
		domains = append(domains, host)
	}
	sort.Strings(domains)
	return domains, nil
}

func normalizeRealityCandidates(values []config.RealityCandidate) ([]config.RealityCandidate, error) {
	if len(values) > 64 {
		return nil, errors.New("候选伪装域名最多 64 个")
	}
	seen := make(map[string]bool, len(values))
	out := make([]config.RealityCandidate, 0, len(values))
	for _, value := range values {
		host, err := normalizeSNIHost(value.Host)
		if err != nil {
			return nil, err
		}
		if seen[host] {
			continue
		}
		seen[host] = true
		out = append(out, config.RealityCandidate{Host: host, Port: 443})
	}
	return out, nil
}

func normalizeOutboundStrategy(value string) (string, error) {
	value = strings.TrimSpace(value)
	switch value {
	case "auto", "prefer_ipv4", "prefer_ipv6", "ipv4_only", "ipv6_only":
		return value, nil
	default:
		return "", errors.New("出站网络策略无效")
	}
}

// normalizeIPv6 校验“指定网站走 IPv6”：分类必须是已知 id，自定义域名
// 与黑名单同款校验；关闭时也校验并保留勾选，重新打开不用重填。
func normalizeIPv6(incoming config.IPv6Settings) (config.IPv6Settings, error) {
	categories := make([]string, 0, len(incoming.Categories))
	seen := make(map[string]bool, len(incoming.Categories))
	for _, id := range incoming.Categories {
		if !proxy.RelayCategoryKnown(id) {
			return config.IPv6Settings{}, fmt.Errorf("IPv6 分类无效：%s", id)
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		categories = append(categories, id)
	}
	domains, err := normalizeDomainList(incoming.Domains, "IPv6 域名")
	if err != nil {
		return config.IPv6Settings{}, err
	}
	return config.IPv6Settings{Enabled: incoming.Enabled, Categories: categories, Domains: domains}, nil
}

// normalizeIPv6Current 把已存配置的 nil 切片归一成空切片，供变更比对，
// 免得旧 state（无 ipv6 字段）每次保存都被误判为变更。
func normalizeIPv6Current(current config.IPv6Settings) config.IPv6Settings {
	if current.Categories == nil {
		current.Categories = []string{}
	}
	if current.Domains == nil {
		current.Domains = []string{}
	}
	return current
}

// normalizeRelayCurrent 把 nil 分类归一成空切片供变更比对，免得
// 旧 state 每次保存都被误判为中转变更、平白重启核心。
func normalizeRelayCurrent(relay config.RelaySettings) config.RelaySettings {
	if relay.Categories == nil {
		relay.Categories = []string{}
	}
	return relay
}

// normalizeRelay 校验中转配置：关闭时保留已存配置（只关开关，不清字段，
// 重新开启不用重填）；落地机首次开启时随机生成端口和账号并固定下来，
// 关了再开凭据不变。
func (a *App) normalizeRelay(incoming config.RelaySettings) (config.RelaySettings, error) {
	snapshot := a.store.Snapshot()
	previous := snapshot.Settings.Relay
	if !incoming.Enabled {
		return mergeDisabledRelay(previous, incoming), nil
	}
	relay := incoming
	relay.Host = strings.TrimSpace(relay.Host)
	relay.Username = strings.TrimSpace(relay.Username)
	relay.Password = strings.TrimSpace(relay.Password)
	switch relay.Role {
	case "":
		relay.Role = "transit"
	case "transit", "landing":
	default:
		return config.RelaySettings{}, errors.New("中转角色无效")
	}
	switch relay.Mode {
	case "":
		relay.Mode = "all"
	case "all", "categories":
	default:
		return config.RelaySettings{}, errors.New("中转流量模式无效")
	}
	// 启用中转且指定分类时与 IPv6 同口径：未知分类直接报错，
	// 不能静默过滤后变成“以为在中转、实际没中转”。
	categories := make([]string, 0, len(relay.Categories))
	seen := make(map[string]bool, len(relay.Categories))
	for _, id := range relay.Categories {
		if !proxy.RelayCategoryKnown(id) {
			if relay.Mode == "categories" {
				return config.RelaySettings{}, fmt.Errorf("中转分类无效：%s", id)
			}
			continue
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		categories = append(categories, id)
	}
	relay.Categories = categories
	if relay.Role == "transit" && relay.Mode == "categories" && len(categories) == 0 {
		return config.RelaySettings{}, errors.New("中转指定分类模式至少选择一个分类")
	}
	if relay.Role == "transit" {
		host, err := normalizeRelayHost(relay.Host)
		if err != nil {
			return config.RelaySettings{}, err
		}
		relay.Host = host
		if relay.Port < 1 || relay.Port > 65535 {
			return config.RelaySettings{}, errors.New("中转端口无效")
		}
		// 密码不下发到页面，密码框留空表示不变：保留已存的中转密码。
		if relay.Password == "" && previous.Role == "transit" {
			relay.Password = previous.Password
		}
		if relay.Username == "" || relay.Password == "" {
			return config.RelaySettings{}, errors.New("中转机需要填写落地机账号和密码")
		}
		return relay, nil
	}
	// 落地机凭据已齐全就原样保留（包括之前关闭保留下来的），不重新随机，
	// 免得中转机那边填的账号失效。只有缺失的字段才补生成。
	if previous.Role == "landing" && previous.Port >= 1 && previous.Port <= 65535 && previous.Username != "" && previous.Password != "" {
		relay.Port = previous.Port
		relay.Username = previous.Username
		relay.Password = previous.Password
		if err := a.validateRelayLanding(relay, snapshot); err != nil {
			return config.RelaySettings{}, err
		}
		return relay, nil
	}
	used := map[int]bool{}
	for _, inbound := range snapshot.Inbounds {
		used[inbound.Port] = true
	}
	for port := range reservedServicePorts(a.runtime) {
		used[port] = true
	}
	if relay.Port < 1 || relay.Port > 65535 {
		if previous.Role == "landing" && previous.Port >= 1 && previous.Port <= 65535 {
			relay.Port = previous.Port
		} else {
			port, err := randomRelayPort(used)
			if err != nil {
				return config.RelaySettings{}, err
			}
			relay.Port = port
		}
	}
	if relay.Username == "" {
		if previous.Role == "landing" && previous.Username != "" {
			relay.Username = previous.Username
		} else {
			relay.Username = "relay-" + config.RandomLetters(6)
			for relayUsernameTaken(relay.Username, snapshot) {
				relay.Username = "relay-" + config.RandomLetters(6)
			}
		}
	}
	if relay.Password == "" {
		if previous.Role == "landing" && previous.Password != "" {
			relay.Password = previous.Password
		} else {
			relay.Password = config.RandomHex(16) // 16 字节随机（32 hex），旧版 7 字节太短
		}
	}
	if err := a.validateRelayLanding(relay, snapshot); err != nil {
		return config.RelaySettings{}, err
	}
	return relay, nil
}

// validateRelayLanding 启用落地前的冲突校验：端口不能撞入站/保留端口，
// 账号不能与已有客户端重名（否则流量统计双记到同一用户名下）。
func (a *App) validateRelayLanding(relay config.RelaySettings, snapshot config.State) error {
	if err := validateRelayLandingPort(relay.Port, a.runtime, snapshot); err != nil {
		return err
	}
	if relayUsernameTaken(relay.Username, snapshot) {
		return fmt.Errorf("中转账号 %q 与已有客户端重名，请先改客户端用户名", relay.Username)
	}
	return nil
}

func relayUsernameTaken(username string, snapshot config.State) bool {
	for _, client := range snapshot.Clients {
		if client.Username == username {
			return true
		}
	}
	return false
}

// mergeDisabledRelay 关闭中转时保留配置：以已存为底，叠加 incoming 的
// 非空字段，空字段绝不覆盖已存值（前端关闭时可能发空 host 等回显值）。
// 关闭状态不校验必填，非法 role/mode 回落已存或默认，未知分类过滤掉。
func mergeDisabledRelay(previous, incoming config.RelaySettings) config.RelaySettings {
	relay := previous
	relay.Enabled = false
	if host := strings.TrimSpace(incoming.Host); host != "" {
		relay.Host = host
	}
	if incoming.Port >= 1 && incoming.Port <= 65535 {
		relay.Port = incoming.Port
	}
	if username := strings.TrimSpace(incoming.Username); username != "" {
		relay.Username = username
	}
	if password := strings.TrimSpace(incoming.Password); password != "" {
		relay.Password = password
	}
	// 已存角色合法时关闭不改角色：前端回显问题会把落地机发成 transit，
	// 若照单全收，重新开启时凭据就对不上了；换角色在开启时生效。
	if relay.Role != "transit" && relay.Role != "landing" {
		if incoming.Role == "transit" || incoming.Role == "landing" {
			relay.Role = incoming.Role
		} else {
			relay.Role = "transit"
		}
	}
	switch incoming.Mode {
	case "all", "categories":
		relay.Mode = incoming.Mode
	default:
		if relay.Mode != "all" && relay.Mode != "categories" {
			relay.Mode = "all"
		}
	}
	categories := make([]string, 0, len(incoming.Categories))
	for _, id := range incoming.Categories {
		if proxy.RelayCategoryKnown(id) {
			categories = append(categories, id)
		}
	}
	if len(categories) > 0 {
		relay.Categories = categories
	}
	return relay
}

func randomRelayPort(used map[int]bool) (int, error) {
	for range 100 {
		value, err := rand.Int(rand.Reader, big.NewInt(55536))
		if err != nil {
			return 0, errors.New("无法生成中转端口")
		}
		port := 10000 + int(value.Int64())
		if !used[port] {
			return port, nil
		}
	}
	return 0, errors.New("无法生成中转端口")
}
