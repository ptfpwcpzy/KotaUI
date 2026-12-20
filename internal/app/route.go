package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 回程路由：打开主页时从服务器向看面板的人的 IP 做一次路由追踪，
// 画在世界地图上。只测一次，不做后台定时探测；5 分钟内重复打开直接用缓存。
// 保持轻量：最多 20 跳，每跳最多等 1 秒，整体 25 秒封顶；定位走
// HTTPS 免费接口（ip-api 免费版只有 HTTP，故换 ipwho.is），并发封顶。

type routeHop struct {
	IP    string  `json:"ip"`
	Name  string  `json:"name"`
	Lat   float64 `json:"lat"`
	Lon   float64 `json:"lon"`
	Ms    float64 `json:"ms"`
	Doubt bool    `json:"doubt,omitempty"`
}

type routeCacheEntry struct {
	result map[string]any
	at     time.Time
}

const (
	routeCacheTTL        = 5 * time.Minute
	routeCacheMaxEntries = 128
)

var (
	routeCacheMu sync.Mutex
	routeCache   = map[string]routeCacheEntry{}
	// routeTraceSem 限制同时进行的路由追踪数，防多来源并发把
	// traceroute 进程和定位请求一起放大。
	routeTraceSem = make(chan struct{}, 2)

	errNoTraceroute = errors.New("服务器缺少 traceroute 工具，请执行 apt install -y traceroute 后重试")
	errTraceFailed  = errors.New("路由探测失败，请稍后重试")
)

func (a *App) routeTrace(w http.ResponseWriter, r *http.Request) {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	target := strings.Trim(host, "[]")
	if net.ParseIP(target) == nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "无法识别你的 IP"})
		return
	}
	routeCacheMu.Lock()
	if e, ok := routeCache[target]; ok && time.Since(e.at) < routeCacheTTL {
		res := e.result
		routeCacheMu.Unlock()
		writeJSON(w, http.StatusOK, res)
		return
	}
	routeCacheMu.Unlock()
	select {
	case routeTraceSem <- struct{}{}:
		defer func() { <-routeTraceSem }()
	default:
		writeJSON(w, http.StatusOK, map[string]any{"error": "路由探测正在进行，请稍后重试"})
		return
	}
	result, err := traceRoute(target)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"error": err.Error()})
		return
	}
	putRouteCache(target, result, time.Now())
	writeJSON(w, http.StatusOK, result)
}

// putRouteCache 写入缓存：顺手清掉过期条目，并把总数封顶，
// 避免不同来源 IP 无限堆积（最旧的先淘汰）。
func putRouteCache(target string, result map[string]any, now time.Time) {
	routeCacheMu.Lock()
	defer routeCacheMu.Unlock()
	for key, entry := range routeCache {
		if now.Sub(entry.at) >= routeCacheTTL {
			delete(routeCache, key)
		}
	}
	if _, exists := routeCache[target]; !exists {
		for len(routeCache) >= routeCacheMaxEntries {
			oldestKey := ""
			var oldest time.Time
			for key, entry := range routeCache {
				if oldestKey == "" || entry.at.Before(oldest) {
					oldestKey, oldest = key, entry.at
				}
			}
			delete(routeCache, oldestKey)
		}
	}
	routeCache[target] = routeCacheEntry{result: result, at: now}
}

type tracedHop struct {
	ip string
	ms float64
}

var (
	tracerouteLine = regexp.MustCompile(`^\s*\d+\s+([0-9a-fA-F:.]+)\s+([\d.]+)\s*ms`)
	tracepathLine  = regexp.MustCompile(`^\s*\d+:\s+(\S+)\s+([\d.]+)ms`)
)

