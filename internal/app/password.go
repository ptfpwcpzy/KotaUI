package app

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"
)

// 管理员密码哈希格式：pbkdf2-sha256$<迭代次数>$<盐 base64>$<密钥 base64>，
// 存 runtime.env 的 KOTAUI_ADMIN_PASSWORD_HASH。旧的明文校验值仍可登录
// （启动时自动迁移，见 cmd/kotaui），VerifyAdminPassword 两种都认。
const (
	adminPasswordHashPrefix = "pbkdf2-sha256"
	adminPasswordIterations = 600000
	adminPasswordSaltBytes  = 16
	adminPasswordKeyBytes   = 32
	// 解析上限：防手写/损坏的哈希值把登录拖进天文数字的迭代。
	adminPasswordMaxIterations = 5000000
)

// HashAdminPassword 生成新的管理员密码哈希（随机盐，每次结果不同）。
func HashAdminPassword(plain string) (string, error) {
	salt := make([]byte, adminPasswordSaltBytes)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("生成密码盐失败：%w", err)
	}
	key, err := pbkdf2.Key(sha256.New, plain, salt, adminPasswordIterations, adminPasswordKeyBytes)
	if err != nil {
		return "", fmt.Errorf("计算密码哈希失败：%w", err)
	}
	return strings.Join([]string{
		adminPasswordHashPrefix,
		strconv.Itoa(adminPasswordIterations),
		base64.StdEncoding.EncodeToString(salt),
		base64.StdEncoding.EncodeToString(key),
	}, "$"), nil
}

// parseAdminPasswordHash 解析哈希格式，格式不对返回 ok=false。
func parseAdminPasswordHash(stored string) (iterations int, salt, key []byte, ok bool) {
	parts := strings.Split(stored, "$")
	if len(parts) != 4 || parts[0] != adminPasswordHashPrefix {
		return 0, nil, nil, false
	}
	iterations, err := strconv.Atoi(parts[1])
	if err != nil || iterations < 1 || iterations > adminPasswordMaxIterations {
		return 0, nil, nil, false
	}
	salt, err = base64.StdEncoding.DecodeString(parts[2])
	if err != nil || len(salt) < 8 || len(salt) > 64 {
		return 0, nil, nil, false
	}
	key, err = base64.StdEncoding.DecodeString(parts[3])
	if err != nil || len(key) < 16 || len(key) > 64 {
		return 0, nil, nil, false
	}
	return iterations, salt, key, true
}

// IsAdminPasswordHash 报告 stored 是否是可解析的密码哈希（而非旧明文）。
func IsAdminPasswordHash(stored string) bool {
	_, _, _, ok := parseAdminPasswordHash(stored)
	return ok
}

// VerifyAdminPassword 校验明文密码与存储的校验值：哈希走 PBKDF2 比对，
// 旧明文走常量时间比对（先各自 sha256，避免长度差异泄露）。
func VerifyAdminPassword(stored, plain string) bool {
	if iterations, salt, key, ok := parseAdminPasswordHash(stored); ok {
		derived, err := pbkdf2.Key(sha256.New, plain, salt, iterations, len(key))
		if err != nil {
			return false
		}
		return subtle.ConstantTimeCompare(derived, key) == 1
	}
	storedHash := sha256.Sum256([]byte(stored))
	plainHash := sha256.Sum256([]byte(plain))
	return subtle.ConstantTimeCompare(storedHash[:], plainHash[:]) == 1
}
