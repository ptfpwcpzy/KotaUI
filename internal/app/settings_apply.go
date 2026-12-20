package app

import (
	"errors"

	"github.com/ptfpwcpzy/KotaUI/internal/config"
)

func (a *App) startSettingsApply(fn func(*config.State) error) error {
	if a.updateIsRunning() {
		return errors.New("面板更新正在执行，暂不能修改配置")
	}
	a.settingsApplyMu.Lock()
	if a.settingsApplying {
		a.settingsApplyMu.Unlock()
		return errors.New("设置正在应用，正在等待 sing-box 核心恢复")
	}
	a.settingsApplying = true
	a.settingsApplyErr = ""
	a.settingsApplyMu.Unlock()

	// 与 mutate 共用统一锁，并持有到后台重启/回滚完成：
	// 期间其它配置变更要么被 applying 检查挡住、要么等锁，
	// 回滚的 previous 快照在拿锁后取，不会盖掉并发改动。
	a.mutateMu.Lock()
	previous := a.store.Snapshot()
	err := a.commitConfigMutation(fn)
	if err != nil {
		a.mutateMu.Unlock()
		a.settingsApplyMu.Lock()
		a.settingsApplying = false
		a.settingsApplyMu.Unlock()
		return err
	}

	go func() {
		defer a.mutateMu.Unlock()
		if err := a.restartManagedSingBox(); err != nil {
			// 回滚完成前保持 applying，前端轮询到失败时看到的
			// 已是回滚后的真实状态。
			message := "sing-box 核心重启失败，已回滚到改动前配置：" + err.Error()
			if rollbackErr := a.rollbackConfig(previous); rollbackErr != nil {
				message = "sing-box 核心重启失败（" + err.Error() + "），且回滚未完全成功：" + rollbackErr.Error()
			}
			a.settingsApplyMu.Lock()
			a.settingsApplyErr = message
			a.settingsApplyMu.Unlock()
		}
		a.settingsApplyMu.Lock()
		a.settingsApplying = false
		a.settingsApplyMu.Unlock()
	}()
	return nil
}

func (a *App) settingsApplyInProgress() bool {
	a.settingsApplyMu.Lock()
	running := a.settingsApplying
	a.settingsApplyMu.Unlock()
	return running
}

// settingsApplyStatus 返回设置应用任务的状态与最近一次失败信息（供前端轮询）。
func (a *App) settingsApplyStatus() (applying bool, applyErr string) {
	a.settingsApplyMu.Lock()
	defer a.settingsApplyMu.Unlock()
	return a.settingsApplying, a.settingsApplyErr
}
