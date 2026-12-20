package app

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/ptfpwcpzy/KotaUI/internal/config"
)

var usernamePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{3,32}$`)

type loginAttempt struct {
	count        int       // failures within the current window
	inflight     int       // reserved attempts being verified right now
	windowStart  time.Time // start of the current counting window
	blockedUntil time.Time // zero when not banned
	bans         int       // bans served; drives ban escalation
}

const (
	loginMaxAttempts = 5
	// 全局同时校验上限：单 IP 限速挡不住分布式来源一起烧 PBKDF2。
	loginMaxInflight   = 8
	loginAttemptWindow = 10 * time.Minute // quiet IP resets its failure count
	loginMaxBan        = 24 * time.Hour
	loginFailMapCap    = 1024
)

// loginBanDuration escalates per ban: 1m, 2m, 4m, … capped at 24h.
func loginBanDuration(bans int) time.Duration {
	d := time.Minute
	for i := 1; i < bans; i++ {
		d *= 2
		if d >= loginMaxBan {
			return loginMaxBan
		}
	}
	return d
}

func (a *App) login(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w)
		return
	}
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := decodeJSON(r, &body); err != nil {
		badRequest(w, err)
		return
	}
	// 校验密码前先原子预占一个尝试名额：并发请求不能在失败计数
	// 落地前一起挤过上限（PBKDF2 校验慢，窗口足够大）。
	if !a.reserveLoginAttempt(r) {
		http.Error(w, "登录失败次数过多，请稍后再试", http.StatusTooManyRequests)
		return
	}
	// 账号和密码都校验完再判，避免响应时序泄露账号是否存在。
	usernameHash := sha256.Sum256([]byte(body.Username))
	adminUserHash := sha256.Sum256([]byte(a.runtime.AdminUser))
	userOK := subtle.ConstantTimeCompare(usernameHash[:], adminUserHash[:]) == 1
	passwordOK := VerifyAdminPassword(a.runtime.AdminPassword, body.Password)
	if !userOK || !passwordOK {
		a.noteLoginFailure(r)
		http.Error(w, "账号或密码错误", http.StatusUnauthorized)
		return
	}
	a.clearLoginFailures(r)
	value := a.signSession(time.Now().Add(30 * 24 * time.Hour))
	http.SetCookie(w, &http.Cookie{Name: "kotaui_session", Value: value, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: r.TLS != nil, MaxAge: 30 * 24 * 60 * 60})
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// logout 服务端失效当前会话：旧 cookie 即使被留存也不能再用，
// 失效名单落盘，面板重启后仍然失效。只失效当前会话，
// 其它设备登录不受影响。
func (a *App) logout(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie("kotaui_session"); err == nil {
		if err := a.revokeSession(cookie.Value); err != nil {
			serverError(w, err)
			return
		}
	}
	http.SetCookie(w, &http.Cookie{Name: "kotaui_session", Value: "", Path: "/", MaxAge: -1, HttpOnly: true})
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func loginClientKey(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func (a *App) loginBlocked(r *http.Request) bool {
	a.loginMu.Lock()
	defer a.loginMu.Unlock()
	attempt, exists := a.loginFails[loginClientKey(r)]
	return exists && time.Now().Before(attempt.blockedUntil)
}

// reserveLoginAttempt 原子预占一次登录尝试：封禁中、失败数加
// 在途预占已达单 IP 上限、或全局在途校验已达上限时拒绝。
// 预占在 noteLoginFailure/clearLoginFailures 时释放。
func (a *App) reserveLoginAttempt(r *http.Request) bool {
	a.loginMu.Lock()
	defer a.loginMu.Unlock()
	if a.loginFails == nil {
		a.loginFails = map[string]loginAttempt{}
	}
	if a.loginInflight >= loginMaxInflight {
		return false
	}
	key := loginClientKey(r)
	now := time.Now()
	attempt := a.loginFails[key]
	if now.Before(attempt.blockedUntil) {
		return false
	}
	if now.Sub(attempt.windowStart) > loginAttemptWindow {
		attempt.count = 0
		attempt.windowStart = now
	}
	if attempt.count+attempt.inflight >= loginMaxAttempts {
		a.loginFails[key] = attempt
		return false
	}
	attempt.inflight++
	a.loginInflight++
	a.loginFails[key] = attempt
	a.sweepLoginFailsLocked(now)
	return true
}

func (a *App) noteLoginFailure(r *http.Request) {
	a.loginMu.Lock()
	defer a.loginMu.Unlock()
	key := loginClientKey(r)
	now := time.Now()
	attempt := a.loginFails[key]
	if attempt.inflight > 0 {
		attempt.inflight--
	}
	if a.loginInflight > 0 {
		a.loginInflight--
	}
	if now.Sub(attempt.windowStart) > loginAttemptWindow {
		attempt.count = 0
		attempt.windowStart = now
	}
	attempt.count++
	if attempt.count >= loginMaxAttempts {
		attempt.bans++
		attempt.blockedUntil = now.Add(loginBanDuration(attempt.bans))
		attempt.count = 0
		attempt.windowStart = now
	}
	a.loginFails[key] = attempt
	a.sweepLoginFailsLocked(now)
}

// sweepLoginFailsLocked drops stale entries so a distributed attack can't
// grow the map without bound. Callers must hold loginMu.
func (a *App) sweepLoginFailsLocked(now time.Time) {
	if len(a.loginFails) <= loginFailMapCap {
		return
	}
	for key, attempt := range a.loginFails {
		if attempt.inflight == 0 && now.After(attempt.blockedUntil) && now.Sub(attempt.windowStart) > loginAttemptWindow {
			delete(a.loginFails, key)
		}
	}
	// 封禁中的条目绝不淘汰：淘汰等于提前解封，攻击者用大量新 IP
	// 就能把自己的封禁挤掉。全是封禁条目时宁可暂时超上限。
	for len(a.loginFails) > loginFailMapCap {
		oldestKey := ""
		var oldest time.Time
		first := true
		for key, attempt := range a.loginFails {
			if now.Before(attempt.blockedUntil) || attempt.inflight > 0 {
				continue
			}
			if first || attempt.windowStart.Before(oldest) {
				oldestKey, oldest, first = key, attempt.windowStart, false
			}
		}
		if oldestKey == "" {
			break
		}
		delete(a.loginFails, oldestKey)
	}
}

func (a *App) clearLoginFailures(r *http.Request) {
	a.loginMu.Lock()
	defer a.loginMu.Unlock()
	if a.loginInflight > 0 {
		a.loginInflight--
	}
	delete(a.loginFails, loginClientKey(r))
}

func (a *App) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c, e := r.Cookie("kotaui_session")
		if e != nil || !a.verifySession(c.Value) {
			http.Error(w, "请先登录", http.StatusUnauthorized)
			return
		}
		next(w, r)
	}
}

// sessionKey 返回会话签名密钥：数据目录 session.key 里的随机持久密钥，
// 不再由密码派生（密码校验值泄露也推不出会话密钥）。文件同时记账号+
// 密码校验值的指纹，指纹变化（改密码/改账号）时轮换新密钥，旧会话
// 全部失效；不变时重启不踢人。升级到本版本旧会话失效一次，属预期。
func sessionKey(runtime config.Runtime) ([]byte, error) {
	fingerprint := sha256.Sum256([]byte(runtime.AdminUser + "|" + runtime.AdminPassword))
	fingerprintHex := hex.EncodeToString(fingerprint[:])
	path := filepath.Join(runtime.DataDir, "session.key")
	if body, err := os.ReadFile(path); err == nil {
		parts := strings.Split(strings.TrimSpace(string(body)), "\n")
		if len(parts) == 2 && parts[1] == fingerprintHex {
			if key, err := hex.DecodeString(parts[0]); err == nil && len(key) == 32 {
				return key, nil
			}
		}
	} else if !os.IsNotExist(err) {
		log.Printf("读取会话密钥失败，重新生成（旧会话失效）：%v", err)
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(runtime.DataDir, 0700); err != nil {
		return nil, err
	}
	tmp, err := os.CreateTemp(runtime.DataDir, ".session.key.tmp-*")
	if err != nil {
		return nil, err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := tmp.Chmod(0600); err != nil {
		tmp.Close()
		return nil, err
	}
	if _, err := tmp.WriteString(hex.EncodeToString(key) + "\n" + fingerprintHex + "\n"); err != nil {
		tmp.Close()
		return nil, err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return nil, err
	}
	if err := tmp.Close(); err != nil {
		return nil, err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return nil, err
	}
	return key, nil
}

// signSession 签发带随机 id 的会话：每台设备每次登录 id 都不同，
// 退出登录时只失效这一张。旧格式（只有到期时间）仍可校验，
// 退出时按整张 cookie 失效，升级不踢人。
func (a *App) signSession(expiry time.Time) string {
	id := make([]byte, 16)
	if _, err := rand.Read(id); err != nil {
		panic(err)
	}
	payload := strconv.FormatInt(expiry.Unix(), 10) + ":" + hex.EncodeToString(id)
	mac := hmac.New(sha256.New, a.key)
	_, _ = mac.Write([]byte(payload))
	return base64.RawURLEncoding.EncodeToString([]byte(payload + ":" + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))))
}

// parseSession 校验签名与到期，返回失效名单用的键与到期时间。
func (a *App) parseSession(value string) (revocationKey string, expiry int64, ok bool) {
	raw, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		return "", 0, false
	}
	parts := strings.Split(string(raw), ":")
	if len(parts) != 2 && len(parts) != 3 {
		return "", 0, false
	}
	stamp, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || time.Now().Unix() > stamp {
		return "", 0, false
	}
	payload := parts[0]
	if len(parts) == 3 {
		if _, err := hex.DecodeString(parts[1]); err != nil || len(parts[1]) != 32 {
			return "", 0, false
		}
		payload = parts[0] + ":" + parts[1]
	}
	mac := hmac.New(sha256.New, a.key)
	_, _ = mac.Write([]byte(payload))
	expected := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(parts[len(parts)-1]), []byte(expected)) {
		return "", 0, false
	}
	identity := value
	if len(parts) == 3 {
		identity = parts[1]
	}
	sum := sha256.Sum256([]byte(identity))
	return hex.EncodeToString(sum[:]), stamp, true
}

func (a *App) verifySession(value string) bool {
	key, _, ok := a.parseSession(value)
	if !ok {
		return false
	}
	a.sessionMu.Lock()
	defer a.sessionMu.Unlock()
	_, revoked := a.revokedSessions[key]
	return !revoked
}

// revokeSession 把当前会话加入失效名单并落盘；签名无效或已过期的
// cookie 无需记录。落盘失败返回错误，不假装已退出。
func (a *App) revokeSession(value string) error {
	key, expiry, ok := a.parseSession(value)
	if !ok {
		return nil
	}
	a.sessionMu.Lock()
	defer a.sessionMu.Unlock()
	if a.revokedSessions == nil {
		a.revokedSessions = map[string]int64{}
	}
	previous, existed := a.revokedSessions[key]
	a.revokedSessions[key] = expiry
	if err := saveRevokedSessions(a.runtime.DataDir, a.revokedSessions); err != nil {
		if existed {
			a.revokedSessions[key] = previous
		} else {
			delete(a.revokedSessions, key)
		}
		return err
	}
	return nil
}

func revokedSessionsPath(dataDir string) string {
	return filepath.Join(dataDir, "revoked-sessions.json")
}

// loadRevokedSessions 读失效名单并清掉已过期的条目。文件损坏时
// 报错拒绝启动（fail-closed），不能让已退出的会话悄悄复活。
func loadRevokedSessions(dataDir string) (map[string]int64, error) {
	body, err := os.ReadFile(revokedSessionsPath(dataDir))
	if os.IsNotExist(err) {
		return map[string]int64{}, nil
	}
	if err != nil {
		return nil, err
	}
	sessions := map[string]int64{}
	if err := json.Unmarshal(body, &sessions); err != nil {
		return nil, err
	}
	now := time.Now().Unix()
	for key, expiry := range sessions {
		if expiry < now {
			delete(sessions, key)
		}
	}
	return sessions, nil
}

func saveRevokedSessions(dataDir string, sessions map[string]int64) error {
	if err := os.MkdirAll(dataDir, 0700); err != nil {
		return err
	}
	now := time.Now().Unix()
	pruned := make(map[string]int64, len(sessions))
	for key, expiry := range sessions {
		if expiry >= now {
			pruned[key] = expiry
		}
	}
	body, err := json.Marshal(pruned)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dataDir, ".revoked-sessions.tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := tmp.Chmod(0600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(body); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, revokedSessionsPath(dataDir)); err != nil {
		return err
	}
	if dir, err := os.Open(dataDir); err == nil {
		_ = dir.Sync()
		_ = dir.Close()
	}
	return nil
}
