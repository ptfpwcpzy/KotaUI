package app

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ptfpwcpzy/KotaUI/internal/config"
	"github.com/ptfpwcpzy/KotaUI/internal/system"
)

type certificateInfo struct {
	Present   bool   `json:"present"`
	Valid     bool   `json:"valid"`
	Days      int    `json:"days"`
	ExpiresAt string `json:"expiresAt,omitempty"`
	Message   string `json:"message"`
}

type healthHint struct {
	Level  string `json:"level"`
	Title  string `json:"title"`
	Detail string `json:"detail"`
	Target string `json:"target"`
}

// 在线窗口须明显大于 15 秒流量同步间隔：活跃连接在两次同步间
// 可能没有流量增量，窗口太短会把正在用的用户误报为不在线。
const onlineActivityWindow = 45 * time.Second

// splitHostAddresses 把地址字符串分成 IPv4/IPv6 两组：去掉回环、链路本地、
// 组播和非法地址，去掉掩码和 zone 后缀，去重并排序。
func splitHostAddresses(addrs []string) (ipv4, ipv6 []string) {
	seen4, seen6 := map[string]bool{}, map[string]bool{}
	for _, raw := range addrs {
		text := raw
		if i := strings.Index(text, "/"); i >= 0 {
			text = text[:i]
		}
		if i := strings.Index(text, "%"); i >= 0 {
			text = text[:i]
		}
		ip := net.ParseIP(strings.TrimSpace(text))
		if ip == nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsMulticast() {
			continue
		}
		if ip.To4() != nil {
			if !seen4[ip.String()] {
				seen4[ip.String()] = true
				ipv4 = append(ipv4, ip.String())
			}
		} else {
			if !seen6[ip.String()] {
				seen6[ip.String()] = true
				ipv6 = append(ipv6, ip.String())
			}
		}
	}
	sort.Strings(ipv4)
	sort.Strings(ipv6)
	return ipv4, ipv6
}

// hostAddresses 返回主机各网卡上的 IPv4/IPv6 地址（不含回环与链路本地）。
func hostAddresses() (ipv4, ipv6 []string) {
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil, nil
	}
	raw := []string{}
	for _, iface := range interfaces {
		if iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			raw = append(raw, addr.String())
		}
	}
	return splitHostAddresses(raw)
}

func recordedUptime(path string, now time.Time) int64 {
	body, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	started, err := strconv.ParseInt(strings.TrimSpace(string(body)), 10, 64)
	if err != nil || started <= 0 {
		return 0
	}
	elapsed := now.Sub(time.Unix(started, 0))
	if elapsed <= 0 {
		return 0
	}
	return int64(elapsed.Seconds())
}

func coreUptimeSeconds(now time.Time, bootSeconds float64) int64 {
	if u := managedSingBoxProcessUptime(bootSeconds); u > 0 {
		return u
	}
	if u := recordedUptime("/run/kotaui-singbox.started", now); u > 0 {
		return u
	}
	if stamp := serviceActiveUnix("kotaui-singbox"); stamp > 0 {
		elapsed := now.Unix() - stamp
		if elapsed > 0 {
			return elapsed
		}
	}
	return 0
}

func managedSingBoxProcessUptime(bootSeconds float64) int64 {
	pid := singBoxServicePID()
	if pid <= 0 {
		return 0
	}
	return singBoxProcessUptimeFromProc("/proc", pid, bootSeconds)
}

func singBoxServicePID() int {
	if systemdAvailable() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		out, err := exec.CommandContext(ctx, "systemctl", "show", "kotaui-singbox", "--property=MainPID", "--value").Output()
		cancel()
		if err != nil {
			return 0
		}
		return parseProcessID(out)
	}
	return processIDFromFile("/run/kotaui-singbox.pid")
}

func parseProcessID(raw []byte) int {
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 0 {
		return 0
	}
	return pid
}

func processIDFromFile(path string) int {
	body, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	return parseProcessID(body)
}

func processUptimeFromProc(procRoot string, pid int, bootSeconds float64) int64 {
	if pid <= 0 || bootSeconds <= 0 {
		return 0
	}
	processDir := filepath.Join(procRoot, strconv.Itoa(pid))
	ticks := procStartTicks(filepath.Join(processDir, "stat"))
	return uptimeFromStartTicks(ticks, 100, bootSeconds)
}

