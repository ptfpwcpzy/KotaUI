package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/ptfpwcpzy/KotaUI/internal/app"
)

// 显式新 env 无效时 fail-closed，不回退文件里的旧密码。
func TestLoadRuntimeInvalidExplicitEnvFailsClosed(t *testing.T) {
	hash, err := app.HashAdminPassword("file-password")
	if err != nil {
		t.Fatal(err)
	}
	body := "KOTAUI_ADMIN_PASSWORD_HASH='" + hash + "'\nKOTAUI_DOMAIN=example.test\n"

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "runtime.env"), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	clearRuntimeEnv(t)
	t.Setenv("KOTAUI_DATA_DIR", dir)
	t.Setenv("KOTAUI_ADMIN_PASSWORD_HASH", "not-a-hash")
	if _, err := loadRuntime(); err == nil {
		t.Fatal("invalid explicit env hash must fail, not fall back to file password")
	}

	dir2 := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir2, "runtime.env"), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	clearRuntimeEnv(t)
	t.Setenv("KOTAUI_DATA_DIR", dir2)
	t.Setenv("KOTAUI_ADMIN_PASSWORD", "short")
	if _, err := loadRuntime(); err == nil {
		t.Fatal("invalid explicit env plaintext must fail, not fall back to file password")
	}
}
