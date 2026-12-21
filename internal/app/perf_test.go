package app

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestStaticAssetCaching(t *testing.T) {
	asset := staticAssets["web/overview.js"]
	if asset == nil || asset.gz == nil {
		t.Fatal("overview.js asset not precompressed")
	}
	handler := embeddedAsset("web/overview.js", "application/javascript; charset=utf-8")

	// 带版本指纹：强缓存。
	req := httptest.NewRequest("GET", "/assets/overview.js?v="+asset.version, nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	handler(rec, req)
	if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "immutable") {
		t.Fatalf("versioned asset should be immutable, got %q", cc)
	}
	if rec.Header().Get("content-encoding") != "gzip" {
		t.Fatal("expected precompressed gzip body")
	}

	// ETag 命中：304 无正文。
	req2 := httptest.NewRequest("GET", "/assets/overview.js", nil)
	req2.Header.Set("If-None-Match", asset.etag)
	rec2 := httptest.NewRecorder()
	handler(rec2, req2)
	if rec2.Code != http.StatusNotModified || rec2.Body.Len() != 0 {
		t.Fatalf("expected 304 empty, got %d %d bytes", rec2.Code, rec2.Body.Len())
	}
}

func TestPanelAssetVersionedURLs(t *testing.T) {
	if panelAsset == nil {
		t.Fatal("panel asset missing")
	}
	html := string(panelAsset.body)
	if !strings.Contains(html, "/assets/overview.js?v=") {
		t.Fatal("panel HTML should reference versioned assets")
	}
	if strings.Contains(html, `<script src="/assets/world-land.js`) {
		t.Fatal("world-land.js should be lazy-loaded, not in first screen")
	}
}

func TestLogoShrunk(t *testing.T) {
	logo := staticAssets["web/kotaui-logo.png"]
	if logo == nil {
		t.Fatal("logo asset missing")
	}
	if len(logo.body) > 20000 {
		t.Fatalf("logo should shrink below 20KB, got %d", len(logo.body))
	}
}

func TestGzipAPIMiddleware(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "application/json")
		_, _ = w.Write([]byte(strings.Repeat(`{"ok":true}`, 200)))
	})
	req := httptest.NewRequest("GET", "/api/dashboard", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	gzipAPIMiddleware(next).ServeHTTP(rec, req)
	if rec.Header().Get("content-encoding") != "gzip" {
		t.Fatal("large API JSON should be gzipped")
	}
	if rec.Body.Len() >= 2200 {
		t.Fatalf("gzipped body too large: %d", rec.Body.Len())
	}
	// 终端不走压缩中间件。
	req2 := httptest.NewRequest("GET", "/api/terminal", nil)
	req2.Header.Set("Accept-Encoding", "gzip")
	rec2 := httptest.NewRecorder()
	gzipAPIMiddleware(next).ServeHTTP(rec2, req2)
	if rec2.Header().Get("content-encoding") != "" {
		t.Fatal("terminal must not be gzipped")
	}
}

func TestGzipAPIMiddlewareSingleCompress(t *testing.T) {
	// handler 只写明文 JSON，中间件是唯一压缩层：解一层即原文。
	payload := []byte(strings.Repeat(`{"targets":[]}`, 200))
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload)
	})
	req := httptest.NewRequest("GET", "/api/network-quality", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	gzipAPIMiddleware(next).ServeHTTP(rec, req)
	if rec.Header().Get("content-encoding") != "gzip" {
		t.Fatalf("expected single gzip content-encoding, got %q", rec.Header().Get("content-encoding"))
	}
	reader, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatalf("body is not single gzip: %v", err)
	}
	decoded, err := io.ReadAll(reader)
	if err != nil || string(decoded) != string(payload) {
		t.Fatalf("decoded mismatch err=%v len=%d want %d", err, len(decoded), len(payload))
	}
}
