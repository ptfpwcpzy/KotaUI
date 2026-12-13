package app

import (
	"encoding/json"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"strings"
	"time"

	"github.com/creack/pty"
	"github.com/gorilla/websocket"
)

// maxConcurrentTerminals caps simultaneous terminal shells.
const maxConcurrentTerminals = 4

// terminalReadLimit caps one inbound frame (keystrokes or a resize
// message); pasting more than this in one go is rejected by closing.
const terminalReadLimit = 1 << 20

var terminalUpgrader = websocket.Upgrader{
	ReadBufferSize:  4096,
	WriteBufferSize: 4096,
	CheckOrigin:     terminalCheckOrigin,
}

// terminalCheckOrigin 只允许面板自身 Origin：浏览器跨站发起的
// WebSocket（带面板 cookie 的 CSWSH）Origin 主机与面板 Host 不一致，
// 直接拒绝。没有 Origin 的请求不是浏览器同源页面发起的，同样拒绝。
func terminalCheckOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" || r.Host == "" {
		return false
	}
	parsed, err := url.Parse(origin)
	if err != nil || parsed.Host == "" {
		return false
	}
	wantScheme := "http"
	if r.TLS != nil {
		wantScheme = "https"
	}
	return parsed.Scheme == wantScheme && strings.EqualFold(parsed.Host, r.Host)
}

type terminalResize struct {
	Cols int `json:"cols"`
	Rows int `json:"rows"`
}

// clampTerminalSize 把终端尺寸钳制到 1–1000，避免异常值溢出 uint16
// 或让 pty 分配离谱的窗口。
func clampTerminalSize(value int) uint16 {
	if value < 1 {
		return 1
	}
	if value > 1000 {
		return 1000
	}
	return uint16(value)
}

func (a *App) terminalSlot() bool {
	a.terminalMu.Lock()
	defer a.terminalMu.Unlock()
	if a.terminalCount >= maxConcurrentTerminals {
		return false
	}
	a.terminalCount++
	return true
}

func (a *App) releaseTerminalSlot() {
	a.terminalMu.Lock()
	defer a.terminalMu.Unlock()
	if a.terminalCount > 0 {
		a.terminalCount--
	}
}

// terminalEnv 构造终端环境：剔除管理员密码相关 env，避免 shell 里
// 一句 env 就把密码校验值/明文漏出来。
func terminalEnv() []string {
	env := make([]string, 0, len(os.Environ())+1)
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if strings.Contains(strings.ToUpper(key), "ADMIN_PASSWORD") {
			continue
		}
		env = append(env, entry)
	}
	return append(env, "TERM=xterm-256color")
}

func terminalShell() string {
	if _, err := os.Stat("/bin/bash"); err == nil {
		return "/bin/bash"
	}
	return "/bin/sh"
}

func terminalWorkDir() string {
	// /root 存在不代表进得去（非 root 运行时 Stat 成功但 chdir 失败，
	// shell 直接起不来）。实际打开验证，进不去回落 HOME。
	for _, dir := range []string{"/root", os.Getenv("HOME")} {
		if dir == "" {
			continue
		}
		if f, err := os.Open(dir); err == nil {
			_ = f.Close()
			return dir
		}
	}
	return "/"
}

// terminalMessage 是发往 websocket 的一帧。closeAfter 表示写完这帧
// 就关闭连接（shell 退出通知用）。
type terminalMessage struct {
	messageType int
	data        []byte
	closeAfter  bool
}

