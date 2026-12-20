package app

import (
	"errors"
	"fmt"
	"log"

	"github.com/ptfpwcpzy/KotaUI/internal/config"
)

// mutate 提交配置改动并同步重启核心。重启失败时回滚 state 与核心
// 配置文件到改动前并再次重启恢复核心，返回明确错误：页面看到的
// 状态与核心实际运行的配置始终一致，不会出现“显示已生效、实际
// 还是旧配置”。
func (a *App) mutate(fn func(*config.State) error) error {
	if a.updateIsRunning() {
		return errors.New("面板更新正在执行，暂不能修改配置")
	}
	if a.settingsApplyInProgress() {
		return errors.New("设置正在应用，暂不能修改配置")
	}
	// mutateMu 是配置变更的统一锁：提交、写核心配置、重启、回滚
	// 全程持有，设置应用/流量重载/月翻转/规则集重启/服务操作都走
	// 同一把锁，不会出现两条路径互相覆盖配置或回滚掉对方的改动。
	a.mutateMu.Lock()
	defer a.mutateMu.Unlock()
	// 拿锁后复查：等锁期间更新/设置应用可能刚启动。
	if a.updateIsRunning() {
		return errors.New("面板更新正在执行，暂不能修改配置")
	}
	if a.settingsApplyInProgress() {
		return errors.New("设置正在应用，暂不能修改配置")
	}
	previous := a.store.Snapshot()
	if err := a.commitConfigMutation(fn); err != nil {
		return err
	}
	if err := a.restartManagedSingBox(); err != nil {
		if rollbackErr := a.rollbackConfig(previous); rollbackErr != nil {
			return fmt.Errorf("sing-box 核心重启失败（%v），且回滚未完全成功：%w", err, rollbackErr)
		}
		return fmt.Errorf("sing-box 核心重启失败，已回滚到改动前配置：%w", err)
	}
	return nil
}

// rollbackConfig 把 state 与核心配置文件恢复到 previous 并重启核心。
// 流量账目保留当前值：回滚的是配置，不是这段时间真实产生的用量。
func (a *App) rollbackConfig(previous config.State) error {
	if err := a.commitConfigMutation(func(s *config.State) error {
		*s = mergeRollbackState(previous, *s)
		return nil
	}); err != nil {
		return fmt.Errorf("恢复改动前状态失败：%w", err)
	}
	if err := a.restartManagedSingBox(); err != nil {
		return fmt.Errorf("状态与配置已回滚，但核心仍未恢复运行：%w", err)
	}
	log.Printf("核心重启失败，已回滚到改动前配置并恢复核心")
	return nil
}

func mergeRollbackState(previous, current config.State) config.State {
	merged := previous
	// 回程监测目标与核心配置无关，独立增删不被配置回滚带走。
	merged.Settings.PingTargets = current.Settings.PingTargets
	merged.RelayTraffic = current.RelayTraffic
	merged.TrafficCounters = current.TrafficCounters
	merged.DailyUsage = current.DailyUsage
	merged.DailyDate = current.DailyDate
	merged.DailyAnchor = current.DailyAnchor
	usage := make(map[string]config.Client, len(current.Clients))
	for _, client := range current.Clients {
		usage[client.ID] = client
	}
	for i := range merged.Clients {
		now, ok := usage[merged.Clients[i].ID]
		if !ok {
			continue
		}
		client := &merged.Clients[i]
		client.UsedBytes = now.UsedBytes
		client.UploadBytes = now.UploadBytes
		client.DownloadBytes = now.DownloadBytes
		client.MonthlyUsedBytes = now.MonthlyUsedBytes
		client.MonthlyDownloadBytes = now.MonthlyDownloadBytes
		client.DailyUsedBytes = now.DailyUsedBytes
		client.DailyHistory = now.DailyHistory
		client.Month = now.Month
		client.DailyDate = now.DailyDate
		client.LastActiveAt = now.LastActiveAt
	}
	return merged
}

// persistStateOnly persists a state mutation (regenerating the sing-box
// config file) without restarting the core. Use it for bookkeeping that
// never affects the generated core config, e.g. the daily usage rollover,
// so routine accounting doesn't drop active connections.
func (a *App) persistStateOnly(fn func(*config.State) error) error {
	if a.updateIsRunning() {
		return errors.New("面板更新正在执行，暂不能修改配置")
	}
	if a.settingsApplyInProgress() {
		return errors.New("设置正在应用，暂不能修改配置")
	}
	a.mutateMu.Lock()
	defer a.mutateMu.Unlock()
	if a.updateIsRunning() {
		return errors.New("面板更新正在执行，暂不能修改配置")
	}
	if a.settingsApplyInProgress() {
		return errors.New("设置正在应用，暂不能修改配置")
	}
	return a.commitConfigMutation(fn)
}
