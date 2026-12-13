package config

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strings"
	"time"
)

const Version = "1.0.0"

// PanelLocation is the calendar timezone used for client expiry dates.
var PanelLocation = func() *time.Location {
	location, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		return time.FixedZone("CST", 8*3600)
	}
	return location
}()

type Runtime struct {
	DataDir          string
	Listen           string
	PanelPath        string
	SubscriptionPort int
	Domain           string
	CertificateType  string
	TLSCert          string
	TLSKey           string
	AdminUser        string
	AdminPassword    string
	SingBoxBin       string
	SingBoxConfig    string
	ManageSingBox    bool
	StatsPort        int
}

type State struct {
	Settings        Settings                   `json:"settings"`
	Inbounds        []Inbound                  `json:"inbounds"`
	Clients         []Client                   `json:"clients"`
	RelayTraffic    RelayTraffic               `json:"relayTraffic,omitempty"`
	TrafficCounters map[string]TrafficCounters `json:"trafficCounters,omitempty"`
	DailyUsage      []DailyUsage               `json:"dailyUsage,omitempty"`
	DailyDate       string                     `json:"dailyDate,omitempty"`
	DailyAnchor     int64                      `json:"dailyAnchor,omitempty"`
	Created         time.Time                  `json:"created"`
}

type DailyUsage struct {
	Date  string `json:"date"`
	Bytes int64  `json:"bytes"`
}

// RelayTraffic 是落地机上中转流量的累计：来源是中转入站专用账号的统计，
// 在面板上以“中转主机A”的名义展示，不占用一个真实客户端名额。
type RelayTraffic struct {
	UsedBytes        int64        `json:"usedBytes"`
	MonthlyUsedBytes int64        `json:"monthlyUsedBytes"`
	DailyUsedBytes   int64        `json:"dailyUsedBytes"`
	Month            string       `json:"month"`
	DailyDate        string       `json:"dailyDate"`
	DailyHistory     []DailyUsage `json:"dailyHistory,omitempty"`
}

type TrafficCounters struct {
	Upload   int64 `json:"upload"`
	Download int64 `json:"download"`
}

type Settings struct {
	Domain            string             `json:"domain"`
	SubscriptionPath  string             `json:"subscriptionPath"`
	RealityCandidates []RealityCandidate `json:"realityCandidates"`
	OutboundStrategy  string             `json:"outboundStrategy"`
	BlockedDomains    []string           `json:"blockedDomains"`
	BlockBitTorrent   bool               `json:"blockBitTorrent"`
	SiteDetailEnabled bool               `json:"siteDetailEnabled"`
	PingTargets       []PingTarget       `json:"pingTargets,omitempty"`
	MonthlyQuotaGB    int                `json:"monthlyQuotaGB,omitempty"`
	BandwidthMbps     int                `json:"bandwidthMbps,omitempty"`
	TrafficDirection  string             `json:"trafficDirection,omitempty"`
	Relay             RelaySettings      `json:"relay"`
	IPv6              IPv6Settings       `json:"ipv6"`
}

// IPv6Settings 是“指定网站走 IPv6”的配置：勾选的分类和自定义域名
// 走 prefer_ipv6 的专用出站，其余流量仍按全局出站策略。旧 state 无
// 此字段时零值即关闭，升级兼容。
type IPv6Settings struct {
	Enabled    bool     `json:"enabled"`
	Categories []string `json:"categories"`
	Domains    []string `json:"domains"`
}

// RelaySettings 是中转功能的配置：中转机用它连向落地机，落地机用它接中转机。
// 角色为 landing 时，Port/Username/Password 由面板首次开启时随机生成并固定下来。
type RelaySettings struct {
	Enabled    bool     `json:"enabled"`
	Role       string   `json:"role"` // transit（中转机）或 landing（落地机）
	Host       string   `json:"host"`
	Port       int      `json:"port"`
	Username   string   `json:"username"`
	Password   string   `json:"password"`
	Mode       string   `json:"mode"` // all（全部流量）或 categories（指定分类）
	Categories []string `json:"categories"`
}

