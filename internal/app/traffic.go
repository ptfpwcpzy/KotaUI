package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"strings"
	"time"

	"github.com/ptfpwcpzy/KotaUI/internal/config"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

const statsQueryMethod = "/v2ray.core.app.stats.command.StatsService/QueryStats"

type statsQueryRequest struct {
	Patterns []string `protobuf:"bytes,3,rep,name=patterns,proto3"`
	Regexp   bool     `protobuf:"varint,4,opt,name=regexp,proto3"`
}

func (*statsQueryRequest) Reset()         {}
func (*statsQueryRequest) String() string { return "" }
func (*statsQueryRequest) ProtoMessage()  {}

type statsCounter struct {
	Name  string `protobuf:"bytes,1,opt,name=name,proto3"`
	Value int64  `protobuf:"varint,2,opt,name=value,proto3"`
}

func (*statsCounter) Reset()         {}
func (*statsCounter) String() string { return "" }
func (*statsCounter) ProtoMessage()  {}

type statsQueryResponse struct {
	Stats []*statsCounter `protobuf:"bytes,1,rep,name=stat,proto3"`
}

func (*statsQueryResponse) Reset()         {}
func (*statsQueryResponse) String() string { return "" }
func (*statsQueryResponse) ProtoMessage()  {}

// userTrafficSample 是一次统计查询里某用户的计数器采样。
// HasUpload/HasDownload 区分“计数器缺失”（核心还没为该用户建
// 计数器、或查询没返回）与“明确为 0”（核心重启后归零）：
// 缺失时必须保留上次基线，否则下次计数器回来会把同一段流量
// 再计一遍；明确 0 则更新基线为 0。
type userTrafficSample struct {
	Upload      int64
	Download    int64
	HasUpload   bool
	HasDownload bool
}

// effectiveCounters 把采样叠到上次基线上：缺失方向保留基线值。
func (sample userTrafficSample) effectiveCounters(before config.TrafficCounters) config.TrafficCounters {
	out := before
	if sample.HasUpload {
		out.Upload = sample.Upload
	}
	if sample.HasDownload {
		out.Download = sample.Download
	}
	return out
}

func queryUserTraffic(ctx context.Context, port int, usernames []string) (map[string]userTrafficSample, error) {
	if port < 1 || port > 65535 {
		return nil, errors.New("流量统计端口无效")
	}
	if len(usernames) == 0 {
		return map[string]userTrafficSample{}, nil
	}
	address := fmt.Sprintf("127.0.0.1:%d", port)
	dialer := net.Dialer{}
	connection, err := grpc.DialContext(ctx, address, grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
		return dialer.DialContext(ctx, "tcp", address)
	}), grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithBlock())
	if err != nil {
		return nil, err
	}
	defer connection.Close()
	response := &statsQueryResponse{}
	request := &statsQueryRequest{Patterns: []string{"user>>>"}, Regexp: false}
	if err := connection.Invoke(ctx, statsQueryMethod, request, response); err != nil {
		return nil, err
	}
	wanted := make(map[string]struct{}, len(usernames))
	for _, username := range usernames {
		wanted[username] = struct{}{}
	}
	traffic := make(map[string]userTrafficSample, len(usernames))
	for _, stat := range response.Stats {
		username, direction, ok := parseUserTrafficCounter(stat.Name)
		if !ok || stat.Value < 0 {
			continue
		}
		if _, exists := wanted[username]; !exists {
			continue
		}
		value := traffic[username]
		if direction == "uplink" {
			value.Upload = stat.Value
			value.HasUpload = true
		} else {
			value.Download = stat.Value
			value.HasDownload = true
		}
		traffic[username] = value
	}
	return traffic, nil
}

func parseUserTrafficCounter(name string) (string, string, bool) {
	parts := strings.Split(name, ">>>")
	if len(parts) != 4 || parts[0] != "user" || parts[2] != "traffic" || (parts[3] != "uplink" && parts[3] != "downlink") || parts[1] == "" {
		return "", "", false
	}
	return parts[1], parts[3], true
}

func trafficDelta(current, previous int64) int64 {
	if current <= previous {
		if current < previous {
			return current
		}
		return 0
	}
	return current - previous
}

// trafficSaveInterval batches state.json writes for pure traffic counter growth.
const trafficSaveInterval = time.Minute

// maybePersistTrafficLocked 把批量落盘攒下的流量刷盘：流量停了之后
// 不再有新变化触发保存，超间隔且内存比磁盘新时强制 Persist，
// 否则这段用量重启就丢。调用方须持有 trafficMu。
func (a *App) maybePersistTrafficLocked(nowTime time.Time) {
	if !a.trafficDirty || nowTime.Sub(a.lastTrafficSave) < trafficSaveInterval {
		return
	}
	if err := a.store.Persist(); err == nil {
		a.trafficDirty = false
		a.lastTrafficSave = nowTime
	}
}