func singBoxProcessUptimeFromProc(procRoot string, pid int, bootSeconds float64) int64 {
	if pid <= 0 {
		return 0
	}
	cmd, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "cmdline"))
	if err != nil || !isManagedSingBox(cmd) {
		return 0
	}
	return processUptimeFromProc(procRoot, pid, bootSeconds)
}

func panelUptimeSeconds(startedAt time.Time, bootSeconds float64) int64 {
	// Use the same kernel process-start clock as the core, so simultaneous
	// starts are compared on the same time base rather than mixing clocks.
	if elapsed := processUptimeFromProc("/proc", os.Getpid(), bootSeconds); elapsed > 0 {
		return elapsed
	}
	if elapsed := time.Since(startedAt); elapsed > 0 {
		return int64(elapsed.Seconds())
	}
	return 0
}

func isManagedSingBox(raw []byte) bool {
	text := strings.ToLower(string(bytes.ReplaceAll(raw, []byte{0}, []byte{' '})))
	return strings.Contains(text, "sing-box") && strings.Contains(text, " run")
}

func procBootSeconds() float64 {
	body, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return 0
	}
	fields := strings.Fields(string(body))
	if len(fields) == 0 {
		return 0
	}
	boot, err := strconv.ParseFloat(fields[0], 64)
	if err != nil || boot <= 0 {
		return 0
	}
	return boot
}

func procStartTicks(path string) int64 {
	body, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	text := string(body)
	end := strings.LastIndex(text, ")")
	if end < 0 || end+1 >= len(text) {
		return 0
	}
	fields := strings.Fields(text[end+1:])
	// starttime is field 22 of /proc/pid/stat. Fields 1-2 are before ")".
	if len(fields) < 20 {
		return 0
	}
	ticks, err := strconv.ParseInt(fields[19], 10, 64)
	if err != nil || ticks <= 0 {
		return 0
	}
	return ticks
}

func uptimeFromStartTicks(startTicks int64, clk int64, bootSeconds float64) int64 {
	if startTicks <= 0 || clk <= 0 || bootSeconds <= 0 {
		return 0
	}
	elapsed := int64(bootSeconds - float64(startTicks)/float64(clk))
	if elapsed < 1 {
		return 1
	}
	return elapsed
}

func serviceActiveUnix(unit string) int64 {
	if !systemdAvailable() {
		return 0
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	out, err := exec.CommandContext(ctx, "systemctl", "show", unit, "--property=ActiveEnterTimestampUSec", "--value").Output()
	cancel()
	if err != nil {
		return 0
	}
	usec, err := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
	if err != nil || usec <= 0 {
		return 0
	}
	return usec / 1_000_000
}

func recentOnlineUsers(clients []config.Client, now time.Time) []map[string]any {
	users := make([]config.Client, 0, 5)
	for _, client := range clients {
		if client.Paused || !client.Active(now) || client.LastActiveAt.IsZero() || now.Sub(client.LastActiveAt) > onlineActivityWindow {
			continue
		}
		users = append(users, client)
	}
	sort.Slice(users, func(i, j int) bool { return users[i].LastActiveAt.After(users[j].LastActiveAt) })
	if len(users) > 5 {
		users = users[:5]
	}
	out := make([]map[string]any, 0, len(users))
	for _, client := range users {
		out = append(out, map[string]any{"username": client.Username, "lastActiveAt": client.LastActiveAt})
	}
	return out
}

func certificateStatus(certPath string) certificateInfo {
	return certificateStatusForHost(certPath, "")
}

// certificateStatusForHost 在有效期之外还校验 SAN 与当前域名/IP 一致：
// 换域名后旧证书还在有效期，但浏览器/客户端会因名字不匹配拒绝。
func certificateStatusForHost(certPath, host string) certificateInfo {
	body, err := os.ReadFile(certPath)
	if err != nil {
		return certificateInfo{Message: "未找到证书"}
	}
	block, _ := pem.Decode(body)
	if block == nil {
		return certificateInfo{Present: true, Message: "证书文件格式无效"}
	}
	certificate, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return certificateInfo{Present: true, Message: "无法读取证书"}
	}
	expiresAt := certificate.NotAfter.In(config.PanelLocation).Format("2006-01-02")
	now := time.Now()
	days := int(certificate.NotAfter.Sub(now).Hours() / 24)
	if now.Before(certificate.NotBefore) {
		return certificateInfo{Present: true, Days: days, ExpiresAt: expiresAt, Message: "证书尚未生效"}
	}
	if !now.Before(certificate.NotAfter) {
		return certificateInfo{Present: true, Days: days, ExpiresAt: expiresAt, Message: "证书已过期"}
	}
	if host = strings.TrimSpace(host); host != "" {
		if err := certificate.VerifyHostname(host); err != nil {
			return certificateInfo{Present: true, Days: days, ExpiresAt: expiresAt, Message: "证书与当前域名/IP 不匹配"}
		}
	}
	return certificateInfo{Present: true, Valid: true, Days: days, ExpiresAt: expiresAt, Message: "证书有效"}
}

