package app

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 静态资源启动时预压缩、算好 ETag 和版本指纹：请求时零压缩、零读盘。
// 面板 HTML 里的资源 URL 带 ?v=指纹，浏览器可强缓存一年；面板更新后
// 指纹变化，旧缓存自动失效，不会新旧混用。HTML 本身 no-cache+ETag，
// 重复打开只回 304。
type staticAsset struct {
	body        []byte
	gz          []byte
	etag        string
	version     string
	contentType string
}

var staticAssets = map[string]*staticAsset{}
var panelAsset *staticAsset

func gzipBest(body []byte) []byte {
	var buf bytes.Buffer
	gz, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	_, _ = gz.Write(body)
	_ = gz.Close()
	return buf.Bytes()
}

// logo 原图 256px/63KB，页面只显示 30px。启动时缩到 96px（三倍图），
// 传输约 10KB。仓库里换成小图后这里自动跳过（宽度已达标）。
func shrinkLogo(body []byte) []byte {
	img, err := png.Decode(bytes.NewReader(body))
	if err != nil {
		return body
	}
	b := img.Bounds()
	if b.Dx() <= 96 {
		return body
	}
	const size = 96
	dst := image.NewRGBA(image.Rect(0, 0, size, size))
	for y := 0; y < size; y++ {
		y0 := b.Min.Y + y*b.Dy()/size
		y1 := b.Min.Y + (y+1)*b.Dy()/size
		if y1 <= y0 {
			y1 = y0 + 1
		}
		for x := 0; x < size; x++ {
			x0 := b.Min.X + x*b.Dx()/size
			x1 := b.Min.X + (x+1)*b.Dx()/size
			if x1 <= x0 {
				x1 = x0 + 1
			}
			var r, g, bl, a, n uint32
			for yy := y0; yy < y1; yy++ {
				for xx := x0; xx < x1; xx++ {
					cr, cg, cb, ca := img.At(xx, yy).RGBA()
					r += cr >> 8
					g += cg >> 8
					bl += cb >> 8
					a += ca >> 8
					n++
				}
			}
			dst.SetRGBA(x, y, color.RGBA{uint8(r / n), uint8(g / n), uint8(bl / n), uint8(a / n)})
		}
	}
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestCompression}
	if err := enc.Encode(&buf, dst); err != nil || buf.Len() >= len(body) {
		return body
	}
	return buf.Bytes()
}

func makeAsset(body []byte, contentType string) *staticAsset {
	sum := sha256.Sum256(body)
	etag := `"` + hex.EncodeToString(sum[:16]) + `"`
	asset := &staticAsset{body: body, etag: etag, version: hex.EncodeToString(sum[:6]), contentType: contentType}
	if !strings.HasPrefix(contentType, "image/") {
		asset.gz = gzipBest(body)
	}
	return asset
}

func init() {
	defs := map[string]string{
		"web/overview.js":            "application/javascript; charset=utf-8",
		"web/world-land.js":          "application/javascript; charset=utf-8",
		"web/client-subscription.js": "application/javascript; charset=utf-8",
		"web/tuic.js":                "application/javascript; charset=utf-8",
		"web/xterm.js":               "application/javascript; charset=utf-8",
		"web/xterm.css":              "text/css; charset=utf-8",
		"web/xterm-addon-fit.js":     "application/javascript; charset=utf-8",
		"web/kotaui-logo.png":        "image/png",
	}
	// overview.js 里懒加载的地图数据 URL 也带版本指纹。
	if world, err := files.ReadFile("web/world-land.js"); err == nil {
		staticAssets["web/world-land.js"] = makeAsset(world, defs["web/world-land.js"])
	}
	for name, contentType := range defs {
		body, err := files.ReadFile(name)
		if err != nil {
			continue
		}
		if name == "web/kotaui-logo.png" {
			body = shrinkLogo(body)
		}
		if name == "web/overview.js" {
			if world := staticAssets["web/world-land.js"]; world != nil {
				body = []byte(strings.ReplaceAll(string(body),
					"/assets/world-land.js", "/assets/world-land.js?v="+world.version))
			}
		}
		staticAssets[name] = makeAsset(body, contentType)
	}
	if body, err := files.ReadFile("web/index.html"); err == nil {
		html := string(body)
		for name, asset := range staticAssets {
			url := "/assets/" + strings.TrimPrefix(name, "web/")
			html = strings.ReplaceAll(html, url, url+"?v="+asset.version)
		}
		html = strings.ReplaceAll(html, "/favicon.ico?v=china-map-v2",
			"/favicon.ico?v="+staticAssets["web/kotaui-logo.png"].version)
		panelAsset = makeAsset([]byte(html), "text/html; charset=utf-8")
	}
}

