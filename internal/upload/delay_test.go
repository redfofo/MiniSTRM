package upload

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ministrm/internal/config"
	"ministrm/internal/database"
	"ministrm/internal/lifecycle"
	"ministrm/internal/pan115"
)

func setupDelayTestEnv(t *testing.T) (context.Context, *database.DB, *lifecycle.Service, string, string, config.Config) {
	t.Helper()
	ctx := context.Background()
	tmp := t.TempDir()
	watchDir := filepath.Join(tmp, "watch")
	strmDir := filepath.Join(tmp, "strm")
	if err := os.MkdirAll(filepath.Join(watchDir, "Movies"), 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := database.Open(filepath.Join(tmp, "ministrm.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	now := database.UTCNow()
	if _, err := db.Exec(ctx,
		`INSERT INTO accounts(name, client_type, cookie_path, role, enabled, created_at, updated_at) VALUES('Main','web','UID=1_A_1','main',1,?,?)`,
		now, now,
	); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{
		STRMDir:              strmDir,
		STRMBaseURL:          "http://127.0.0.1:8090",
		UploadChunkSize:      1024 * 1024,
		UploadStableDuration: 50 * time.Millisecond,
	}
	lc := lifecycle.NewService(cfg, db)
	return ctx, db, lc, watchDir, strmDir, cfg
}

func TestDelayUploadLocalSTRMThenRapidHitReplacesURL(t *testing.T) {
	ctx, db, lc, watchDir, strmDir, cfg := setupDelayTestEnv(t)
	videoFile := filepath.Join(watchDir, "Movies", "DelayDemo.mkv")
	if err := os.WriteFile(videoFile, []byte("payload-larger-than-test-threshold"), 0o644); err != nil {
		t.Fatal(err)
	}

	var initCalls atomic.Int32
	var ossCalls atomic.Int32
	var hitRapid atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/files":
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "count": 0, "data": []any{}})
		case "/files/add":
			_ = r.ParseForm()
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "cid": "cid_" + r.FormValue("cname")})
		case "/4.0/initupload.php":
			initCalls.Add(1)
			if hitRapid.Load() {
				_ = json.NewEncoder(w).Encode(map[string]any{"status": 2, "fileid": "f_delay_1", "pickcode": "pc_delay_1"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"status": 1, "bucket": "b", "object": "o"})
		case "/3.0/getuploadinfo.php", "/3.0/gettoken.php":
			ossCalls.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	svc := NewService(cfg, db, lc, func(cookie string) *pan115.Client {
		return pan115.NewClient(cookie, pan115.WithEndpoints(pan115.Endpoints{WebAPI: srv.URL, UplbAPI: srv.URL}))
	}, nil)
	svc.delayMinBytes = 4 // keep test fast without writing >10MB

	rule := config.WatchRule{
		Name:                 "延迟测试",
		LocalDir:             watchDir,
		TargetType:           "115",
		RemotePath:           "/CloudMedia",
		STRMDir:              strmDir,
		GenerateSTRM:         true,
		DeleteLocal:          true,
		IncludeExts:          config.DefaultVideoExts,
		DelayUploadEnabled:   true,
		DelayIntervalMinutes: 15,
		DelayMaxChecks:       3,
		DelayFallbackPolicy:  "upload",
	}

	// 1st check misses rapid -> pending, local-path STRM created, local file kept, no OSS upload.
	if _, err := svc.ProcessFile(ctx, rule, videoFile); err != nil {
		t.Fatalf("first ProcessFile: %v", err)
	}
	if ossCalls.Load() != 0 {
		t.Fatalf("expected 0 OSS calls on rapid miss, got %d", ossCalls.Load())
	}
	if _, err := os.Stat(videoFile); err != nil {
		t.Fatalf("expected local file preserved while waiting: %v", err)
	}
	expectedSTRM := filepath.Join(strmDir, "Movies", "DelayDemo.strm")
	data, err := os.ReadFile(expectedSTRM)
	if err != nil {
		t.Fatalf("expected local placeholder STRM at %s: %v", expectedSTRM, err)
	}
	if string(data) != videoFile {
		t.Fatalf("expected placeholder STRM content %q, got %q", videoFile, string(data))
	}
	jobs, err := svc.ListJobs(ctx, 10)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("ListJobs: %v len=%d", err, len(jobs))
	}
	if jobs[0].State != "pending" || jobs[0].RapidChecks != 1 || jobs[0].DelayMaxChecks != 3 || jobs[0].SHA1 == "" || jobs[0].NextCheckAt == "" || jobs[0].LocalSTRMPath != expectedSTRM {
		t.Fatalf("unexpected pending job state: %+v", jobs[0])
	}

	// Calling before next_check_at must return ErrDelayWaiting without hitting 115 again.
	if _, err := svc.ProcessFile(ctx, rule, videoFile); !errors.Is(err, ErrDelayWaiting) {
		t.Fatalf("expected ErrDelayWaiting, got %v", err)
	}
	if initCalls.Load() != 1 {
		t.Fatalf("expected initCalls to stay 1 while waiting, got %d", initCalls.Load())
	}

	// Move next_check_at to past and make 115 rapid-hit.
	past := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339)
	if _, err := db.Exec(ctx, `UPDATE upload_jobs SET next_check_at=? WHERE id=?`, past, jobs[0].ID); err != nil {
		t.Fatal(err)
	}
	hitRapid.Store(true)

	res, err := svc.ProcessFile(ctx, rule, videoFile)
	if err != nil {
		t.Fatalf("second ProcessFile rapid hit: %v", err)
	}
	if !res.InstantHit || res.PickCode != "pc_delay_1" {
		t.Fatalf("expected rapid hit result, got %+v", res)
	}
	// STRM must now be replaced with 115 HTTP pickcode URL.
	data, err = os.ReadFile(expectedSTRM)
	if err != nil {
		t.Fatalf("read replaced STRM: %v", err)
	}
	wantURL := "http://127.0.0.1:8090/redirect/p/pc_delay_1/DelayDemo.mkv"
	if string(data) != wantURL {
		t.Fatalf("expected replaced STRM %q, got %q", wantURL, string(data))
	}
	// Local file deleted after successful replacement.
	if _, err := os.Stat(videoFile); !os.IsNotExist(err) {
		t.Fatalf("expected local file deleted after completion, got err=%v", err)
	}
	jobs, _ = svc.ListJobs(ctx, 10)
	if jobs[0].State != "completed" || jobs[0].UploadMode != "rapid" || jobs[0].RapidChecks != 2 || jobs[0].NextCheckAt != "" || jobs[0].LocalSTRMPath != "" {
		t.Fatalf("unexpected completed job: %+v", jobs[0])
	}
}

