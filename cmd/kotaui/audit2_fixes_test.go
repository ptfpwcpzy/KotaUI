package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ptfpwcpzy/KotaUI/internal/app"
)

// 2：clash 端口（stats+1）与面板冲突时启动校验拒绝。
func TestLoadRuntimeRejectsClashPortConflict(t *testing.T) {
	dir := t.TempDir()
	clearRuntimeEnv(t)
	t.Setenv("KOTAUI_DATA_DIR", dir)
	t.Setenv("KOTAUI_ADMIN_PASSWORD", "strong-password")
	t.Setenv("KOTAUI_PANEL_PORT", "1989")
	t.Setenv("KOTAUI_STATS_PORT", "1988") // clash = 1989
	if _, err := loadRuntime(); err == nil {
		t.Fatal("clash port colliding with panel must fail")
	}
}

// 12 修订：显式 env 哈希无效时 fail-closed，不回退文件旧密码
// （无法区分新设的坏值与 OpenRC 残留旧值，安全优先，宁可报错）。
func TestLoadRuntimeEnvBadHashFileGoodHash(t *testing.T) {
	dir := t.TempDir()
	hash, err := app.HashAdminPassword("file-password")
	if err != nil {
		t.Fatal(err)
	}
	body := "KOTAUI_ADMIN_PASSWORD_HASH='" + hash + "'\nKOTAUI_DOMAIN=example.test\n"
	if err := os.WriteFile(filepath.Join(dir, "runtime.env"), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	clearRuntimeEnv(t)
	t.Setenv("KOTAUI_DATA_DIR", dir)
	t.Setenv("KOTAUI_ADMIN_PASSWORD_HASH", "stale-invalid-hash")
	if _, err := loadRuntime(); err == nil {
		t.Fatal("invalid explicit env hash must fail closed, not fall back to file password")
	}
}

// 12 修订：显式 env 明文不合法时 fail-closed，不回退文件旧密码。
func TestLoadRuntimeEnvBadPlainFileMigrated(t *testing.T) {
	dir := t.TempDir()
	hash, err := app.HashAdminPassword("file-password")
	if err != nil {
		t.Fatal(err)
	}
	body := "KOTAUI_ADMIN_PASSWORD_HASH='" + hash + "'\nKOTAUI_DOMAIN=example.test\n"
	if err := os.WriteFile(filepath.Join(dir, "runtime.env"), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	clearRuntimeEnv(t)
	t.Setenv("KOTAUI_DATA_DIR", dir)
	t.Setenv("KOTAUI_ADMIN_PASSWORD", "change-me")
	if _, err := loadRuntime(); err == nil {
		t.Fatal("invalid explicit env plaintext must fail closed, not fall back to file password")
	}
}

// 25：文件哈希损坏但明文有效时回落明文并迁移自愈。
func TestLoadRuntimeCorruptHashValidPlain(t *testing.T) {
	dir := t.TempDir()
	body := "KOTAUI_ADMIN_PASSWORD=strong-password\nKOTAUI_ADMIN_PASSWORD_HASH=corrupt-hash\nKOTAUI_DOMAIN=example.test\n"
	if err := os.WriteFile(filepath.Join(dir, "runtime.env"), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	clearRuntimeEnv(t)
	t.Setenv("KOTAUI_DATA_DIR", dir)
	runtime, err := loadRuntime()
	if err != nil {
		t.Fatal(err)
	}
	if !app.VerifyAdminPassword(runtime.AdminPassword, "strong-password") {
		t.Fatalf("must fall back to plaintext password, got %q", runtime.AdminPassword)
	}
	after, _ := os.ReadFile(filepath.Join(dir, "runtime.env"))
	if strings.Contains(string(after), "strong-password") || strings.Contains(string(after), "corrupt-hash") {
		t.Fatalf("runtime.env not healed:\n%s", after)
	}
}

// 22：hash-password 超 4096 字节报错不截断。
func TestRunHashPasswordTooLong(t *testing.T) {
	long := strings.Repeat("a", 4097) + "\n"
	if err := runHashPassword(strings.NewReader(long), &strings.Builder{}); err == nil {
		t.Fatal("password over 4096 bytes must fail, not truncate")
	}
	exact := strings.Repeat("a", 4096) + "\n"
	var out strings.Builder
	if err := runHashPassword(strings.NewReader(exact), &out); err != nil {
		t.Fatal(err)
	}
	if !app.VerifyAdminPassword(strings.TrimSpace(out.String()), strings.Repeat("a", 4096)) {
		t.Fatal("4096-byte password hash must verify")
	}
}
