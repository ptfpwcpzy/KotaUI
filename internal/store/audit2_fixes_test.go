package store

import (
	"os"
	"path/filepath"
	"testing"
)

// 6：主文件缺失但 .bak 存在时从备份恢复，不建新 state。
func TestOpenRecoversFromBakWhenMainMissing(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir, "example.com")
	if err != nil {
		t.Fatal(err)
	}
	setAnchor(t, s, 111)
	setAnchor(t, s, 222) // .bak 里是 111，主文件 222
	if err := os.Remove(filepath.Join(dir, "state.json")); err != nil {
		t.Fatal(err)
	}
	recovered, err := Open(dir, "example.com")
	if err != nil {
		t.Fatal(err)
	}
	if got := recovered.Snapshot().RelayTraffic.UsedBytes; got != 111 {
		t.Fatalf("recovered anchor = %d, want 111 from bak", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "state.json")); err != nil {
		t.Fatalf("main file must be rewritten after recovery: %v", err)
	}
}

// 6：主文件损坏时恢复保存不能拿损坏主文件覆盖好 .bak。
func TestSaveDoesNotOverwriteBakWithCorruptMain(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir, "example.com")
	if err != nil {
		t.Fatal(err)
	}
	setAnchor(t, s, 111)
	setAnchor(t, s, 222)
	bakBefore, err := os.ReadFile(filepath.Join(dir, "state.json.bak"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte("{corrupt"), 0600); err != nil {
		t.Fatal(err)
	}
	recovered, err := Open(dir, "example.com")
	if err != nil {
		t.Fatal(err)
	}
	if got := recovered.Snapshot().RelayTraffic.UsedBytes; got != 111 {
		t.Fatalf("recovered anchor = %d, want 111", got)
	}
	bakAfter, err := os.ReadFile(filepath.Join(dir, "state.json.bak"))
	if err != nil {
		t.Fatal(err)
	}
	if string(bakBefore) != string(bakAfter) {
		t.Fatal("good .bak was overwritten during recovery save")
	}
	// 主文件已被恢复的好数据写回。
	again, err := Open(dir, "example.com")
	if err != nil {
		t.Fatal(err)
	}
	if got := again.Snapshot().RelayTraffic.UsedBytes; got != 111 {
		t.Fatalf("anchor after reopen = %d", got)
	}
}
