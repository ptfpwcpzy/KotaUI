package app

import (
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func (a *App) startBackgroundTasks() {
	a.backgroundOnce.Do(func() {
		go a.backgroundSchedulerLoop()
		go a.removeUnusedDistroSingBox()
	})
}

// relayRuleSetMarkerAbsent 表示启动时标记文件还不存在：运行中标记
// 首次出现说明规则集刚下载好、核心启动时没引用上，必须重启引用；
// 与“启动时已有标记”（只记基线）区分开。
const relayRuleSetMarkerAbsent = "\x00absent"

// nextRelayRuleSetMarker 推进规则集更新标记状态：空标记不推进；
// 启动已有标记第一次见到只记基线；启动时没有、运行中首次出现或
// 标记变化都触发重启。
func nextRelayRuleSetMarker(applied, marker string) (string, bool) {
	if marker == "" {
		return applied, false
	}
	if applied == "" {
		return marker, false
	}
	if applied == relayRuleSetMarkerAbsent {
		return marker, true
	}
	if marker == applied {
		return applied, false
	}
	return marker, true
}

// initialRelayRuleSetMarker 读启动时的标记作基线；文件不存在返回
// absent 哨兵，之后首次出现会触发重启。
func (a *App) initialRelayRuleSetMarker() string {
	body, err := os.ReadFile(filepath.Join(a.runtime.DataDir, "rule-sets", ".updated"))
	if err != nil {
		return relayRuleSetMarkerAbsent
	}
	if marker := strings.TrimSpace(string(body)); marker != "" {
		return marker
	}
	return relayRuleSetMarkerAbsent
}

// backgroundSchedulerLoop 是面板唯一的常驻定时循环：15 秒一拍，每拍同步流量；
// 每 4 拍（60 秒）盯一次中转规则集标记，每 8 拍（120 秒）测一次速；两者的拍次
// 错开，互不撞到同一拍。测速单独起 goroutine 跑（带重叠保护），不阻塞流量同步。
func (a *App) backgroundSchedulerLoop() {
	// 启动先探测清理上次进程残留的 tc 限速规则（面板被杀/重启时
	// applied 记忆丢失，残留规则会一直限速且没人拆）。
	if err := a.shaper.CleanupStale(); err != nil {
		log.Printf("清理残留限速规则失败：%v", err)
	}
	relayApplied := a.initialRelayRuleSetMarker()
	a.syncTrafficStep()
	a.dispatchPingChecks()
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for tick := 1; ; tick++ {
		<-ticker.C
		a.syncTrafficStep()
		a.syncSpeedLimits()
		a.enforceMaxOnlineIPs()
		if tick%4 == 2 {
			relayApplied = a.relayRuleSetWatchStep(relayApplied)
		}
		if tick%4 == 0 {
			// 站点账本后台定时聚合：没人打开仪表盘时记录文件
			// 也不会无限增长（聚合内含截断）。
			a.aggregateSiteRecordsStep()
		}
		if tick%8 == 4 {
			a.dispatchPingChecks()
		}
	}
}

func (a *App) aggregateSiteRecordsStep() {
	if a.updateIsRunning() {
		return
	}
	state := a.store.Snapshot()
	aggregateSiteRecords(a.runtime.DataDir, state.Settings.Relay.Username, state.Settings.Domain, false, state.Settings.SiteDetailEnabled)
}

func (a *App) syncTrafficStep() {
	a.syncTraffic()
	a.recordDailyUsage(totalClientUsage(a.store.Snapshot()), time.Now())
}

// relayRuleSetWatchStep 是单拍的规则集盯梢：中转分类或指定网站走 IPv6
// 用到分类规则集时，盯 kota-autoupdate 写的更新标记，标记变化时重启核心
// （重启会重写配置，之前缺失的规则集文件这时也会被引用上）；第一次见到
// 标记只记基线不重启（刚启动的核心本来就读到了最新的规则集文件）。
func (a *App) relayRuleSetWatchStep(applied string) string {
	if a.updateIsRunning() {
		return applied
	}
	state := a.store.Snapshot()
	relay := state.Settings.Relay
	relayUsesRuleSets := relay.Enabled && relay.Role == "transit" && relay.Mode == "categories"
	ipv6UsesRuleSets := state.Settings.IPv6.Enabled && len(state.Settings.IPv6.Categories) > 0 &&
		!(relay.Enabled && relay.Role == "transit" && relay.Mode == "all")
	if !relayUsesRuleSets && !ipv6UsesRuleSets {
		return applied
	}
	body, err := os.ReadFile(filepath.Join(a.runtime.DataDir, "rule-sets", ".updated"))
	if err != nil {
		return applied
	}
	marker := strings.TrimSpace(string(body))
	return applyRelayRuleSetMarker(applied, marker, func() error {
		a.mutateMu.Lock()
		defer a.mutateMu.Unlock()
		if err := writeAndValidateConfig(a.store.Snapshot(), a.runtime); err != nil {
			return err
		}
		return a.restartManagedSingBox()
	})
}

// applyRelayRuleSetMarker 在标记变化时重启核心；重启失败返回旧的
// applied，下一拍还会重试，而不是把新标记当成已生效。
func applyRelayRuleSetMarker(applied, marker string, restart func() error) string {
	next, changed := nextRelayRuleSetMarker(applied, marker)
	if !changed {
		return next
	}
	if err := restart(); err != nil {
		log.Printf("中转规则集更新后核心重启失败：%v", err)
		return applied
	}
	return next
}

// dispatchPingChecks 在后台测速：测速可能耗时（多目标 × 超时），不能阻塞流量
// 同步；重叠保护避免上一轮还没跑完又起一轮。
func (a *App) dispatchPingChecks() {
	if !a.pingRunning.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer a.pingRunning.Store(false)
		a.runPingChecks()
	}()
}