func traceRoute(target string) (map[string]any, error) {
	tool := ""
	if _, err := exec.LookPath("traceroute"); err == nil {
		tool = "traceroute"
	} else if _, err := exec.LookPath("tracepath"); err == nil {
		tool = "tracepath"
	} else {
		return nil, errNoTraceroute
	}
	// 总预算 25 秒，留出写响应余量，与服务器 WriteTimeout 30 秒对齐。
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	execCtx, execCancel := context.WithTimeout(ctx, 18*time.Second)
	defer execCancel()
	var out []byte
	var err error
	if tool == "traceroute" {
		out, err = exec.CommandContext(execCtx, "traceroute", "-n", "-w", "1", "-q", "1", "-m", "20", target).Output()
	} else {
		out, err = exec.CommandContext(execCtx, "tracepath", "-n", target).Output()
	}
	if err != nil && len(out) == 0 {
		return nil, errTraceFailed
	}
	lineRe := tracerouteLine
	if tool == "tracepath" {
		lineRe = tracepathLine
	}
	seen := map[string]bool{}
	hops := []tracedHop{}
	for _, line := range strings.Split(string(out), "\n") {
		m := lineRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		ip := m[1]
		if net.ParseIP(ip) == nil || seen[ip] {
			continue
		}
		ms, _ := strconv.ParseFloat(m[2], 64)
		seen[ip] = true
		hops = append(hops, tracedHop{ip: ip, ms: ms})
	}
	if len(hops) == 0 {
		return nil, errTraceFailed
	}
	// 定位：服务器自身 + 每一跳（内网 IP 不用查，定位接口也查不到）。
	serverLat, serverLon := geolocateSelf(ctx)
	geo := geolocateBatch(ctx, hopIPs(hops))
	result := []routeHop{{IP: "server", Name: "服务器", Lat: serverLat, Lon: serverLon, Ms: 0}}
	for i, h := range hops {
		g, ok := geo[h.ip]
		result = append(result, routeDisplayHop(h, g, ok, serverLat, serverLon, i == len(hops)-1))
	}
	return map[string]any{"viewerIp": target, "hops": result}, nil
}

// 光在光纤里每毫秒往返约 100 公里：延迟 ms 的一跳，离服务器不可能超过 ms*100 公里。
// 再放 200 公里余量（归属地给的是城市中心坐标、服务器自身定位也有误差）。
// 超出这个距离的归属地在物理上不可能，判定存疑。
const (
	routeKmPerMs = 100.0
	routeSlackKm = 200.0
)

// haversineKm 返回两点间的大圆距离（公里）。
func haversineKm(lat1, lon1, lat2, lon2 float64) float64 {
	const earthRadiusKm = 6371.0
	dLat := (lat2 - lat1) * math.Pi / 180
	dLon := (lon2 - lon1) * math.Pi / 180
	a := math.Sin(dLat/2)*math.Sin(dLat/2) +
		math.Cos(lat1*math.Pi/180)*math.Cos(lat2*math.Pi/180)*math.Sin(dLon/2)*math.Sin(dLon/2)
	return 2 * earthRadiusKm * math.Asin(math.Sqrt(a))
}

// routeLocationDoubtful 判断归属地是否与延迟矛盾：按延迟算出的最远距离
// 都到不了归属地标的位置，就是库标错了。服务器自身位置未知、
// 或这一跳本来就没定位时无法校验，返回不存疑。
func routeLocationDoubtful(serverLat, serverLon, ms, lat, lon float64) bool {
	if serverLat == 0 && serverLon == 0 {
		return false
	}
	if lat == 0 && lon == 0 {
		return false
	}
	return haversineKm(serverLat, serverLon, lat, lon) > ms*routeKmPerMs+routeSlackKm
}

// 一跳的展示：归属地先过延迟校验，对不上物理规律就降级——只显示 IP、
// 不上地图，避免把路线画到澳洲去。最后一跳（你的位置）是整张卡的终点，始终保留。
func routeDisplayHop(h tracedHop, g ipGeo, located bool, serverLat, serverLon float64, isLast bool) routeHop {
	name := h.ip
	lat, lon := 0.0, 0.0
	doubt := false
	if located && g.Status == "success" {
		lat, lon = g.Lat, g.Lon
		if n := chineseName(g); n != "" {
			name = n
		}
		if !isLast && routeLocationDoubtful(serverLat, serverLon, h.ms, lat, lon) {
			doubt = true
			name = h.ip
			lat, lon = 0, 0
		}
	}
	if isLast {
		name = "你的位置"
	}
	return routeHop{IP: h.ip, Name: name, Lat: lat, Lon: lon, Ms: h.ms, Doubt: doubt}
}

