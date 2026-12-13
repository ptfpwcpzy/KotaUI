package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ptfpwcpzy/KotaUI/internal/app"
)

// clearRuntimeEnv 清掉可能从外部环境漏进来的 KOTAUI_*，让 loadRuntime
// 只看测试自己写的文件和显式 Setenv。
func clearRuntimeEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"KOTAUI_ADMIN_PASSWORD", "KOTAUI_ADMIN_PASSWORD_HASH", "KOTAUI_ADMIN_USER",
		"KOTAUI_PANEL_PORT", "KOTAUI_SUBSCRIPTION_PORT", "KOTAUI_STATS_PORT",
		"KOTAUI_LISTEN", "KOTAUI_DOMAIN",
	} {
		t.Setenv(key, "")
	}
}

func TestLoadRuntimeRejectsWeakDefaultPassword(t *testing.T) {
	dir := t.TempDir()
	clearRuntimeEnv(t)
	t.Setenv("KOTAUI_DATA_DIR", dir)
	t.Setenv("KOTAUI_ADMIN_PASSWORD", "change-me")
	if _, err := loadRuntime(); err == nil {
		t.Fatal("expected weak default password to fail")
	}
}

func TestLoadRuntimeRejectsDuplicatePorts(t *testing.T) {
	dir := t.TempDir()
	clearRuntimeEnv(t)
	t.Setenv("KOTAUI_DATA_DIR", dir)
	t.Setenv("KOTAUI_ADMIN_PASSWORD", "strong-password")
	t.Setenv("KOTAUI_PANEL_PORT", "1989")
	t.Setenv("KOTAUI_SUBSCRIPTION_PORT", "1989")
	if _, err := loadRuntime(); err == nil {
		t.Fatal("expected duplicate ports to fail")
	}
}

