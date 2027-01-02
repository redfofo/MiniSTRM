package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ministrm/internal/config"
	"ministrm/internal/database"
	"ministrm/internal/emby"
	"ministrm/internal/lifecycle"
	"ministrm/internal/observability"
	"ministrm/internal/pan115"
	"ministrm/internal/playback"
	syncsvc "ministrm/internal/sync"
	"ministrm/internal/upload"
)

func TestEmbyWebhookDeleteAndRefreshURLs(t *testing.T) {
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
		`INSERT INTO accounts(name, client_type, cookie_path, role, temp_folder_path, enabled, auth_mode, created_at, updated_at) VALUES('Main','web','UID=1_A','main','/tmp',1,'cookie',?,?)`,
		now, now,
	)
	strmPath := filepath.Join(tmp, "Movies", "Film.strm")
	nfoPath := filepath.Join(tmp, "Movies", "Film.nfo")
	_ = os.MkdirAll(filepath.Dir(strmPath), 0o755)
	_ = os.WriteFile(strmPath, []byte("http://old-host:3005/redirect?pickcode=pc1&filepath=/Movies/Film.mkv"), 0o644)
	_ = os.WriteFile(nfoPath, []byte("<movie/>"), 0o644)
	_, _ = db.Exec(ctx, `
INSERT INTO media_files(account_id, file_id, parent_id, pick_code, source_name, source_path, remote_path, strm_path, status, fingerprint, last_seen_run, updated_at)
VALUES(1,'f_del','0','pc1','Film.mkv','/Movies/Movies/Film.mkv','/Movies/Movies/Film.mkv',?,'ready','fp1','r1',?)`,
		strmPath, now,
	)
	_, _ = db.Exec(ctx, `INSERT INTO app_settings(key, value, updated_at) VALUES('emby_delete_mode','cloud',?)`, now)
	_, _ = db.Exec(ctx, `INSERT INTO app_settings(key, value, updated_at) VALUES('emby_webhook_secret','topsecret',?)`, now)

	var cloudDeleteCalls atomic.Int32
	mock115 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/rb/delete" {
			cloudDeleteCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer mock115.Close()

	factory := func(ref string) *pan115.Client {
		return pan115.NewClient("UID=1_A", pan115.WithEndpoints(pan115.Endpoints{WebAPI: mock115.URL, ProAPI: mock115.URL}))
	}
	cfg := config.Config{STRMDir: tmp, STRMBaseURL: "http://127.0.0.1:3005", RequestTimeout: 5 * time.Second}
	lc := lifecycle.NewService(cfg, db)
	pb := playback.NewService(cfg, db, factory, nil)
	sy := syncsvc.NewService(cfg, db, lc, factory, nil)
	up := upload.NewService(cfg, db, lc, factory, nil)
	embyCli := emby.NewClient("", "", "/emby_media=/Movies", nil)
	srv, err := NewServer(cfg, db, observability.NewLiveLogBuffer(50), nil, pb, sy, up, pan115.NewQRLoginManager(nil, ""))
	if err != nil {
		t.Fatal(err)
	}
	srv.SetLifecycle(lc)
	srv.SetClientFactory(factory)
	srv.SetEmbyClient(embyCli)

	// 1. Refresh existing STRM URLs to unified short-path format without rescanning 115.
	recRefresh := httptest.NewRecorder()
	srv.ServeHTTP(recRefresh, httptest.NewRequest(http.MethodPost, "/api/strm/refresh-urls", nil))
	if recRefresh.Code != http.StatusOK {
		t.Fatalf("refresh-urls failed: %d %s", recRefresh.Code, recRefresh.Body.String())
	}
	gotContent, _ := os.ReadFile(strmPath)
	if string(gotContent) != "http://127.0.0.1:3005/redirect/p/pc1/Film.mkv" {
		t.Fatalf("unexpected rewritten STRM: %q", string(gotContent))
	}

	// 2. Webhook rejects missing/wrong secret.
	badReq := httptest.NewRequest(http.MethodPost, "/api/webhooks/emby", bytes.NewBufferString(`{"Event":"library.deleted","Item":{"Path":"/emby_media/Movies/Film.strm"}}`))
	recBad := httptest.NewRecorder()
	srv.ServeHTTP(recBad, badReq)
	if recBad.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for missing secret, got %d", recBad.Code)
	}

	// 3. Webhook maps Emby path -> 115 cloud path, deletes 115 file + index, ignores companion .nfo file.
	okBody := `{"Event":"library.deleted","Items":[{"Path":"/emby_media/Movies/Film.strm"},{"Path":"/emby_media/Movies/Film.nfo"}]}`
	okReq := httptest.NewRequest(http.MethodPost, "/api/webhooks/emby", bytes.NewBufferString(okBody))
	okReq.Header.Set("X-MiniSTRM-Webhook-Secret", "topsecret")
	recOK := httptest.NewRecorder()
	srv.ServeHTTP(recOK, okReq)
	if recOK.Code != http.StatusOK {
		t.Fatalf("webhook failed: %d %s", recOK.Code, recOK.Body.String())
	}
	if cloudDeleteCalls.Load() != 1 {
		t.Fatalf("expected 1 cloud delete call, got %d", cloudDeleteCalls.Load())
	}
	if _, err := os.Stat(strmPath); !os.IsNotExist(err) {
		t.Fatalf("expected .strm deleted, err=%v", err)
	}
	if _, err := os.Stat(nfoPath); err != nil {
		t.Fatalf("companion .nfo should be preserved, err=%v", err)
	}

	// 4. Cache status & clear endpoints work.
	recStatus := httptest.NewRecorder()
	srv.ServeHTTP(recStatus, httptest.NewRequest(http.MethodGet, "/api/cache/status", nil))
	if recStatus.Code != http.StatusOK {
		t.Fatalf("cache/status failed: %d", recStatus.Code)
	}
	recClear := httptest.NewRecorder()
	srv.ServeHTTP(recClear, httptest.NewRequest(http.MethodPost, "/api/cache/clear", nil))
	if recClear.Code != http.StatusOK {
		t.Fatalf("cache/clear failed: %d", recClear.Code)
	}
}