func serveAsset(w http.ResponseWriter, r *http.Request, asset *staticAsset, cacheControl string) {
	w.Header().Set("content-type", asset.contentType)
	w.Header().Set("ETag", asset.etag)
	w.Header().Set("Cache-Control", cacheControl)
	if r != nil && r.Header.Get("If-None-Match") == asset.etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	if r != nil && r.Method == http.MethodGet && asset.gz != nil &&
		acceptsGzip(r.Header.Get("Accept-Encoding")) {
		w.Header().Set("Vary", "Accept-Encoding")
		w.Header().Set("content-encoding", "gzip")
		w.Header().Set("content-length", strconv.Itoa(len(asset.gz)))
		_, _ = w.Write(asset.gz)
		return
	}
	w.Header().Set("content-length", strconv.Itoa(len(asset.body)))
	_, _ = w.Write(asset.body)
}

// API JSON gzip：dashboard/state 等大 JSON 压缩传输。只处理 GET /api/，
// 终端 WebSocket 和订阅端点不走这里。
type gzipResponseWriter struct {
	http.ResponseWriter
	status int
	buf    bytes.Buffer
}

func (g *gzipResponseWriter) WriteHeader(status int) { g.status = status }
func (g *gzipResponseWriter) Write(p []byte) (int, error) {
	if g.status == 0 {
		g.status = http.StatusOK
	}
	return g.buf.Write(p)
}

func gzipAPIMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || !strings.HasPrefix(r.URL.Path, "/api/") ||
			r.URL.Path == "/api/terminal" || !acceptsGzip(r.Header.Get("Accept-Encoding")) {
			next.ServeHTTP(w, r)
			return
		}
		g := &gzipResponseWriter{ResponseWriter: w}
		next.ServeHTTP(g, r)
		body := g.buf.Bytes()
		if g.status == 0 {
			g.status = http.StatusOK
		}
		if w.Header().Get("content-encoding") != "" {
			// handler 已自行压缩（如 network-quality），不能再压一层，
			// 否则浏览器解一层后还是二进制，JSON 解析失败一直重试。
			w.Header().Set("content-length", strconv.Itoa(len(body)))
			w.WriteHeader(g.status)
			_, _ = w.Write(body)
			return
		}
		if len(body) < 1024 || g.status != http.StatusOK {
			w.Header().Set("content-length", strconv.Itoa(len(body)))
			w.WriteHeader(g.status)
			_, _ = w.Write(body)
			return
		}
		gz := gzipBest(body)
		w.Header().Set("Vary", "Accept-Encoding")
		w.Header().Set("content-encoding", "gzip")
		w.Header().Set("content-length", strconv.Itoa(len(gz)))
		w.WriteHeader(g.status)
		_, _ = w.Write(gz)
	})
}

// 服务状态和证书状态短缓存：dashboard 每 2 秒刷新，原来每次 fork 两个
// rc-service/systemctl 并读盘解析证书。状态最多滞后 5 秒，证书按文件
// mtime 失效，续签后立即新值。
var (
	serviceCacheMu sync.Mutex
	serviceCache   = map[string]struct {
		running bool
		at      time.Time
	}{}
	certCacheMu sync.Mutex
	certCache   struct {
		key   string
		mtime time.Time
		at    time.Time
		info  certificateInfo
	}
)

func serviceRunningCached(name string) bool {
	serviceCacheMu.Lock()
	if entry, ok := serviceCache[name]; ok && time.Since(entry.at) < 5*time.Second {
		serviceCacheMu.Unlock()
		return entry.running
	}
	serviceCacheMu.Unlock()
	running := serviceRunning(name)
	serviceCacheMu.Lock()
	serviceCache[name] = struct {
		running bool
		at      time.Time
	}{running, time.Now()}
	serviceCacheMu.Unlock()
	return running
}

func certificateStatusCached(certPath, host string) certificateInfo {
	var mtime time.Time
	if info, err := os.Stat(certPath); err == nil {
		mtime = info.ModTime()
	}
	key := certPath + "|" + host
	certCacheMu.Lock()
	if certCache.key == key && certCache.mtime.Equal(mtime) && !mtime.IsZero() && time.Since(certCache.at) < time.Hour {
		info := certCache.info
		certCacheMu.Unlock()
		return info
	}
	certCacheMu.Unlock()
	info := certificateStatusForHost(certPath, host)
	if !mtime.IsZero() {
		certCacheMu.Lock()
		certCache.key = key
		certCache.mtime = mtime
		certCache.at = time.Now()
		certCache.info = info
		certCacheMu.Unlock()
	}
	return info
}
