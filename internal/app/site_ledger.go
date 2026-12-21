package app

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ptfpwcpzy/KotaUI/internal/config"
	"github.com/ptfpwcpzy/KotaUI/internal/proxy"
	"golang.org/x/net/publicsuffix"
)

// 网站排行账本：核心在连接关闭时写一条 JSON 记录，面板增量聚合到每天一个
// 文件、只留 31 天。总量不单独计数，由明细求和得出；现有 v2ray 总量统计
// 不动，两套账各司其职。

// siteRecord 是核心 site_log 写出的一行。
type siteRecord struct {
	User     string `json:"user"`
	Host     string `json:"host"`
	Dst      string `json:"dst"`
	Upload   int64  `json:"upload"`
	Download int64  `json:"download"`
	Start    int64  `json:"start"`
	End      int64  `json:"end"`
}

// siteInterval 是当天内的一段真实时间，单位为距上海时区午夜的秒数。
type siteInterval [2]int64

const siteDaySeconds = 86400

// siteTotals 是一天内某用户在某服务上的累计：双向流量 + 当天真实
// 时间段并集的时长。Intervals 保存合并后的区间，Duration 是派生总秒数，
// 单服务单日最多 86400 秒；并发连接重叠部分只计一次。
type siteTotals struct {
	Upload    int64          `json:"up"`
	Download  int64          `json:"down"`
	Duration  int64          `json:"dur"`
	Intervals []siteInterval `json:"iv,omitempty"`
}

func (t *siteTotals) bytes() int64 { return t.Upload + t.Download }

// mergeSiteIntervals 合并重叠或相接的区间，并裁剪到当天范围内。
func mergeSiteIntervals(intervals []siteInterval) []siteInterval {
	clean := make([]siteInterval, 0, len(intervals))
	for _, interval := range intervals {
		start, end := interval[0], interval[1]
		if start < 0 {
			start = 0
		}
		if end > siteDaySeconds {
			end = siteDaySeconds
		}
		if end > start {
			clean = append(clean, siteInterval{start, end})
		}
	}
	if len(clean) == 0 {
		return nil
	}
	sort.Slice(clean, func(a, b int) bool {
		if clean[a][0] != clean[b][0] {
			return clean[a][0] < clean[b][0]
		}
		return clean[a][1] < clean[b][1]
	})
	merged := clean[:1]
	for _, interval := range clean[1:] {
		last := &merged[len(merged)-1]
		if interval[0] <= last[1] {
			if interval[1] > last[1] {
				last[1] = interval[1]
			}
			continue
		}
		merged = append(merged, interval)
	}
	return merged
}

func siteIntervalsDuration(intervals []siteInterval) int64 {
	var total int64
	for _, interval := range mergeSiteIntervals(intervals) {
		total += interval[1] - interval[0]
	}
	if total > siteDaySeconds {
		return siteDaySeconds
	}
	return total
}

// addInterval 把一段绝对时间（已切到同一天）并入当天区间。
func (t *siteTotals) addInterval(dayStart, start, end int64) {
	if end <= start {
		return
	}
	t.Intervals = mergeSiteIntervals(append(t.Intervals, siteInterval{start - dayStart, end - dayStart}))
	t.Duration = siteIntervalsDuration(t.Intervals)
}

// normalize 兼容旧账本：旧文件只有 dur 总数、没有区间，无法还原真实
// 时段，近似转成当天起始的一段并封顶 24 小时；之后新区间与它求并集，
// 避免升级当天重复计。已有区间的则按区间重算 Duration。
func (t *siteTotals) normalize() {
	if len(t.Intervals) == 0 {
		if t.Duration <= 0 {
			t.Duration = 0
			return
		}
		duration := t.Duration
		if duration > siteDaySeconds {
			duration = siteDaySeconds
		}
		t.Intervals = []siteInterval{{0, duration}}
		t.Duration = duration
		return
	}
	t.Intervals = mergeSiteIntervals(t.Intervals)
	t.Duration = siteIntervalsDuration(t.Intervals)
}

// daySiteLedger 是一天的账本：用户 -> 服务 -> 累计。
type daySiteLedger struct {
	Date     string                            `json:"date"`
	Services map[string]map[string]*siteTotals `json:"services"`
}

