package pan115

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestStrategyClientFallback(t *testing.T) {
	ctx := context.Background()
	var openDownCalls, cookieDownCalls atomic.Int32
	var openListCalls, cookieListCalls atomic.Int32
	var openUpCalls, cookieUpCalls atomic.Int32
	var openGetCalls, cookieGetCalls atomic.Int32
	var lifeCalls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open/ufile/downurl":
			openDownCalls.Add(1)
			w.WriteHeader(http.StatusBadGateway)
		case "/app/chrome/downurl":
			cookieDownCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"data":  map[string]any{"url": "https://cdn.cookie/ok"},
			})
		case "/open/ufile/files":
			openListCalls.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
		case "/files":
			cookieListCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true, "count": 1,
				"data": []any{map[string]any{"fid": "f1", "pid": "0", "n": "Movie.mkv", "pc": "pc1", "s": 123}},
			})
		case "/open/upload/init":
			openUpCalls.Add(1)
			w.WriteHeader(http.StatusServiceUnavailable)
		case "/4.0/initupload.php":
			cookieUpCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"status": 2, "fileid": "fu1", "pickcode": "pcu1"})
		case "/open/folder/get_info":
			openGetCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"state": false, "errno": 20004})
		case "/files/get_info":
			cookieGetCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "data": map[string]any{"fid": "f1", "n": "x.mkv"}})
		case "/behavior/detail":
			lifeCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "data": map[string]any{"count": 0, "list": []any{}}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	ep := Endpoints{WebAPI: srv.URL, ProAPI: srv.URL, UplbAPI: srv.URL, QRAPI: srv.URL}
	cookieCli := NewClient("UID=123_A1_1; CID=x; SEID=y", WithEndpoints(ep))
	openCli := NewOpenClient("999", "tok", "", time.Now().Add(time.Hour).Unix(), WithEndpoints(ep))

	cli := NewStrategyClient(StrategyOpenFirst, cookieCli, openCli)
	if cli.Strategy() != StrategyOpenFirst {
		t.Fatalf("expected open_first, got %q", cli.Strategy())
	}
	if !cli.SupportsLifeEvents() {
		t.Fatal("expected SupportsLifeEvents=true with cookie fallback")
	}

	// DownloadLink falls back from open to cookie.
	link, err := cli.DownloadLink(ctx, "pc1", "Player/1")
	if err != nil || link.URL != "https://cdn.cookie/ok" {
		t.Fatalf("DownloadLink fallback failed: %+v err=%v", link, err)
	}
	if openDownCalls.Load() != 2 || cookieDownCalls.Load() != 1 {
		t.Fatalf("unexpected download calls open=%d cookie=%d", openDownCalls.Load(), cookieDownCalls.Load())
	}

	// ListFolder falls back from open to cookie.
	items, _, err := cli.ListFolder(ctx, "0", 0, 100)
	if err != nil || len(items) != 1 || items[0].Name != "Movie.mkv" {
		t.Fatalf("ListFolder fallback failed: %+v err=%v", items, err)
	}
	if openListCalls.Load() != 1 || cookieListCalls.Load() != 1 {
		t.Fatalf("unexpected list calls open=%d cookie=%d", openListCalls.Load(), cookieListCalls.Load())
	}

	// UploadFile falls back from open to cookie.
	tmpFile := filepath.Join(t.TempDir(), "demo.mkv")
	if err := os.WriteFile(tmpFile, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	upRes, err := cli.UploadFile(ctx, tmpFile, "0", "demo.mkv", UploadOptions{})
	if err != nil || !upRes.InstantHit || upRes.FileID != "fu1" {
		t.Fatalf("UploadFile fallback failed: %+v err=%v", upRes, err)
	}
	if openUpCalls.Load() != 1 || cookieUpCalls.Load() != 1 {
		t.Fatalf("unexpected upload calls open=%d cookie=%d", openUpCalls.Load(), cookieUpCalls.Load())
	}

	// GetFile should NOT fallback on ErrNotFound.
	if _, err := cli.GetFile(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
	if openGetCalls.Load() != 1 || cookieGetCalls.Load() != 0 {
		t.Fatalf("expected no fallback on ErrNotFound, open=%d cookie=%d", openGetCalls.Load(), cookieGetCalls.Load())
	}

	// LifeEvents routes directly to cookie fallback.
	if _, err := cli.LifeEvents(ctx, 0, 0, 0); err != nil {
		t.Fatalf("LifeEvents fallback failed: %v", err)
	}
	if lifeCalls.Load() != 1 {
		t.Fatalf("expected 1 life event call, got %d", lifeCalls.Load())
	}
}

func TestNormalizeAndResolveStrategy(t *testing.T) {
	if got, err := NormalizeAuthStrategy("open_first"); err != nil || got != StrategyOpenFirst {
		t.Fatalf("got %q err=%v", got, err)
	}
	if _, err := NormalizeAuthStrategy("open-first"); err == nil {
		t.Fatal("expected error for legacy alias open-first")
	}
	if _, err := NormalizeAuthStrategy("invalid_mode"); err == nil {
		t.Fatal("expected error for invalid strategy")
	}
	if got := ResolveEffectiveStrategy(StrategyAuto, StrategyOpenFirst); got != StrategyOpenFirst {
		t.Fatalf("expected account mode open_first, got %q", got)
	}
	if got := ResolveEffectiveStrategy(StrategyCookie, StrategyOpenFirst); got != StrategyCookie {
		t.Fatalf("expected override cookie, got %q", got)
	}
}

func TestDownloadLinkTransientRetryAndErrorDetail(t *testing.T) {
	ctx := context.Background()
	var transientCalls, permanentCalls, fallbackCalls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app/chrome/downurl":
			n := transientCalls.Add(1)
			if n == 1 {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"data":  map[string]any{"url": "https://cdn.retry/ok"},
			})
		case "/open/ufile/downurl":
			permanentCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state":   false,
				"errno":   99,
				"message": "请重新登录",
			})
		default:
			fallbackCalls.Add(1)
			w.WriteHeader(http.StatusBadGateway)
		}
	}))
	defer srv.Close()

	ep := Endpoints{WebAPI: srv.URL, ProAPI: srv.URL, UplbAPI: srv.URL, QRAPI: srv.URL}
	cookieCli := NewClient("UID=123_A1_1; CID=x; SEID=y", WithEndpoints(ep))
	link, err := cookieCli.DownloadLink(ctx, "pc1", "Player/1")
	if err != nil || link.URL != "https://cdn.retry/ok" || transientCalls.Load() != 2 {
		t.Fatalf("expected transient retry recovery, link=%+v err=%v calls=%d", link, err, transientCalls.Load())
	}

	openCli := NewOpenClient("999", "tok", "", time.Now().Add(time.Hour).Unix(), WithEndpoints(ep))
	if _, err := openCli.DownloadLink(ctx, "pc1", "Player/1"); err == nil || permanentCalls.Load() != 1 {
		t.Fatalf("expected no retry on permanent API error, err=%v calls=%d", err, permanentCalls.Load())
	}

	badEP := Endpoints{WebAPI: srv.URL + "/bad", ProAPI: srv.URL + "/bad", UplbAPI: srv.URL, QRAPI: srv.URL}
	p := NewOpenClient("999", "tok", "", time.Now().Add(time.Hour).Unix(), WithEndpoints(badEP))
	f := NewClient("UID=123_A1_1; CID=x; SEID=y", WithEndpoints(badEP))
	both := NewStrategyClient(StrategyOpenFirst, f, p)
	_, err = both.DownloadLink(ctx, "pc1", "Player/1")
	if err == nil {
		t.Fatal("expected error when both primary and fallback fail")
	}
	msg := err.Error()
	if msg == "" || !containsAll(msg, "primary(open)", "fallback(cookie)") {
		t.Fatalf("expected combined primary+fallback error, got %q", msg)
	}
}

func containsAll(s string, subs ...string) bool {
	for _, sub := range subs {
		found := false
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}
