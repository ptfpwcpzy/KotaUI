package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// taskProgress is the common JSON on-disk contract for maintenance work.
type taskProgress struct {
	RunID     string `json:"runId,omitempty"`
	State     string `json:"state"`
	Message   string `json:"message,omitempty"`
	UpdatedAt int64  `json:"updatedAt"`
}

func writeTaskProgress(path, runID, state, message string) error {
	if !validTaskState(state) {
		return os.ErrInvalid
	}
	progress := taskProgress{
		RunID:     strings.TrimSpace(runID),
		State:     strings.TrimSpace(state),
		Message:   strings.TrimSpace(message),
		UpdatedAt: time.Now().Unix(),
	}
	body, err := json.Marshal(progress)
	if err != nil {
		return err
	}
	// 随机临时名：面板与脚本并发写同一状态文件时不互相踩。
	tmpFile, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	temporary := tmpFile.Name()
	defer os.Remove(temporary)
	if _, err := tmpFile.Write(append(body, '\n')); err != nil {
		tmpFile.Close()
		return err
	}
	if err := tmpFile.Chmod(0600); err != nil {
		tmpFile.Close()
		return err
	}
	if err := tmpFile.Close(); err != nil {
		return err
	}
	return os.Rename(temporary, path)
}

func readTaskProgress(path string) taskProgress {
	body, err := os.ReadFile(path)
	if err != nil {
		return taskProgress{}
	}
	var progress taskProgress
	if json.Unmarshal(body, &progress) == nil && validTaskState(progress.State) {
		return progress
	}
	return taskProgress{}
}

func validTaskState(value string) bool {
	switch strings.TrimSpace(value) {
	case "running", "success", "failed":
		return true
	default:
		return false
	}
}