func newDaySiteLedger(date string) *daySiteLedger {
	return &daySiteLedger{Date: date, Services: map[string]map[string]*siteTotals{}}
}

// siteService 是域名后缀到服务的映射：一个品牌一个服务，域名行显示的域名
// 是该服务的代表域名。
type siteService struct {
	suffixes []string
	id       string
	name     string
	domain   string
	icon     string
}

// siteServiceTable 每行一个服务：id|名称|代表域名|图标|后缀,后缀…
// 代表域名为空取第一个后缀，图标为空取 id。原表 gzip+base64 紧凑存，信息不变，
// 解码后 sha256 见 site_ledger_test.go 金标准；改分类先解码改明文再重新压缩。
const siteServiceTableGz = `H4sIAAAAAAACA4W92ZbktrEufJ9P0fd/Za2e1JIuNVnysSXruNuy974DSSQTnSTB5pBDLT78HyMQyCr5rFqVjPgAgpgRAAKBW1yX
tfLb/8T1Ez637cbIYx37B6IfK//Qxth2/hwaH9lhCX2bvVR+P8Q6xlPg99p2PC6P9fBwCcvxWYBAO5/JLpPGw5LJp0RWLpM5hKrN
5DGTMZO3RNbOkPkbdX6vzvGpoyFtnJFbLFdPljuulgtNwXUFN1ju82i5U/G9U/GF3llueLLcciy4wm1tC+5kuXPxvafiC08Xw/WP
birZtWSfCrZqSvZYsrFky5BtyQFbl56bkvV1yfqSbUt2Lti2jFVbRqNdCvZ4KtmhZMt3P/clW8b5VGZsV5XsuWTL3OjLaPRlJPtr
yZbvDmVuDKFgYxnn0ZVsmbFjmXVjGauxjNVYRuNLGfJUZs5cus5lnOcyc5ayFJayFJYyn9cy5LWMlW0JJphcrZvsocnJNRXO1K5D
ztpDDqzNfk1dM/XM1DFToUzPEnIIphcJXzKZ4xByuKb+me7G9C6nnMwu51KXo9PlwLocHVNVTTU1/VSfu4E+R93U4T6nwtRdU29N
nTX1dcgd6pDTZqqsqa6mqppqOuYQxpwPpuKaWmpq6JTzd8r5YOrsnD9squ6coz7nOMw58XPMSTZ13NTvJaOmIpu+3dTnc3rNNysM
eSEOdiQ+uOHg58VCrevDUAzubSzHMeGHgi992568vXs3v3gKzWxf7WMVOj+v4xgnidMCI/1u8MuhC9ftN3lumyDkZzh0V39dEo2i
CbgTzSKLcrOQ8jLSByepTyE6JZthXiBvXltnwd68hL3k8e0L2LsXsPcvYF+9gH14Afv6BeybF7BvLRaGM0Bxstji62PVxbbISaVn
76b6iHm2W0Csq4/bJ35sG/NYLZmqm4Hy9vNyHi5ELZlivxgqlNk+v9qFs9/n4pKQpLYyN59r/n44LfG0fQqnT/CA7xPPHonECGTu
THSobovXBCEdz36CRD3j8evkuVki185+nTVEIEPtOuzj0qf2wX5tPsYxhdm4sSdmivH85PadW4f66OdHN47zobvBF5uT8QBtA13+
1Pn/+f58cg1Cz9whcnuInRuDieseWnqYLTBFKaaUOL+WGbtf7QuN8d08xqkV2q/7shDaLlauw8w5G5S/v87Cwtf392Xn10Qmf5eM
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
h/8f3uuv9or8AAA=`

func siteServiceTableText() string {
	raw, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(siteServiceTableGz, "\n", ""))
	if err != nil {
		panic(err)
	}
	r, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		panic(err)
	}
	out, err := io.ReadAll(r)
	if err != nil {
		panic(err)
	}
	return string(out)
}

var siteServices []siteService

// siteSuffixMap 是后缀到服务的查表。后缀唯一性由 TestSiteSuffixesUnique 保证，
// 建表时不会互相覆盖。匹配时从 host 本身开始逐级剥掉首段标签、从长到短查表，
// 第一个命中就是最长后缀匹配，和原来按长度排序的线性扫描等价，表再大也不会变慢。
var siteSuffixMap map[string]*siteService

