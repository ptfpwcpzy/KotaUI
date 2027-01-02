package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ptfpwcpzy/KotaUI/internal/config"
)

// TestDashboardRefreshSkipsUnchangedSections 保证仪表盘 2 秒刷新时走增量
// 更新：速率卡只改数字/仪表弧线（整卡重写会闪烁并重启入场动画），统计和
// 资源只改文本/进度条宽度，待处理和流量详情没变不重写 innerHTML。
func TestDashboardRefreshSkipsUnchangedSections(t *testing.T) {
	raw, err := os.ReadFile("web/index.html")
	if err != nil {
		t.Fatal(err)
	}
	html := string(raw)
	for _, want := range []string{
		"if(!updateHeroLive({rx:netRates.rx,tx:netRates.tx,today,tcp:m.activeConnections||0,uptime:dash.panelUptime,liveHTML}))host.querySelector('.dash-hero').innerHTML=hero;",
		"if(!updateLiveTexts('.dash-stats',{month:bytes(monthUsed),total:bytes(dash.totalUsed),inb:enabledIn+' / '+(dash.inboundCount||0),cli:enabledCl+' / '+totalCl}))host.querySelector('.dash-stats').innerHTML=stats;",
		"cpuBar.style.width=cpuPct+'%';memBar.style.width=memPct+'%'",
		"if(lastDashParts.notices!==notices)host.querySelector('.dashboard-notices').innerHTML=notices;",
		"lastDashParts=parts;",
		"if(html!==lastWeekDetailHTML){el.innerHTML=html;lastWeekDetailHTML=html}",
		"lastWeekDetailHTML=weekDetailHTML();",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("web/index.html missing %q", want)
		}
	}
}

// TestHostAddressCopyOnClick 保证主机地址每个地址都能点一下复制，且拖选
// 文字松开时不会误触发复制；没有地址时显示的“无”不带点击复制。
// TestWeekSiteDomainOpensSite 保证流量详情里每条网站行的图标、名称、
// 域名整块点一下就在新标签页打开该网站。
func TestWeekSiteDomainOpensSite(t *testing.T) {
	raw, err := os.ReadFile("web/index.html")
	if err != nil {
		t.Fatal(err)
	}
	html := string(raw)
	for _, want := range []string{
		`<a class="week-site-link" href="https://${esc(s.domain)}" target="_blank" rel="noopener" title="点击打开 ${esc(s.domain)}">${inner}</a>`,
		".week-site-link{display:grid;grid-column:2/4;",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("web/index.html missing %q", want)
		}
	}
	if strings.Contains(html, `class="week-site-dm" onclick="copyText(this)"`) {
		t.Errorf("web/index.html: 网站域名不应再带点一下复制")
	}
}

// TestMaintenanceVersionAndTerminalTile 维护区显示 installed.commit 短版；
// 终端服务状态按 init 兼容 systemctl/rc-service；监测目标 placeholder 不截断。
func TestMaintenanceVersionAndTerminalTile(t *testing.T) {
	dir := t.TempDir()
	app := &App{runtime: config.Runtime{DataDir: dir}}
	if got := app.installedCommit(); got != "" {
		t.Fatalf("missing commit = %q, want empty", got)
	}
	if err := os.WriteFile(filepath.Join(dir, "installed.commit"), []byte("352df19ba26cb4a946a9779ee097dc1f72a525ae\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := app.installedCommit(); got != "352df19" {
		t.Fatalf("installedCommit = %q, want 352df19", got)
	}
	if err := os.WriteFile(filepath.Join(dir, "installed.commit"), []byte("not-a-commit\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := app.installedCommit(); got != "" {
		t.Fatalf("invalid commit = %q, want empty", got)
	}
	raw, err := os.ReadFile("web/index.html")
	if err != nil {
		t.Fatal(err)
	}
	html := string(raw)
	for _, want := range []string{
		"维护${state.version?",
		`placeholder="例如 1.1.1.1"`,
		"[ -d /run/systemd/system ] && systemctl status kotaui --no-pager || rc-service kotaui status",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("web/index.html missing %q", want)
		}
	}
	if strings.Contains(html, "例如：1.1.1.1 或 example.com") {
		t.Errorf("placeholder still too long")
	}
}