func TestDelayUploadFallbackUploadReplacesLocalSTRM(t *testing.T) {
	ctx, db, lc, watchDir, strmDir, cfg := setupDelayTestEnv(t)
	videoFile := filepath.Join(watchDir, "Movies", "Fallback.mkv")
	if err := os.WriteFile(videoFile, []byte("fallback-video-payload"), 0o644); err != nil {
		t.Fatal(err)
	}

	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/files":
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "count": 0, "data": []any{}})
		case "/files/add":
			_ = r.ParseForm()
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "cid": "cid_" + r.FormValue("cname")})
		case "/4.0/initupload.php":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": 1, "bucket": "bkt", "object": "obj/fallback.mkv",
				"callback": map[string]any{"callback": "cb", "callback_var": "cv"},
			})
		case "/3.0/getuploadinfo.php":
			_ = json.NewEncoder(w).Encode(map[string]any{"endpoint": srvURL, "gettokenurl": srvURL + "/3.0/gettoken.php"})
		case "/3.0/gettoken.php":
			_ = json.NewEncoder(w).Encode(map[string]any{"AccessKeyId": "ak", "AccessKeySecret": "sk", "SecurityToken": "tok"})
		case "/bkt/obj/fallback.mkv":
			if r.Method == http.MethodPost && strings.Contains(r.URL.RawQuery, "uploads") {
				_, _ = io.WriteString(w, `<InitiateMultipartUploadResult><UploadId>up123</UploadId></InitiateMultipartUploadResult>`)
				return
			}
			if r.Method == http.MethodPut {
				_, _ = io.Copy(io.Discard, r.Body)
				w.Header().Set("ETag", `"etag1"`)
				w.WriteHeader(http.StatusOK)
				return
			}
			if r.Method == http.MethodPost {
				_, _ = io.Copy(io.Discard, r.Body)
				_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"file_id": "f_fb_1", "pick_code": "pc_fb_1"}})
				return
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	svc := NewService(cfg, db, lc, func(cookie string) *pan115.Client {
		return pan115.NewClient(cookie, pan115.WithEndpoints(pan115.Endpoints{WebAPI: srv.URL, UplbAPI: srv.URL}))
	}, nil)
	svc.delayMinBytes = 4

	rule := config.WatchRule{
		Name:                 "兜底上传",
		LocalDir:             watchDir,
		TargetType:           "115",
		RemotePath:           "/CloudMedia",
		STRMDir:              strmDir,
		GenerateSTRM:         true,
		IncludeExts:          config.DefaultVideoExts,
		DelayUploadEnabled:   true,
		DelayIntervalMinutes: 15,
		DelayMaxChecks:       2,
		DelayFallbackPolicy:  "upload",
	}

	// Check 1 misses -> pending + local STRM.
	if _, err := svc.ProcessFile(ctx, rule, videoFile); err != nil {
		t.Fatalf("check 1: %v", err)
	}
	strmPath := filepath.Join(strmDir, "Movies", "Fallback.strm")
	if b, _ := os.ReadFile(strmPath); string(b) != videoFile {
		t.Fatalf("expected local STRM after check 1, got %q", string(b))
	}

	// Check 2 misses -> hits maxChecks=2 -> fallback OSS upload replaces STRM.
	past := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339)
	_, _ = db.Exec(ctx, `UPDATE upload_jobs SET next_check_at=?`, past)

	res, err := svc.ProcessFile(ctx, rule, videoFile)
	if err != nil {
		t.Fatalf("check 2 fallback upload: %v", err)
	}
	if res.InstantHit || res.PickCode != "pc_fb_1" {
		t.Fatalf("unexpected fallback result: %+v", res)
	}
	b, err := os.ReadFile(strmPath)
	if err != nil {
		t.Fatal(err)
	}
	wantURL := "http://127.0.0.1:8090/redirect/p/pc_fb_1/Fallback.mkv"
	if string(b) != wantURL {
		t.Fatalf("expected replaced STRM %q, got %q", wantURL, string(b))
	}
	jobs, _ := svc.ListJobs(ctx, 10)
	if jobs[0].State != "completed" || jobs[0].UploadMode != "upload" {
		t.Fatalf("expected completed/upload, got %+v", jobs[0])
	}
}

