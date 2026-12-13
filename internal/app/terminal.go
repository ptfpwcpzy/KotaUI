package app

import (
	"encoding/json"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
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
	for {
		mt, msg, err := conn.ReadMessage()
		if err != nil {
			return
		}
		switch mt {
		case websocket.TextMessage:
			if _, err := ptmx.Write(msg); err != nil {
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