func dashboardHints(state config.State, certificate certificateInfo, services []map[string]any) []healthHint {
	hints := make([]healthHint, 0, 4)
	for _, service := range services {
		running, _ := service["running"].(bool)
		if !running {
			name, _ := service["name"].(string)
			if name == "" {
				name = "服务"
			}
			hints = append(hints, healthHint{Level: "danger", Title: name + " 未运行", Detail: "请检查服务状态后重新启动。", Target: "settings"})
		}
	}
	if !certificate.Valid {
		hints = append(hints, healthHint{Level: "danger", Title: "证书不可用", Detail: certificate.Message, Target: "settings"})
	} else if certificate.Days <= 3 {
		hints = append(hints, healthHint{Level: "warning", Title: "证书即将到期", Detail: fmt.Sprintf("剩余 %d 天，自动续签会定期执行。", certificate.Days), Target: "settings"})
	}
	now := time.Now()
	for _, client := range state.Clients {
		if len(hints) >= 5 {
			break
		}
		if client.TotalLimitBytes > 0 && client.UsedBytes*100 >= client.TotalLimitBytes*80 {
			hints = append(hints, healthHint{Level: "warning", Title: client.Username + " 总流量接近上限", Detail: "已使用 " + formatBytes(client.UsedBytes) + "。", Target: "clients"})
			continue
		}
		if client.MonthlyLimitBytes > 0 && client.MonthlyUsedBytes*100 >= client.MonthlyLimitBytes*80 {
			hints = append(hints, healthHint{Level: "warning", Title: client.Username + " 本月流量接近上限", Detail: "已使用 " + formatBytes(client.MonthlyUsedBytes) + "。", Target: "clients"})
			continue
		}
		if client.ExpiresAt != "" {
			if expires, err := time.ParseInLocation("2006-01-02", client.ExpiresAt, config.PanelLocation); err == nil {
				localNow := now.In(config.PanelLocation)
				today := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, config.PanelLocation)
				days := int(expires.Sub(today).Hours() / 24)
				if days >= 0 && days <= 3 {
					hints = append(hints, healthHint{Level: "warning", Title: client.Username + " 即将到期", Detail: fmt.Sprintf("剩余 %d 天。", days), Target: "clients"})
				}
			}
		}
	}
	return hints
}

func formatBytes(value int64) string {
	if value < 1024 {
		return fmt.Sprintf("%d B", value)
	}
	if value < 1024*1024 {
		return fmt.Sprintf("%.1f KB", float64(value)/1024)
	}
	if value < 1024*1024*1024 {
		return fmt.Sprintf("%.1f MB", float64(value)/(1024*1024))
	}
	return fmt.Sprintf("%.1f GB", float64(value)/(1024*1024*1024))
}

var systemdAvailable = hasSystemd

func serviceCommand(ctx context.Context, unit, action string) *exec.Cmd {
	if systemdAvailable() {
		return exec.CommandContext(ctx, "systemctl", action, unit)
	}
	return exec.CommandContext(ctx, "rc-service", unit, action)
}

// runServiceCommand 执行服务启停命令并封顶 30 秒，避免 systemctl
// 挂死时把面板请求或核心重启一直拖住。
func runServiceCommand(unit, action string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return serviceCommand(ctx, unit, action).CombinedOutput()
}

func serviceRunning(name string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if systemdAvailable() {
		return exec.CommandContext(ctx, "systemctl", "is-active", "--quiet", name).Run() == nil
	}
	return exec.CommandContext(ctx, "rc-service", name, "status").Run() == nil
}