func TestLoadRuntimeReadsValidRuntimeEnv(t *testing.T) {
	dir := t.TempDir()
	body := "KOTAUI_PANEL_PORT=1989\nKOTAUI_LISTEN=0.0.0.0:1989\nKOTAUI_SUBSCRIPTION_PORT=1109\nKOTAUI_STATS_PORT=9090\nKOTAUI_ADMIN_USER=admin\nKOTAUI_ADMIN_PASSWORD=strong-password\nKOTAUI_DOMAIN=example.test\n"
	if err := os.WriteFile(filepath.Join(dir, "runtime.env"), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	clearRuntimeEnv(t)
	t.Setenv("KOTAUI_DATA_DIR", dir)
	runtime, err := loadRuntime()
	if err != nil {
		t.Fatal(err)
	}
	if runtime.Listen != "0.0.0.0:1989" || runtime.SubscriptionPort != 1109 || runtime.StatsPort != 9090 {
		t.Fatalf("unexpected runtime: %#v", runtime)
	}
	// 文件里的明文启动时自动迁移成哈希，本次就用哈希校验。
	if !app.IsAdminPasswordHash(runtime.AdminPassword) || !app.VerifyAdminPassword(runtime.AdminPassword, "strong-password") {
		t.Fatalf("password not migrated to hash: %q", runtime.AdminPassword)
	}
	migrated, err := os.ReadFile(filepath.Join(dir, "runtime.env"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(migrated), "strong-password") || strings.Contains(string(migrated), "KOTAUI_ADMIN_PASSWORD=") {
		t.Fatalf("plaintext left in runtime.env:\n%s", migrated)
	}
	if !strings.Contains(string(migrated), "KOTAUI_ADMIN_PASSWORD_HASH='"+runtime.AdminPassword+"'") {
		t.Fatalf("hash line missing in runtime.env:\n%s", migrated)
	}
	for _, line := range []string{"KOTAUI_PANEL_PORT=1989", "KOTAUI_ADMIN_USER=admin", "KOTAUI_DOMAIN=example.test"} {
		if !strings.Contains(string(migrated), line) {
			t.Fatalf("line %q not preserved:\n%s", line, migrated)
		}
	}
	info, err := os.Stat(filepath.Join(dir, "runtime.env"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("runtime.env perm = %o, want 600", info.Mode().Perm())
	}
	// 迁移后再次启动：校验值不变，旧会话不失效。
	again, err := loadRuntime()
	if err != nil {
		t.Fatal(err)
	}
	if again.AdminPassword != runtime.AdminPassword {
		t.Fatal("stored verifier changed across restart after migration")
	}
}

func TestLoadRuntimeReadsShellQuotedRuntimeEnv(t *testing.T) {
	dir := t.TempDir()
	// 与 install.sh 写入格式一致：单引号包裹，内含 '\'' 转义
	body := "KOTAUI_PANEL_PORT=1989\nKOTAUI_LISTEN=0.0.0.0:1989\nKOTAUI_SUBSCRIPTION_PORT=1109\nKOTAUI_STATS_PORT=9090\n" +
		"KOTAUI_ADMIN_USER='admin'\nKOTAUI_ADMIN_PASSWORD='p@ss'\\''w0rd'\nKOTAUI_DOMAIN=\"example.test\"\n"
	if err := os.WriteFile(filepath.Join(dir, "runtime.env"), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	clearRuntimeEnv(t)
	t.Setenv("KOTAUI_DATA_DIR", dir)
	runtime, err := loadRuntime()
	if err != nil {
		t.Fatal(err)
	}
	if runtime.AdminUser != "admin" {
		t.Fatalf("single-quoted user not unquoted: %q", runtime.AdminUser)
	}
	// 引号里的明文正确解析后迁移成哈希，能用原密码校验通过。
	if !app.VerifyAdminPassword(runtime.AdminPassword, "p@ss'w0rd") {
		t.Fatalf("escaped single quote not handled: %q", runtime.AdminPassword)
	}
	if runtime.Domain != "example.test" {
		t.Fatalf("double-quoted domain not unquoted: %q", runtime.Domain)
	}
}

func TestShellUnquote(t *testing.T) {
	cases := map[string]string{
		`admin`:        `admin`,
		`'admin'`:      `admin`,
		`"admin"`:      `admin`,
		`'a'\''b'`:     `a'b`,
		`"a\"b"`:       `a"b`,
		`it's`:         `it's`,
		`'unbalanced`:  `'unbalanced`,
		`p@ss=w0rd`:    `p@ss=w0rd`,
		`'p@ss=w0rd'`:  `p@ss=w0rd`,
		`  'spaced'  `: `spaced`,
		``:             ``,
		`''`:           ``,
		`'a'b`:         `'a'b`,
	}
	for in, want := range cases {
		if got := shellUnquote(in); got != want {
			t.Errorf("shellUnquote(%q) = %q, want %q", in, got, want)
		}
	}
}

// systemd EnvironmentFile 把文件明文灌进 env 时，迁移后本次就用哈希，
// 旧会话只失效一次。
func TestLoadRuntimeMigratesWhenEnvMirrorsFile(t *testing.T) {
	dir := t.TempDir()
	body := "# comment\nKOTAUI_ADMIN_USER=admin\nKOTAUI_ADMIN_PASSWORD=strong-password\nKOTAUI_DOMAIN=example.test\n"
	if err := os.WriteFile(filepath.Join(dir, "runtime.env"), []byte(body), 0644); err != nil {
		t.Fatal(err)
	}
	clearRuntimeEnv(t)
	t.Setenv("KOTAUI_DATA_DIR", dir)
	t.Setenv("KOTAUI_ADMIN_PASSWORD", "strong-password")
	runtime, err := loadRuntime()
	if err != nil {
		t.Fatal(err)
	}
	if !app.IsAdminPasswordHash(runtime.AdminPassword) || !app.VerifyAdminPassword(runtime.AdminPassword, "strong-password") {
		t.Fatalf("expected migrated hash, got %q", runtime.AdminPassword)
	}
	migrated, _ := os.ReadFile(filepath.Join(dir, "runtime.env"))
	if !strings.Contains(string(migrated), "# comment") || strings.Contains(string(migrated), "strong-password") {
		t.Fatalf("migration did not preserve other lines:\n%s", migrated)
	}
	info, _ := os.Stat(filepath.Join(dir, "runtime.env"))
	if info.Mode().Perm() != 0600 {
		t.Fatalf("runtime.env perm = %o, want 600", info.Mode().Perm())
	}
}

// env 显式明文覆盖文件哈希：以明文登录，不动文件里的哈希。
func TestLoadRuntimeEnvPlainOverridesFileHash(t *testing.T) {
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
	t.Setenv("KOTAUI_ADMIN_PASSWORD", "env-password")
	// systemd 同时把文件哈希灌进 env 时也一样。
	t.Setenv("KOTAUI_ADMIN_PASSWORD_HASH", hash)
	runtime, err := loadRuntime()
	if err != nil {
		t.Fatal(err)
	}
	if runtime.AdminPassword != "env-password" {
		t.Fatalf("env plaintext should win, got %q", runtime.AdminPassword)
	}
	after, _ := os.ReadFile(filepath.Join(dir, "runtime.env"))
	if string(after) != body {
		t.Fatalf("runtime.env modified:\n%s", after)
	}
}

// env 哈希优先于文件明文；文件明文仍被迁移清掉。
func TestLoadRuntimeEnvHashPreferred(t *testing.T) {
	dir := t.TempDir()
	hash, err := app.HashAdminPassword("env-password")
	if err != nil {
		t.Fatal(err)
	}
	body := "KOTAUI_ADMIN_PASSWORD=file-password\nKOTAUI_DOMAIN=example.test\n"
	if err := os.WriteFile(filepath.Join(dir, "runtime.env"), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	clearRuntimeEnv(t)
	t.Setenv("KOTAUI_DATA_DIR", dir)
	t.Setenv("KOTAUI_ADMIN_PASSWORD_HASH", hash)
	runtime, err := loadRuntime()
	if err != nil {
		t.Fatal(err)
	}
	if runtime.AdminPassword != hash {
		t.Fatalf("env hash should win, got %q", runtime.AdminPassword)
	}
	after, _ := os.ReadFile(filepath.Join(dir, "runtime.env"))
	if strings.Contains(string(after), "file-password") {
		t.Fatalf("plaintext left in runtime.env:\n%s", after)
	}
}

// 文件里哈希和明文都有：哈希生效，明文行清掉。
func TestLoadRuntimeStripsPlaintextWhenHashPresent(t *testing.T) {
	dir := t.TempDir()
	hash, err := app.HashAdminPassword("file-password")
	if err != nil {
		t.Fatal(err)
	}
	body := "KOTAUI_ADMIN_PASSWORD=old-password\nKOTAUI_ADMIN_PASSWORD_HASH=" + hash + "\nKOTAUI_DOMAIN=example.test\n"
	if err := os.WriteFile(filepath.Join(dir, "runtime.env"), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	clearRuntimeEnv(t)
	t.Setenv("KOTAUI_DATA_DIR", dir)
	runtime, err := loadRuntime()
	if err != nil {
		t.Fatal(err)
	}
	if runtime.AdminPassword != hash {
		t.Fatalf("file hash should win, got %q", runtime.AdminPassword)
	}
	after, _ := os.ReadFile(filepath.Join(dir, "runtime.env"))
	if strings.Contains(string(after), "old-password") || !strings.Contains(string(after), hash) {
		t.Fatalf("plaintext not stripped:\n%s", after)
	}
}

func TestLoadRuntimeRejectsMalformedHash(t *testing.T) {
	dir := t.TempDir()
	clearRuntimeEnv(t)
	t.Setenv("KOTAUI_DATA_DIR", dir)
	t.Setenv("KOTAUI_ADMIN_PASSWORD_HASH", "not-a-hash")
	if _, err := loadRuntime(); err == nil {
		t.Fatal("expected malformed hash to fail")
	}
}

// 迁移失败只记日志，继续用明文，不阻止启动。
func TestResolveAdminPasswordMigrationFailureFallsBackToPlaintext(t *testing.T) {
	clearRuntimeEnv(t)
	missing := filepath.Join(t.TempDir(), "no-such-dir", "runtime.env")
	stored, err := resolveAdminPassword(missing, map[string]string{"KOTAUI_ADMIN_PASSWORD": "strong-password"})
	if err != nil {
		t.Fatal(err)
	}
	if stored != "strong-password" {
		t.Fatalf("expected plaintext fallback, got %q", stored)
	}
}

func TestRunHashPassword(t *testing.T) {
	var out strings.Builder
	if err := runHashPassword(strings.NewReader("secret-password\n"), &out); err != nil {
		t.Fatal(err)
	}
	hash := strings.TrimSpace(out.String())
	if !app.IsAdminPasswordHash(hash) || !app.VerifyAdminPassword(hash, "secret-password") {
		t.Fatalf("hash-password output does not verify: %q", hash)
	}
	// CRLF 结尾同样去掉换行。
	out.Reset()
	if err := runHashPassword(strings.NewReader("secret-password\r\n"), &out); err != nil {
		t.Fatal(err)
	}
	if !app.VerifyAdminPassword(strings.TrimSpace(out.String()), "secret-password") {
		t.Fatal("CRLF input hash does not verify")
	}
	for _, weak := range []string{"short\n", "change-me\n", "\n", ""} {
		if err := runHashPassword(strings.NewReader(weak), &strings.Builder{}); err == nil {
			t.Errorf("runHashPassword(%q) expected error", weak)
		}
	}
}

// sourceRuntimeEnvHash 用 sh set -u source runtime.env 并打印哈希值，
// 复现 kota 菜单的读取方式：未加引号时 $600000 会报 parameter not set。
func sourceRuntimeEnvHash(t *testing.T, path string) string {
	t.Helper()
	out, err := exec.Command("sh", "-c", `set -u; . "$1"; printf %s "$KOTAUI_ADMIN_PASSWORD_HASH"`, "sh", path).Output()
	if err != nil {
		t.Fatalf("sh source runtime.env failed: %v", err)
	}
	return string(out)
}

// 迁移写出的 runtime.env 必须能被 shell source，哈希完整无展开。
func TestMigratedRuntimeEnvShellSourceable(t *testing.T) {
	dir := t.TempDir()
	body := "KOTAUI_ADMIN_USER=admin\nKOTAUI_ADMIN_PASSWORD=<redacted>\n"
	if err := os.WriteFile(filepath.Join(dir, "runtime.env"), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	clearRuntimeEnv(t)
	t.Setenv("KOTAUI_DATA_DIR", dir)
	runtime, err := loadRuntime()
	if err != nil {
		t.Fatal(err)
	}
	if got := sourceRuntimeEnvHash(t, filepath.Join(dir, "runtime.env")); got != runtime.AdminPassword {
		t.Fatalf("sourced hash = %q, want %q", got, runtime.AdminPassword)
	}
}

// 旧版迁移写坏的未加引号哈希行，面板启动时自愈成单引号，
// 校验值不变（旧会话不失效），之后 shell 能正常 source。
func TestLoadRuntimeRepairsUnquotedHashLine(t *testing.T) {
	dir := t.TempDir()
	hash, err := app.HashAdminPassword("file-password")
	if err != nil {
		t.Fatal(err)
	}
	body := "KOTAUI_ADMIN_USER=admin\nKOTAUI_ADMIN_PASSWORD_HASH=" + hash + "\nKOTAUI_DOMAIN=example.test\n"
	if err := os.WriteFile(filepath.Join(dir, "runtime.env"), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	clearRuntimeEnv(t)
	t.Setenv("KOTAUI_DATA_DIR", dir)
	runtime, err := loadRuntime()
	if err != nil {
		t.Fatal(err)
	}
	if runtime.AdminPassword != hash || !app.VerifyAdminPassword(runtime.AdminPassword, "file-password") {
		t.Fatalf("verifier changed or does not verify: %q", runtime.AdminPassword)
	}
	after, _ := os.ReadFile(filepath.Join(dir, "runtime.env"))
	if !strings.Contains(string(after), "KOTAUI_ADMIN_PASSWORD_HASH='"+hash+"'") {
		t.Fatalf("hash line not repaired:\n%s", after)
	}
	if got := sourceRuntimeEnvHash(t, filepath.Join(dir, "runtime.env")); got != hash {
		t.Fatalf("sourced hash = %q, want %q", got, hash)
	}
}

// 菜单/install 写的带单引号哈希行正常解析校验，文件不被改动。
func TestLoadRuntimeQuotedHashVerifies(t *testing.T) {
	dir := t.TempDir()
	hash, err := app.HashAdminPassword("file-password")
	if err != nil {
		t.Fatal(err)
	}
	body := "KOTAUI_ADMIN_PASSWORD_HASH='" + hash + "'\n"
	if err := os.WriteFile(filepath.Join(dir, "runtime.env"), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	clearRuntimeEnv(t)
	t.Setenv("KOTAUI_DATA_DIR", dir)
	runtime, err := loadRuntime()
	if err != nil {
		t.Fatal(err)
	}
	if !app.VerifyAdminPassword(runtime.AdminPassword, "file-password") {
		t.Fatal("quoted hash does not verify")
	}
	after, _ := os.ReadFile(filepath.Join(dir, "runtime.env"))
	if string(after) != body {
		t.Fatalf("runtime.env modified:\n%s", after)
	}
}