func (a *App) syncTraffic() { a.syncTrafficInternal(false) }

// syncTrafficForce 绕过 15 秒节流立即同步（流量重置前用）。
func (a *App) syncTrafficForce() { a.syncTrafficInternal(true) }

func (a *App) syncTrafficInternal(force bool) {
	// 更新期间不写 state、不重启核心，避免与更新脚本竞态。
	if a.updateIsRunning() {
		return
	}
	a.trafficMu.Lock()
	defer a.trafficMu.Unlock()
	nowTime := time.Now()
	if !force && a.trafficSyncInterval > 0 && nowTime.Sub(a.lastTrafficSync) < a.trafficSyncInterval {
		return
	}
	prevSync := a.lastTrafficSync
	if prevSync.IsZero() {
		// First sync after startup: the config New just wrote reflects
		// expiry as of startedAt, so compare against that instead of
		// skipping the check and missing a flip right after startup.
		prevSync = a.startedAt
	}
	a.lastTrafficSync = nowTime
	state := a.store.Snapshot()
	relayLanding := state.Settings.Relay.Enabled && state.Settings.Relay.Role == "landing" && state.Settings.Relay.Username != ""
	relayUsername := ""
	if relayLanding {
		relayUsername = state.Settings.Relay.Username
	}
	if len(state.Clients) == 0 && !relayLanding {
		a.maybePersistTrafficLocked(nowTime)
		return
	}
	// Expiry flips are purely time-driven: expiry depends only on nowTime
	// and the unchanged ExpiresAt, so comparing Active(nowTime) against
	// itself inside one sync can never see one. Evaluate Active against
	// the same client state at the previous sync time and at now instead;
	// only the expiry check can differ (paused state and traffic limits do
	// not depend on time), and edits made through the panel cannot trip
	// this because both sides use the current ExpiresAt.
	expiryChanged := false
	if !prevSync.IsZero() {
		for _, client := range state.Clients {
			if client.Active(prevSync) != client.Active(nowTime) {
				expiryChanged = true
				break
			}
		}
	}
	usernames := make([]string, 0, len(state.Clients)+1)
	for _, client := range state.Clients {
		usernames = append(usernames, client.Username)
	}
	if relayLanding {
		usernames = append(usernames, relayUsername)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 1200*time.Millisecond)
	defer cancel()
	current, err := queryUserTraffic(ctx, a.runtime.StatsPort, usernames)
	if err != nil {
		// The expiry check above needs no traffic data, and lastTrafficSync
		// already advanced past the flip, so reload now instead of waiting
		// for a later sync that would no longer see it.
		if expiryChanged {
			a.reloadCoreConfig()
		}
		return
	}
	month := nowTime.In(config.PanelLocation).Format("2006-01")
	today := nowTime.In(config.PanelLocation).Format("2006-01-02")
	expectedCounters := len(state.Clients)
	if relayLanding {
		expectedCounters++
	}
	needsSave := len(state.TrafficCounters) != expectedCounters
	if !needsSave {
		for _, client := range state.Clients {
			before := state.TrafficCounters[client.Username]
			if client.Month != month || client.DailyDate != today || before != current[client.Username].effectiveCounters(before) {
				needsSave = true
				break
			}
		}
	}
	if !needsSave && relayLanding {
		before := state.TrafficCounters[relayUsername]
		if state.RelayTraffic.Month != month || state.RelayTraffic.DailyDate != today || before != current[relayUsername].effectiveCounters(before) {
			needsSave = true
		}
	}
	if !needsSave {
		a.maybePersistTrafficLocked(nowTime)
		if expiryChanged {
			a.reloadCoreConfig()
		}
		return
	}
	// Structural changes (month/day rollover, clients added or removed) persist
	// immediately; plain counter growth is batched and flushed at most once a
	// minute, so state.json is not rewritten on every 15s sync while traffic flows.
	structural := len(state.TrafficCounters) != expectedCounters
	if !structural {
		for _, client := range state.Clients {
			if client.Month != month || client.DailyDate != today {
				structural = true
				break
			}
		}
	}
	if !structural && relayLanding {
		if state.RelayTraffic.Month != month || state.RelayTraffic.DailyDate != today {
			structural = true
		}
	}
	if !structural {
		for username := range state.TrafficCounters {
			found := false
			for _, client := range state.Clients {
				if client.Username == username {
					found = true
					break
				}
			}
			if !found {
				structural = true
				break
			}
		}
	}
	persist := structural || nowTime.Sub(a.lastTrafficSave) >= trafficSaveInterval
	update := a.store.Update
	if !persist {
		update = a.store.UpdateNoSave
	}
	reloadCore := false
	if err := update(func(next *config.State) error {
		if next.TrafficCounters == nil {
			next.TrafficCounters = map[string]config.TrafficCounters{}
		}
		for i := range next.Clients {
			client := &next.Clients[i]
			wasActive := client.Active(nowTime)
			blockedByStalePeriod := (client.MonthlyLimitBytes > 0 && client.Month != month && client.MonthlyUsedBytes >= client.MonthlyLimitBytes) ||
				(client.DailyLimitBytes > 0 && client.DailyDate != today && client.DailyUsedBytes >= client.DailyLimitBytes)
			if client.Month != month {
				client.Month = month
				client.MonthlyUsedBytes = 0
				client.MonthlyDownloadBytes = 0
			}
			if client.DailyDate != today {
				if client.DailyDate != "" {
					client.DailyHistory = append(client.DailyHistory, config.DailyUsage{Date: client.DailyDate, Bytes: client.DailyUsedBytes})
					if len(client.DailyHistory) > 31 {
						client.DailyHistory = client.DailyHistory[len(client.DailyHistory)-31:]
					}
				}
				client.DailyDate = today
				client.DailyUsedBytes = 0
			}
			sample := current[client.Username]
			before := next.TrafficCounters[client.Username]
			now := sample.effectiveCounters(before)
			var upload, download int64
			if sample.HasUpload {
				upload = trafficDelta(now.Upload, before.Upload)
			}
			if sample.HasDownload {
				download = trafficDelta(now.Download, before.Download)
			}
			if delta := upload + download; delta > 0 {
				client.UploadBytes += upload
				client.DownloadBytes += download
				client.UsedBytes += delta
				client.MonthlyUsedBytes += delta
				client.MonthlyDownloadBytes += download
				client.DailyUsedBytes += delta
				client.LastActiveAt = nowTime.UTC()
			}
			next.TrafficCounters[client.Username] = now
			if wasActive != client.Active(nowTime) || (blockedByStalePeriod && client.Active(nowTime)) {
				reloadCore = true
			}
		}
		if relayLanding {
			relay := &next.RelayTraffic
			if relay.Month != month {
				relay.Month = month
				relay.MonthlyUsedBytes = 0
			}
			if relay.DailyDate != today {
				if relay.DailyDate != "" {
					relay.DailyHistory = append(relay.DailyHistory, config.DailyUsage{Date: relay.DailyDate, Bytes: relay.DailyUsedBytes})
					if len(relay.DailyHistory) > 31 {
						relay.DailyHistory = relay.DailyHistory[len(relay.DailyHistory)-31:]
					}
				}
				relay.DailyDate = today
				relay.DailyUsedBytes = 0
			}
			sample := current[relayUsername]
			before := next.TrafficCounters[relayUsername]
			now := sample.effectiveCounters(before)
			var delta int64
			if sample.HasUpload {
				delta += trafficDelta(now.Upload, before.Upload)
			}
			if sample.HasDownload {
				delta += trafficDelta(now.Download, before.Download)
			}
			if delta > 0 {
				relay.UsedBytes += delta
				relay.MonthlyUsedBytes += delta
				relay.DailyUsedBytes += delta
			}
			next.TrafficCounters[relayUsername] = now
		}
		for username := range next.TrafficCounters {
			found := false
			for _, client := range next.Clients {
				if client.Username == username {
					found = true
					break
				}
			}
			if !found && relayLanding && username == relayUsername {
				found = true
			}
			if !found {
				delete(next.TrafficCounters, username)
			}
		}
		return nil
	}); err != nil {
		if expiryChanged {
			a.reloadCoreConfig()
		}
		return
	}
	if persist {
		a.lastTrafficSave = nowTime
		a.trafficDirty = false
	} else {
		a.trafficDirty = true
	}
	if reloadCore || expiryChanged {
		a.reloadCoreConfig()
	}
}

