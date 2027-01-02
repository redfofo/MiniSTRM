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
			cids[idx], errs[idx] = svc.ensureRemoteDir(context.Background(), 1, cli, parts)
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
			Text        string `json:"text"`
			ParseMode   string `json:"parse_mode"`
			RichMessage struct {
				HTML string `json:"html"`
			} `json:"rich_message"`
		}
		_ = json.NewDecoder(r.Body).Decode(&payload)
		msg := payload.RichMessage.HTML
		if msg == "" {
			if payload.ParseMode != "HTML" {
				t.Errorf("expected HTML parse_mode or rich_message.html, got path=%s parse_mode=%q", r.URL.Path, payload.ParseMode)
			}
			msg = payload.Text
		}
		mu.Lock()
		tgMessages = append(tgMessages, msg)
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
	for _, want := range []string{"<table bordered striped compact>", "MyShow (2026)", "已入库 2 集", "S01E01–E02", "剧集规则"} {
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
	const gib = 1 << 30
	for i, r := range rows {
		if _, err := db.Exec(ctx, `
INSERT INTO upload_jobs(account_id, target_type, local_path, remote_root, remote_path, state, upload_mode, completed_at, created_at, updated_at, size)
VALUES(0,'115',?,'/',?,?,?,?,?,?,?)`,
			r.local, r.remote, r.state, r.mode, r.completed, r.updated, r.updated, int64(i+1)*gib,
		); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := db.Exec(ctx, `
INSERT INTO upload_jobs(account_id, target_type, local_path, remote_root, remote_path, state, upload_mode, created_at, updated_at, size, hidden_at)
VALUES(0,'115','/hidden','/','/hidden','completed','upload',?,?,999,?)`, rows[0].updated, rows[0].updated, rows[0].updated); err != nil {
		t.Fatal(err)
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
	// Legacy jobs count towards totals even if their upload mode is unknown.
	if st.TodayTotalBytes != 6*gib || st.TodayRapidBytes != gib || st.TodayUploadBytes != 2*gib {
		t.Fatalf("unexpected daily file sizes: %+v", st)
	}
	if st.TotalCompletedBytes != 10*gib || st.TotalRapidBytes != 5*gib || st.TotalUploadBytes != 2*gib {
		t.Fatalf("unexpected cumulative file sizes: %+v", st)
	}
}

func TestDeleteLocalRemovesEmptyMovieAndShowFolders(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	watchDir := filepath.Join(tmp, "watch")
	strmDir := filepath.Join(tmp, "media")
	tvCategory := filepath.Join(watchDir, "tv")
	movieCategory := filepath.Join(watchDir, "movie")
	showDir := filepath.Join(tvCategory, "MyShow (2026)")
	seasonDir := filepath.Join(showDir, "Season 1")
	spDir := filepath.Join(tvCategory, "MyOVA (2026)", "SPs")
	movieDir := filepath.Join(movieCategory, "MyMovie (2026)")
	for _, d := range []string{seasonDir, spDir, movieDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	ep1 := filepath.Join(seasonDir, "MyShow.S01E01.mkv")
	ep2 := filepath.Join(seasonDir, "MyShow.S01E02.mkv")
	ova := filepath.Join(spDir, "MyOVA.SP01.mkv")
	movie := filepath.Join(movieDir, "MyMovie.mkv")
	for _, f := range []string{ep1, ep2, ova, movie} {
		if err := os.WriteFile(f, []byte("video-"+filepath.Base(f)), 0o644); err != nil {
			t.Fatal(err)
		}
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

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/files":
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "count": 0, "data": []any{}})
		case "/files/add":
			_ = r.ParseForm()
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "cid": "cid_" + r.FormValue("cname")})
		case "/4.0/initupload.php":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": 2, "fileid": "f_1", "pickcode": "pc_1"})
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
		LocalDir:    watchDir,
		RemotePath:  "/CloudMedia",
		DeleteLocal: true,
		IncludeExts: config.DefaultVideoExts,
	}

	// Upload first episode: Season 1 and show folder must remain while ep2 is still present.
	if _, err := svc.ProcessFile(ctx, rule, ep1); err != nil {
		t.Fatalf("ProcessFile ep1: %v", err)
	}
	if _, err := os.Stat(seasonDir); err != nil {
		t.Fatalf("seasonDir should still exist before ep2 uploads: %v", err)
	}

	// Upload second episode: Season 1 and MyShow (2026) removed, tv category preserved.
	if _, err := svc.ProcessFile(ctx, rule, ep2); err != nil {
		t.Fatalf("ProcessFile ep2: %v", err)
	}
	if _, err := os.Stat(seasonDir); !os.IsNotExist(err) {
		t.Fatalf("expected seasonDir removed, got err=%v", err)
	}
	if _, err := os.Stat(showDir); !os.IsNotExist(err) {
		t.Fatalf("expected showDir removed, got err=%v", err)
	}

	// Upload SPs episode: SPs and MyOVA (2026) removed, tv category STILL preserved even when empty.
	if _, err := svc.ProcessFile(ctx, rule, ova); err != nil {
		t.Fatalf("ProcessFile ova: %v", err)
	}
	if _, err := os.Stat(spDir); !os.IsNotExist(err) {
		t.Fatalf("expected spDir removed, got err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(tvCategory, "MyOVA (2026)")); !os.IsNotExist(err) {
		t.Fatalf("expected MyOVA dir removed, got err=%v", err)
	}
	if _, err := os.Stat(tvCategory); err != nil {
		t.Fatalf("tv category dir must be preserved: %v", err)
	}

	// Upload movie: movieDir removed, movie category dir and watchDir root must remain.
	if _, err := svc.ProcessFile(ctx, rule, movie); err != nil {
		t.Fatalf("ProcessFile movie: %v", err)
	}
	if _, err := os.Stat(movieDir); !os.IsNotExist(err) {
		t.Fatalf("expected movieDir removed, got err=%v", err)
	}
	if _, err := os.Stat(movieCategory); err != nil {
		t.Fatalf("movie category dir must be preserved: %v", err)
	}
	if _, err := os.Stat(watchDir); err != nil {
		t.Fatalf("watchDir root must remain: %v", err)
	}
}

