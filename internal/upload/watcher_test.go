package upload

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ministrm/internal/config"
	"ministrm/internal/database"
	"ministrm/internal/lifecycle"
	"ministrm/internal/notify"
	"ministrm/internal/pan115"
)

func TestUploadProcessGeneratesSTRMAndDeduplicates(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	watchDir := filepath.Join(tmp, "watch")
	strmDir := filepath.Join(tmp, "media")
	subDir := filepath.Join(watchDir, "Movies")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	videoFile := filepath.Join(subDir, "Demo.mkv")
	if err := os.WriteFile(videoFile, []byte("fake-video-payload"), 0o644); err != nil {
		t.Fatal(err)
	}

	db, err := database.Open(filepath.Join(tmp, "ministrm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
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

	var initCount atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/files":
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "count": 0, "data": []any{}})
		case "/files/add":
			_ = r.ParseForm()
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "cid": "cid_" + r.FormValue("cname")})
		case "/4.0/initupload.php":
			initCount.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"status": 2, "fileid": "f_up_1", "pickcode": "pc_up_1"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfg := config.Config{
		STRMDir:              strmDir,
		STRMBaseURL:          "http://127.0.0.1:8090",
		UploadChunkSize:      1024 * 1024,
		UploadStableDuration: 50 * time.Millisecond,
	}
	lc := lifecycle.NewService(cfg, db)
	svc := NewService(cfg, db, lc, func(cookie string) *pan115.Client {
		return pan115.NewClient(cookie, pan115.WithEndpoints(pan115.Endpoints{WebAPI: srv.URL, UplbAPI: srv.URL}))
	}, nil)

	rule := config.WatchRule{
		LocalDir:     watchDir,
		RemotePath:   "/CloudMedia",
		GenerateSTRM: true,
		IncludeExts:  config.DefaultVideoExts,
	}
	res, err := svc.ProcessFile(ctx, rule, videoFile)
	if err != nil {
		t.Fatalf("ProcessFile: %v", err)
	}
	if !res.InstantHit || res.PickCode != "pc_up_1" {
		t.Fatalf("unexpected upload result: %+v", res)
	}
	jobs, err := svc.ListJobs(ctx, 10)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("ListJobs: %v (len=%d)", err, len(jobs))
	}
	if jobs[0].UploadMode != "rapid" || jobs[0].CompletedAt == "" {
		t.Fatalf("expected upload_mode=rapid and completed_at set, got %+v", jobs[0])
	}
	stats, err := svc.Stats(ctx)
	if err != nil {
		t.Fatalf("Stats: %v", err)
	}
	if stats.TodayRapid != 1 || stats.TodayUpload != 0 || stats.TodayTotal != 1 || stats.TotalRapid != 1 {
		t.Fatalf("unexpected stats after rapid hit: %+v", stats)
	}
	expectedSTRM := filepath.Join(strmDir, "CloudMedia", "Movies", "Demo.strm")
	data, err := os.ReadFile(expectedSTRM)
	if err != nil {
		t.Fatalf("expected STRM at %s: %v", expectedSTRM, err)
	}
	wantURL := "http://127.0.0.1:8090/redirect/p/pc_up_1/Demo.mkv"
	if string(data) != wantURL {
		t.Fatalf("got %q want %q", string(data), wantURL)
	}

	// Second call with unchanged file must skip re-uploading.
	if _, err := svc.ProcessFile(ctx, rule, videoFile); err != nil {
		t.Fatalf("second ProcessFile: %v", err)
	}
	if initCount.Load() != 1 {
		t.Fatalf("expected upload init called once due to dedup, got %d", initCount.Load())
	}
}

func TestEnsureRemoteDirSerializesConcurrentWorkers(t *testing.T) {
	var mkdirCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/files":
			time.Sleep(20 * time.Millisecond)
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "count": 0, "data": []any{}})
		case "/files/add":
			_ = r.ParseForm()
			n := mkdirCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"cid":   "cid_" + r.FormValue("cname") + "_" + string(rune('0'+n)),
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	svc := NewService(config.Config{}, nil, nil, nil, nil)
	cli := pan115.NewClient("UID=1_A_1", pan115.WithEndpoints(pan115.Endpoints{WebAPI: srv.URL}))
	parts := []string{"qplay", "anime", "Season 1"}

	var wg sync.WaitGroup
	cids := make([]string, 4)
	errs := make([]error, 4)
	for i := range 4 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			cids[idx], errs[idx] = svc.ensureRemoteDir(context.Background(), cli, parts)
		}(i)
	}
	wg.Wait()

	for i := range 4 {
		if errs[i] != nil {
			t.Fatalf("worker %d failed: %v", i, errs[i])
		}
		if cids[i] != cids[0] {
			t.Fatalf("worker %d got different cid %q vs %q", i, cids[i], cids[0])
		}
	}
	if mkdirCalls.Load() != int32(len(parts)) {
		t.Fatalf("expected exactly %d mkdir calls, got %d", len(parts), mkdirCalls.Load())
	}
}

