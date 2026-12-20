package main

import (
	"bufio"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/ptfpwcpzy/KotaUI/internal/app"
	"github.com/ptfpwcpzy/KotaUI/internal/config"
	"github.com/ptfpwcpzy/KotaUI/internal/proxy"
)

func main() {
	// hash-password 子命令供 shell 菜单和 install.sh 调用：stdin 读明文，
	// stdout 输出哈希，不启动面板。
	if len(os.Args) > 1 && os.Args[1] == "hash-password" {
		if err := runHashPassword(os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	runtime, err := loadRuntime()
	if err != nil {
		log.Fatal(err)
	}
	application, err := app.New(runtime)
	if err != nil {
		log.Fatal(err)
	}
	go func() {
		if err := application.ServeSubscription(); err != nil {
			log.Printf("subscription listener: %v", err)
		}
	}()
	log.Printf("KotaUI listening on %s%s", runtime.Listen, runtime.PanelPath)
	if err := application.Serve(); err != nil {
		log.Fatal(err)
	}
}

func loadRuntime() (config.Runtime, error) {
	dataDir := env("KOTAUI_DATA_DIR", "/var/lib/kotaui")
	runtimeEnvPath := filepath.Join(dataDir, "runtime.env")
	values, err := readRuntimeEnv(runtimeEnvPath)
	if err != nil {
		return config.Runtime{}, err
	}
	value := func(key, fallback string) string {
		if v := os.Getenv(key); v != "" {
			return v
		}
		if v := values[key]; v != "" {
			return v
		}
		return fallback
	}
	panelPort, err := portValue("KOTAUI_PANEL_PORT", value("KOTAUI_PANEL_PORT", "1989"), 1024)
	if err != nil {
		return config.Runtime{}, err
	}
	subscriptionPort, err := portValue("KOTAUI_SUBSCRIPTION_PORT", value("KOTAUI_SUBSCRIPTION_PORT", "1109"), 1)
	if err != nil {
		return config.Runtime{}, err
	}
	statsPort, err := portValue("KOTAUI_STATS_PORT", value("KOTAUI_STATS_PORT", "9090"), 1)
	if err != nil {
		return config.Runtime{}, err
	}
	clashPort := proxy.ClashPort(statsPort)
	if subscriptionPort == panelPort || statsPort == panelPort || statsPort == subscriptionPort ||
		clashPort == panelPort || clashPort == subscriptionPort {
		return config.Runtime{}, fmt.Errorf("面板、订阅、统计和实时流量预览端口不能重复")
	}
	listen := value("KOTAUI_LISTEN", fmt.Sprintf("0.0.0.0:%d", panelPort))
	_, listenPort, err := net.SplitHostPort(listen)
	if err != nil {
		return config.Runtime{}, fmt.Errorf("KOTAUI_LISTEN 无效：%w", err)
	}
	if listenPort != strconv.Itoa(panelPort) {
		return config.Runtime{}, fmt.Errorf("KOTAUI_LISTEN 端口必须与 KOTAUI_PANEL_PORT 一致")
	}
	adminUser := strings.TrimSpace(value("KOTAUI_ADMIN_USER", "admin"))
	if adminUser == "" {
		return config.Runtime{}, fmt.Errorf("管理员账号不能为空")
	}
	adminPassword, err := resolveAdminPassword(runtimeEnvPath, values)
	if err != nil {
		return config.Runtime{}, err
	}
	domain := strings.TrimSpace(value("KOTAUI_DOMAIN", "127.0.0.1"))
	if domain == "" {
		return config.Runtime{}, fmt.Errorf("KOTAUI_DOMAIN 不能为空")
	}
	return config.Runtime{
		DataDir:          dataDir,
		Listen:           listen,
		PanelPath:        config.NormalizePath(value("KOTAUI_PANEL_PATH", "ptf")),
		SubscriptionPort: subscriptionPort,
		Domain:           domain,
		CertificateType:  value("KOTAUI_CERT_TYPE", "domain"),
		TLSCert:          value("KOTAUI_TLS_CERT", filepath.Join(dataDir, "certs", "fullchain.pem")),
		TLSKey:           value("KOTAUI_TLS_KEY", filepath.Join(dataDir, "certs", "privkey.pem")),
		AdminUser:        adminUser,
		AdminPassword:    adminPassword,
		SingBoxBin:       value("KOTAUI_SINGBOX_BIN", "/usr/local/bin/sing-box"),
		SingBoxConfig:    value("KOTAUI_SINGBOX_CONFIG", filepath.Join(dataDir, "sing-box", "config.json")),
		ManageSingBox:    value("KOTAUI_MANAGE_SINGBOX", "1") == "1",
		StatsPort:        statsPort,
	}, nil
}

// resolveAdminPassword 决定管理员密码的存储校验值（哈希或旧明文）。
// 优先 KOTAUI_ADMIN_PASSWORD_HASH，没有再用明文 KOTAUI_ADMIN_PASSWORD；
// env 优先于 runtime.env 文件（与 value() 一致）。systemd EnvironmentFile
// 会把文件值灌进 env，所以 env 值与文件值相同视为来自文件，env 给了
// 不同值才算显式覆盖：显式明文覆盖文件哈希时以明文登录、不动文件。
//
// 文件里只有明文时顺手自动迁移成哈希行（原子写）；迁移失败只记日志，
// 继续用明文登录，不阻止启动。迁移成功后本次就用哈希，旧会话失效一次。
func resolveAdminPassword(runtimeEnvPath string, values map[string]string) (string, error) {
	envHash := os.Getenv("KOTAUI_ADMIN_PASSWORD_HASH")
	envPlain := os.Getenv("KOTAUI_ADMIN_PASSWORD")
	fileHash := values["KOTAUI_ADMIN_PASSWORD_HASH"]
	filePlain := values["KOTAUI_ADMIN_PASSWORD"]

	// 显式新 env（与文件值不同）无效时 fail-closed：不能静默回落
	// 旧密码，否则改密码的人以为已生效、实际旧密码还能登。
	// env 与文件相同视为 systemd EnvironmentFile 灌入，不算显式。
	if envHash != "" && envHash != fileHash && !app.IsAdminPasswordHash(envHash) {
		return "", fmt.Errorf("KOTAUI_ADMIN_PASSWORD_HASH 格式无效")
	}
	if envPlain != "" && envPlain != filePlain && !validAdminPlainPassword(envPlain) {
		return "", fmt.Errorf("管理员密码至少需要 6 个字符，且不能使用默认密码")
	}

	// 旧版迁移写出的哈希行没加引号，hash 里的 $600000 会被 shell
	// source 时当成位置参数，kota 菜单直接报错。启动时先自愈成
	// 单引号写法，不依赖 kota 脚本；失败只记日志，不阻止启动。
	if err := repairUnquotedHashLine(runtimeEnvPath); err != nil {
		log.Printf("修复 runtime.env 哈希行引号失败：%v", err)
	}

	migratedHash := ""
	switch {
	case filePlain != "" && !app.IsAdminPasswordHash(fileHash):
		// 文件哈希缺失或已损坏、明文有效：回落明文并迁移成新哈希
		// 自愈，不因损坏哈希退出。迁移失败也继续用明文登录。
		if fileHash != "" {
			log.Printf("警告：runtime.env 里的管理员密码哈希已损坏，回落明文并重新迁移")
		}
		if validAdminPlainPassword(filePlain) {
			hash, err := migrateRuntimeEnvPassword(runtimeEnvPath, filePlain)
			if err != nil {
				log.Printf("管理员密码迁移为哈希失败，继续用明文登录：%v", err)
			} else {
				migratedHash = hash
			}
		}
	case filePlain != "" && fileHash != "" && app.IsAdminPasswordHash(fileHash):
		// 哈希已生效，明文行只剩泄露风险，清掉；失败不影响启动。
		if err := rewriteRuntimeEnv(runtimeEnvPath, func(lines []string) []string {
			return dropRuntimeEnvKey(lines, "KOTAUI_ADMIN_PASSWORD")
		}); err != nil {
			log.Printf("清除 runtime.env 明文密码行失败：%v", err)
		}
	}

	explicitHash := envHash != "" && envHash != fileHash
	explicitPlain := envPlain != "" && envPlain != filePlain
	// 按优先级逐个候选校验，取第一个合法的。显式新 env 的有效性
	// 已在上面 fail-closed 校验；这里的回落只处理 env 与文件相同
	// （EnvironmentFile 灌入）且文件自愈迁移的情形。
	type candidate struct {
		value    string
		fromHash bool
		source   string
	}
	var candidates []candidate
	if explicitHash {
		candidates = append(candidates, candidate{envHash, true, "env 哈希"})
	}
	if explicitPlain {
		candidates = append(candidates, candidate{envPlain, false, "env 明文"})
	}
	if envHash != "" {
		candidates = append(candidates, candidate{envHash, true, "env 哈希"})
	}
	if migratedHash != "" {
		candidates = append(candidates, candidate{migratedHash, true, "迁移哈希"})
	}
	if fileHash != "" {
		candidates = append(candidates, candidate{fileHash, true, "文件哈希"})
	}
	if envPlain != "" {
		candidates = append(candidates, candidate{envPlain, false, "env 明文"})
	}
	if filePlain != "" {
		candidates = append(candidates, candidate{filePlain, false, "文件明文"})
	}
	candidates = append(candidates, candidate{"change-me", false, "默认密码"})
	for _, c := range candidates {
		valid := validAdminPlainPassword(c.value)
		if c.fromHash {
			valid = app.IsAdminPasswordHash(c.value)
		}
		if valid {
			return c.value, nil
		}
		log.Printf("警告：%s无效，尝试下一个密码来源", c.source)
	}
	for _, c := range candidates {
		if c.fromHash {
			return "", fmt.Errorf("KOTAUI_ADMIN_PASSWORD_HASH 格式无效")
		}
	}
	return "", fmt.Errorf("管理员密码至少需要 6 个字符，且不能使用默认密码")
}

func validAdminPlainPassword(plain string) bool {
	return plain != "change-me" && utf8.RuneCountInString(plain) >= 6
}

// migrateRuntimeEnvPassword 把 runtime.env 里的明文密码行替换成哈希行，
// 其他行原样保留，返回生成的哈希。
func migrateRuntimeEnvPassword(path, plain string) (string, error) {
	hash, err := app.HashAdminPassword(plain)
	if err != nil {
		return "", err
	}
	err = rewriteRuntimeEnv(path, func(lines []string) []string {
		out := make([]string, 0, len(lines))
		replaced := false
		for _, line := range lines {
			switch runtimeEnvLineKey(line) {
			case "KOTAUI_ADMIN_PASSWORD":
				if !replaced {
					out = append(out, adminPasswordHashLine(hash))
					replaced = true
				}
			case "KOTAUI_ADMIN_PASSWORD_HASH":
				// 迁移时文件里本无有效哈希，空行之类直接丢弃，避免重复键。
				continue
			default:
				out = append(out, line)
			}
		}
		if !replaced {
			out = append(out, adminPasswordHashLine(hash))
		}
		return out
	})
	if err != nil {
		return "", err
	}
	return hash, nil
}

// adminPasswordHashLine 生成带单引号的哈希行，与 kota 菜单、install.sh
// 写出格式一致。hash 含 $，不加引号会被 shell source 时展开。
func adminPasswordHashLine(hash string) string {
	return "KOTAUI_ADMIN_PASSWORD_HASH=" + shellQuote(hash)
}

// shellQuote 单引号转义一个值，写进 runtime.env 时用。
func shellQuote(v string) string {
	return "'" + strings.ReplaceAll(v, "'", `'\''`) + "'"
}

// repairUnquotedHashLine 把 runtime.env 里未用单引号包裹的有效哈希行
// 改成单引号写法（旧版迁移写坏的文件自愈）。已是单引号、或值不是
// 有效哈希时不动文件。
func repairUnquotedHashLine(path string) error {
	body, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	needsRepair := false
	for _, line := range strings.Split(string(body), "\n") {
		if runtimeEnvLineKey(line) != "KOTAUI_ADMIN_PASSWORD_HASH" {
			continue
		}
		raw := strings.TrimSpace(strings.SplitN(strings.TrimSpace(line), "=", 2)[1])
		if strings.HasPrefix(raw, "'") {
			continue
		}
		if app.IsAdminPasswordHash(shellUnquote(raw)) {
			needsRepair = true
		}
	}
	if !needsRepair {
		return nil
	}
	return rewriteRuntimeEnv(path, func(lines []string) []string {
		out := make([]string, 0, len(lines))
		for _, line := range lines {
			if runtimeEnvLineKey(line) == "KOTAUI_ADMIN_PASSWORD_HASH" {
				raw := strings.TrimSpace(strings.SplitN(strings.TrimSpace(line), "=", 2)[1])
				if !strings.HasPrefix(raw, "'") && app.IsAdminPasswordHash(shellUnquote(raw)) {
					out = append(out, adminPasswordHashLine(shellUnquote(raw)))
					continue
				}
			}
			out = append(out, line)
		}
		return out
	})
}

func dropRuntimeEnvKey(lines []string, key string) []string {
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		if runtimeEnvLineKey(line) != key {
			out = append(out, line)
		}
	}
	return out
}

// runtimeEnvLineKey 返回一行 runtime.env 的键名，注释/空行/无等号返回空。
func runtimeEnvLineKey(line string) string {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") {
		return ""
	}
	pair := strings.SplitN(trimmed, "=", 2)
	if len(pair) != 2 {
		return ""
	}
	return strings.TrimSpace(pair[0])
}