func TestEmbyWebhookDeleteSeriesFolderAndSingleEpisode(t *testing.T) {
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
		`INSERT INTO accounts(name, client_type, cookie_path, role, temp_folder_path, enabled, auth_mode, created_at, updated_at) VALUES('Main','web','UID=1_A','main','/tmp',1,'cookie',?,?)`,
		now, now,
	)
	_, _ = db.Exec(ctx, `INSERT INTO app_settings(key, value, updated_at) VALUES('emby_delete_mode','cloud',?)`, now)

	// Index two episodes under a Series folder.
	ep1STRM := filepath.Join(tmp, "国漫", "测试剧 (2026) {tmdb-1}", "Season 1", "测试剧.S01E01.strm")
	ep2STRM := filepath.Join(tmp, "国漫", "测试剧 (2026) {tmdb-1}", "Season 1", "测试剧.S01E02.strm")
	_ = os.MkdirAll(filepath.Dir(ep1STRM), 0o755)
	_ = os.WriteFile(ep1STRM, []byte("u1"), 0o644)
	_ = os.WriteFile(ep2STRM, []byte("u2"), 0o644)
	_, _ = db.Exec(ctx, `
INSERT INTO media_files(account_id, file_id, parent_id, pick_code, source_name, source_path, remote_path, strm_path, status, fingerprint, last_seen_run, updated_at)
VALUES
(1,'f_ep1','cid_s1','pc1','测试剧.S01E01.mkv','/qplay/媒体库/国漫/测试剧 (2026) {tmdb-1}/Season 1/测试剧.S01E01.mkv','/qplay/媒体库/国漫/测试剧 (2026) {tmdb-1}/Season 1/测试剧.S01E01.mkv',?,'ready','fp1','r1',?),
(1,'f_ep2','cid_s1','pc2','测试剧.S01E02.mkv','/qplay/媒体库/国漫/测试剧 (2026) {tmdb-1}/Season 1/测试剧.S01E02.mkv','/qplay/媒体库/国漫/测试剧 (2026) {tmdb-1}/Season 1/测试剧.S01E02.mkv',?,'ready','fp2','r1',?)`,
		ep1STRM, now, ep2STRM, now,
	)

	var mu sync.Mutex
	var deletedIDs []string
	mock115 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/files":
			cid := r.URL.Query().Get("cid")
			switch cid {
			case "0":
				_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "count": 1, "data": []any{
					map[string]any{"cid": "cid_qplay", "pid": "0", "n": "qplay", "fc": 0},
				}})
			case "cid_qplay":
				_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "count": 1, "data": []any{
					map[string]any{"cid": "cid_lib", "pid": "cid_qplay", "n": "媒体库", "fc": 0},
				}})
			case "cid_lib":
				_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "count": 1, "data": []any{
					map[string]any{"cid": "cid_guoman", "pid": "cid_lib", "n": "国漫", "fc": 0},
				}})
			case "cid_guoman":
				_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "count": 1, "data": []any{
					map[string]any{"cid": "cid_series", "pid": "cid_guoman", "n": "测试剧 (2026) {tmdb-1}", "fc": 0},
				}})
			case "cid_series":
				_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "count": 1, "data": []any{
					map[string]any{"cid": "cid_s1", "pid": "cid_series", "n": "Season 1", "fc": 0},
				}})
			case "cid_s1":
				_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "count": 2, "data": []any{
					map[string]any{"fid": "f_ep1", "pid": "cid_s1", "n": "测试剧.S01E01.mkv", "fc": 1, "s": 10},
					map[string]any{"fid": "f_ep2", "pid": "cid_s1", "n": "测试剧.S01E02.mkv", "fc": 1, "s": 10},
				}})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "count": 0, "data": []any{}})
			}
		case "/rb/delete":
			_ = r.ParseForm()
			mu.Lock()
			deletedIDs = append(deletedIDs, r.FormValue("fid[0]"))
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mock115.Close()

	factory := func(ref string) *pan115.Client {
		return pan115.NewClient("UID=1_A", pan115.WithEndpoints(pan115.Endpoints{WebAPI: mock115.URL, ProAPI: mock115.URL}))
	}
	cfg := config.Config{STRMDir: tmp, STRMBaseURL: "http://127.0.0.1:3005", RequestTimeout: 5 * time.Second}
	lc := lifecycle.NewService(cfg, db)
	pb := playback.NewService(cfg, db, factory, nil)
	sy := syncsvc.NewService(cfg, db, lc, factory, nil)
	up := upload.NewService(cfg, db, lc, factory, nil)
	embyCli := emby.NewClient("", "", "/media=/qplay/媒体库", nil)
	srv, err := NewServer(cfg, db, observability.NewLiveLogBuffer(50), nil, pb, sy, up, pan115.NewQRLoginManager(nil, ""))
	if err != nil {
		t.Fatal(err)
	}
	srv.SetLifecycle(lc)
	srv.SetClientFactory(factory)
	srv.SetEmbyClient(embyCli)

	// 1. Refuse deleting protected mapping root.
	rootBody := `{"Event":"deep.delete","Item":{"Type":"Folder","IsFolder":true,"Path":"/media"}}`
	recRoot := httptest.NewRecorder()
	srv.ServeHTTP(recRoot, httptest.NewRequest(http.MethodPost, "/api/webhooks/emby", bytes.NewBufferString(rootBody)))
	if recRoot.Code != http.StatusOK || len(deletedIDs) != 0 {
		t.Fatalf("expected protected root skipped, code=%d deleted=%v body=%s", recRoot.Code, deletedIDs, recRoot.Body.String())
	}

	// 2. Single-episode extensionless folder path -> deletes ONLY that single episode file (f_ep1).
	epBody := `{"Event":"deep.delete","Item":{"Type":"Episode","IsFolder":false,"Path":"/media/国漫/测试剧 (2026) {tmdb-1}/Season 1/测试剧.S01E01"}}`
	recEP := httptest.NewRecorder()
	srv.ServeHTTP(recEP, httptest.NewRequest(http.MethodPost, "/api/webhooks/emby", bytes.NewBufferString(epBody)))
	if recEP.Code != http.StatusOK {
		t.Fatalf("single episode webhook failed: %d %s", recEP.Code, recEP.Body.String())
	}
	if len(deletedIDs) != 1 || deletedIDs[0] != "f_ep1" {
		t.Fatalf("expected only f_ep1 deleted, got %v", deletedIDs)
	}
	if _, err := os.Stat(ep1STRM); !os.IsNotExist(err) {
		t.Fatalf("expected ep1 STRM removed, err=%v", err)
	}
	if _, err := os.Stat(ep2STRM); err != nil {
		t.Fatalf("expected ep2 STRM preserved, err=%v", err)
	}

	// 3. Whole Series folder deletion -> deletes the entire 115 folder (cid_series) and remaining indexed files.
	seriesBody := `{"Event":"deep.delete","Item":{"Type":"Series","IsFolder":true,"Path":"/media/国漫/测试剧 (2026) {tmdb-1}"}}`
	recSeries := httptest.NewRecorder()
	srv.ServeHTTP(recSeries, httptest.NewRequest(http.MethodPost, "/api/webhooks/emby", bytes.NewBufferString(seriesBody)))
	if recSeries.Code != http.StatusOK {
		t.Fatalf("series folder webhook failed: %d %s", recSeries.Code, recSeries.Body.String())
	}
	if len(deletedIDs) != 2 || deletedIDs[1] != "cid_series" {
		t.Fatalf("expected cid_series deleted, got %v", deletedIDs)
	}
	if _, err := os.Stat(ep2STRM); !os.IsNotExist(err) {
		t.Fatalf("expected ep2 STRM removed after series deletion, err=%v", err)
	}
	var remaining int
	_ = db.QueryRow(ctx, `SELECT count(*) FROM media_files`).Scan(&remaining)
	if remaining != 0 {
		t.Fatalf("expected 0 remaining media_files, got %d", remaining)
	}
}

