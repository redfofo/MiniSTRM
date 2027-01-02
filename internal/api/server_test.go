package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ministrm/internal/auth"
	"ministrm/internal/config"
	"ministrm/internal/database"
	"ministrm/internal/emby"
	"ministrm/internal/lifecycle"
	"ministrm/internal/observability"
	"ministrm/internal/pan115"
	"ministrm/internal/playback"
	"ministrm/internal/proxy"
	syncsvc "ministrm/internal/sync"
	"ministrm/internal/upload"
)

func TestRedirectAndProxyRecoveryFlow(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	db, err := database.Open(filepath.Join(tmp, "ministrm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	now := database.UTCNow()
	_, _ = db.Exec(ctx,
		`INSERT INTO accounts(name, client_type, cookie_path, role, enabled, created_at, updated_at) VALUES('Main','web','UID=1_A_1','main',1,?,?)`,
		now, now,
	)
	_, _ = db.Exec(ctx,
		`INSERT INTO media_files(account_id, file_id, parent_id, pick_code, source_name, source_path, remote_path, size, sha1, fingerprint, last_seen_run, updated_at)
         VALUES(1, 'f1', '10', 'pc1', 'Film.mkv', '/Movies/Film.mkv', '/Movies/Film.mkv', 100, 'SHA1', 'fp1', 'r1', ?)`,
		now,
	)

	var cdnHits atomic.Int32
	cdnSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit := cdnHits.Add(1)
		if hit == 1 {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if r.Header.Get("Range") != "bytes=2-5" {
			t.Errorf("expected Range header forwarded, got %q", r.Header.Get("Range"))
		}
		w.Header().Set("Content-Type", "video/x-matroska")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = io.WriteString(w, "2345")
	}))
	defer cdnSrv.Close()

	var mode atomic.Value
	mode.Store("redirect")
	panSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/app/chrome/downurl" {
			headers := map[string]any{"User-Agent": r.Header.Get("User-Agent")}
			if mode.Load() == "proxy" {
				headers["X-CDN-Auth"] = "required"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"data":  map[string]any{"url": cdnSrv.URL + "/stream", "headers": headers},
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer panSrv.Close()

	cfg := config.Config{DirectLinkCacheTTL: time.Minute, DirectLinkCacheMaxSize: 32, RequestTimeout: 5 * time.Second}
	factory := func(c string) *pan115.Client {
		return pan115.NewClient(c, pan115.WithEndpoints(pan115.Endpoints{WebAPI: panSrv.URL, ProAPI: panSrv.URL}))
	}
	lc := lifecycle.NewService(cfg, db)
	pb := playback.NewService(cfg, db, factory, nil)
	sy := syncsvc.NewService(cfg, db, lc, factory, nil)
	up := upload.NewService(cfg, db, lc, factory, nil)
	logs := observability.NewLiveLogBuffer(100)
	srv, err := NewServer(cfg, db, logs, observability.NewLogger(io.Discard, logs, slog.LevelInfo), pb, sy, up, pan115.NewQRLoginManager(nil, panSrv.URL))
	if err != nil {
		t.Fatal(err)
	}

	// 1. Direct 302 redirect when CDN requires only matching User-Agent
	req := httptest.NewRequest(http.MethodGet, "/redirect/p/pc1/Film.mkv", nil)
	req.Header.Set("User-Agent", "Infuse/8")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != cdnSrv.URL+"/stream" {
		t.Fatalf("expected 302 to CDN, got status=%d loc=%q", rec.Code, rec.Header().Get("Location"))
	}
	entries := logs.After(0)
	if len(entries) == 0 || !strings.Contains(entries[len(entries)-1].Message, "file=Film.mkv") {
		t.Fatalf("expected 302 log with file=Film.mkv, got %+v", entries)
	}
	lastSeq := entries[len(entries)-1].ID

	// 1b. Redirect without filename segment falls back to media_files.source_name in log
	reqNoName := httptest.NewRequest(http.MethodGet, "/redirect/p/pc1", nil)
	reqNoName.Header.Set("User-Agent", "Infuse/8")
	recNoName := httptest.NewRecorder()
	srv.ServeHTTP(recNoName, reqNoName)
	if recNoName.Code != http.StatusFound {
		t.Fatalf("expected 302 without filename segment, got status=%d", recNoName.Code)
	}
	entriesNoName := logs.After(lastSeq)
	if len(entriesNoName) == 0 || !strings.Contains(entriesNoName[len(entriesNoName)-1].Message, "file=Film.mkv") {
		t.Fatalf("expected 302 log fallback with file=Film.mkv, got %+v", entriesNoName)
	}

	// An Emby-origin fetch can get the exact same 302 as a proxy client.
	embySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/emby/Sessions":
			io.WriteString(w, `[{"Id":"login","DeviceId":"device-private","UserId":"u1",
				"RemoteEndPoint":"192.0.2.1:1234","PlayState":{"PlayMethod":"DirectPlay","PlaySessionId":"ps-private"},
				"NowPlayingItem":{"Id":"42","Path":"/死神.S01E09.strm","MediaSources":[{"Path":"http://example.com/redirect/p/pc1/Film.mkv"}]}}]`)
		case "/Items":
			io.WriteString(w, `{"Items":[{"Path":"http://example.com/redirect/p/pc1/Film.mkv"}]}`)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer embySrv.Close()
	srv.SetEmbyClient(emby.NewClient(embySrv.URL, "key", "", nil))
	srv.cfg.EmbyAPIKey = "key"
	if err := srv.applyEmbyUpstream(embySrv.URL); err != nil {
		t.Fatal(err)
	}
	gateway, err := proxy.NewEmbyGateway(embySrv.URL, "", srv, nil)
	if err != nil {
		t.Fatal(err)
	}
	checkActivity := func(want string) {
		t.Helper()
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/activity", nil))
		var activity struct{ Sessions []emby.ActiveSession }
		if err := json.Unmarshal(rec.Body.Bytes(), &activity); err != nil || len(activity.Sessions) != 1 ||
			!activity.Sessions[0].IsSTRM || activity.Sessions[0].TransferMode != want || strings.Contains(rec.Body.String(), "-private") {
			t.Fatalf("want STRM mode %s without private session identifiers, got %s", want, rec.Body.String())
		}
	}
	const directURL = "/redirect/p/pc1/Film.mkv?ItemId=42&UserId=u1&PlaySessionId=ps-private"
	// During startup grace period, an unmatched STRM session reports pending.
	checkActivity("pending")
	// Advance past startup grace period to test deterministic direct_origin detection.
	srv.transfers.mu.Lock()
	srv.transfers.startedAt = time.Now().Add(-time.Minute)
	srv.transfers.mu.Unlock()
	for _, tc := range []struct {
		handler           http.Handler
		method, url, want string
	}{
		{srv, "GET", directURL, "direct_origin"},
		{gateway, "HEAD", directURL, "direct_origin"},
		{gateway, "GET", "/Videos/42/stream?UserId=u1", "cdn_redirect"},
		{gateway, "GET", directURL, "cdn_redirect"},
	} {
		res := httptest.NewRecorder()
		tc.handler.ServeHTTP(res, httptest.NewRequest(tc.method, tc.url, nil))
		if res.Code != http.StatusFound {
			t.Fatalf("%s %s: status %d", tc.method, tc.url, res.Code)
		}
		checkActivity(tc.want)
		if tc.want == "cdn_redirect" {
			gateway.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/Sessions/Playing/Stopped?UserId=u1",
				strings.NewReader(`{"PlaySessionId":"ps-private","ItemId":"42"}`)))
			checkActivity("direct_origin")
		}
	}

	// Progress heartbeat arriving via proxy without prior stream GET marks session as proxy_only.
	gateway.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/Sessions/Playing/Progress?UserId=u1",
		strings.NewReader(`{"PlaySessionId":"ps-private","ItemId":"42"}`)))
	checkActivity("proxy_only")

	// 2. Proxy mode with extra CDN header: explicit refresh forces re-resolve; first hit returns 403 -> automatic refresh -> 206 partial content
	mode.Store("proxy")
	req2 := httptest.NewRequest(http.MethodGet, directURL+"&refresh=1", nil)
	req2.Header.Set("User-Agent", "Infuse/8")
	req2.Header.Set("Range", "bytes=2-5")
	rec2 := httptest.NewRecorder()
	gateway.ServeHTTP(rec2, req2)
	checkActivity("ministrm_proxy")
	if rec2.Code != http.StatusPartialContent || rec2.Body.String() != "2345" {
		t.Fatalf("expected recovered 206 '2345', got status=%d body=%q", rec2.Code, rec2.Body.String())
	}
	if cdnHits.Load() != 2 {
		t.Fatalf("expected 2 CDN hits (403 -> retry 206), got %d", cdnHits.Load())
	}
}

