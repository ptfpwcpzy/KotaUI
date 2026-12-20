package app

import (
	"errors"
	"net/http"
	"time"

	"github.com/ptfpwcpzy/KotaUI/internal/config"
)

// 面板页面只需要展示与编辑用的字段。私钥、入站服务端密钥、混淆密码、
// 客户端凭据、TUIC 密码和中转密码都不下发：订阅与核心配置仍由后端
// 用完整 state 生成，不受这里收敛的影响。显式列字段，state 以后新增
// 密钥字段也不会被顺手带出去。

type publicRelaySettings struct {
	Enabled     bool     `json:"enabled"`
	Role        string   `json:"role"`
	Host        string   `json:"host"`
	Port        int      `json:"port"`
	Username    string   `json:"username"`
	PasswordSet bool     `json:"passwordSet"`
	Mode        string   `json:"mode"`
	Categories  []string `json:"categories"`
}

type publicSettings struct {
	Domain            string                    `json:"domain"`
	SubscriptionPath  string                    `json:"subscriptionPath"`
	RealityCandidates []config.RealityCandidate `json:"realityCandidates"`
	OutboundStrategy  string                    `json:"outboundStrategy"`
	BlockedDomains    []string                  `json:"blockedDomains"`
	BlockBitTorrent   bool                      `json:"blockBitTorrent"`
	SiteDetailEnabled bool                      `json:"siteDetailEnabled"`
	PingTargets       []config.PingTarget       `json:"pingTargets,omitempty"`
	MonthlyQuotaGB    int                       `json:"monthlyQuotaGB,omitempty"`
	BandwidthMbps     int                       `json:"bandwidthMbps,omitempty"`
	TrafficDirection  string                    `json:"trafficDirection,omitempty"`
	Relay             publicRelaySettings       `json:"relay"`
	IPv6              config.IPv6Settings       `json:"ipv6"`
}

type publicInbound struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	Type            string `json:"type"`
	Listen          string `json:"listen"`
	Port            int    `json:"port"`
	Enabled         bool   `json:"enabled"`
	Network         string `json:"network,omitempty"`
	HandshakeServer string `json:"handshakeServer,omitempty"`
	HandshakePort   int    `json:"handshakePort,omitempty"`
	SNI             string `json:"sni,omitempty"`
	UpMbps          int    `json:"upMbps,omitempty"`
	DownMbps        int    `json:"downMbps,omitempty"`
	ObfsEnabled     bool   `json:"obfsEnabled"`
	UseIPv6         bool   `json:"useIPv6,omitempty"`
	SelfSignedCert  bool   `json:"selfSignedCert,omitempty"`
}

type publicClient struct {
	ID                   string              `json:"id"`
	Username             string              `json:"username"`
	Relay                bool                `json:"relay,omitempty"`
	SubscriptionSuffix   string              `json:"subscriptionSuffix,omitempty"`
	InboundIDs           []string            `json:"inboundIds"`
	TotalLimitBytes      int64               `json:"totalLimitBytes"`
	MonthlyLimitBytes    int64               `json:"monthlyLimitBytes"`
	UsedBytes            int64               `json:"usedBytes"`
	UploadBytes          int64               `json:"uploadBytes"`
	DownloadBytes        int64               `json:"downloadBytes"`
	MonthlyUsedBytes     int64               `json:"monthlyUsedBytes"`
	MonthlyDownloadBytes int64               `json:"monthlyDownloadBytes,omitempty"`
	Month                string              `json:"month"`
	DailyLimitBytes      int64               `json:"dailyLimitBytes"`
	DailyUsedBytes       int64               `json:"dailyUsedBytes"`
	DailyDate            string              `json:"dailyDate,omitempty"`
	DailyHistory         []config.DailyUsage `json:"dailyHistory,omitempty"`
	ExpiresAt            string              `json:"expiresAt,omitempty"`
	MaxOnlineIPs         int                 `json:"maxOnlineIps"`
	SpeedLimitEnabled    bool                `json:"speedLimitEnabled,omitempty"`
	SpeedLimitKBps       int                 `json:"speedLimitKBps,omitempty"`
	Paused               bool                `json:"paused"`
	LastActiveAt         time.Time           `json:"lastActiveAt,omitempty"`
	CreatedAt            time.Time           `json:"createdAt"`
}

type publicState struct {
	Settings     publicSettings      `json:"settings"`
	Inbounds     []publicInbound     `json:"inbounds"`
	Clients      []publicClient      `json:"clients"`
	RelayTraffic config.RelayTraffic `json:"relayTraffic,omitempty"`
	DailyUsage   []config.DailyUsage `json:"dailyUsage,omitempty"`
	DailyDate    string              `json:"dailyDate,omitempty"`
	Created      time.Time           `json:"created"`
}