func (a *App) serviceAction(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w)
		return
	}
	parts := strings.Split(strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/services/"), "/"), "/")
	if len(parts) != 2 || (parts[0] != "panel" && parts[0] != "singbox") {
		badRequest(w, errors.New("无效服务操作"))
		return
	}
	if parts[1] != "restart" && parts[1] != "start" && parts[1] != "stop" {
		badRequest(w, errors.New("无效操作"))
		return
	}
	if a.updateIsRunning() {
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "message": "面板更新正在执行，请等待更新完成后再操作服务"})
		return
	}
	unit := "kotaui"
	if parts[0] == "singbox" {
		unit = "kotaui-singbox"
		if !a.runtime.ManageSingBox || !filePresent(a.runtime.SingBoxBin) {
			// 未托管时如实返回，不能误报操作成功。
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "message": "sing-box 核心未由面板托管，无法执行服务操作"})
			return
		}
	}
	if parts[0] == "singbox" && (parts[1] == "restart" || parts[1] == "start") {
		if err := a.controlManagedSingBox(parts[1]); err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "message": "sing-box 核心操作失败：" + err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": "sing-box 核心已恢复运行"})
		return
	}
	if parts[0] == "panel" && parts[1] == "restart" {
		writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "message": "面板正在重启，请稍候等待自动恢复"})
		go func() {
			time.Sleep(250 * time.Millisecond)
			_, _ = runServiceCommand(unit, parts[1])
		}()
		return
	}
	if output, err := runServiceCommand(unit, parts[1]); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "message": strings.TrimSpace(string(output))})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": "服务操作已执行"})
}

func hasSystemd() bool {
	if _, err := os.Stat("/run/systemd/system"); err != nil {
		return false
	}
	return true
}

func (a *App) state(w http.ResponseWriter, _ *http.Request) {
	a.resetMonth()
	a.syncTraffic()
	writeJSON(w, http.StatusOK, toPublicState(a.store.Snapshot()))
}

func (a *App) dashboard(w http.ResponseWriter, _ *http.Request) {
	a.resetMonth()
	a.syncTraffic()
	s := a.store.Snapshot()
	aggregateSiteRecords(a.runtime.DataDir, s.Settings.Relay.Username, s.Settings.Domain, false, s.Settings.SiteDetailEnabled)
	liveSites := []string{}
	if s.Settings.SiteDetailEnabled {
		liveSites = liveSiteIcons(a.runtime.DataDir, a.runtime.StatsPort)
	}
	active, totalUsed, monthlyUsed, monthlyDownload := 0, int64(0), int64(0), int64(0)
	ports := make([]int, 0, len(s.Inbounds))
	for _, inbound := range s.Inbounds {
		if inbound.Enabled {
			ports = append(ports, inbound.Port)
		}
	}
	for _, client := range s.Clients {
		if client.Active(time.Now()) {
			active++
		}
		totalUsed += client.UsedBytes
		monthlyUsed += client.MonthlyUsedBytes
		monthlyDownload += client.MonthlyDownloadBytes
	}
	certificate := certificateStatusForHost(a.runtime.TLSCert, a.runtime.Domain)
	services := []map[string]any{
		{"id": "panel", "name": "KotaUI 面板", "running": serviceRunning("kotaui")},
		{"id": "singbox", "name": "sing-box 核心", "running": serviceRunning("kotaui-singbox")},
	}
	uptimeNow := time.Now()
	bootSeconds := procBootSeconds()
	hostIPv4, hostIPv6 := hostAddresses()
	writeJSON(w, http.StatusOK, map[string]any{
		"hostIPv4":            hostIPv4,
		"hostIPv6":            hostIPv6,
		"metrics":             system.Collect(a.runtime.DataDir, ports),
		"activeClients":       active,
		"onlineUsers":         recentOnlineUsers(s.Clients, time.Now()),
		"panelUptime":         panelUptimeSeconds(a.startedAt, bootSeconds),
		"coreUptime":          coreUptimeSeconds(uptimeNow, bootSeconds),
		"inboundCount":        len(s.Inbounds),
		"clientCount":         len(s.Clients),
		"totalUsed":           totalUsed,
		"monthlyUsed":         monthlyUsed,
		"monthlyDownload":     monthlyDownload,
		"panelURL":            a.panelURL(),
		"subscriptionBaseURL": a.subscriptionBaseURL(s.Settings.SubscriptionPath),
		"version":             config.Version,
		"certificate":         certificate,
		"services":            services,
		"healthHints":         dashboardHints(s, certificate, services),
		"dailyTraffic":        lastFifteenDays(s, time.Now()),
		"dailyTrafficByUser":  dailyTrafficByUser(s, time.Now()),
		"liveSites":           liveSites,
	})
}
