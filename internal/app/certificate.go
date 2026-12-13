package app

import (
	"context"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

func (a *App) renewCertificate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w)
		return
	}
	if a.updateIsRunning() {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "面板更新正在执行，请等待更新完成后再检查证书"})
		return
	}
	a.certificateRenewMu.Lock()
	if a.certificateRenewing {
		a.certificateRenewMu.Unlock()
		writeJSON(w, http.StatusConflict, map[string]string{"error": "证书续签检查正在执行，请稍候"})
		return
	}
	if state, _ := a.readCertificateRenewProgress(); state == "running" && !a.certificateRenewStateOlderThan(15*time.Minute) {
		a.certificateRenewMu.Unlock()
		writeJSON(w, http.StatusConflict, map[string]string{"error": "证书续签检查正在执行，请稍候"})
		return
	}
	a.certificateRenewing = true
	a.certificateRenewMu.Unlock()
	finish := func(state, message string) {
		_ = a.writeCertificateRenewProgress(state, message)
		a.certificateRenewMu.Lock()
		a.certificateRenewing = false
		a.certificateRenewMu.Unlock()
	}
	if err := os.MkdirAll(a.runtime.DataDir, 0700); err != nil {
		finish("failed", "无法创建证书续签状态目录。")
		serverError(w, err)
		return
	}
	if err := a.writeCertificateRenewProgress("running", "正在检查证书续签条件…"); err != nil {
		a.certificateRenewMu.Lock()
		a.certificateRenewing = false
		a.certificateRenewMu.Unlock()
		serverError(w, err)
		return
	}
	logFile, err := os.OpenFile(filepath.Join(a.runtime.DataDir, "cert-renew.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		finish("failed", "无法写入证书续签日志。")
		serverError(w, err)
		return
	}
	_, _ = logFile.WriteString("\n[" + time.Now().Format(time.RFC3339) + "] 面板请求续签检查\n")
	_ = logFile.Close()
	if systemdAvailable() {
		// 面板服务有 ProtectSystem=full 沙箱，直接跑 certbot 写不了
		// 证书目录（/etc/letsencrypt 只读，Errno 30）。
		// 改触发沙箱外的 kota-cert-renew.service
		// （与每日定时续签同一 unit），最终状态和日志由续签脚本自己
		// 写文件，deploy hook 重启面板也不会丢结果、不误报失败。
		_ = runCommandTimeout(15*time.Second, "systemctl", "reset-failed", "kota-cert-renew.service")
		if output, err := commandOutputTimeout(15*time.Second, "systemctl", "start", "--no-block", "kota-cert-renew.service"); err != nil {
			finish("failed", "无法启动证书续签检查。")
			serverError(w, errors.New("无法启动证书续签检查："+strings.TrimSpace(string(output))))
			return
		}
		a.certificateRenewMu.Lock()
		a.certificateRenewing = false
		a.certificateRenewMu.Unlock()
		writeJSON(w, http.StatusAccepted, map[string]string{"message": "已开始检查证书续签条件，完成后会显示结果"})
		return
	}
	logFile, err = os.OpenFile(filepath.Join(a.runtime.DataDir, "cert-renew.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		finish("failed", "无法写入证书续签日志。")
		serverError(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	cmd := exec.CommandContext(ctx, "/usr/local/bin/kota-cert-renew")
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	if err := cmd.Start(); err != nil {
		cancel()
		_ = logFile.Close()
		finish("failed", "无法启动证书续签检查。")
		serverError(w, err)
		return
	}
	go func() {
		defer cancel()
		err := cmd.Wait()
		_ = logFile.Close()
		if err != nil {
			finish("failed", "证书续签检查失败，请查看续签日志。")
			return
		}
		finish("success", "证书续签检查完成；若证书已更新，面板与核心已自动重载。")
	}()
	writeJSON(w, http.StatusAccepted, map[string]string{"message": "已开始检查证书续签条件，完成后会显示结果"})
}

func (a *App) certificateRenewStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w)
		return
	}
	state, message := a.readCertificateRenewProgress()
	if state == "running" && a.certificateRenewStateOlderThan(15*time.Minute) {
		// GET 不写状态文件，避免与续签脚本竞态；只在响应里报失败，
		// 下次手动续签时旧状态会被覆盖。
		state = "failed"
		message = "证书续签检查长时间未完成，请查看续签日志后重试。"
	}
	writeJSON(w, http.StatusOK, map[string]any{"running": state == "running", "message": message})
}

func (a *App) certificateRenewStatusPath() string {
	return filepath.Join(a.runtime.DataDir, "certificate-renew.status")
}

func (a *App) certificateRenewStateOlderThan(age time.Duration) bool {
	info, err := os.Stat(a.certificateRenewStatusPath())
	return err == nil && time.Since(info.ModTime()) > age
}

func (a *App) writeCertificateRenewProgress(state, message string) error {
	return writeTaskProgress(a.certificateRenewStatusPath(), "", state, message)
}

func (a *App) readCertificateRenewProgress() (string, string) {
	progress := readTaskProgress(a.certificateRenewStatusPath())
	return progress.State, progress.Message
}
