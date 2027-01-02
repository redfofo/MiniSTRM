package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ministrm/internal/config"
)

func TestHandleEmbyStatusCacheAndRefresh(t *testing.T) {
	var publicHits, countsHits, usersHits atomic.Int32
	embyMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/System/Info/Public":
			publicHits.Add(1)
			_, _ = w.Write([]byte(`{"Version":"4.8.10"}`))
		case "/Items/Counts":
			countsHits.Add(1)
			time.Sleep(40 * time.Millisecond)
			_, _ = w.Write([]byte(`{"MovieCount":12}`))
		case "/Users":
			usersHits.Add(1)
			time.Sleep(40 * time.Millisecond)
			_, _ = w.Write([]byte(`[{"Id":"u1"},{"Id":"u2"}]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer embyMock.Close()

	srv, err := NewServer(config.Config{EmbyUpstream: embyMock.URL, EmbyAPIKey: "k"}, nil, nil, nil, nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	req1 := httptest.NewRequest(http.MethodGet, "/api/emby/status", nil)
	rec1 := httptest.NewRecorder()
	start := time.Now()
	srv.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec1.Code, rec1.Body.String())
	}
	var p1 map[string]any
	if err := json.Unmarshal(rec1.Body.Bytes(), &p1); err != nil {
		t.Fatal(err)
	}
	if p1["available"] != true || p1["version"] != "4.8.10" || p1["user_count"] != float64(2) {
		t.Fatalf("unexpected payload: %+v", p1)
	}
	if publicHits.Load() != 1 || countsHits.Load() != 1 || usersHits.Load() != 1 {
		t.Fatalf("expected 1 hit each, got pub=%d cnt=%d usr=%d", publicHits.Load(), countsHits.Load(), usersHits.Load())
	}
	_ = start

	// Second call should hit cache.
	rec2 := httptest.NewRecorder()
	srv.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/api/emby/status", nil))
	if rec2.Code != http.StatusOK {
		t.Fatalf("cached status=%d", rec2.Code)
	}
	if publicHits.Load() != 1 || countsHits.Load() != 1 || usersHits.Load() != 1 {
		t.Fatalf("expected cache hit, got pub=%d cnt=%d usr=%d", publicHits.Load(), countsHits.Load(), usersHits.Load())
	}

	// refresh=1 bypasses cache.
	rec3 := httptest.NewRecorder()
	srv.ServeHTTP(rec3, httptest.NewRequest(http.MethodGet, "/api/emby/status?refresh=1", nil))
	if publicHits.Load() != 2 || countsHits.Load() != 2 || usersHits.Load() != 2 {
		t.Fatalf("expected refresh to hit upstream, got pub=%d cnt=%d usr=%d", publicHits.Load(), countsHits.Load(), usersHits.Load())
	}
}

func TestFrontendETagAndIcons(t *testing.T) {
	tmp := t.TempDir()
	appDir := filepath.Join(tmp, "react-app")
	if err := os.MkdirAll(filepath.Join(appDir, "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(appDir, "index.html"), []byte("<!doctype html><title>ok</title>"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"apple-touch-icon.png", "pwa-192x192.png", "pwa-512x512.png", "pwa-maskable-512x512.png"} {
		if err := os.WriteFile(filepath.Join(appDir, name), []byte("pngdata"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(appDir, "manifest.webmanifest"), []byte(`{"name":"MiniSTRM"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(appDir, "sw.js"), []byte("self.addEventListener('fetch',()=>{});"), 0o644); err != nil {
		t.Fatal(err)
	}

	srv, err := NewServer(config.Config{}, nil, nil, nil, nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv.SetStaticDir(tmp)

	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	etag := rec.Header().Get("ETag")
	if rec.Code != http.StatusOK || etag == "" {
		t.Fatalf("expected 200 with ETag, code=%d etag=%q", rec.Code, etag)
	}

	condReq := httptest.NewRequest(http.MethodGet, "/", nil)
	condReq.Header.Set("If-None-Match", etag)
	condRec := httptest.NewRecorder()
	srv.ServeHTTP(condRec, condReq)
	if condRec.Code != http.StatusNotModified {
		t.Fatalf("expected 304 for matching ETag, got %d", condRec.Code)
	}

	for _, p := range []string{
		"/apple-touch-icon.png",
		"/apple-touch-icon-precomposed.png",
		"/favicon.ico",
		"/app-assets/apple-touch-icon.png",
		"/pwa-192x192.png",
		"/pwa-512x512.png",
		"/pwa-maskable-512x512.png",
	} {
		ir := httptest.NewRecorder()
		srv.ServeHTTP(ir, httptest.NewRequest(http.MethodGet, p, nil))
		if ir.Code != http.StatusOK {
			t.Fatalf("%s expected 200, got %d", p, ir.Code)
		}
	}

	mr := httptest.NewRecorder()
	srv.ServeHTTP(mr, httptest.NewRequest(http.MethodGet, "/manifest.webmanifest", nil))
	if mr.Code != http.StatusOK {
		t.Fatalf("manifest expected 200, got %d", mr.Code)
	}
	if ct := mr.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/manifest+json") {
		t.Fatalf("manifest unexpected Content-Type: %q", ct)
	}
	if cc := mr.Header().Get("Cache-Control"); cc != "no-cache" {
		t.Fatalf("manifest unexpected Cache-Control: %q", cc)
	}

	sr := httptest.NewRecorder()
	srv.ServeHTTP(sr, httptest.NewRequest(http.MethodGet, "/sw.js", nil))
	if sr.Code != http.StatusOK {
		t.Fatalf("sw.js expected 200, got %d", sr.Code)
	}
	if ct := sr.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/javascript") {
		t.Fatalf("sw.js unexpected Content-Type: %q", ct)
	}
	if cc := sr.Header().Get("Cache-Control"); cc != "no-cache" {
		t.Fatalf("sw.js unexpected Cache-Control: %q", cc)
	}
	if swa := sr.Header().Get("Service-Worker-Allowed"); swa != "/" {
		t.Fatalf("sw.js unexpected Service-Worker-Allowed: %q", swa)
	}
}