func TestControlPlaneAuthProtection(t *testing.T) {
	ctx := context.Background()
	db, err := database.Open(filepath.Join(t.TempDir(), "ministrm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	authMgr := auth.NewManager(db)
	pw, err := authMgr.Initialize(ctx)
	if err != nil {
		t.Fatal(err)
	}

	cfg := config.Config{RequestTimeout: 5 * time.Second}
	lc := lifecycle.NewService(cfg, db)
	pb := playback.NewService(cfg, db, nil, nil)
	sy := syncsvc.NewService(cfg, db, lc, nil, nil)
	up := upload.NewService(cfg, db, lc, nil, nil)
	srv, err := NewServer(cfg, db, observability.NewLiveLogBuffer(50), nil, pb, sy, up, pan115.NewQRLoginManager(nil, ""))
	if err != nil {
		t.Fatal(err)
	}
	srv.SetAuth(authMgr)

	// Unauthenticated /api/accounts must return 401
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/accounts", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 before login, got %d", rec.Code)
	}

	// Health check stays public
	recHealth := httptest.NewRecorder()
	srv.ServeHTTP(recHealth, httptest.NewRequest(http.MethodGet, "/api/health", nil))
	if recHealth.Code != http.StatusOK {
		t.Fatalf("expected 200 on /api/health, got %d", recHealth.Code)
	}

	// Login -> obtain session cookie
	loginBody, _ := json.Marshal(map[string]string{"username": "admin", "password": pw})
	reqLogin := httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewReader(loginBody))
	reqLogin.RemoteAddr = "127.0.0.1:1234"
	recLogin := httptest.NewRecorder()
	srv.ServeHTTP(recLogin, reqLogin)
	if recLogin.Code != http.StatusOK {
		t.Fatalf("login failed: %d %s", recLogin.Code, recLogin.Body.String())
	}
	cookies := recLogin.Result().Cookies()
	if len(cookies) == 0 || cookies[0].Name != auth.SessionCookieName {
		t.Fatalf("expected session cookie, got %+v", cookies)
	}

	// Authenticated /api/accounts succeeds
	reqAcc := httptest.NewRequest(http.MethodGet, "/api/accounts", nil)
	reqAcc.AddCookie(cookies[0])
	recAcc := httptest.NewRecorder()
	srv.ServeHTTP(recAcc, reqAcc)
	if recAcc.Code != http.StatusOK {
		t.Fatalf("expected 200 after login, got %d %s", recAcc.Code, recAcc.Body.String())
	}

	// Logout invalidates cookie
	reqOut := httptest.NewRequest(http.MethodPost, "/api/auth/logout", nil)
	reqOut.AddCookie(cookies[0])
	recOut := httptest.NewRecorder()
	srv.ServeHTTP(recOut, reqOut)

	reqAfter := httptest.NewRequest(http.MethodGet, "/api/accounts", nil)
	reqAfter.AddCookie(cookies[0])
	recAfter := httptest.NewRecorder()
	srv.ServeHTTP(recAfter, reqAfter)
	if recAfter.Code != http.StatusUnauthorized || !strings.Contains(recAfter.Body.String(), "请先登录") {
		t.Fatalf("expected 401 after logout, got %d %s", recAfter.Code, recAfter.Body.String())
	}
}