// reloadCoreConfig regenerates the sing-box config from the current state
// and restarts the managed core. 写配置与重启都在统一锁 mutateMu 内
// 同步完成（快照在拿锁后取），不会把旧快照盖到并发提交的新配置上。
// 调用方不得持有 mutateMu。
func (a *App) reloadCoreConfig() {
	if a.updateIsRunning() {
		return
	}
	a.mutateMu.Lock()
	defer a.mutateMu.Unlock()
	if a.updateIsRunning() {
		return
	}
	if err := writeAndValidateConfig(a.store.Snapshot(), a.runtime); err != nil {
		log.Printf("生成 sing-box 配置失败: %v", err)
		return
	}
	if err := a.restartManagedSingBox(); err != nil {
		log.Printf("sing-box 核心重启失败: %v", err)
	}
}

func totalClientUsage(state config.State) int64 {
	var total int64
	for _, client := range state.Clients {
		total += client.UsedBytes
	}
	return total
}

func (a *App) resetMonth() {
	if a.updateIsRunning() || a.settingsApplyInProgress() {
		return
	}
	// 快路径：没人需要翻月时不拿统一锁，仪表盘轮询不被配置
	// 变更的重启挡住。拿锁后下面还会复查。
	currentMonth := time.Now().In(config.PanelLocation).Format("2006-01")
	needsReset := false
	for _, client := range a.store.Snapshot().Clients {
		if client.Month != currentMonth {
			needsReset = true
			break
		}
	}
	if !needsReset {
		return
	}
	a.mutateMu.Lock()
	defer a.mutateMu.Unlock()
	if a.updateIsRunning() || a.settingsApplyInProgress() {
		return
	}
	current := time.Now().In(config.PanelLocation).Format("2006-01")
	snapshot := a.store.Snapshot()
	needsReset = false
	for _, client := range snapshot.Clients {
		if client.Month != current {
			needsReset = true
			break
		}
	}
	if !needsReset {
		return
	}
	if err := a.commitConfigMutation(func(s *config.State) error {
		for i := range s.Clients {
			if s.Clients[i].Month != current {
				s.Clients[i].Month = current
				s.Clients[i].MonthlyUsedBytes = 0
				s.Clients[i].MonthlyDownloadBytes = 0
			}
		}
		return nil
	}); err != nil {
		return
	}
	if err := a.restartManagedSingBox(); err != nil {
		log.Printf("sing-box 核心重启失败: %v", err)
	}
}