func init() {
	for _, line := range strings.Split(siteServiceTableText(), "\n") {
		f := strings.SplitN(line, "|", 5)
		svc := siteService{id: f[0], name: f[1], domain: f[2], icon: f[3], suffixes: strings.Split(f[4], ",")}
		if svc.domain == "" {
			svc.domain = svc.suffixes[0]
		}
		if svc.icon == "" {
			svc.icon = svc.id
		}
		siteServices = append(siteServices, svc)
	}
	siteSuffixMap = make(map[string]*siteService)
	for i := range siteServices {
		for _, suffix := range siteServices[i].suffixes {
			siteSuffixMap[suffix] = &siteServices[i]
		}
	}
}

// normalizeSiteHost 归一化连接 host：小写、去尾随点、去端口
// （example.com:443、[::1]:443），否则同一站点拆成多行、
// 带端口的还匹配不上服务后缀表。
func normalizeSiteHost(host string) string {
	host = strings.ToLower(strings.TrimSpace(host))
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	} else if strings.Count(host, ":") == 1 {
		// 无括号的 host:port（SplitHostPort 对缺端口等情形报错时兜底）
		if h, port, found := strings.Cut(host, ":"); found && port != "" {
			if _, err := strconv.Atoi(port); err == nil {
				host = h
			}
		}
	}
	host = strings.TrimPrefix(strings.TrimSuffix(host, "]"), "[")
	return strings.TrimSuffix(host, ".")
}

// baseDomain 把域名归约到可注册主域名（eTLD+1）：同主域名的各级子域名
// 在排行里归并到同一行。IP、单标签域名或算不出的，返回原域名。
func baseDomain(host string) string {
	host = normalizeSiteHost(host)
	if host == "" || net.ParseIP(host) != nil {
		return host
	}
	if base, err := publicsuffix.EffectiveTLDPlusOne(host); err == nil && base != "" {
		return base
	}
	return host
}

// isOwnDomain 判断连接域名是不是本机域名：主机在安装时绑定的域名
// （Settings.Domain）所在的主域名家族都算本机流量，排行里排除——
// 绑定域名本身、它的子域名、同主域名下的其他子域名（同一域名下的
// 其他服务器）都排，因为整域名都是本机的。
func isOwnDomain(host, ownDomain string) bool {
	host = normalizeSiteHost(host)
	ownDomain = normalizeSiteHost(ownDomain)
	if host == "" || ownDomain == "" {
		return false
	}
	return baseDomain(host) == baseDomain(ownDomain)
}

// mapSiteHost 把连接域名归到服务：返回服务 id；未映射的域名返回以主域名为
// 键的键，空域名返回未知服务键。
func mapSiteHost(host string) (key string, service *siteService) {
	host = normalizeSiteHost(host)
	if host == "" {
		return "unknown", nil
	}
	for rest := host; ; {
		if service, ok := siteSuffixMap[rest]; ok {
			return service.id, service
		}
		i := strings.IndexByte(rest, '.')
		if i < 0 {
			break
		}
		rest = rest[i+1:]
	}
	return "domain:" + baseDomain(host), nil
}

// serviceIPRanges 是各服务商公开的自有网络 IP 段：只有域名为空的直连 IP
// 连接才按 IP 段归类（域名优先，IP 只补域名不存在的情况）。只收自有网络、
// 不会混进第三方流量的段；云厂商共享段（AWS、Azure、谷歌云、Cloudflare
// 等）故意不收，否则第三方站点会被错归到云厂商名下。
var serviceIPRanges = map[string][]string{
	"telegram": {
		"149.154.164.0/22", "149.154.168.0/22", "149.154.172.0/22",
		"91.108.12.0/22", "91.108.16.0/22", "91.108.56.0/22",
		"91.105.192.0/24",
		"2001:b28:f23d::/48", "2001:b28:f23f::/48", "2001:67c:4e8::/48",
	},
	"apple": {"17.0.0.0/8"},
}

