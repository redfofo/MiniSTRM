package playback

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ministrm/internal/config"
	"ministrm/internal/database"
	"ministrm/internal/pan115"
)

func TestMultiDeviceMainCopyAndSubAccountTransfer(t *testing.T) {
	ctx := context.Background()
	db, err := database.Open(filepath.Join(t.TempDir(), "ministrm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Initialize(ctx); err != nil {
		t.Fatal(err)
	}

	now := database.UTCNow()
	if _, err := db.Exec(ctx,
		`INSERT INTO accounts(name, client_type, cookie_path, role, temp_folder_path, enabled, created_at, updated_at) VALUES('Main','web','UID=1_A_1','main','/ministrm/临时',1,?,?)`,
		now, now,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx,
		`INSERT INTO accounts(name, client_type, cookie_path, role, temp_folder_path, enabled, created_at, updated_at) VALUES('Sub','web','UID=2_A_1','sub','/sub/tmp',1,?,?)`,
		now, now,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx,
		`INSERT INTO media_files(account_id, file_id, parent_id, pick_code, source_name, source_path, remote_path, size, sha1, fingerprint, last_seen_run, updated_at)
         VALUES(1, 'f1', '10', 'pc_main', 'Movie.mkv', '/Movies/Movie.mkv', '/Movies/Movie.mkv', 4096, 'ABCD', 'fp1', 'r1', ?)`,
		now,
	); err != nil {
		t.Fatal(err)
	}

	var copyCalls, instantCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/files":
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "count": 0, "data": []any{}})
		case "/files/add":
			_ = r.ParseForm()
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "cid": "cid_" + r.FormValue("cname")})
		case "/files/copy":
			copyCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"data":  map[string]any{"fid": "f_copy_1", "pc": "pc_copy_1", "n": "Movie.mkv"},
			})
		case "/4.0/initupload.php":
			instantCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": 2, "fileid": "f_sub_1", "pickcode": "pc_sub_1",
			})
		case "/app/chrome/downurl":
			_ = r.ParseForm()
			pc := r.FormValue("pickcode")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"data": map[string]any{
					"url":     "https://cdn.example/" + pc,
					"headers": map[string]any{"User-Agent": r.Header.Get("User-Agent")},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfg := config.Config{
		TempFolderPath:               "/ministrm/临时",
		DirectLinkCacheTTL:           time.Minute,
		DirectLinkCacheMaxSize:       64,
		PlaybackCopyRetentionMinutes: 30,
	}
	svc := NewService(cfg, db, func(cookie string) *pan115.Client {
		return pan115.NewClient(cookie, pan115.WithEndpoints(pan115.Endpoints{
			WebAPI: srv.URL, ProAPI: srv.URL, UplbAPI: srv.URL,
		}))
	}, nil)

	// Device 1 on main account uses the original file.
	d1, err := svc.DecideDelivery(ctx, "pc_main", "/Movies/Movie.mkv", PlaybackRequestContext{
		UserAgent: "Player/1", UserIdentity: "dev1", PlaySessionID: "sess-1", ClientName: "TV",
	}, false, true)
	if err != nil {
		t.Fatalf("device 1: %v", err)
	}
	if d1.Link.URL != "https://cdn.example/pc_main" || !d1.CanRedirect() {
		t.Fatalf("unexpected device 1 delivery: %+v", d1)
	}

	// Device 2 concurrently on main account automatically receives a copied file!
	d2, err := svc.DecideDelivery(ctx, "pc_main", "/Movies/Movie.mkv", PlaybackRequestContext{
		UserAgent: "Player/2", UserIdentity: "dev2", PlaySessionID: "sess-2", ClientName: "Phone",
	}, false, true)
	if err != nil {
		t.Fatalf("device 2: %v", err)
	}
	if d2.Link.URL != "https://cdn.example/pc_copy_1" || !d2.Target.IsCopy || copyCalls.Load() != 1 {
		t.Fatalf("expected device 2 to receive copy, got %+v copyCalls=%d", d2, copyCalls.Load())
	}

	// Bind Emby user to sub-account (id=2); playback transfers via SHA1 rapid upload.
	if _, err := svc.BindEmbyUser(ctx, "emby-u2", 2); err != nil {
		t.Fatalf("BindEmbyUser: %v", err)
	}
	d3, err := svc.DecideDelivery(ctx, "pc_main", "/Movies/Movie.mkv", PlaybackRequestContext{
		UserAgent: "Player/3", UserIdentity: "u2", EmbyUserID: "emby-u2", PlaySessionID: "sess-3", ClientName: "Web",
	}, false, true)
	if err != nil {
		t.Fatalf("sub-account device 3: %v", err)
	}
	if d3.Link.URL != "https://cdn.example/pc_sub_1" || !d3.Target.IsSub || instantCalls.Load() != 1 {
		t.Fatalf("expected sub-account transfer, got %+v instantCalls=%d", d3, instantCalls.Load())
	}

	// Stopping session 1 frees the main source slot.
	svc.NoteEmbySessionEvent("sess-1", true)
	recs, err := svc.ListRecords(ctx, 10)
	if err != nil || len(recs) != 3 {
		t.Fatalf("expected 3 playback records, got %d err=%v", len(recs), err)
	}
}

