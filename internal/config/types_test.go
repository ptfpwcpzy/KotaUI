package config

import (
	"testing"
	"time"
)

// 月/日限额只看当期用量：周期已翻转但还没清零时，过期用量不挡人。
func TestClientActiveIgnoresStalePeriodUsage(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, PanelLocation)
	stale := Client{
		Month: "2026-11", MonthlyLimitBytes: 100, MonthlyUsedBytes: 100,
		DailyDate: "2026-12-11", DailyLimitBytes: 100, DailyUsedBytes: 100,
	}
	if !stale.Active(now) {
		t.Fatal("stale monthly/daily usage must not block after period flip")
	}
	current := Client{
		Month: "2026-12", MonthlyLimitBytes: 100, MonthlyUsedBytes: 100,
	}
	if current.Active(now) {
		t.Fatal("current-month usage at limit must block")
	}
	current.MonthlyUsedBytes = 99
	current.DailyDate = "2026-12-12"
	current.DailyLimitBytes = 100
	current.DailyUsedBytes = 100
	if current.Active(now) {
		t.Fatal("today's usage at limit must block")
	}
	// now 用 UTC 传入时也要按面板时区判断周期：
	// 上海 2026-12-01 00:30 = UTC 2026-11-30 16:30，11 月用量已过期。
	flip := time.Date(2026, 11, 30, 16, 30, 0, 0, time.UTC)
	legacy := Client{MonthlyLimitBytes: 100, MonthlyUsedBytes: 100, DailyLimitBytes: 100, DailyUsedBytes: 100}
	if legacy.Active(now) {
		t.Fatal("empty period (legacy client) must keep blocking")
	}
	november := Client{Month: "2026-11", MonthlyLimitBytes: 100, MonthlyUsedBytes: 100}
	if !november.Active(flip) {
		t.Fatal("month must be judged in panel timezone")
	}
}

// TestDefaultStateSiteDetailOff 锁住：新装各用户流量详情默认关闭，
// 手动打开后才生效；已有 state 里开着的不受默认值影响。
func TestDefaultStateSiteDetailOff(t *testing.T) {
	if DefaultState("example.test").Settings.SiteDetailEnabled {
		t.Fatal("新装默认应关闭各用户流量详情")
	}
}
