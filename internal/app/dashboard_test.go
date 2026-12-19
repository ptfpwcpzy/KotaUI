package app

import (
	"os"
	"strings"
	"testing"
)

// TestDashboardRefreshSkipsUnchangedSections 保证仪表盘 2 秒刷新时，内容没
// 变的区块不再重写 innerHTML（重写会把用户正在选中的文字打断，主机地址
// 和流量详情里的网站选不中都是这么来的）。四个区块和流量详情区都要守，
// 首屏渲染也要把主机地址条算进去、并记下初始内容，否则第一次刷新仍会重写。
func TestDashboardRefreshSkipsUnchangedSections(t *testing.T) {
	raw, err := os.ReadFile("web/index.html")
	if err != nil {
		t.Fatal(err)
	}
	html := string(raw)
	for _, want := range []string{
		"if(lastDashParts.hero!==hero)host.querySelector('.dash-hero').innerHTML=hero;",
		"if(lastDashParts.stats!==stats)host.querySelector('.dash-stats').innerHTML=stats;",
		"if(lastDashParts.res!==res)host.querySelector('.dash-res').innerHTML=res;",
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
// TestWeekSiteDomainOpensSite 保证流量详情里每条网站行的域名点一下就
// 在新标签页打开该网站（不再是点一下复制，复制改走长按选中）。
func TestWeekSiteDomainOpensSite(t *testing.T) {
	raw, err := os.ReadFile("web/index.html")
	if err != nil {
		t.Fatal(err)
	}
	html := string(raw)
	for _, want := range []string{
		`<a class="week-site-dm" href="https://${esc(s.domain)}" target="_blank" rel="noopener" title="点击打开">${esc(s.domain)}</a>`,
		".week-site-dm{color:var(--faint);font-size:11px;text-decoration:none;margin-left:6px}",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("web/index.html missing %q", want)
		}
	}
	if strings.Contains(html, `class="week-site-dm" onclick="copyText(this)"`) {
		t.Errorf("web/index.html: 网站域名不应再带点一下复制")
	}
}