type RealityCandidate struct {
	Host string `json:"host"`
	Port int    `json:"port"`
}

type PingTarget struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Address   string    `json:"address"`
	CreatedAt time.Time `json:"createdAt"`
}

type Inbound struct {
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
	PublicKey       string `json:"publicKey,omitempty"`
	PrivateKey      string `json:"privateKey,omitempty"`
	ShortID         string `json:"shortId,omitempty"`
	UpMbps          int    `json:"upMbps,omitempty"`
	DownMbps        int    `json:"downMbps,omitempty"`
	ObfsPassword    string `json:"obfsPassword,omitempty"`
	ServerPassword  string `json:"serverPassword,omitempty"`
	UseIPv6         bool   `json:"useIPv6,omitempty"`
	SelfSignedCert  bool   `json:"selfSignedCert,omitempty"`
}

type Client struct {
	ID                   string            `json:"id"`
	Username             string            `json:"username"`
	Relay                bool              `json:"relay,omitempty"`
	SubscriptionSuffix   string            `json:"subscriptionSuffix,omitempty"`
	InboundIDs           []string          `json:"inboundIds"`
	Credentials          map[string]string `json:"credentials"`
	TUICPasswords        map[string]string `json:"tuicPasswords,omitempty"`
	TotalLimitBytes      int64             `json:"totalLimitBytes"`
	MonthlyLimitBytes    int64             `json:"monthlyLimitBytes"`
	UsedBytes            int64             `json:"usedBytes"`
	UploadBytes          int64             `json:"uploadBytes"`
	DownloadBytes        int64             `json:"downloadBytes"`
	MonthlyUsedBytes     int64             `json:"monthlyUsedBytes"`
	MonthlyDownloadBytes int64             `json:"monthlyDownloadBytes,omitempty"`
	Month                string            `json:"month"`
	DailyLimitBytes      int64             `json:"dailyLimitBytes"`
	DailyUsedBytes       int64             `json:"dailyUsedBytes"`
	DailyDate            string            `json:"dailyDate,omitempty"`
	DailyHistory         []DailyUsage      `json:"dailyHistory,omitempty"`
	ExpiresAt            string            `json:"expiresAt,omitempty"`
	MaxOnlineIPs         int               `json:"maxOnlineIps"`
	SpeedLimitEnabled    bool              `json:"speedLimitEnabled,omitempty"`
	SpeedLimitKBps       int               `json:"speedLimitKBps,omitempty"`
	Paused               bool              `json:"paused"`
	LastActiveAt         time.Time         `json:"lastActiveAt,omitempty"`
	CreatedAt            time.Time         `json:"createdAt"`
}

// DefaultSpeedLimitKBps 是勾选限速后未填速度时用的默认值：100 KB/s，
// 普通 2MB 网页约 20 秒打开，重一点的 30 秒，能上网但刷视频卡。
const DefaultSpeedLimitKBps = 100

// MaxSpeedLimitKBps 是限速输入框的上限：100000 KB/s（约 800Mbps）。
const MaxSpeedLimitKBps = 100000

// EffectiveSpeedLimitKBps 返回该用户实际生效的限速（KB/s）：
// 未开启返回 0；开启但没填速度返回默认值。
func (c Client) EffectiveSpeedLimitKBps() int {
	if !c.SpeedLimitEnabled {
		return 0
	}
	if c.SpeedLimitKBps <= 0 {
		return DefaultSpeedLimitKBps
	}
	return c.SpeedLimitKBps
}