// serviceIPRangeOrder 固定 IP 段的匹配顺序（各服务段互不重叠，顺序只为确定性）。
var serviceIPRangeOrder = []string{"telegram", "apple"}

var serviceIPNets = func() map[string][]netip.Prefix {
	nets := make(map[string][]netip.Prefix, len(serviceIPRanges))
	for id, ranges := range serviceIPRanges {
		for _, r := range ranges {
			if prefix, err := netip.ParsePrefix(r); err == nil {
				nets[id] = append(nets[id], prefix)
			}
		}
	}
	return nets
}()

// mapSiteIP 按目标 IP 段归到服务；不在任何段里返回 nil。
func mapSiteIP(dst string) *siteService {
	addr, err := netip.ParseAddr(strings.TrimSpace(dst))
	if err != nil || !addr.IsValid() {
		return nil
	}
	addr = addr.Unmap()
	for _, id := range serviceIPRangeOrder {
		for _, prefix := range serviceIPNets[id] {
			if prefix.Contains(addr) {
				return siteServiceByID(id)
			}
		}
	}
	return nil
}

func siteServiceByID(id string) *siteService {
	for i := range siteServices {
		if siteServices[i].id == id {
			return &siteServices[i]
		}
	}
	return nil
}

const (
	siteLedgerRetentionDays = 31
	siteRecordsMaxBytes     = 16 << 20
	// siteRecordsChunkBytes 是单次聚合最多读入内存的记录字节数：
	// 记录文件再大也分块消费，不整文件读入防 OOM。
	siteRecordsChunkBytes = 8 << 20
	// siteRecordsMaxChunks 是一次聚合最多连吃的块数：内存按块封顶，
	// 总量也封顶（32MiB），超出的留到下次聚合。
	siteRecordsMaxChunks = 4
	siteAggregateMinGap  = 5 * time.Second
	siteCleanupMinGap    = time.Hour
)

var (
	siteAggregateMu   sync.Mutex
	siteLastAggregate time.Time
	siteLastCleanup   time.Time
)

func siteLedgerDir(dataDir string) string {
	return filepath.Join(dataDir, "site-ledger")
}

func siteLedgerOffsetPath(dataDir string) string {
	return filepath.Join(siteLedgerDir(dataDir), "offset")
}

func siteLedgerDayPath(dataDir, date string) string {
	return filepath.Join(siteLedgerDir(dataDir), date+".json")
}

func writeFileAtomic(path string, body []byte, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, body, perm); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func readSiteOffset(dataDir string) (int64, error) {
	raw, err := os.ReadFile(siteLedgerOffsetPath(dataDir))
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	offset, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
	if err != nil || offset < 0 {
		// 偏移文件损坏：跳到文件末尾，只丢聚合间隙的新记录，
		// 绝不从头重算导致整月翻倍。
		return -1, nil
	}
	return offset, nil
}

// aggregateSiteRecords 把核心记录文件里的新记录聚合进日账本。force 为
// false 时 5 秒内只跑一次（仪表盘 2 秒一刷时不重复写盘）；钻取接口用
// force 保证看到最新数据。siteDetailEnabled 为 false 时只排空记录文件
// 不写账本：关闭状态下不留存任何网站明细，记录也不会无限增长。
// 失败只记日志，不影响仪表盘和钻取返回。
func aggregateSiteRecords(dataDir, relayUsername, ownDomain string, force, siteDetailEnabled bool) {
	siteAggregateMu.Lock()
	defer siteAggregateMu.Unlock()
	now := time.Now()
	if !force && now.Sub(siteLastAggregate) < siteAggregateMinGap {
		return
	}
	siteLastAggregate = now
	if err := aggregateSiteRecordsOnce(dataDir, relayUsername, ownDomain, now, siteDetailEnabled); err != nil {
		log.Printf("聚合网站排行账本失败：%v", err)
	}
}

func aggregateSiteRecordsOnce(dataDir, relayUsername, ownDomain string, now time.Time, siteDetailEnabled bool) error {
	for chunk := 0; chunk < siteRecordsMaxChunks; chunk++ {
		done, err := aggregateSiteRecordsChunk(dataDir, relayUsername, ownDomain, now, siteDetailEnabled)
		if err != nil || done {
			return err
		}
	}
	return nil
}

