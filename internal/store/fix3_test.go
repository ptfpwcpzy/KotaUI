package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ptfpwcpzy/KotaUI/internal/config"
)

// 订阅随机串落盘加密、内存明文：链接值不变，state.json 里查不到明文。
func TestSubscriptionSuffixEncryptedAtRest(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir, "example.test")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Update(func(state *config.State) error {
		state.Clients = []config.Client{{ID: "c1", Username: "alice", SubscriptionSuffix: "abcdwxyz", Credentials: map[string]string{}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "abcdwxyz") {
		t.Fatalf("subscription suffix stored in plaintext:\n%s", raw)
	}
	if got := s.Snapshot().Clients[0].SubscriptionSuffix; got != "abcdwxyz" {
		t.Fatalf("in-memory suffix = %q, want abcdwxyz", got)
	}
	reopened, err := Open(dir, "example.test")
	if err != nil {
		t.Fatal(err)
	}
	if got := reopened.Snapshot().Clients[0].SubscriptionSuffix; got != "abcdwxyz" {
		t.Fatalf("reopened suffix = %q, want abcdwxyz (link must stay byte-identical)", got)
	}
}

// 旧版明文随机串启动时自动迁移加密，值不变。
func TestSubscriptionSuffixPlaintextMigration(t *testing.T) {
	dir := t.TempDir()
	legacy := `{"settings":{"domain":"example.test","subscriptionPath":"/kota-sub"},"inbounds":[],"clients":[{"id":"c1","username":"alice","subscriptionSuffix":"legacyab","inboundIds":[],"credentials":{}}],"created":"2026-01-01T00:00:00Z"}`
	if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte(legacy), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(dir, "example.test")
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Snapshot().Clients[0].SubscriptionSuffix; got != "legacyab" {
		t.Fatalf("migrated suffix = %q, want legacyab", got)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "legacyab") {
		t.Fatalf("legacy suffix still plaintext after migration:\n%s", raw)
	}
}