func DefaultState(domain string) State {
	candidates := []RealityCandidate{
		{Host: "www.cloudflare.com", Port: 443}, {Host: "www.microsoft.com", Port: 443},
		{Host: "www.apple.com", Port: 443}, {Host: "www.amazon.com", Port: 443},
		{Host: "www.bing.com", Port: 443}, {Host: "www.nvidia.com", Port: 443},
		{Host: "www.adobe.com", Port: 443}, {Host: "www.ibm.com", Port: 443},
		{Host: "www.oracle.com", Port: 443}, {Host: "www.mozilla.org", Port: 443},
	}
	return State{Settings: Settings{Domain: domain, SubscriptionPath: "/kota-sub", RealityCandidates: candidates, OutboundStrategy: "auto", MonthlyQuotaGB: 1000, BandwidthMbps: 500, TrafficDirection: "both"}, Inbounds: []Inbound{}, Clients: []Client{}, TrafficCounters: map[string]TrafficCounters{}, Created: time.Now().UTC()}
}

func NewID() string            { return randomHex(16) }
func RandomHex(n int) string   { return randomHex(n) }
func RandomToken(n int) string { return randomHex(n) }
func RandomLetters(n int) string {
	if n <= 0 {
		return ""
	}
	const alphabet = "abcdefghijklmnopqrstuvwxyz"
	limit := 256 - (256 % len(alphabet))
	output := make([]byte, n)
	for index := range output {
		for {
			var value [1]byte
			if _, err := rand.Read(value[:]); err != nil {
				panic(fmt.Sprintf("random source: %v", err))
			}
			if int(value[0]) < limit {
				output[index] = alphabet[int(value[0])%len(alphabet)]
				break
			}
		}
	}
	return string(output)
}
func RandomUUID() string {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		panic(fmt.Sprintf("random source: %v", err))
	}
	buf[6] = (buf[6] & 0x0f) | 0x40
	buf[8] = (buf[8] & 0x3f) | 0x80
	value := hex.EncodeToString(buf)
	return value[0:8] + "-" + value[8:12] + "-" + value[12:16] + "-" + value[16:20] + "-" + value[20:]
}
func ValidUUID(value string) bool {
	if len(value) != 36 || value[8] != '-' || value[13] != '-' || value[18] != '-' || value[23] != '-' {
		return false
	}
	decoded, err := hex.DecodeString(strings.ReplaceAll(value, "-", ""))
	return err == nil && len(decoded) == 16
}
func RandomBase64(bytes int) string {
	buf := make([]byte, bytes)
	if _, err := rand.Read(buf); err != nil {
		panic(fmt.Sprintf("random source: %v", err))
	}
	return base64.StdEncoding.EncodeToString(buf)
}

func randomHex(bytes int) string {
	buf := make([]byte, bytes)
	if _, err := rand.Read(buf); err != nil {
		panic(fmt.Sprintf("random source: %v", err))
	}
	return hex.EncodeToString(buf)
}

func NormalizePath(path string) string {
	path = strings.TrimSpace(path)
	path = strings.Trim(path, "/")
	if path == "" {
		return "/ptf"
	}
	return "/" + path
}

func (c Client) Active(now time.Time) bool {
	if c.Paused {
		return false
	}
	if c.ExpiresAt != "" {
		if expiry, err := time.ParseInLocation("2006-01-02", c.ExpiresAt, PanelLocation); err != nil || !now.Before(expiry.AddDate(0, 0, 1)) {
			return false
		}
	}
	if c.TotalLimitBytes > 0 && c.UsedBytes >= c.TotalLimitBytes {
		return false
	}
	// 月/日用量只在所属周期内有效：周期已翻转但后台还没清零时，
	// 过期用量不能继续挡人（清零由后台同步完成，这里只判断）。
	if c.MonthlyLimitBytes > 0 && (c.Month == "" || c.Month == now.In(PanelLocation).Format("2006-01")) && c.MonthlyUsedBytes >= c.MonthlyLimitBytes {
		return false
	}
	if c.DailyLimitBytes > 0 && (c.DailyDate == "" || c.DailyDate == now.In(PanelLocation).Format("2006-01-02")) && c.DailyUsedBytes >= c.DailyLimitBytes {
		return false
	}
	return true
}