func TestDelayUploadFallbackFailAndSkipAndSmallFileAndForceNow(t *testing.T) {
	ctx, db, lc, watchDir, strmDir, cfg := setupDelayTestEnv(t)

	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/files":
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "count": 0, "data": []any{}})
		case "/files/add":
			_ = r.ParseForm()
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "cid": "cid_" + r.FormValue("cname")})
		case "/4.0/initupload.php":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": 1, "bucket": "bkt", "object": "obj/now.mkv",
				"callback": map[string]any{"callback": "cb", "callback_var": "cv"},
			})
		case "/3.0/getuploadinfo.php":
			_ = json.NewEncoder(w).Encode(map[string]any{"endpoint": srvURL, "gettokenurl": srvURL + "/3.0/gettoken.php"})
		case "/3.0/gettoken.php":
			_ = json.NewEncoder(w).Encode(map[string]any{"AccessKeyId": "ak", "AccessKeySecret": "sk", "SecurityToken": "tok"})
		case "/bkt/obj/now.mkv":
			if r.Method == http.MethodPost && strings.Contains(r.URL.RawQuery, "uploads") {
				_, _ = io.WriteString(w, `<InitiateMultipartUploadResult><UploadId>upNow</UploadId></InitiateMultipartUploadResult>`)
				return
			}
			if r.Method == http.MethodPut {
				_, _ = io.Copy(io.Discard, r.Body)
				w.Header().Set("ETag", `"etag1"`)
				w.WriteHeader(http.StatusOK)
				return
			}
			if r.Method == http.MethodPost {
				_, _ = io.Copy(io.Discard, r.Body)
				_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"file_id": "f_now", "pick_code": "pc_now"}})
				return
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	svc := NewService(cfg, db, lc, func(cookie string) *pan115.Client {
		return pan115.NewClient(cookie, pan115.WithEndpoints(pan115.Endpoints{WebAPI: srv.URL, UplbAPI: srv.URL}))
	}, nil)
	svc.delayMinBytes = 100

	// Small file bypasses delay and uploads directly.
	smallFile := filepath.Join(watchDir, "Movies", "Small.mkv")
	_ = os.WriteFile(smallFile, []byte("tiny"), 0o644)
	ruleSkip := config.WatchRule{
		LocalDir: watchDir, TargetType: "115", RemotePath: "/CloudMedia", STRMDir: strmDir,
		GenerateSTRM: true, DelayUploadEnabled: true, DelayIntervalMinutes: 15, DelayMaxChecks: 1, DelayFallbackPolicy: "skip",
	}
	if res, err := svc.ProcessFile(ctx, ruleSkip, smallFile); err != nil || res.PickCode != "pc_now" {
		t.Fatalf("expected small file direct upload, got res=%+v err=%v", res, err)
	}

	// Large file with fallback=skip marks skipped and keeps local file.
	skipFile := filepath.Join(watchDir, "Movies", "Skip.mkv")
	_ = os.WriteFile(skipFile, make([]byte, 200), 0o644)
	if _, err := svc.ProcessFile(ctx, ruleSkip, skipFile); err != nil {
		t.Fatalf("skip policy unexpected error: %v", err)
	}
	var state string
	_ = db.QueryRow(ctx, `SELECT state FROM upload_jobs WHERE local_path=?`, skipFile).Scan(&state)
	if state != "skipped" {
		t.Fatalf("expected state=skipped, got %q", state)
	}

	// Large file with fallback=fail marks failed and keeps local file.
	failFile := filepath.Join(watchDir, "Movies", "Fail.mkv")
	_ = os.WriteFile(failFile, make([]byte, 200), 0o644)
	ruleFail := ruleSkip
	ruleFail.DelayFallbackPolicy = "fail"
	if _, err := svc.ProcessFile(ctx, ruleFail, failFile); err == nil {
		t.Fatal("expected error for fail fallback policy")
	}
	_ = db.QueryRow(ctx, `SELECT state FROM upload_jobs WHERE local_path=?`, failFile).Scan(&state)
	if state != "failed" {
		t.Fatalf("expected state=failed, got %q", state)
	}

	// Force-now bypasses waiting state and replaces local STRM with HTTP URL.
	forceFile := filepath.Join(watchDir, "Movies", "Force.mkv")
	_ = os.WriteFile(forceFile, make([]byte, 200), 0o644)
	ruleWait := ruleSkip
	ruleWait.DelayMaxChecks = 3
	if _, err := svc.ProcessFile(ctx, ruleWait, forceFile); err != nil {
		t.Fatalf("initial delay check: %v", err)
	}
	if res, err := svc.ProcessFileNow(ctx, ruleWait, forceFile); err != nil || res.PickCode != "pc_now" {
		t.Fatalf("ProcessFileNow: res=%+v err=%v", res, err)
	}
	forceSTRM := filepath.Join(strmDir, "Movies", "Force.strm")
	b, _ := os.ReadFile(forceSTRM)
	wantURL := "http://127.0.0.1:8090/redirect/p/pc_now/Force.mkv"
	if string(b) != wantURL {
		t.Fatalf("expected replaced STRM %q after ProcessFileNow, got %q", wantURL, string(b))
	}
}