func TestRecordPlaybackMergesReusedDirectLink(t *testing.T) {
	ctx := context.Background()
	db, err := database.Open(filepath.Join(t.TempDir(), "ministrm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	svc := NewService(config.Config{}, db, nil, nil)

	// Same direct link resolved once (279ms), then hit cache twice (0ms) -> 1 merged record, reuse_count=3, resolve_ms=279.
	if err := svc.RecordPlayback(ctx, "pc1", "/show/ep3.mkv", "Lenna", "115直连", "https://cdn.example/link1", 279); err != nil {
		t.Fatal(err)
	}
	if err := svc.RecordPlayback(ctx, "pc1", "/show/ep3.mkv", "Lenna", "115直连", "https://cdn.example/link1", 0); err != nil {
		t.Fatal(err)
	}
	if err := svc.RecordPlayback(ctx, "pc1", "/show/ep3.mkv", "Lenna", "115直连", "https://cdn.example/link1", 0); err != nil {
		t.Fatal(err)
	}
	// A fresh direct link (new signature/URL) starts a separate record.
	if err := svc.RecordPlayback(ctx, "pc1", "/show/ep3.mkv", "Lenna", "115直连", "https://cdn.example/link2", 232); err != nil {
		t.Fatal(err)
	}

	recs, err := svc.ListRecords(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 2 {
		t.Fatalf("expected 2 records (1 merged + 1 new link), got %d: %+v", len(recs), recs)
	}
	if recs[0].ResolveMS != 232 || recs[0].ReuseCount != 1 {
		t.Fatalf("expected latest record resolve=232 reuse=1, got %+v", recs[0])
	}
	if recs[1].ResolveMS != 279 || recs[1].ReuseCount != 3 {
		t.Fatalf("expected merged record resolve=279 reuse=3, got %+v", recs[1])
	}

	// Different users / IPs / proxy entry sharing the same cached direct link stay separate records.
	base := PlaybackRecordMeta{
		PickCode: "pc2", FilePath: "/show/ep4.mkv", Client: "Infuse-Library", Mode: "115直连",
		LinkURL: "https://cdn.example/shared", ResolveMS: 120,
		EmbyUserID: "u1", UserName: "Beans", ClientIP: "116.11.65.34", DeviceName: "Apple TV",
		DeviceID: "dev1", UserAgent: "Infuse/8", AccountName: "主账号", FileSize: 1024, ViaProxy: true, DeliveryMode: "cdn_redirect",
	}
	if err := svc.RecordPlaybackWithMeta(ctx, base); err != nil {
		t.Fatal(err)
	}
	sameReuse := base
	sameReuse.ResolveMS = 0
	if err := svc.RecordPlaybackWithMeta(ctx, sameReuse); err != nil {
		t.Fatal(err)
	}
	otherUser := base
	otherUser.EmbyUserID, otherUser.UserName = "u2", "Alice"
	if err := svc.RecordPlaybackWithMeta(ctx, otherUser); err != nil {
		t.Fatal(err)
	}
	embyFetch := base
	embyFetch.ViaProxy, embyFetch.DeliveryMode, embyFetch.ClientIP = false, "emby_fetch", "172.18.0.5"
	if err := svc.RecordPlaybackWithMeta(ctx, embyFetch); err != nil {
		t.Fatal(err)
	}
	recs, err = svc.ListRecords(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 5 {
		t.Fatalf("expected 5 records after distinct user/proxy inserts, got %d: %+v", len(recs), recs)
	}
	if recs[0].DeliveryMode != "emby_fetch" || recs[0].ViaProxy || recs[0].ClientIP != "172.18.0.5" {
		t.Fatalf("unexpected emby_fetch record: %+v", recs[0])
	}
	if recs[1].UserName != "Alice" || recs[1].EmbyUserID != "u2" || recs[1].ReuseCount != 1 {
		t.Fatalf("unexpected second user record: %+v", recs[1])
	}
	if recs[2].UserName != "Beans" || recs[2].ReuseCount != 2 || recs[2].AccountName != "主账号" || recs[2].FileSize != 1024 || !recs[2].ViaProxy || recs[2].DeliveryMode != "cdn_redirect" {
		t.Fatalf("unexpected merged Beans record: %+v", recs[2])
	}
}

func TestCleanupExpiredCopiesProtectsActiveSessionAndUsesAccountRef(t *testing.T) {
	ctx := context.Background()
	db, err := database.Open(filepath.Join(t.TempDir(), "ministrm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	now := database.UTCNow()
	_, err = db.Exec(ctx,
		`INSERT INTO accounts(name, client_type, cookie_path, role, temp_folder_path, auth_mode, access_token, enabled, created_at, updated_at)
         VALUES('OpenMain','web','','main','/临时','open','tok-open',1,?,?)`,
		now, now,
	)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(ctx,
		`INSERT INTO media_files(account_id, file_id, parent_id, pick_code, source_name, source_path, remote_path, size, sha1, fingerprint, last_seen_run, updated_at)
         VALUES(1, 'f1', '10', 'pc_main', 'LongMovie.mkv', '/Movies/LongMovie.mkv', '/Movies/LongMovie.mkv', 4096, 'ABCD', 'fp1', 'r1', ?)`,
		now,
	)
	if err != nil {
		t.Fatal(err)
	}

	var deletedRef atomic.Value
	var deletedID atomic.Value
	var deleteCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open/ufile/files":
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "count": 0, "data": []any{}})
		case "/open/ufile/delete":
			_ = r.ParseForm()
			deleteCalls.Add(1)
			deletedID.Store(r.FormValue("file_ids"))
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfg := config.Config{
		TempFolderPath:               "/临时",
		DirectLinkCacheTTL:           time.Minute,
		DirectLinkCacheMaxSize:       16,
		PlaybackCopyRetentionMinutes: 30,
	}
	svc := NewService(cfg, db, func(ref string) *pan115.Client {
		if deleteCalls.Load() == 0 && strings.HasPrefix(ref, "acct:1:") {
			deletedRef.Store(ref)
		}
		return pan115.NewOpenClient("100", "tok-open", "", time.Now().Add(time.Hour).Unix(), pan115.WithEndpoints(pan115.Endpoints{
			ProAPI: srv.URL, WebAPI: srv.URL,
		}))
	}, nil)

	// Mark sess-2 as an active copy session and backdate its copy row past retention.
	sid := "sess-2"
	identity := playSessionIdentity(sid)
	svc.sessions["sess-1"] = &activeSession{sourceKey: "1:f1", requiresCopy: false, lastSeen: time.Now()}
	svc.sessions[sid] = &activeSession{sourceKey: "1:f1", requiresCopy: true, lastSeen: time.Now()}
	old := time.Now().UTC().Add(-2 * time.Hour).Format(time.RFC3339Nano)
	_, err = db.Exec(ctx, `
INSERT INTO main_playback_copies(
    source_account_id, source_file_id, playback_identity,
    source_pick_code, source_name, source_size, source_sha1,
    target_folder_path, target_file_id, target_pick_code, updated_at
) VALUES(1,'f1',?,'pc_main','LongMovie.mkv',4096,'ABCD','/临时/复制播放/id-1/src','f_copy_old','pc_copy_old',?)`,
		identity, old,
	)
	if err != nil {
		t.Fatal(err)
	}

	// Active session must protect the copy from premature deletion.
	if err := svc.CleanupExpiredCopies(ctx); err != nil {
		t.Fatalf("CleanupExpiredCopies active: %v", err)
	}
	if deleteCalls.Load() != 0 {
		t.Fatalf("expected active copy protected, got %d delete calls", deleteCalls.Load())
	}

	// Once the session stops, CleanupExpiredCopies deletes via accountRef (Open API).
	svc.NoteEmbySessionEvent(sid, true)
	if err := svc.CleanupExpiredCopies(ctx); err != nil {
		t.Fatalf("CleanupExpiredCopies stopped: %v", err)
	}
	if deleteCalls.Load() != 1 || deletedID.Load() != "f_copy_old" {
		t.Fatalf("expected f_copy_old deleted via Open API, calls=%d id=%v", deleteCalls.Load(), deletedID.Load())
	}
	if gotRef, _ := deletedRef.Load().(string); gotRef != "acct:1:file" {
		t.Fatalf("expected accountRef acct:1:file, got %q", gotRef)
	}

	// Verify transferLocks is released after use.
	rel := svc.acquireTransferLock("copy:1:f1:test")
	rel()
	svc.transferMu.Lock()
	remainingLocks := len(svc.transferLocks)
	svc.transferMu.Unlock()
	if remainingLocks != 0 {
		t.Fatalf("expected 0 lingering transferLocks, got %d", remainingLocks)
	}
}

func TestDeliveryModeLabelsCopyPlayback(t *testing.T) {
	direct := Delivery{
		Link:   pan115.DownloadLink{URL: "https://cdn.115.com/a.mp4"},
		Target: playbackTarget{IsCopy: false},
	}
	if got := direct.Mode(); got != "115直连" {
		t.Fatalf("expected 115直连, got %q", got)
	}
	copied := Delivery{
		Link:   pan115.DownloadLink{URL: "https://cdn.115.com/b.mp4"},
		Target: playbackTarget{IsCopy: true},
	}
	if got := copied.Mode(); got != "复制播放" {
		t.Fatalf("expected 复制播放, got %q", got)
	}
	copiedProxy := Delivery{
		Link:   pan115.DownloadLink{URL: "https://cdn.115.com/b.mp4", Headers: map[string]string{"Cookie": "a=b"}},
		Target: playbackTarget{IsCopy: true},
	}
	if got := copiedProxy.Mode(); got != "复制代理" {
		t.Fatalf("expected 复制代理, got %q", got)
	}
}
