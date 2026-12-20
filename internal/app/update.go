package app

import (
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// lastUpdateRunID 保证 runID 单调递增不重复（脚本只认数字 runId）。
var lastUpdateRunID atomic.Int64

func nextUpdateRunID() string {
	for {
		now := time.Now().UnixNano()
		last := lastUpdateRunID.Load()
		next := now
		if next <= last {
			next = last + 1
		}
		if lastUpdateRunID.CompareAndSwap(last, next) {
			return strconv.FormatInt(next, 10)
		}
	}
}

func (a *App) updatePanel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w)
		return
	}
	// 与配置变更共用统一锁到更新任务启动为止：不能在配置提交/
	// 回滚中途启动更新，也不能让配置变更插进更新启动窗口。
	a.mutateMu.Lock()
	defer a.mutateMu.Unlock()
	if progress := a.readUpdateProgressDetail(); progress.State == "running" && !a.updateIsRunning() {
		a.finishUpdateForRun(progress.RunID, "failed", "上一更新任务未完成或已停止，请查看更新日志后重新尝试。")
	}
	if a.updateIsRunning() {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "更新任务正在执行，请稍候"})
		return
	}
	runID := nextUpdateRunID()
	a.updateMu.Lock()
	if a.updateRunning {
		a.updateMu.Unlock()
		writeJSON(w, http.StatusConflict, map[string]string{"error": "更新任务正在执行，请稍候"})
		return
	}
	a.updateRunning = true
	a.updateRunID = runID
	a.updateMessage = "正在准备更新…"
	a.updateMu.Unlock()

	if err := os.MkdirAll(a.runtime.DataDir, 0700); err != nil {
		a.finishUpdateForRun(runID, "failed", "无法创建更新状态目录")
		serverError(w, err)
		return
	}
	if err := a.writeUpdateProgressForRun(runID, "running", "正在启动独立更新服务…"); err != nil {
		a.finishUpdateForRun(runID, "failed", "无法记录更新状态")
		serverError(w, err)
		return
	}
	if err := os.WriteFile(filepath.Join(a.runtime.DataDir, "update.context"), []byte("KOTAUI_UPDATE_RUN_ID="+runID+"\n"), 0600); err != nil {
		a.finishUpdateForRun(runID, "failed", "无法准备更新任务上下文")
		serverError(w, err)
		return
	}

	if systemdAvailable() {
		_ = runCommandTimeout(15*time.Second, "systemctl", "reset-failed", "kota-update.service")
		if output, err := commandOutputTimeout(15*time.Second, "systemctl", "start", "--no-block", "kota-update.service"); err != nil {
			a.finishUpdateForRun(runID, "failed", "无法启动独立更新服务")
			serverError(w, errors.New("无法启动独立更新服务："+strings.TrimSpace(string(output))))
			return
		}
		a.setUpdateMessageForRun(runID, "更新服务已启动，正在等待任务上报阶段进度…")
		writeJSON(w, http.StatusAccepted, map[string]string{"runId": runID, "message": "更新任务已接受，正在后台下载和构建。"})
		return
	}

	logFile, err := os.OpenFile(filepath.Join(a.runtime.DataDir, "update.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		a.finishUpdateForRun(runID, "failed", "无法写入更新日志")
		serverError(w, err)
		return
	}
	_, _ = logFile.WriteString("\n[" + time.Now().Format(time.RFC3339) + "] 面板请求更新 run=" + runID + "\n")
	cmd := exec.Command("/usr/local/bin/kota", "update", "--yes")
	cmd.Env = append(os.Environ(), "KOTAUI_PANEL_UPDATE=1", "KOTAUI_UPDATE_RUN_ID="+runID)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		a.finishUpdateForRun(runID, "failed", "无法启动更新脚本")
		serverError(w, err)
		return
	}
	a.setUpdateMessageForRun(runID, "正在下载、构建并替换面板与核心，请勿关闭页面。")
	go func() {
		err := cmd.Wait()
		_ = logFile.Close()
		if err != nil {
			a.finishUpdateForRun(runID, "failed", "更新失败，请查看更新日志。")
			return
		}
		a.finishUpdateForRun(runID, "success", "更新完成，服务正在恢复。")
	}()
	writeJSON(w, http.StatusAccepted, map[string]string{"runId": runID, "message": "更新任务已接受，正在后台下载和构建。"})
}