// terminal upgrades an authenticated session to a websocket carrying a local
// root shell. Text frames from the client are keystrokes; binary frames are
// JSON resize messages {"cols":N,"rows":N}. Shell output is sent back as
// binary frames. The shell dies when the websocket closes.
func (a *App) terminal(w http.ResponseWriter, r *http.Request) {
	if !a.terminalSlot() {
		http.Error(w, "终端数量已达上限", http.StatusServiceUnavailable)
		return
	}
	defer a.releaseTerminalSlot()

	conn, err := terminalUpgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()
	conn.SetReadLimit(terminalReadLimit)

	connectedAt := time.Now()
	clientIP := loginClientKey(r)
	// 只记连接/断开的时间与 IP，不记任何按键内容。
	log.Printf("终端连接：%s %s", connectedAt.Format(time.RFC3339), clientIP)
	defer func() {
		log.Printf("终端断开：%s %s（持续 %s）", time.Now().Format(time.RFC3339), clientIP, time.Since(connectedAt).Round(time.Second))
	}()

	cmd := exec.Command(terminalShell())
	cmd.Env = terminalEnv()
	cmd.Dir = terminalWorkDir()
	ptmx, err := pty.Start(cmd)
	if err != nil {
		return
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = ptmx.Close()
	}()
	_ = pty.Setsize(ptmx, &pty.Winsize{Cols: 80, Rows: 24})

	conn.SetReadDeadline(time.Now().Add(60 * time.Second))
	conn.SetPongHandler(func(string) error {
		conn.SetReadDeadline(time.Now().Add(60 * time.Second))
		return nil
	})

	// gorilla/websocket 只允许一个并发写者：ping、shell 输出、退出
	// 通知全部经 channel 汇到这一个写 goroutine 串行发送，
	// 避免并发 WriteMessage panic 杀掉整个面板。
	done := make(chan struct{})
	defer close(done)
	outgoing := make(chan terminalMessage, 64)
	go func() {
		for {
			select {
			case <-done:
				return
			case msg := <-outgoing:
				_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
				var err error
				if msg.messageType == websocket.PingMessage {
					err = conn.WriteControl(websocket.PingMessage, msg.data, time.Now().Add(10*time.Second))
				} else {
					err = conn.WriteMessage(msg.messageType, msg.data)
				}
				if err != nil {
					conn.Close()
					return
				}
				if msg.closeAfter {
					conn.Close()
					return
				}
			}
		}
	}()
	send := func(msg terminalMessage) bool {
		select {
		case <-done:
			return false
		case outgoing <- msg:
			return true
		}
	}

	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				if !send(terminalMessage{messageType: websocket.PingMessage}) {
					return
				}
			}
		}
	}()

	// Shell output -> websocket.
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := ptmx.Read(buf)
			if n > 0 {
				// buf 会被下一轮 Read 复用，入队前必须拷贝。
				data := make([]byte, n)
				copy(data, buf[:n])
				if !send(terminalMessage{messageType: websocket.BinaryMessage, data: data}) {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()

	// Shell exit -> tell the client, then close.
	go func() {
		_ = cmd.Wait()
		send(terminalMessage{messageType: websocket.TextMessage, data: []byte("\r\n[终端已退出]\r\n"), closeAfter: true})
	}()

	// Websocket -> shell.
	tracker := &terminalLineTracker{}
	for {
		mt, msg, err := conn.ReadMessage()
		if err != nil {
			return
		}
		switch mt {
		case websocket.TextMessage:
			// 逐字跟踪输入行：kota 更新/卸载等会停掉面板本身的
			// 命令在回车前拦截（不转发原回车，改发 Ctrl-U 清行
			// 后提交空行），提示去 SSH 执行，避免半途失败。
			// 不用 Ctrl-C：shell 刚启动还没装信号处理时会被杀掉。
			var forward []byte
			flush := func() bool {
				if len(forward) == 0 {
					return true
				}
				_, err := ptmx.Write(forward)
				forward = nil
				return err == nil
			}
			for _, r := range string(msg) {
				if tracker.feed(r) == terminalEnterBlocked {
					forward = append(forward, 0x15, '\r')
					if !flush() {
						return
					}
					send(terminalMessage{messageType: websocket.BinaryMessage, data: []byte("\r\n[面板终端已拦截：kota 更新/卸载会停掉面板，请通过 SSH 执行]\r\n")})
					continue
				}
				forward = append(forward, []byte(string(r))...)
			}
			if !flush() {
				return
			}
		case websocket.BinaryMessage:
			var rz terminalResize
			if json.Unmarshal(msg, &rz) == nil {
				_ = pty.Setsize(ptmx, &pty.Winsize{Cols: clampTerminalSize(rz.Cols), Rows: clampTerminalSize(rz.Rows)})
			}
		}
	}
}

// ---- 面板终端命令拦截 ----
// 只做输入行匹配：能挡住直接敲 kota / kota update / 停面板服务这类
// 会把面板终端自己停掉的命令；别名、脚本、补全绕过不在拦截范围，
// 这是防误操作，不是安全边界（终端本身就是 root shell）。

type terminalEnter int

const (
	terminalEnterNone terminalEnter = iota
	terminalEnterBlocked
)

// terminalLineTracker 跟踪当前输入行。光标移动、历史召回等让缓冲
// 与 shell 实际行对不上的操作把 unknown 置位，该行放行不误拦。
type terminalLineTracker struct {
	buf     []rune
	unknown bool
	escape  int // 0 无，1 已见 ESC，2 CSI 序列中
}

func (t *terminalLineTracker) reset() {
	t.buf = t.buf[:0]
	t.unknown = false
	t.escape = 0
}

func (t *terminalLineTracker) feed(r rune) terminalEnter {
	if t.escape == 1 {
		if r == '[' {
			t.escape = 2
		} else {
			t.escape = 0
			t.unknown = true
		}
		return terminalEnterNone
	}
	if t.escape == 2 {
		if r >= 0x40 && r <= 0x7e {
			t.escape = 0
		}
		t.unknown = true
		return terminalEnterNone
	}
	switch r {
	case '\r', '\n':
		blocked := !t.unknown && terminalLineBlocked(string(t.buf))
		t.reset()
		if blocked {
			return terminalEnterBlocked
		}
	case 0x1b:
		t.escape = 1
	case 0x03, 0x15: // Ctrl-C / Ctrl-U：整行取消
		t.reset()
	case 0x7f, 0x08: // 退格
		if len(t.buf) > 0 {
			t.buf = t.buf[:len(t.buf)-1]
		}
	case 0x17: // Ctrl-W：删一个词
		for len(t.buf) > 0 && t.buf[len(t.buf)-1] == ' ' {
			t.buf = t.buf[:len(t.buf)-1]
		}
		for len(t.buf) > 0 && t.buf[len(t.buf)-1] != ' ' {
			t.buf = t.buf[:len(t.buf)-1]
		}
	case '\t': // 补全：按空格记，已敲出的命令名仍可匹配
		t.appendRune(' ')
	case 0x01, 0x05, 0x0b: // Ctrl-A/E/K：光标位置不明
		t.unknown = true
	default:
		if r >= 0x20 {
			t.appendRune(r)
		}
	}
	return terminalEnterNone
}

func (t *terminalLineTracker) appendRune(r rune) {
	if len(t.buf) < 8192 {
		t.buf = append(t.buf, r)
	}
}

// terminalLineBlocked 判断一行命令是否会停掉/更新面板本身。
func terminalLineBlocked(line string) bool {
	for _, segment := range splitShellSegments(line) {
		if shellSegmentBlocked(shellTokens(segment)) {
			return true
		}
	}
	return false
}

// splitShellSegments 按 ; & | ( ) ` 切分，尊重引号与转义。
func splitShellSegments(line string) []string {
	segments := []string{}
	var current strings.Builder
	var quote rune
	escaped := false
	for _, r := range line {
		if escaped {
			current.WriteRune(r)
			escaped = false
			continue
		}
		if r == '\\' && quote != '\'' {
			escaped = true
			current.WriteRune(r)
			continue
		}
		if quote != 0 {
			current.WriteRune(r)
			if r == quote {
				quote = 0
			}
			continue
		}
		switch r {
		case '\'', '"':
			quote = r
			current.WriteRune(r)
		case ';', '&', '|', '(', ')', '`', '\n':
			segments = append(segments, current.String())
			current.Reset()
		default:
			current.WriteRune(r)
		}
	}
	return append(segments, current.String())
}

// shellTokens 按空白分词并去掉引号。
func shellTokens(segment string) []string {
	tokens := []string{}
	var current strings.Builder
	var quote rune
	escaped := false
	started := false
	flush := func() {
		if started {
			tokens = append(tokens, current.String())
			current.Reset()
			started = false
		}
	}
	for _, r := range segment {
		if escaped {
			current.WriteRune(r)
			started = true
			escaped = false
			continue
		}
		if r == '\\' && quote != '\'' {
			escaped = true
			started = true
			continue
		}
		if quote != 0 {
			if r == quote {
				quote = 0
			} else {
				current.WriteRune(r)
			}
			started = true
			continue
		}
		switch r {
		case '\'', '"':
			quote = r
			started = true
		case ' ', '\t':
			flush()
		default:
			current.WriteRune(r)
			started = true
		}
	}
	flush()
	return tokens
}

func shellSegmentBlocked(tokens []string) bool {
	// 跳过 sudo/env/command 等前缀与 VAR=value 赋值。
	for len(tokens) > 0 {
		base := path.Base(tokens[0])
		if strings.Contains(tokens[0], "=") && !strings.Contains(tokens[0], "/") {
			tokens = tokens[1:]
			continue
		}
		switch base {
		case "sudo", "env", "command", "exec", "nohup", "time", "nice", "xargs":
			tokens = tokens[1:]
			for len(tokens) > 0 && strings.HasPrefix(tokens[0], "-") {
				tokens = tokens[1:]
			}
			continue
		}
		break
	}
	if len(tokens) == 0 {
		return false
	}
	base := path.Base(tokens[0])
	switch base {
	case "kota", "kota-autoupdate", "kotaui-update-run":
		// kota 无参进菜单也能更新/卸载，整条拦截。
		return true
	case "sh", "bash", "zsh", "dash", "ash":
		for i, token := range tokens[1:] {
			if token == "-c" && i+2 < len(tokens) && terminalLineBlocked(tokens[i+2]) {
				return true
			}
			switch path.Base(token) {
			case "kota", "kota-autoupdate", "kotaui-update-run":
				return true
			}
		}
	case "systemctl":
		action, unit := "", false
		for _, token := range tokens[1:] {
			switch strings.TrimSuffix(token, ".service") {
			case "kotaui", "kota-update":
				unit = true
			case "restart", "stop", "try-restart", "reload-or-restart", "kill":
				action = token
			}
		}
		return unit && action != ""
	case "rc-service", "service":
		if len(tokens) >= 3 && strings.TrimSuffix(tokens[1], ".service") == "kotaui" {
			switch tokens[2] {
			case "restart", "stop":
				return true
			}
		}
	case "killall", "pkill":
		for _, token := range tokens[1:] {
			if token == "kotaui" {
				return true
			}
		}
	}
	return false
}