func TestInitialPasswordHintLifecycle(t *testing.T) {
	ctx := context.Background()
	configDir := t.TempDir()
	db, err := database.Open(filepath.Join(configDir, "ministrm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	authMgr := auth.NewManager(db)
	pw, err := authMgr.Initialize(ctx)
	if err != nil {
		t.Fatal(err)
	}

	cfg := config.Config{ConfigDir: configDir, RequestTimeout: 5 * time.Second}
	lc := lifecycle.NewService(cfg, db)
	pb := playback.NewService(cfg, db, nil, nil)
	sy := syncsvc.NewService(cfg, db, lc, nil, nil)
	up := upload.NewService(cfg, db, lc, nil, nil)
	srv, err := NewServer(cfg, db, observability.NewLiveLogBuffer(50), nil, pb, sy, up, pan115.NewQRLoginManager(nil, ""))
	if err != nil {
		t.Fatal(err)
	}
	srv.SetAuth(authMgr)

	getStatus := func(cookie *http.Cookie) auth.Status {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/auth/status", nil)
		if cookie != nil {
			req.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status failed: %d %s", rec.Code, rec.Body.String())
		}
		var st auth.Status
		if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
			t.Fatal(err)
		}
		return st
	}

	// No file on disk -> no hint.
	if st := getStatus(nil); st.InitialPasswordHint || st.MustChange {
		t.Fatalf("expected no hint without file, got %+v", st)
	}

	// File exists + must_change=1 + unauthenticated -> show hint.
	if _, err := auth.WriteInitialPassword(configDir, pw); err != nil {
		t.Fatal(err)
	}
	if st := getStatus(nil); !st.InitialPasswordHint || st.Authenticated || st.MustChange {
		t.Fatalf("expected initial_password_hint=true unauthenticated, got %+v", st)
	}

	// Login -> authenticated status shows must_change=true and hides initial_password_hint.
	loginBody, _ := json.Marshal(map[string]string{"username": "admin", "password": pw})
	reqLogin := httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewReader(loginBody))
	reqLogin.RemoteAddr = "127.0.0.1:1234"
	recLogin := httptest.NewRecorder()
	srv.ServeHTTP(recLogin, reqLogin)
	if recLogin.Code != http.StatusOK {
		t.Fatalf("login failed: %d %s", recLogin.Code, recLogin.Body.String())
	}
	cookie := recLogin.Result().Cookies()[0]
	if st := getStatus(cookie); !st.Authenticated || !st.MustChange || st.InitialPasswordHint {
		t.Fatalf("unexpected authenticated status: %+v", st)
	}

	// Change password -> removes initial password file and permanently hides hint.
	pwBody, _ := json.Marshal(map[string]string{"current_password": pw, "new_password": "new-strong-password-123"})
	reqPW := httptest.NewRequest(http.MethodPost, "/api/auth/password", bytes.NewReader(pwBody))
	reqPW.AddCookie(cookie)
	recPW := httptest.NewRecorder()
	srv.ServeHTTP(recPW, reqPW)
	if recPW.Code != http.StatusOK {
		t.Fatalf("change password failed: %d %s", recPW.Code, recPW.Body.String())
	}
	if auth.HasInitialPasswordFile(configDir) {
		t.Fatal("expected initial_admin_password file removed after password change")
	}
	if st := getStatus(nil); st.InitialPasswordHint || st.MustChange {
		t.Fatalf("expected no hint after password change, got %+v", st)
	}

	// Even if a stale file reappears, must_change=0 prevents showing the hint.
	if _, err := auth.WriteInitialPassword(configDir, "stale"); err != nil {
		t.Fatal(err)
	}
	if st := getStatus(nil); st.InitialPasswordHint {
		t.Fatalf("expected no hint when must_change=0 even if file exists, got %+v", st)
	}
}