func (a *App) updateStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w)
		return
	}
	expectedRunID := strings.TrimSpace(r.URL.Query().Get("runId"))
	progress := a.readUpdateProgressDetail()
	if expectedRunID != "" && progress.RunID != "" && progress.RunID != expectedRunID {
		writeJSON(w, http.StatusOK, map[string]any{"running": false, "state": "superseded", "runId": progress.RunID, "message": "本次更新已被新的更新任务替代。"})
		return
	}
	// GET 不写状态文件，避免与更新脚本竞态；过期 running 只在
	// 响应与内存标志里按失败处理，文件由脚本/下次更新覆盖。
	if progress.State == "running" && !a.updateIsRunning() {
		progress.State = "failed"
		progress.Message = "更新任务已停止，请查看更新日志后重新尝试。"
	}
	if progress.State == "running" && strings.Contains(progress.Message, "正在启动独立更新服务") && a.updateStateOlderThan(time.Minute) {
		progress.State = "failed"
		progress.Message = "更新服务启动后未上报进度，请查看更新日志后重新尝试。"
	}
	a.updateMu.Lock()
	// 文件里是旧轮次的状态、内存里已有新一轮在跑时，旧状态不能
	// 覆盖新轮次（否则新更新会被误报完成、标志被清掉）。
	staleProgress := progress.RunID != "" && a.updateRunID != "" && progress.RunID != a.updateRunID && a.updateRunning
	if staleProgress {
		running, message, runID := a.updateRunning, a.updateMessage, a.updateRunID
		a.updateMu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"running": running, "state": "running", "runId": runID, "message": message, "updatedAt": progress.UpdatedAt})
		return
	}
	switch progress.State {
	case "running":
		a.updateRunning = true
		if progress.RunID != "" {
			a.updateRunID = progress.RunID
		}
		if progress.Message != "" {
			a.updateMessage = progress.Message
		}
	case "success", "failed":
		a.updateRunning = false
		if progress.Message != "" {
			a.updateMessage = progress.Message
		}
	}
	running, message, runID := a.updateRunning, a.updateMessage, a.updateRunID
	a.updateMu.Unlock()
	if progress.State == "" {
		progress.State = "idle"
	}
	writeJSON(w, http.StatusOK, map[string]any{"running": running, "state": progress.State, "runId": firstNonEmpty(progress.RunID, runID), "message": message, "updatedAt": progress.UpdatedAt})
}

func (a *App) updateStatePath() string { return filepath.Join(a.runtime.DataDir, "update.status") }

func (a *App) updateStateStale() bool { return a.updateStateOlderThan(15 * time.Second) }

func (a *App) updateStateOlderThan(age time.Duration) bool {
	info, err := os.Stat(a.updateStatePath())
	return err == nil && time.Since(info.ModTime()) > age
}

func (a *App) writeUpdateProgressForRun(runID, state, message string) error {
	return writeTaskProgress(a.updateStatePath(), runID, state, message)
}

func (a *App) readUpdateProgressDetail() taskProgress {
	return readTaskProgress(a.updateStatePath())
}

// setUpdateMessageForRun 只更新本轮次的消息，旧轮次的迟到回调
// 不能覆盖新轮次状态。
func (a *App) setUpdateMessageForRun(runID, message string) {
	a.updateMu.Lock()
	defer a.updateMu.Unlock()
	if runID != "" && a.updateRunID != "" && runID != a.updateRunID {
		return
	}
	a.updateMessage = message
}

func (a *App) finishUpdateForRun(runID, state, message string) {
	a.updateMu.Lock()
	// 旧轮次迟到的完成回调（上一轮 goroutine/请求）不能写状态
	// 文件、不能清掉新轮次的运行标志。
	if runID != "" && a.updateRunID != "" && runID != a.updateRunID && a.updateRunning {
		a.updateMu.Unlock()
		return
	}
	a.updateRunning = false
	if runID != "" {
		a.updateRunID = runID
	}
	a.updateMessage = message
	a.updateMu.Unlock()
	_ = a.writeUpdateProgressForRun(runID, state, message)
}

func (a *App) updateIsRunning() bool {
	progress := a.readUpdateProgressDetail()
	if progress.State == "success" || progress.State == "failed" {
		// 文件已到终态：本轮更新已结束。systemd 路径下更新由外部服务
		// 完成，面板侧从不调用 finishUpdateForRun，内存标志只能靠
		// 这里清掉；否则更新失败（面板没重启）后所有配置修改会被
		// 长期阻塞，直到有人打开更新状态页或重启面板。
		// 只有终态属于内存里这一轮（或无法区分轮次）时才清：新一轮
		// 更新刚置位、文件还没来得及写成 running 时，文件里还是上
		// 一轮的终态，不能把新一轮的标志清掉。
		a.updateMu.Lock()
		defer a.updateMu.Unlock()
		if progress.RunID == "" || a.updateRunID == "" || progress.RunID == a.updateRunID {
			a.updateRunning = false
			return false
		}
		return a.updateRunning
	}
	a.updateMu.Lock()
	inMemory := a.updateRunning
	a.updateMu.Unlock()
	if progress.State != "running" {
		return inMemory
	}
	if systemdAvailable() {
		return updateServiceActive() || !a.updateStateStale()
	}
	return inMemory || !a.updateStateStale()
}

func updateServiceActive() bool {
	output, err := commandOutputTimeout(5*time.Second, "systemctl", "show", "kota-update.service", "--property=ActiveState", "--value")
	if err != nil {
		return false
	}
	switch strings.TrimSpace(string(output)) {
	case "active", "activating", "reloading":
		return true
	default:
		return false
	}
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			return value
		}
	}
	return ""
}
