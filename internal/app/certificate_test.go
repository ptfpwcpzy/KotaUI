package app

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCertificateRenewStatusExpiresStaleTask(t *testing.T) {
	a := testApp(t)
	if err := a.writeCertificateRenewProgress("running", "正在检查证书续签条件…"); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-16 * time.Minute)
	if err := os.Chtimes(a.certificateRenewStatusPath(), old, old); err != nil {
		t.Fatal(err)
	}
	w := request(t, a.Handler(), http.MethodGet, "/api/certificate/status", nil, login(t, a))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "长时间未完成") || strings.Contains(w.Body.String(), `"running":true`) {
		t.Fatalf("unexpected certificate status: %d %s", w.Code, w.Body.String())
	}
}

// systemd 下手动续签必须触发沙箱外的 kota-cert-renew.service，
// 不能在面板进程里直接跑 certbot（ProtectSystem=full 写不了
// /etc/letsencrypt）。触发后状态保持 running，最终结果由脚本写。
func TestRenewCertificateTriggersSystemdUnit(t *testing.T) {
	a := testApp(t)
	previous := systemdAvailable
	systemdAvailable = func() bool { return true }
	t.Cleanup(func() { systemdAvailable = previous })
	binDir := t.TempDir()
	logPath := filepath.Join(binDir, "systemctl.log")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"" + logPath + "\"\n"
	if err := os.WriteFile(filepath.Join(binDir, "systemctl"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)
	w := request(t, a.Handler(), http.MethodPost, "/api/certificate/renew", nil, login(t, a))
	if w.Code != http.StatusAccepted {
		t.Fatalf("renew status = %d, body %s", w.Code, w.Body.String())
	}
	calls, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(calls), "start --no-block kota-cert-renew.service") {
		t.Fatalf("systemctl calls = %q", calls)
	}
	if state, _ := a.readCertificateRenewProgress(); state != "running" {
		t.Fatalf("progress state = %q, want running (script writes final)", state)
	}
	a.certificateRenewMu.Lock()
	renewing := a.certificateRenewing
	a.certificateRenewMu.Unlock()
	if renewing {
		t.Fatal("certificateRenewing not released after triggering unit")
	}
}