func TestEmbyPlaybackInfoPreservesPlaySessionAndUserID(t *testing.T) {
	embyMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"PlaySessionId": "ps-abc-123",
			"MediaSources": []any{
				map[string]any{
					"Id":   "ms1",
					"Path": "http://10.0.0.10:3005/redirect/p/pc_demo/Movie.mkv",
				},
			},
		})
	}))
	defer embyMock.Close()

	tmp := t.TempDir()
	db, err := database.Open(filepath.Join(tmp, "ministrm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Initialize(context.Background()); err != nil {
		t.Fatal(err)
	}

	cfg := config.Config{STRMDir: tmp, EmbyUpstream: embyMock.URL, RequestTimeout: 5 * time.Second}
	pb := playback.NewService(cfg, db, nil, nil)
	sy := syncsvc.NewService(cfg, db, nil, nil, nil)
	up := upload.NewService(cfg, db, nil, nil, nil)
	srv, err := NewServer(cfg, db, observability.NewLiveLogBuffer(10), nil, pb, sy, up, pan115.NewQRLoginManager(nil, ""))
	if err != nil {
		t.Fatal(err)
	}
	srv.SetEmbyClient(emby.NewClient(embyMock.URL, "", "", nil))

	req := httptest.NewRequest(http.MethodPost, "/emby/Items/101/PlaybackInfo?UserId=user-999", bytes.NewBufferString(`{}`))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PlaybackInfo failed: %d %s", rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode PlaybackInfo: %v", err)
	}
	sources, _ := out["MediaSources"].([]any)
	ms, _ := sources[0].(map[string]any)
	directURL, _ := ms["DirectStreamUrl"].(string)
	if !strings.Contains(directURL, "/redirect/p/pc_demo/Movie.mkv?") ||
		!strings.Contains(directURL, "ItemId=101") ||
		!strings.Contains(directURL, "PlaySessionId=ps-abc-123") ||
		!strings.Contains(directURL, "UserId=user-999") {
		t.Fatalf("expected PlaySessionId and UserId preserved in DirectStreamUrl, got %q", directURL)
	}
}

func TestRequestWantsRefreshIgnoresRange(t *testing.T) {
	rangeReq := httptest.NewRequest(http.MethodGet, "/redirect/p/pc/Movie.mp4", nil)
	rangeReq.Header.Set("Range", "bytes=1048576-")
	if requestWantsRefresh(rangeReq) {
		t.Fatalf("expected Range bytes>0 not to force direct-link refresh")
	}
	headerReq := httptest.NewRequest(http.MethodGet, "/redirect/p/pc/Movie.mp4", nil)
	headerReq.Header.Set("X-MiniSTRM-Refresh", "1")
	if !requestWantsRefresh(headerReq) {
		t.Fatalf("expected X-MiniSTRM-Refresh=1 to force refresh")
	}
	noCacheReq := httptest.NewRequest(http.MethodGet, "/redirect/p/pc/Movie.mp4", nil)
	noCacheReq.Header.Set("Cache-Control", "no-cache")
	if !requestWantsRefresh(noCacheReq) {
		t.Fatalf("expected Cache-Control: no-cache to force refresh")
	}
}