// aggregateSiteRecordsChunk 消费一块记录，返回是否已消费到文件末尾
// （或只剩未写完的半行）。
func aggregateSiteRecordsChunk(dataDir, relayUsername, ownDomain string, now time.Time, siteDetailEnabled bool) (bool, error) {
	maybeCleanupSiteLedgers(dataDir, now)
	recordsPath := proxy.SiteRecordsPath(dataDir)
	info, err := os.Stat(recordsPath)
	if err != nil {
		if os.IsNotExist(err) {
			return true, nil
		}
		return false, err
	}
	size := info.Size()
	offset, err := readSiteOffset(dataDir)
	if err != nil {
		return false, err
	}
	if offset < 0 {
		offset = size
	}
	if offset > size {
		// 记录文件被截断或轮转过，从头开始。
		offset = 0
	}
	if offset == size {
		return true, nil
	}
	// 分块读：一次最多消费 siteRecordsChunkBytes，剩下的下次再聚合，
	// 记录文件异常膨胀时也不会整文件读入内存。
	readEnd := size
	if readEnd-offset > siteRecordsChunkBytes {
		readEnd = offset + siteRecordsChunkBytes
	}
	raw, err := readSiteRecordsRange(recordsPath, offset, readEnd)
	if err != nil {
		return false, err
	}
	// 只处理以换行结尾的完整行：最后一行可能正在被核心写入，
	// 留到下次再读，不丢也不重。
	lastNewline := bytes.LastIndexByte(raw, '\n')
	if lastNewline < 0 {
		if readEnd < size {
			// 一整块里没有换行：单行长到离谱的毒行。跳过整行
			// 推进偏移，否则聚合永远卡在这里、文件无限增长。
			skipTo, err := skipSiteRecordLine(recordsPath, offset, size)
			if err != nil {
				return false, err
			}
			log.Printf("跳过超长网站记录行（偏移 %d -> %d）", offset, skipTo)
			return skipTo == size, advanceSiteOffset(dataDir, recordsPath, size, skipTo)
		}
		if size-offset > siteRecordsChunkBytes {
			// 到文件末尾仍无换行且已超块大小：同样是毒行，
			// 排空到末尾（核心之后补写的残行会被当坏行跳过）。
			log.Printf("跳过超长网站记录行（偏移 %d -> %d）", offset, size)
			return true, advanceSiteOffset(dataDir, recordsPath, size, size)
		}
		return true, nil
	}
	complete := raw[:lastNewline+1]
	newOffset := offset + int64(len(complete))
	if !siteDetailEnabled {
		// 关闭时不解析、不写账本，只排空到最后一个完整换行。
		return newOffset == size, advanceSiteOffset(dataDir, recordsPath, size, newOffset)
	}
	type parsedRecord struct {
		record siteRecord
		key    string
	}
	var records []parsedRecord
	for _, line := range bytes.Split(complete, []byte("\n")) {
		if len(line) > 1024*1024 {
			// 超长毒行跳过并继续推进偏移，不能卡死整块聚合。
			log.Printf("跳过超长网站记录行（%d 字节）", len(line))
			continue
		}
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var record siteRecord
		if err := json.Unmarshal(line, &record); err != nil {
			continue
		}
		if record.Upload < 0 || record.Download < 0 {
			log.Printf("跳过网站记录：流量为负 user=%q upload=%d download=%d", record.User, record.Upload, record.Download)
			continue
		}
		if record.End <= 0 || record.End < record.Start || record.End > now.Unix()+86400 {
			log.Printf("跳过网站记录：结束时间异常 user=%q start=%d end=%d", record.User, record.Start, record.End)
			continue
		}
		if record.User == "" || record.Upload+record.Download == 0 {
			continue
		}
		if isOwnDomain(record.Host, ownDomain) {
			continue
		}
		key, _ := mapSiteHost(record.Host)
		if record.Host == "" {
			if service := mapSiteIP(record.Dst); service != nil {
				key = service.id
			}
		}
		records = append(records, parsedRecord{record: record, key: key})
	}
	ledgers := map[string]*daySiteLedger{}
	getTotals := func(day, user, key string) (*siteTotals, error) {
		ledger := ledgers[day]
		if ledger == nil {
			loaded, err := loadDaySiteLedger(dataDir, day)
			if err != nil {
				return nil, err
			}
			ledger = loaded
			ledgers[day] = ledger
		}
		userServices := ledger.Services[user]
		if userServices == nil {
			userServices = map[string]*siteTotals{}
			ledger.Services[user] = userServices
		}
		totals := userServices[key]
		if totals == nil {
			totals = &siteTotals{}
			userServices[key] = totals
		}
		return totals, nil
	}
	// 时长只保留保留期内的日期：超长连接切出的过旧片段直接丢弃，
	// 不写马上会被清理的账本。
	cutoffDay := now.In(config.PanelLocation).AddDate(0, 0, -(siteLedgerRetentionDays - 1))
	cutoff := cutoffDay.Format("2006-01-02")
	cutoffStart := time.Date(cutoffDay.Year(), cutoffDay.Month(), cutoffDay.Day(), 0, 0, 0, 0, config.PanelLocation).Unix()
	for _, parsed := range records {
		record := parsed.record
		// 流量字节仍按连接结束日（上海时区）归属，保持现状。
		endDay := time.Unix(record.End, 0).In(config.PanelLocation).Format("2006-01-02")
		totals, err := getTotals(endDay, record.User, parsed.key)
		if err != nil {
			return false, err
		}
		totals.Upload += record.Upload
		totals.Download += record.Download
		// 时长按真实时间段切到各天，再与已有区间求并集：
		// 并发重叠不重复计，跨午夜各算各天，单日最多 24 小时。
		if record.Start <= 0 || record.End <= record.Start {
			continue
		}
		// 超长连接只切保留期内的部分，避免按天循环几十年。
		segmentStart := record.Start
		if segmentStart < cutoffStart {
			segmentStart = cutoffStart
		}
		for segmentStart < record.End {
			moment := time.Unix(segmentStart, 0).In(config.PanelLocation)
			dayStart := time.Date(moment.Year(), moment.Month(), moment.Day(), 0, 0, 0, 0, config.PanelLocation)
			segmentEnd := dayStart.AddDate(0, 0, 1).Unix()
			if segmentEnd > record.End {
				segmentEnd = record.End
			}
			if day := dayStart.Format("2006-01-02"); day >= cutoff {
				dayTotals, err := getTotals(day, record.User, parsed.key)
				if err != nil {
					return false, err
				}
				dayTotals.addInterval(dayStart.Unix(), segmentStart, segmentEnd)
			}
			segmentStart = segmentEnd
		}
	}
	for day, ledger := range ledgers {
		body, err := json.Marshal(ledger)
		if err != nil {
			return false, err
		}
		if err := writeFileAtomic(siteLedgerDayPath(dataDir, day), body, 0600); err != nil {
			return false, err
		}
	}
	return newOffset == size, advanceSiteOffset(dataDir, recordsPath, size, newOffset)
}