func hopIPs(hops []tracedHop) []string {
	ips := make([]string, 0, len(hops))
	for _, h := range hops {
		ips = append(ips, h.ip)
	}
	return ips
}

type ipGeo struct {
	Status     string  `json:"status"`
	Lat        float64 `json:"lat"`
	Lon        float64 `json:"lon"`
	City       string  `json:"city"`
	RegionName string  `json:"regionName"`
	Country    string  `json:"country"`
	Query      string  `json:"query"`
}

// 定位接口不翻城市名（还中英文混着来），用对照表转中文；
// 查不到的退回中文省份，再退回中文国家，最后才用英文原名。
var cityZh = map[string]string{
	"Beijing": "北京", "Shanghai": "上海", "Guangzhou": "广州", "Shenzhen": "深圳",
	"Chengdu": "成都", "Hangzhou": "杭州", "Wuhan": "武汉", "Nanjing": "南京",
	"Tianjin": "天津", "Chongqing": "重庆", "Xi'an": "西安", "Xian": "西安",
	"Suzhou": "苏州", "Changsha": "长沙", "Zhengzhou": "郑州", "Qingdao": "青岛",
	"Dalian": "大连", "Xiamen": "厦门", "Fuzhou": "福州", "Kunming": "昆明",
	"Shenyang": "沈阳", "Harbin": "哈尔滨", "Jinan": "济南", "Hefei": "合肥",
	"Nanchang": "南昌", "Changchun": "长春", "Lanzhou": "兰州", "Guiyang": "贵阳",
	"Nanning": "南宁", "Haikou": "海口", "Urumqi": "乌鲁木齐", "Ürümqi": "乌鲁木齐",
	"Hong Kong": "香港", "Taipei": "台北", "Macau": "澳门", "Shijiazhuang": "石家庄",
	"Taiyuan": "太原", "Hohhot": "呼和浩特", "Yinchuan": "银川", "Xining": "西宁",
	"Lhasa": "拉萨", "Ningbo": "宁波", "Wenzhou": "温州", "Dongguan": "东莞",
	"Foshan": "佛山", "Jinrongjie": "北京", "Chaoyang": "北京", "Haidian": "北京",
	"Los Angeles": "洛杉矶", "San Jose": "圣何塞", "San Francisco": "旧金山",
	"San Diego": "圣迭戈", "Sacramento": "萨克拉门托", "Seattle": "西雅图",
	"Portland": "波特兰", "Las Vegas": "拉斯维加斯", "Phoenix": "菲尼克斯",
	"Denver": "丹佛", "Dallas": "达拉斯", "Houston": "休斯顿", "Austin": "奥斯汀",
	"Chicago": "芝加哥", "New York": "纽约", "Newark": "纽瓦克", "Ashburn": "阿什本",
	"Atlanta": "亚特兰大", "Miami": "迈阿密", "Boston": "波士顿", "Philadelphia": "费城",
	"Detroit": "底特律", "Minneapolis": "明尼阿波利斯", "Tokyo": "东京", "Osaka": "大阪",
	"Nagoya": "名古屋", "Seoul": "首尔", "Busan": "釜山", "Singapore": "新加坡",
	"Kuala Lumpur": "吉隆坡", "Bangkok": "曼谷", "Jakarta": "雅加达", "Manila": "马尼拉",
	"Hanoi": "河内", "Ho Chi Minh City": "胡志明市", "London": "伦敦", "Paris": "巴黎",
	"Frankfurt": "法兰克福", "Amsterdam": "阿姆斯特丹", "Berlin": "柏林",
	"Madrid": "马德里", "Milan": "米兰", "Rome": "罗马", "Sydney": "悉尼",
	"Melbourne": "墨尔本", "Toronto": "多伦多", "Vancouver": "温哥华",
	"Montreal": "蒙特利尔", "Moscow": "莫斯科", "Dubai": "迪拜", "Mumbai": "孟买",
}

