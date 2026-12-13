package app

import (
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/ptfpwcpzy/KotaUI/internal/config"
	"github.com/ptfpwcpzy/KotaUI/internal/proxy"
)

func validateClientInput(client config.Client) error {
	if !usernamePattern.MatchString(client.Username) {
		return errors.New("用户名仅允许 3–32 位字母、数字、下划线或连字符")
	}
	if len(client.InboundIDs) == 0 {
		return errors.New("至少选择一个入站")
	}
	if client.TotalLimitBytes < 0 || client.MonthlyLimitBytes < 0 || client.DailyLimitBytes < 0 || client.MaxOnlineIPs < 0 {
		return errors.New("流量配额和在线 IP 限制不能小于 0")
	}
	if client.SpeedLimitKBps < 0 || client.SpeedLimitKBps > config.MaxSpeedLimitKBps {
		return fmt.Errorf("限速速度必须在 0–%d KB/s 之间", config.MaxSpeedLimitKBps)
	}
	if client.ExpiresAt != "" {
		expiry, err := time.ParseInLocation("2006-01-02", client.ExpiresAt, config.PanelLocation)
		if err != nil || expiry.Year() > time.Now().In(config.PanelLocation).Year()+100 {
			return errors.New("有效期格式无效或超过 100 年")
		}
	}
	seen := make(map[string]struct{}, len(client.InboundIDs))
	for _, id := range client.InboundIDs {
		if id == "" {
			return errors.New("入站绑定无效")
		}
		if _, exists := seen[id]; exists {
			return errors.New("入站不能重复绑定")
		}
		seen[id] = struct{}{}
	}
	return nil
}

func validateInboundPort(inbounds []config.Inbound, candidate config.Inbound, excludeID string) error {
	for _, inbound := range inbounds {
		if inbound.ID == excludeID {
			continue
		}
		if inbound.Port == candidate.Port {
			return fmt.Errorf("端口 %d 已被入站 %q 使用", candidate.Port, inbound.Name)
		}
	}
	return nil
}

func reservedServicePorts(runtime config.Runtime) map[int]string {
	ports := map[int]string{}
	if runtime.SubscriptionPort > 0 {
		ports[runtime.SubscriptionPort] = "订阅服务"
	}
	if runtime.StatsPort > 0 {
		ports[runtime.StatsPort] = "流量统计"
		ports[proxy.ClashPort(runtime.StatsPort)] = "实时流量预览"
	}
	if _, port, err := net.SplitHostPort(runtime.Listen); err == nil {
		if value, convErr := strconv.Atoi(port); convErr == nil {
			ports[value] = "面板"
		}
	}
	return ports
}

func validateReservedPort(port int, runtime config.Runtime) error {
	if name, exists := reservedServicePorts(runtime)[port]; exists {
		return fmt.Errorf("端口 %d 已被%s占用", port, name)
	}
	return nil
}

// reservedServicePortsForState 在保留端口基础上加上中转落地端口：
// 落地 socks 入站与普通入站同在核心里监听，端口撞上核心起不来。
func reservedServicePortsForState(runtime config.Runtime, state config.State) map[int]string {
	ports := reservedServicePorts(runtime)
	if relay := state.Settings.Relay; relay.Enabled && relay.Role == "landing" && relay.Port > 0 {
		if _, exists := ports[relay.Port]; !exists {
			ports[relay.Port] = "中转落地"
		}
	}
	return ports
}

func validateReservedPortForState(port int, runtime config.Runtime, state config.State) error {
	if name, exists := reservedServicePortsForState(runtime, state)[port]; exists {
		return fmt.Errorf("端口 %d 已被%s占用", port, name)
	}
	return nil
}

// validateRelayLandingPort 校验启用落地时端口不与入站/保留端口冲突。
func validateRelayLandingPort(port int, runtime config.Runtime, state config.State) error {
	if err := validateReservedPort(port, runtime); err != nil {
		return err
	}
	for _, inbound := range state.Inbounds {
		if inbound.Port == port {
			return fmt.Errorf("中转落地端口 %d 已被入站 %q 使用", port, inbound.Name)
		}
	}
	return nil
}

// normalizeRelayHost 校验中转落地地址：合法 IP（IPv6 可带方括号，
// 存无括号形式供核心 server 字段用）或合法域名。
func normalizeRelayHost(raw string) (string, error) {
	host := strings.TrimSpace(raw)
	host = strings.TrimPrefix(strings.TrimSuffix(host, "]"), "[")
	if host == "" {
		return "", errors.New("中转机需要填写落地机地址")
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.String(), nil
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if len(host) > 253 {
		return "", errors.New("落地机地址无效")
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", errors.New("落地机地址无效")
		}
		for _, char := range label {
			if !(char >= 'a' && char <= 'z' || char >= '0' && char <= '9' || char == '-') {
				return "", errors.New("落地机地址无效")
			}
		}
	}
	return host, nil
}

// reservedPanelPaths 是面板自身已占用的路径前缀，面板路径与订阅路径
// 都不能落在这里，否则 ServeMux 注册重复 pattern 直接 panic。
var reservedPanelPaths = []string{"/health", "/api", "/assets", "/favicon.ico"}

func pathConflictsReserved(path string) bool {
	for _, reserved := range reservedPanelPaths {
		if path == reserved || strings.HasPrefix(path, reserved+"/") {
			return true
		}
	}
	return false
}

// validatePanelPath 校验面板路径不与已有路由重复、也不与订阅路径重叠。
func validatePanelPath(panelPath, subscriptionPath string) error {
	if pathConflictsReserved(panelPath) {
		return fmt.Errorf("面板路径 %s 与系统路由冲突，请换一个", panelPath)
	}
	if subscriptionPath != "" && (panelPath == subscriptionPath ||
		strings.HasPrefix(panelPath, subscriptionPath+"/") ||
		strings.HasPrefix(subscriptionPath, panelPath+"/")) {
		return fmt.Errorf("面板路径 %s 与订阅路径 %s 冲突，请换一个", panelPath, subscriptionPath)
	}
	return nil
}

// validSubscriptionPath 报告订阅路径是否可用：不与系统路由/面板路径冲突，
// 且只含安全字符（字母数字与 -_/.）。
func validSubscriptionPath(path, panelPath string) bool {
	if path == "" || pathConflictsReserved(path) {
		return false
	}
	if panelPath != "" && (path == panelPath ||
		strings.HasPrefix(path, panelPath+"/") ||
		strings.HasPrefix(panelPath, path+"/")) {
		return false
	}
	for _, char := range path {
		if !(char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' ||
			char >= '0' && char <= '9' || char == '/' || char == '-' || char == '_' || char == '.') {
			return false
		}
	}
	return !strings.Contains(path, "..")
}

func protocolDisplayName(protocol string) string {
	switch protocol {
	case "reality":
		return "VLESS Reality"
	case "hysteria2":
		return "Hysteria2"
	case "tuic":
		return "TUIC"
	case "shadowsocks2022":
		return "Shadowsocks 2022"
	default:
		return protocol
	}
}

func detachInboundFromClients(clients []config.Client, inboundID string) []config.Client {
	for i := range clients {
		client := &clients[i]
		kept := client.InboundIDs[:0]
		for _, id := range client.InboundIDs {
			if id != inboundID {
				kept = append(kept, id)
			}
		}
		client.InboundIDs = kept
		delete(client.Credentials, inboundID)
		delete(client.TUICPasswords, inboundID)
	}
	return clients
}