func (a *App) recordDailyUsage(totalUsed int64, now time.Time) {
	today := now.In(config.PanelLocation).Format("2006-01-02")
	// Dashboard is polled frequently; avoid rewriting state.json on every
	// request while the current daily bucket is unchanged.
	if current := a.store.Snapshot(); current.DailyDate == today {
		return
	}
	// Daily usage bookkeeping never touches the generated sing-box config,
	// so persist without restarting the core.
	_ = a.persistStateOnly(func(s *config.State) error {
		if s.DailyDate == "" {
			s.DailyDate = today
			s.DailyAnchor = totalUsed
			return nil
		}
		if s.DailyDate == today {
			return nil
		}
		delta := totalUsed - s.DailyAnchor
		if delta < 0 {
			delta = 0
		}
		s.DailyUsage = append(s.DailyUsage, config.DailyUsage{Date: s.DailyDate, Bytes: delta})
		if len(s.DailyUsage) > 14 {
			s.DailyUsage = s.DailyUsage[len(s.DailyUsage)-14:]
		}
		s.DailyDate = today
		s.DailyAnchor = totalUsed
		return nil
	})
}

func dailyTrafficByUser(s config.State, now time.Time) []map[string]any {
	// 保持客户端列表顺序：图例按此顺序排列，堆叠柱自下而上也是此顺序
	clients := s.Clients
	out := make([]map[string]any, 0, 31)
	base := time.Date(now.In(config.PanelLocation).Year(), now.In(config.PanelLocation).Month(), now.In(config.PanelLocation).Day(), 0, 0, 0, 0, config.PanelLocation)
	// 显示最近一个月：天数按当月天数取 28–31 天
	days := time.Date(base.Year(), base.Month()+1, 0, 0, 0, 0, 0, config.PanelLocation).Day()
	for i := days - 1; i >= 0; i-- {
		day := base.AddDate(0, 0, -i).Format("2006-01-02")
		users := make([]map[string]any, 0, len(clients))
		for _, client := range clients {
			var b int64
			if day == client.DailyDate {
				b = client.DailyUsedBytes
			} else {
				for _, h := range client.DailyHistory {
					if h.Date == day {
						b = h.Bytes
						break
					}
				}
			}
			users = append(users, map[string]any{"username": client.Username, "bytes": b})
		}
		if s.Settings.Relay.Enabled && s.Settings.Relay.Role == "landing" {
			var b int64
			if day == s.RelayTraffic.DailyDate {
				b = s.RelayTraffic.DailyUsedBytes
			} else {
				for _, h := range s.RelayTraffic.DailyHistory {
					if h.Date == day {
						b = h.Bytes
						break
					}
				}
			}
			users = append(users, map[string]any{"username": "中转主机A", "bytes": b})
		}
		out = append(out, map[string]any{"date": day, "users": users})
	}
	return out
}
