package app

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ptfpwcpzy/KotaUI/internal/config"
)

func TestHashAndVerifyAdminPassword(t *testing.T) {
	hash, err := HashAdminPassword("correct horse")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(hash, "pbkdf2-sha256$600000$") {
		t.Fatalf("unexpected hash format: %q", hash)
	}
	if !IsAdminPasswordHash(hash) {
		t.Fatalf("IsAdminPasswordHash(%q) = false", hash)
	}
	if !VerifyAdminPassword(hash, "correct horse") {
		t.Fatal("correct password rejected")
	}
	if VerifyAdminPassword(hash, "wrong horse") {
		t.Fatal("wrong password accepted")
	}
	// 随机盐：同一密码两次哈希不同，但都能校验。
	other, err := HashAdminPassword("correct horse")
	if err != nil {
		t.Fatal(err)
	}
	if other == hash {
		t.Fatal("hashes identical, salt not random")
	}
	if !VerifyAdminPassword(other, "correct horse") {
		t.Fatal("second hash does not verify")
	}
}

func TestVerifyAdminPasswordPlaintextCompat(t *testing.T) {
	if IsAdminPasswordHash("strong-password") {
		t.Fatal("plaintext reported as hash")
	}
	if !VerifyAdminPassword("strong-password", "strong-password") {
		t.Fatal("plaintext match rejected")
	}
	if VerifyAdminPassword("strong-password", "strong-passwore") {
		t.Fatal("plaintext mismatch accepted")
	}
	if VerifyAdminPassword("strong-password", "short") {
		t.Fatal("different-length plaintext accepted")
	}
	for _, malformed := range []string{
		"pbkdf2-sha256$abc$x$y",
		"pbkdf2-sha256$600000$!!$%%",
		"pbkdf2-sha256$0$AAAA$AAAA",
		"pbkdf2-sha256$600000$AAAA",
		"",
	} {
		if IsAdminPasswordHash(malformed) {
			t.Errorf("IsAdminPasswordHash(%q) = true", malformed)
		}
	}
}

func TestLoginWithHashedPassword(t *testing.T) {
	hash, err := HashAdminPassword("test-password")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	runtime := config.Runtime{DataDir: dir, Listen: "127.0.0.1:0", PanelPath: "/ptf", SubscriptionPort: 1109, Domain: "example.test", AdminUser: "admin", AdminPassword: hash, SingBoxConfig: filepath.Join(dir, "sing-box", "config.json"), StatsPort: 9090}
	a, err := New(runtime)
	if err != nil {
		t.Fatal(err)
	}
	w := request(t, a.Handler(), http.MethodPost, "/api/login", map[string]string{"username": "admin", "password": "test-password"}, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("login with hashed password: %d %s", w.Code, w.Body.String())
	}
	w = request(t, a.Handler(), http.MethodPost, "/api/login", map[string]string{"username": "admin", "password": "wrong-password"}, nil)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("login with wrong password: %d", w.Code)
	}
	w = request(t, a.Handler(), http.MethodPost, "/api/login", map[string]string{"username": "nobody", "password": "test-password"}, nil)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("login with wrong user: %d", w.Code)
	}
}

// 明文校验值（未迁移的旧部署）仍能登录，现有 testApp 即明文，这里显式覆盖。
func TestLoginWithPlaintextPassword(t *testing.T) {
	a := testApp(t)
	w := request(t, a.Handler(), http.MethodPost, "/api/login", map[string]string{"username": "admin", "password": "test-password"}, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("login with plaintext password: %d %s", w.Code, w.Body.String())
	}
	w = request(t, a.Handler(), http.MethodPost, "/api/login", map[string]string{"username": "admin", "password": "wrong-password"}, nil)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("login with wrong password: %d", w.Code)
	}
}

func TestSessionSurvivesRestartWithSameCredentials(t *testing.T) {
	runtime := config.Runtime{AdminUser: "admin", AdminPassword: "pbkdf2-sha256$600000$c2FsdA==$a2V5", DataDir: t.TempDir()}
	before := &App{key: mustSessionKey(t, runtime)}
	cookie := before.signSession(time.Now().Add(30 * 24 * time.Hour))
	after := &App{key: mustSessionKey(t, runtime)}
	if !after.verifySession(cookie) {
		t.Fatal("session invalid after restart with same credentials")
	}
}

func TestSessionInvalidAfterPasswordChange(t *testing.T) {
	runtime := config.Runtime{AdminUser: "admin", AdminPassword: "old-password", DataDir: t.TempDir()}
	before := &App{key: mustSessionKey(t, runtime)}
	cookie := before.signSession(time.Now().Add(30 * 24 * time.Hour))
	runtime.AdminPassword = "new-password"
	after := &App{key: mustSessionKey(t, runtime)}
	if after.verifySession(cookie) {
		t.Fatal("session still valid after password change")
	}
}

func TestSessionInvalidAfterUsernameChange(t *testing.T) {
	runtime := config.Runtime{AdminUser: "admin", AdminPassword: "same-password", DataDir: t.TempDir()}
	before := &App{key: mustSessionKey(t, runtime)}
	cookie := before.signSession(time.Now().Add(30 * 24 * time.Hour))
	runtime.AdminUser = "owner"
	after := &App{key: mustSessionKey(t, runtime)}
	if after.verifySession(cookie) {
		t.Fatal("session still valid after username change")
	}
}

func mustSessionKey(t *testing.T, runtime config.Runtime) []byte {
	t.Helper()
	key, err := sessionKey(runtime)
	if err != nil {
		t.Fatal(err)
	}
	return key
}