func TestFlushStableDeduplicatesQueuedFile(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "ep.mkv")
	if err := os.WriteFile(f, []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{UploadStableDuration: 50 * time.Millisecond}
	svc := NewService(cfg, nil, nil, nil, nil)
	rule := config.WatchRule{LocalDir: dir, RemotePath: "/Media", IncludeExts: config.DefaultVideoExts}

	svc.scanRule(rule)
	t0 := time.Now().Add(time.Second)
	svc.flushStable(context.Background(), t0)
	if len(svc.queue) != 1 {
		t.Fatalf("expected 1 queued candidate after first flush, got %d", len(svc.queue))
	}

	// Polling again while the file is still waiting in s.queue must not enqueue a duplicate.
	svc.scanRule(rule)
	svc.flushStable(context.Background(), t0.Add(time.Second))
	if len(svc.queue) != 1 {
		t.Fatalf("expected queue length to stay 1 when file already queued, got %d", len(svc.queue))
	}
}

func TestShouldIncludeAutoIncludesSubtitlesFor115GenerateSTRM(t *testing.T) {
	baseRule := config.WatchRule{
		TargetType:   "115",
		GenerateSTRM: true,
		IncludeExts:  config.DefaultVideoExts,
	}
	if !shouldInclude(baseRule, "/link/Movie/Demo.zh-cn.srt") {
		t.Fatal("expected .srt auto-included when GenerateSTRM=true on 115 rule")
	}
	if !shouldInclude(baseRule, "/link/Movie/Demo.ASS") {
		t.Fatal("expected .ASS auto-included when GenerateSTRM=true on 115 rule")
	}
	if shouldInclude(baseRule, "/link/Movie/Demo.nfo") {
		t.Fatal("expected .nfo excluded")
	}

	ignored := baseRule
	ignored.IgnorePatterns = []string{"*.srt"}
	if shouldInclude(ignored, "/link/Movie/Demo.srt") {
		t.Fatal("expected ignore pattern *.srt to exclude subtitle")
	}

	noSTRM := baseRule
	noSTRM.GenerateSTRM = false
	if shouldInclude(noSTRM, "/link/Movie/Demo.srt") {
		t.Fatal("expected .srt excluded when GenerateSTRM=false and not in IncludeExts")
	}

	cd2Rule := baseRule
	cd2Rule.TargetType = "cd2"
	if shouldInclude(cd2Rule, "/link/Movie/Demo.srt") {
		t.Fatal("expected .srt excluded automatically for CD2 target")
	}
}