func hasChinese(s string) bool {
	for _, r := range s {
		if r >= 0x4E00 && r <= 0x9FFF {
			return true
		}
	}
	return false
}

func chineseName(g ipGeo) string {
	if zh, ok := cityZh[g.City]; ok {
		return zh
	}
	if hasChinese(g.City) {
		return g.City
	}
	if hasChinese(g.RegionName) {
		return g.RegionName
	}
	if hasChinese(g.Country) {
		return g.Country
	}
	return g.City
}

var geoClient = &http.Client{Timeout: 5 * time.Second}

// ipwhoResponse 是 ipwho.is 的响应格式（HTTPS 免费接口）。
type ipwhoResponse struct {
	IP        string  `json:"ip"`
	Success   bool    `json:"success"`
	Country   string  `json:"country"`
	Region    string  `json:"region"`
	City      string  `json:"city"`
	Latitude  float64 `json:"latitude"`
	Longitude float64 `json:"longitude"`
}

func (r ipwhoResponse) toIPGeo() ipGeo {
	status := "fail"
	if r.Success {
		status = "success"
	}
	return ipGeo{Status: status, Lat: r.Latitude, Lon: r.Longitude, City: r.City, RegionName: r.Region, Country: r.Country, Query: r.IP}
}

// geolocateOne 查单个 IP（空字符串查服务器自身公网位置）。
func geolocateOne(ctx context.Context, ip string) (ipGeo, bool) {
	url := "https://ipwho.is/" + ip + "?fields=ip,success,country,region,city,latitude,longitude"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return ipGeo{}, false
	}
	resp, err := geoClient.Do(req)
	if err != nil {
		return ipGeo{}, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ipGeo{}, false
	}
	var decoded ipwhoResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&decoded); err != nil || !decoded.Success {
		return ipGeo{}, false
	}
	return decoded.toIPGeo(), true
}

// 查服务器自己的公网位置：不传 IP 时接口返回调用方自己的位置。
func geolocateSelf(ctx context.Context) (float64, float64) {
	g, ok := geolocateOne(ctx, "")
	if !ok {
		return 0, 0
	}
	return g.Lat, g.Lon
}

// geolocateBatch 并发查每一跳的位置，并发上限 4，内网 IP 不查。
func geolocateBatch(ctx context.Context, ips []string) map[string]ipGeo {
	out := map[string]ipGeo{}
	public := make([]string, 0, len(ips))
	for _, ip := range ips {
		if parsed := net.ParseIP(ip); parsed != nil && !parsed.IsPrivate() && !parsed.IsLoopback() {
			public = append(public, ip)
		}
	}
	sem := make(chan struct{}, 4)
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, ip := range public {
		wg.Add(1)
		go func(ip string) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			g, ok := geolocateOne(ctx, ip)
			if !ok {
				return
			}
			if g.Query == "" {
				g.Query = ip
			}
			mu.Lock()
			out[g.Query] = g
			// 接口回显的 IP 形式可能与查询不同（如 IPv6 压缩），
			// 两个键都存，展示层按跳的 IP 能查到。
			out[ip] = g
			mu.Unlock()
		}(ip)
	}
	wg.Wait()
	return out
}

// geoByQuery 按响应自带的 query 字段配对：没有 query 的条目直接丢弃。
func geoByQuery(list []ipGeo) map[string]ipGeo {
	out := map[string]ipGeo{}
	for _, g := range list {
		if g.Query != "" {
			out[g.Query] = g
		}
	}
	return out
}