// advanceSiteOffset 推进记录消费偏移；记录文件已全部消费且过大时截断
// 归零：核心以 O_APPEND 打开，截断后新记录仍从文件头写，不会丢到旧偏移里。
func advanceSiteOffset(dataDir, recordsPath string, size, newOffset int64) error {
	if err := writeFileAtomic(siteLedgerOffsetPath(dataDir), []byte(strconv.FormatInt(newOffset, 10)), 0600); err != nil {
		return err
	}
	if size > siteRecordsMaxBytes && newOffset == size {
		// 截断前重新 stat：聚合期间核心可能又追加了未消费记录，
		// size 变了就不能截断，否则把新记录一起删掉。
		info, err := os.Stat(recordsPath)
		if err != nil {
			return err
		}
		if info.Size() != size {
			return nil
		}
		if err := os.Truncate(recordsPath, 0); err != nil {
			return err
		}
		if err := writeFileAtomic(siteLedgerOffsetPath(dataDir), []byte("0"), 0600); err != nil {
			return err
		}
	}
	return nil
}

// skipSiteRecordLine 从 offset 起找下一个换行，返回其后位置；
// 到 size 仍无换行返回 size。分块扫描，不整行读入内存。
func skipSiteRecordLine(path string, offset, size int64) (int64, error) {
	file, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer file.Close()
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		return 0, err
	}
	buffer := make([]byte, 64*1024)
	position := offset
	for position < size {
		n, err := file.Read(buffer)
		if n > 0 {
			if i := bytes.IndexByte(buffer[:n], '\n'); i >= 0 {
				return position + int64(i) + 1, nil
			}
			position += int64(n)
		}
		if err != nil {
			if err == io.EOF {
				break
			}
			return 0, err
		}
	}
	return size, nil
}

