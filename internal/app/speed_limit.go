package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/ptfpwcpzy/KotaUI/internal/proxy"
)

// syncSpeedLimits 按当前状态同步 tc 限速规则：被限速用户的在线 IP
// （从核心 /connections 里按用户归属）按各自的速度限速。
// 没人限速且无规则时直接返回，不碰 tc、不查连接。
// live 是查到的各用户在线 IP，desired 是期望的 ip->KB/s；
// err 非空表示本次同步没做成（核心没起、tc 不可用等），旧规则保持不动。
func (a *App) syncSpeedLimits() (live map[string][]string, desired map[string]int, err error) {
	if a.updateIsRunning() {
		return nil, nil, errors.New("面板更新正在执行，暂不同步限速")
	}
	snapshot := a.store.Snapshot()
	limited := map[string]int{}
	for _, client := range snapshot.Clients {
		if kbps := client.EffectiveSpeedLimitKBps(); kbps > 0 {
			limited[client.Username] = kbps
		}
	}
	a.shaperMu.Lock()
	hasApplied := a.shaper.HasApplied()
	a.shaperMu.Unlock()
	if len(limited) == 0 && !hasApplied {
		return map[string][]string{}, map[string]int{}, nil
	}
	live, err = a.liveUserIPs()
	if err != nil {
		// 核心没起或查不到连接：保持旧规则，下次再试。
		return nil, nil, err
	}
	desired = map[string]int{}
	for username, kbps := range limited {
		for _, ip := range live[username] {
			if current, ok := desired[ip]; !ok || kbps < current {
				desired[ip] = kbps
			}
		}
	}
	a.shaperMu.Lock()
	syncErr := a.shaper.Sync(desired)
	if syncErr != nil {
		if syncErr.Error() != a.shaperLastErr {
			log.Printf("限速同步失败：%v", syncErr)
			a.shaperLastErr = syncErr.Error()
		}
	} else {
		a.shaperLastErr = ""
	}
	a.shaperMu.Unlock()
	if syncErr != nil {
		return live, desired, syncErr
	}
	return live, desired, nil
}

// liveUserIPs 查核心 clash_api 的活动连接，按用户归出各用户的来源 IP。
// 需要核心补丁 002（/connections 输出 user 字段）；旧核心没有 user 字段，
// 返回的 map 为空，限速保持关闭，等核心更新后自动生效。
func (a *App) liveUserIPs() (map[string][]string, error) {
	connections, err := a.fetchLiveConnections()
	if err != nil {
		return nil, err
	}
	return parseLiveConnections(connections), nil
}

func (a *App) fetchLiveConnections() ([]liveConnection, error) {
	secret := proxy.ReadClashSecret(a.runtime.DataDir)
	if secret == "" {
		return nil, errors.New("clash 密钥未就绪")
	}
	client := &http.Client{Timeout: time.Second}
	request, err := http.NewRequest(http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/connections", proxy.ClashPort(a.runtime.StatsPort)), nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", "Bearer "+secret)
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("查询活动连接失败：%s", response.Status)
	}
	var snapshot struct {
		Connections []liveConnection `json:"connections"`
	}
	if err := json.NewDecoder(response.Body).Decode(&snapshot); err != nil {
		return nil, err
	}
	return snapshot.Connections, nil
}

// enforceMaxOnlineIPs 执行同时在线 IP 上限：每用户按 IP 最早连接时间
// 排序保留前 MaxOnlineIPs 个 IP，超额 IP 的连接经 clash_api 关闭。
// 没人设上限时不查连接；更新期间不执行。
func (a *App) enforceMaxOnlineIPs() {
	if a.updateIsRunning() {
		return
	}
	limits := map[string]int{}
	for _, client := range a.store.Snapshot().Clients {
		if client.MaxOnlineIPs > 0 {
			limits[client.Username] = client.MaxOnlineIPs
		}
	}
	if len(limits) == 0 {
		return
	}
	connections, err := a.fetchLiveConnections()
	if err != nil {
		return
	}
	for _, id := range excessConnectionIDs(connections, limits) {
		if err := a.closeLiveConnection(id); err != nil {
			log.Printf("关闭超额在线 IP 连接失败：%v", err)
		}
	}
}