func TestUploadProcessEnqueuesMergedShowNotification(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	watchDir := filepath.Join(tmp, "watch")
	strmDir := filepath.Join(tmp, "media")
	showDir := filepath.Join(watchDir, "MyShow (2026)", "Season 1")
	if err := os.MkdirAll(showDir, 0o755); err != nil {
		t.Fatal(err)
	}
	ep1 := filepath.Join(showDir, "MyShow.S01E01.1080p.mkv")
	ep2 := filepath.Join(showDir, "MyShow.S01E02.1080p.mkv")
	if err := os.WriteFile(ep1, []byte("episode-1"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ep2, []byte("episode-2"), 0o644); err != nil {
		t.Fatal(err)
	}

	db, err := database.Open(filepath.Join(tmp, "ministrm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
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

	var mu sync.Mutex
	var tgMessages []string
	tgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Text      string `json:"text"`
			ParseMode string `json:"parse_mode"`
		}
		_ = json.NewDecoder(r.Body).Decode(&payload)
		if payload.ParseMode != "HTML" {
			t.Errorf("expected HTML parse_mode, got %q", payload.ParseMode)
		}
		mu.Lock()
		tgMessages = append(tgMessages, payload.Text)
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	}))
	defer tgSrv.Close()

	var counter atomic.Int32
	panSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/files":
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "count": 0, "data": []any{}})
		case "/files/add":
			_ = r.ParseForm()
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "cid": "cid_" + r.FormValue("cname")})
		case "/4.0/initupload.php":
			n := counter.Add(1)
			fid := "f_ep_" + string(rune('0'+n))
			pc := "pc_ep_" + string(rune('0'+n))
			_ = json.NewEncoder(w).Encode(map[string]any{"status": 2, "fileid": fid, "pickcode": pc})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer panSrv.Close()

	cfg := config.Config{
		STRMDir:              strmDir,
		STRMBaseURL:          "http://127.0.0.1:8090",
		UploadChunkSize:      1024 * 1024,
		UploadStableDuration: 50 * time.Millisecond,
	}
	lc := lifecycle.NewService(cfg, db)
	notifier := notify.New(notify.Config{
		Enabled:      true,
		BotToken:     "TOK",
		ChatID:       "123",
		APIBaseURL:   tgSrv.URL,
		BatchSeconds: 10,
	}, tgSrv.Client(), nil)

	svc := NewService(cfg, db, lc, func(cookie string) *pan115.Client {
		return pan115.NewClient(cookie, pan115.WithEndpoints(pan115.Endpoints{WebAPI: panSrv.URL, UplbAPI: panSrv.URL}))
	}, nil)
	svc.SetNotifier(notifier)

	rule := config.WatchRule{
		Name:         "剧集规则",
		LocalDir:     watchDir,
		RemotePath:   "/Shows",
		GenerateSTRM: true,
		IncludeExts:  config.DefaultVideoExts,
	}
	if _, err := svc.ProcessFile(ctx, rule, ep1); err != nil {
		t.Fatalf("ProcessFile ep1: %v", err)
	}
	if _, err := svc.ProcessFile(ctx, rule, ep2); err != nil {
		t.Fatalf("ProcessFile ep2: %v", err)
	}
	if err := notifier.FlushNow(ctx); err != nil {
		t.Fatalf("FlushNow: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(tgMessages) != 1 {
		t.Fatalf("expected 1 merged Telegram notification, got %d", len(tgMessages))
	}
	msg := tgMessages[0]
	for _, want := range []string{"MyShow (2026)", "共 <b>2</b> 集", "S01E01–E02", "剧集规则"} {
		if !containsStr(msg, want) {
			t.Errorf("notification missing %q:\n%s", want, msg)
		}
	}
}

func containsStr(s, sub string) bool {
	return len(sub) == 0 || (len(s) >= len(sub) && indexStr(s, sub) >= 0)
}

func indexStr(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

func TestUploadStatsDailyBoundariesAndModes(t *testing.T) {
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

	shanghai := time.FixedZone("CST", 8*3600)
	// Today: 2026-12-28 in UTC+8 => [2026-12-27T16:00:00Z, 2026-12-28T16:00:00Z)
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, shanghai)

	rows := []struct {
		local, remote, state, mode, completed, updated string
	}{
		{"/a", "/a", "completed", "rapid", "2026-12-27T16:00:00.123Z", "2026-12-27T16:00:00.123Z"},  // today CST (edge fractional sec)
		{"/b", "/b", "completed", "upload", "2026-12-28T15:59:59Z", "2026-12-28T15:59:59Z"},         // today CST
		{"/c", "/c", "completed", "", "", "2026-12-28T05:00:00Z"},                                   // legacy today CST (no upload_mode)
		{"/d", "/d", "completed", "rapid", "2026-12-27T15:59:59.999Z", "2026-12-27T15:59:59.999Z"},  // yesterday CST
		{"/e", "/e", "failed", "", "", "2026-12-28T06:00:00Z"},                                      // failed
	}
	for _, r := range rows {
		if _, err := db.Exec(ctx, `
INSERT INTO upload_jobs(account_id, target_type, local_path, remote_root, remote_path, state, upload_mode, completed_at, created_at, updated_at)
VALUES(0,'115',?,'/',?,?,?,?,?,?)`,
			r.local, r.remote, r.state, r.mode, r.completed, r.updated, r.updated,
		); err != nil {
			t.Fatal(err)
		}
	}

	svc := NewService(config.Config{}, db, nil, nil, nil)
	st, err := svc.StatsAt(ctx, now)
	if err != nil {
		t.Fatalf("StatsAt: %v", err)
	}
	if st.Date != "2026-12-28" {
		t.Fatalf("Date = %q, want 2026-12-28", st.Date)
	}
	if st.TodayTotal != 3 || st.TodayRapid != 1 || st.TodayUpload != 1 {
		t.Fatalf("unexpected today stats: %+v", st)
	}
	if st.TotalCompleted != 4 || st.TotalRapid != 2 || st.TotalUpload != 1 || st.TotalFailed != 1 {
		t.Fatalf("unexpected total stats: %+v", st)
	}
}