func readSiteRecordsRange(path string, offset, size int64) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		return nil, err
	}
	return io.ReadAll(io.LimitReader(file, size-offset))
}

func loadDaySiteLedger(dataDir, date string) (*daySiteLedger, error) {
	ledger := newDaySiteLedger(date)
	raw, err := os.ReadFile(siteLedgerDayPath(dataDir, date))
	if err != nil {
		if os.IsNotExist(err) {
			return ledger, nil
		}
		return nil, err
	}
	var decoded daySiteLedger
	if err := json.Unmarshal(raw, &decoded); err != nil {
		// 账本文件损坏：从空账本重算当天的增量，旧明细丢弃。
		log.Printf("网站排行账本 %s 损坏，从空账本重算", date)
		return ledger, nil
	}
	if decoded.Services == nil {
		decoded.Services = map[string]map[string]*siteTotals{}
	}
	decoded.Date = date
	for _, userServices := range decoded.Services {
		for _, totals := range userServices {
			if totals != nil {
				totals.normalize()
			}
		}
	}
	return &decoded, nil
}

var siteLedgerDayFilePattern = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2})\.json$`)

func maybeCleanupSiteLedgers(dataDir string, now time.Time) {
	if now.Sub(siteLastCleanup) < siteCleanupMinGap {
		return
	}
	siteLastCleanup = now
	entries, err := os.ReadDir(siteLedgerDir(dataDir))
	if err != nil {
		return
	}
	cutoff := now.In(config.PanelLocation).AddDate(0, 0, -(siteLedgerRetentionDays - 1)).Format("2006-01-02")
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		parts := siteLedgerDayFilePattern.FindStringSubmatch(entry.Name())
		if parts == nil || parts[1] >= cutoff {
			continue
		}
		_ = os.Remove(filepath.Join(siteLedgerDir(dataDir), entry.Name()))
	}
}

// siteRow 是钻取接口返回的一行：流量为主，时长为辅。
type siteRow struct {
	Name     string `json:"name"`
	Domain   string `json:"domain"`
	Icon     string `json:"icon"`
	Bytes    int64  `json:"bytes"`
	Duration int64  `json:"duration"`
}

type siteRanking struct {
	Sites      []siteRow `json:"sites"`
	OtherCount int       `json:"otherCount"`
	OtherBytes int64     `json:"otherBytes"`
}

// buildSiteRanking 把某用户某天的账本排成前 10 + 其余合计。
func buildSiteRanking(ledger *daySiteLedger, username, ownDomain string) siteRanking {
	ranking := siteRanking{Sites: []siteRow{}}
	if ledger == nil || username == "" {
		return ranking
	}
	userServices := ledger.Services[username]
	if len(userServices) == 0 {
		return ranking
	}
	type scored struct {
		key    string
		totals *siteTotals
	}
	// 先按展示键归并：旧账本里按完整域名存的行，按当前服务表重归并，
	// 同主域名的子域名、以及新旧两种键，合并成同一行。
	// 未知域名（空主机）不成行，直接计入其余合计；本机域名行同样排除。
	merged := map[string]*siteTotals{}
	otherCount, otherBytes := 0, int64(0)
	for key, totals := range userServices {
		if totals == nil || totals.bytes() == 0 {
			continue
		}
		if key == "unknown" {
			otherCount++
			otherBytes += totals.bytes()
			continue
		}
		displayKey := key
		if host, ok := strings.CutPrefix(key, "domain:"); ok {
			if isOwnDomain(host, ownDomain) {
				continue
			}
			displayKey, _ = mapSiteHost(host)
		}
		m := merged[displayKey]
		if m == nil {
			m = &siteTotals{}
			merged[displayKey] = m
		}
		m.Upload += totals.Upload
		m.Download += totals.Download
		if len(totals.Intervals) > 0 {
			m.Intervals = append(m.Intervals, totals.Intervals...)
		} else if totals.Duration > 0 {
			// 无区间信息的旧数据只能相加，最后统一封顶 24 小时。
			m.Duration += totals.Duration
		}
	}
	for _, totals := range merged {
		totals.Intervals = mergeSiteIntervals(totals.Intervals)
		totals.Duration += siteIntervalsDuration(totals.Intervals)
		if totals.Duration > siteDaySeconds {
			totals.Duration = siteDaySeconds
		}
	}
	rows := make([]scored, 0, len(merged))
	for key, totals := range merged {
		rows = append(rows, scored{key: key, totals: totals})
	}
	sort.Slice(rows, func(a, b int) bool {
		if rows[a].totals.bytes() != rows[b].totals.bytes() {
			return rows[a].totals.bytes() > rows[b].totals.bytes()
		}
		return rows[a].key < rows[b].key
	})
	for i, row := range rows {
		if i >= 10 {
			ranking.OtherCount++
			ranking.OtherBytes += row.totals.bytes()
			continue
		}
		ranking.Sites = append(ranking.Sites, siteRowFor(row.key, row.totals))
	}
	ranking.OtherCount += otherCount
	ranking.OtherBytes += otherBytes
	return ranking
}

func siteRowFor(key string, totals *siteTotals) siteRow {
	if totals.Duration > siteDaySeconds {
		totals = &siteTotals{Upload: totals.Upload, Download: totals.Download, Duration: siteDaySeconds}
	}
	if key == "unknown" {
		return siteRow{Name: "未知域名", Domain: "", Icon: "un", Bytes: totals.bytes(), Duration: totals.Duration}
	}
	if service := siteServiceByID(key); service != nil {
		return siteRow{Name: service.name, Domain: service.domain, Icon: service.icon, Bytes: totals.bytes(), Duration: totals.Duration}
	}
	if host, ok := strings.CutPrefix(key, "domain:"); ok {
		return siteRow{Name: host, Domain: host, Icon: "un", Bytes: totals.bytes(), Duration: totals.Duration}
	}
	return siteRow{Name: key, Domain: "", Icon: "un", Bytes: totals.bytes(), Duration: totals.Duration}
}

// liveSiteIcons 查询核心 clash_api 的活动连接，去重后返回图标键：
// 只看图标，不分用户，正好绕开 clash_api 没有用户字段的坎。
// 核心没起、没配 clash_api、查询失败都返回空，不影响仪表盘。
func liveSiteIcons(dataDir string, statsPort int) []string {
	icons := []string{}
	secret := proxy.ReadClashSecret(dataDir)
	if secret == "" {
		return icons
	}
	client := &http.Client{Timeout: time.Second}
	request, err := http.NewRequest(http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/connections", proxy.ClashPort(statsPort)), nil)
	if err != nil {
		return icons
	}
	request.Header.Set("Authorization", "Bearer "+secret)
	response, err := client.Do(request)
	if err != nil {
		return icons
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return icons
	}
	var snapshot struct {
		Connections []struct {
			Metadata struct {
				Host          string `json:"host"`
				DestinationIP string `json:"destinationIP"`
			} `json:"metadata"`
		} `json:"connections"`
	}
	if err := json.NewDecoder(response.Body).Decode(&snapshot); err != nil {
		return icons
	}
	seen := map[string]bool{}
	for _, connection := range snapshot.Connections {
		host := strings.TrimSpace(connection.Metadata.Host)
		var service *siteService
		if host != "" {
			_, service = mapSiteHost(host)
		} else {
			// 域名为空的直连 IP 连接：按 IP 段认，认不出照旧跳过。
			service = mapSiteIP(connection.Metadata.DestinationIP)
			if service == nil {
				continue
			}
		}
		icon := "un"
		if service != nil {
			icon = service.icon
		}
		// 预览只看图标：同一图标出现一次就够了。
		if seen[icon] {
			continue
		}
		seen[icon] = true
		icons = append(icons, icon)
		if len(icons) >= 30 {
			break
		}
	}
	return icons
}