// rewriteRuntimeEnv 原子重写 runtime.env：同目录临时文件 0600 + rename，
// transform 拿到按行拆开的内容（保留末尾换行与否），返回新行。
func rewriteRuntimeEnv(path string, transform func([]string) []string) error {
	body, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	lines := transform(strings.Split(string(body), "\n"))
	tmp, err := os.CreateTemp(filepath.Dir(path), ".runtime.env.tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := tmp.Chmod(0600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.WriteString(strings.Join(lines, "\n")); err != nil {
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
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	// 目录也要 fsync，否则断电可能丢掉这次 Rename。
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

// runHashPassword 实现 hash-password 子命令：stdin 读密码（去掉末尾换行），
// 校验后把哈希写到 stdout。
func runHashPassword(stdin io.Reader, stdout io.Writer) error {
	// 多读一点判断超长：超过 4096 字节直接报错，绝不截断后
	// 哈希出一个与原密码不同的校验值。
	body, err := io.ReadAll(io.LimitReader(stdin, 4098))
	if err != nil {
		return err
	}
	plain := strings.TrimSuffix(string(body), "\n")
	plain = strings.TrimSuffix(plain, "\r")
	if len(plain) > 4096 {
		return fmt.Errorf("管理员密码不能超过 4096 字节")
	}
	if !validAdminPlainPassword(plain) {
		return fmt.Errorf("管理员密码至少需要 6 个字符，且不能使用默认密码")
	}
	hash, err := app.HashAdminPassword(plain)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(stdout, hash)
	return err
}

func readRuntimeEnv(path string) (map[string]string, error) {
	values := map[string]string{}
	file, err := os.Open(path)
	if os.IsNotExist(err) {
		return values, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		pair := strings.SplitN(line, "=", 2)
		if len(pair) == 2 {
			key := strings.TrimSpace(pair[0])
			values[key] = shellUnquote(pair[1])
		}
	}
	return values, scanner.Err()
}

// shellUnquote 解析 shell 风格的引号：install.sh 用单引号写值（含 '\” 转义），
// systemd EnvironmentFile / OpenRC 侧也可能出现双引号。只有首尾成对包裹时才去引号，
// 值中间的引号原样保留；无引号时原样返回。与旧逻辑（粗暴 Trim 双引号）相比，
// 已部署的单引号文件能被正确解析，且不会误伤合法值。
func shellUnquote(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 {
		if s[0] == '\'' && s[len(s)-1] == '\'' {
			return strings.ReplaceAll(s[1:len(s)-1], `'\''`, "'")
		}
		if s[0] == '"' && s[len(s)-1] == '"' {
			r := s[1 : len(s)-1]
			r = strings.ReplaceAll(r, `\\`, "\x00")
			r = strings.ReplaceAll(r, `\"`, `"`)
			return strings.ReplaceAll(r, "\x00", `\`)
		}
	}
	return s
}

func portValue(name, raw string, minimum int) (int, error) {
	port, err := strconv.Atoi(raw)
	if err != nil || port < minimum || port > 65535 {
		return 0, fmt.Errorf("%s 必须是 %d–65535 的端口", name, minimum)
	}
	return port, nil
}

func env(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}