func (a *App) closeLiveConnection(id string) error {
	secret := proxy.ReadClashSecret(a.runtime.DataDir)
	if secret == "" {
		return errors.New("clash 密钥未就绪")
	}
	client := &http.Client{Timeout: time.Second}
	request, err := http.NewRequest(http.MethodDelete, fmt.Sprintf("http://127.0.0.1:%d/connections/%s", proxy.ClashPort(a.runtime.StatsPort), id), nil)
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "Bearer "+secret)
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK && response.StatusCode != http.StatusNoContent {
		return fmt.Errorf("关闭连接失败：%s", response.Status)
	}
	return nil
}

// excessConnectionIDs 选出超额 IP 的全部连接 ID：IP 按其最早连接的
// 开始时间排序（先来的保留），同刻按 IP 字符串定序保证确定性。
func excessConnectionIDs(connections []liveConnection, limits map[string]int) []string {
	type ipGroup struct {
		earliest string
		ids      []string
	}
	byUser := map[string]map[string]*ipGroup{}
	for _, connection := range connections {
		user := strings.TrimSpace(connection.Metadata.User)
		ip := strings.TrimSpace(connection.Metadata.SourceIP)
		if user == "" || ip == "" || connection.ID == "" || net.ParseIP(ip) == nil {
			continue
		}
		if _, limited := limits[user]; !limited {
			continue
		}
		if byUser[user] == nil {
			byUser[user] = map[string]*ipGroup{}
		}
		group := byUser[user][ip]
		if group == nil {
			group = &ipGroup{earliest: connection.Start}
			byUser[user][ip] = group
		}
		if connection.Start != "" && (group.earliest == "" || connection.Start < group.earliest) {
			group.earliest = connection.Start
		}
		group.ids = append(group.ids, connection.ID)
	}
	var excess []string
	for user, groups := range byUser {
		if len(groups) <= limits[user] {
			continue
		}
		ips := make([]string, 0, len(groups))
		for ip := range groups {
			ips = append(ips, ip)
		}
		sort.Slice(ips, func(i, j int) bool {
			if groups[ips[i]].earliest != groups[ips[j]].earliest {
				return groups[ips[i]].earliest < groups[ips[j]].earliest
			}
			return ips[i] < ips[j]
		})
		for _, ip := range ips[limits[user]:] {
			excess = append(excess, groups[ip].ids...)
		}
	}
	sort.Strings(excess)
	return excess
}

// liveConnection 是 /connections 返回的一条活动连接（只要归属用户需要的字段）。
type liveConnection struct {
	ID       string `json:"id"`
	Start    string `json:"start"`
	Metadata struct {
		User     string `json:"user"`
		SourceIP string `json:"sourceIP"`
	} `json:"metadata"`
}

// parseLiveConnections 把 /connections 的连接列表按用户归出各用户的来源 IP
// （去重、跳过空用户与非法 IP）。旧核心没有 user 字段时返回空 map。
func parseLiveConnections(connections []liveConnection) map[string][]string {
	ips := map[string][]string{}
	seen := map[string]map[string]bool{}
	for _, connection := range connections {
		user := strings.TrimSpace(connection.Metadata.User)
		ip := strings.TrimSpace(connection.Metadata.SourceIP)
		if user == "" || ip == "" || net.ParseIP(ip) == nil {
			continue
		}
		if seen[user] == nil {
			seen[user] = map[string]bool{}
		}
		if seen[user][ip] {
			continue
		}
		seen[user][ip] = true
		ips[user] = append(ips[user], ip)
	}
	return ips
}