func toPublicSettings(settings config.Settings) publicSettings {
	relay := settings.Relay
	return publicSettings{
		Domain:            settings.Domain,
		SubscriptionPath:  settings.SubscriptionPath,
		RealityCandidates: settings.RealityCandidates,
		OutboundStrategy:  settings.OutboundStrategy,
		BlockedDomains:    settings.BlockedDomains,
		BlockBitTorrent:   settings.BlockBitTorrent,
		SiteDetailEnabled: settings.SiteDetailEnabled,
		PingTargets:       settings.PingTargets,
		MonthlyQuotaGB:    settings.MonthlyQuotaGB,
		BandwidthMbps:     settings.BandwidthMbps,
		TrafficDirection:  settings.TrafficDirection,
		Relay: publicRelaySettings{
			Enabled:     relay.Enabled,
			Role:        relay.Role,
			Host:        relay.Host,
			Port:        relay.Port,
			Username:    relay.Username,
			PasswordSet: relay.Password != "",
			Mode:        relay.Mode,
			Categories:  relay.Categories,
		},
		IPv6: settings.IPv6,
	}
}

func toPublicInbound(inbound config.Inbound) publicInbound {
	return publicInbound{
		ID:              inbound.ID,
		Name:            inbound.Name,
		Type:            inbound.Type,
		Listen:          inbound.Listen,
		Port:            inbound.Port,
		Enabled:         inbound.Enabled,
		Network:         inbound.Network,
		HandshakeServer: inbound.HandshakeServer,
		HandshakePort:   inbound.HandshakePort,
		SNI:             inbound.SNI,
		UpMbps:          inbound.UpMbps,
		DownMbps:        inbound.DownMbps,
		ObfsEnabled:     inbound.ObfsPassword != "",
		UseIPv6:         inbound.UseIPv6,
		SelfSignedCert:  inbound.SelfSignedCert,
	}
}

func toPublicInbounds(inbounds []config.Inbound) []publicInbound {
	out := make([]publicInbound, 0, len(inbounds))
	for _, inbound := range inbounds {
		out = append(out, toPublicInbound(inbound))
	}
	return out
}

func toPublicClient(client config.Client) publicClient {
	return publicClient{
		ID:                   client.ID,
		Username:             client.Username,
		Relay:                client.Relay,
		SubscriptionSuffix:   client.SubscriptionSuffix,
		InboundIDs:           client.InboundIDs,
		TotalLimitBytes:      client.TotalLimitBytes,
		MonthlyLimitBytes:    client.MonthlyLimitBytes,
		UsedBytes:            client.UsedBytes,
		UploadBytes:          client.UploadBytes,
		DownloadBytes:        client.DownloadBytes,
		MonthlyUsedBytes:     client.MonthlyUsedBytes,
		MonthlyDownloadBytes: client.MonthlyDownloadBytes,
		Month:                client.Month,
		DailyLimitBytes:      client.DailyLimitBytes,
		DailyUsedBytes:       client.DailyUsedBytes,
		DailyDate:            client.DailyDate,
		DailyHistory:         client.DailyHistory,
		ExpiresAt:            client.ExpiresAt,
		MaxOnlineIPs:         client.MaxOnlineIPs,
		SpeedLimitEnabled:    client.SpeedLimitEnabled,
		SpeedLimitKBps:       client.SpeedLimitKBps,
		Paused:               client.Paused,
		LastActiveAt:         client.LastActiveAt,
		CreatedAt:            client.CreatedAt,
	}
}

func toPublicClients(clients []config.Client) []publicClient {
	out := make([]publicClient, 0, len(clients))
	for _, client := range clients {
		out = append(out, toPublicClient(client))
	}
	return out
}

func toPublicState(state config.State) publicState {
	return publicState{
		Settings:     toPublicSettings(state.Settings),
		Inbounds:     toPublicInbounds(state.Inbounds),
		Clients:      toPublicClients(state.Clients),
		RelayTraffic: state.RelayTraffic,
		DailyUsage:   state.DailyUsage,
		DailyDate:    state.DailyDate,
		Created:      state.Created,
	}
}

// relayPassword 按需单独取中转密码（设置页复制落地密码用）：
// 密码不进 /api/state，只在已登录用户点复制时经这个端点下发一次。
func (a *App) relayPassword(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w)
		return
	}
	w.Header().Set("cache-control", "no-store")
	writeJSON(w, http.StatusOK, map[string]string{"password": a.store.Snapshot().Settings.Relay.Password})
}

// rotateRelayPassword 轮换落地机中转密码：生成 16 字节随机新密码，
// 经 mutate 提交并重启核心（失败自动回滚），新密码只在响应里下发
// 一次。轮换后中转机那边必须填新密码才能连。中转机角色不允许在
// 本机轮换（密码是落地机发的，本地改了只会断连）。
func (a *App) rotateRelayPassword(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w)
		return
	}
	w.Header().Set("cache-control", "no-store")
	password := config.RandomHex(16)
	err := a.mutate(func(s *config.State) error {
		if s.Settings.Relay.Role != "landing" {
			return errors.New("只有落地机可以轮换中转密码")
		}
		s.Settings.Relay.Password = password
		return nil
	})
	if err != nil {
		badRequest(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"password": password})
}