func TestUploadSubtitleMovesOrCopiesToSTRMDirAndRegistersCompanion(t *testing.T) {
	for _, tc := range []struct {
		name        string
		deleteLocal bool
	}{
		{name: "move_when_delete_local", deleteLocal: true},
		{name: "copy_when_keep_local", deleteLocal: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			tmp := t.TempDir()
			watchDir := filepath.Join(tmp, "link")
			strmDir := filepath.Join(tmp, "strm")
			showDir := filepath.Join(watchDir, "tv", "Show", "Season 1")
			if err := os.MkdirAll(showDir, 0o755); err != nil {
				t.Fatal(err)
			}
			subFile := filepath.Join(showDir, "Show.S01E01.zh.srt")
			subBytes := []byte("1\n00:00:01,000 --> 00:00:02,000\n你好\n")
			if err := os.WriteFile(subFile, subBytes, 0o644); err != nil {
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

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/files":
					_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "count": 0, "data": []any{}})
				case "/files/add":
					_ = r.ParseForm()
					_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "cid": "cid_" + r.FormValue("cname")})
				case "/4.0/initupload.php":
					_ = json.NewEncoder(w).Encode(map[string]any{"status": 2, "fileid": "f_sub_1", "pickcode": "pc_sub_1"})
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
				Name:         "tv",
				LocalDir:     watchDir,
				RemotePath:   "/CloudMedia",
				STRMDir:      strmDir,
				GenerateSTRM: true,
				DeleteLocal:  tc.deleteLocal,
				IncludeExts:  config.DefaultVideoExts,
			}
			if _, err := svc.ProcessFile(ctx, rule, subFile); err != nil {
				t.Fatalf("ProcessFile subtitle: %v", err)
			}

			wantTarget := filepath.Join(strmDir, "tv", "Show", "Season 1", "Show.S01E01.zh.srt")
			got, err := os.ReadFile(wantTarget)
			if err != nil {
				t.Fatalf("expected subtitle saved to %s: %v", wantTarget, err)
			}
			if string(got) != string(subBytes) {
				t.Fatalf("subtitle content mismatch: got %q want %q", string(got), string(subBytes))
			}

			// Verify companion_files row was registered so life events manage it later.
			var targetPath, kind string
			if err := db.QueryRow(ctx, `SELECT target_path, kind FROM companion_files WHERE account_id=1 AND file_id='f_sub_1'`).Scan(&targetPath, &kind); err != nil {
				t.Fatalf("expected companion_files record: %v", err)
			}
			if targetPath != wantTarget || kind != "subtitle" {
				t.Fatalf("unexpected companion row: target=%s kind=%s", targetPath, kind)
			}

			// No stray .strm file should be created for subtitle.
			if _, err := os.Stat(filepath.Join(strmDir, "tv", "Show", "Season 1", "Show.S01E01.zh.strm")); !os.IsNotExist(err) {
				t.Fatalf("subtitle must not create .strm file, got err=%v", err)
			}

			_, srcErr := os.Stat(subFile)
			if tc.deleteLocal && !os.IsNotExist(srcErr) {
				t.Fatalf("expected source subtitle moved/removed when DeleteLocal=true, got err=%v", srcErr)
			}
			if !tc.deleteLocal && srcErr != nil {
				t.Fatalf("expected source subtitle retained when DeleteLocal=false, got err=%v", srcErr)
			}
		})
	}
}
