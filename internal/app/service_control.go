package app

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

// commandOutputTimeout 带超时执行命令并返回合并输出：systemctl 等
// 外部命令挂死时不能把面板请求无限拖住。
func commandOutputTimeout(timeout time.Duration, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return exec.CommandContext(ctx, name, args...).CombinedOutput()
}

func runCommandTimeout(timeout time.Duration, name string, args ...string) error {
	_, err := commandOutputTimeout(timeout, name, args...)
	return err
}

const serviceRecoveryTimeout = 12 * time.Second

func waitForServiceRunning(name string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		if serviceRunning(name) {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s 重启后未在 %s 内恢复运行", name, timeout.Round(time.Second))
		}
		time.Sleep(250 * time.Millisecond)
	}
}

func (a *App) controlManagedSingBox(action string) error {
	if !a.runtime.ManageSingBox || !filePresent(a.runtime.SingBoxBin) {
		return nil
	}
	a.coreReloadMu.Lock()
	defer a.coreReloadMu.Unlock()
	if _, err := runServiceCommand("kotaui-singbox", action); err != nil {
		return fmt.Errorf("sing-box 核心%s失败：%w", action, err)
	}
	return waitForServiceRunning("kotaui-singbox", serviceRecoveryTimeout)
}

func (a *App) restartManagedSingBox() error {
	if a.restartCore != nil {
		return a.restartCore()
	}
	return a.controlManagedSingBox("restart")
}

func (a *App) removeUnusedDistroSingBox() {
	bin := a.runtime.SingBoxBin
	if filepath.Base(bin) != "sing-box-v2ray" || !filePresent(bin) {
		return
	}
	if runCommandTimeout(30*time.Second, "apk", "info", "-e", "sing-box") == nil {
		if err := runCommandTimeout(120*time.Second, "apk", "del", "--no-cache", "sing-box"); err != nil {
			log.Printf("未能移除系统 sing-box 包：%v", err)
		}
		return
	}
	if runCommandTimeout(30*time.Second, "dpkg", "-s", "sing-box") == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "apt-get", "remove", "-y", "sing-box")
		cmd.Env = append(os.Environ(), "DEBIAN_FRONTEND=noninteractive")
		if err := cmd.Run(); err != nil {
			log.Printf("未能移除系统 sing-box 包：%v", err)
		}
	}
}
