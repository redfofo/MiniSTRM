package syncsvc

import (
	"context"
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
	"ministrm/internal/database"
	"ministrm/internal/lifecycle"
	"ministrm/internal/pan115"
)

func TestFullSyncRefusesRootDirectory(t *testing.T) {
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
	if _, err := db.Exec(ctx,
		`INSERT INTO accounts(name, client_type, cookie_path, role, enabled, created_at, updated_at) VALUES('Main','web','UID=99_A_1','main',1,?,?)`,
		now, now,
	); err != nil {
		t.Fatal(err)
	}
	var apiCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		apiCalls.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "data": map[string]any{"list": []any{}, "count": 0}})
	}))
	defer srv.Close()

	cfg := config.Config{STRMDir: filepath.Join(tmp, "media"), STRMBaseURL: "http://127.0.0.1:8090"}
	svc := NewService(cfg, db, lifecycle.NewService(cfg, db), func(cookie string) *pan115.Client {
		return pan115.NewClient(cookie, pan115.WithEndpoints(pan115.Endpoints{WebAPI: srv.URL, ProAPI: srv.URL}))
	}, nil)

	for _, removed := range []string{"full", "auto"} {
		if _, err := svc.Run(ctx, removed); err == nil {
			t.Fatalf("expected removed %q sync mode to be rejected", removed)
		}
	}
	if apiCalls.Load() != 0 {
		t.Fatalf("expected 0 API calls when invalid sync modes are rejected, got %d", apiCalls.Load())
	}

	// Empty mode defaults to incremental.
	res, err := svc.Run(ctx, "")
	if err != nil {
		t.Fatalf("expected empty mode to default to incremental, got err=%v", err)
	}
	if res.Mode != "incremental" {
		t.Fatalf("expected mode incremental, got %q", res.Mode)
	}
}

func TestFullThenIncrementalLifeEvents(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	strmDir := filepath.Join(tmp, "media")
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
		`INSERT INTO accounts(name, client_type, cookie_path, role, enabled, created_at, updated_at) VALUES('Main','web','UID=99_A_1','main',1,?,?)`,
		now, now,
	); err != nil {
		t.Fatal(err)
	}

	var phase atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/files":
			if r.URL.Query().Get("cid") == "10" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"state": true, "count": 1,
					"data": []any{
						map[string]any{"fid": "f1", "pid": "10", "n": "OldMovie.mkv", "pc": "pc1", "s": 1000, "sha": "SHA1OLD"},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "count": 0, "data": []any{}})
		case "/behavior/detail":
			if phase.Load() == 1 {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"state": true,
					"data": map[string]any{
						"count": 2,
						"list": []any{
							map[string]any{"id": 202, "type": 2, "file_id": "f2", "pick_code": "pc2", "update_time": 9999999999},
							map[string]any{"id": 201, "type": 22, "file_id": "f1", "update_time": 9999999998},
						},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "data": map[string]any{"count": 0, "list": []any{}}})
		case "/files/get_info":
			if r.URL.Query().Get("file_id") == "f2" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"state": true,
					"data": map[string]any{
						"fid": "f2", "pid": "10", "n": "NewMovie.mkv", "pc": "pc2", "s": 2048, "sha": "SHA1NEW",
						"paths": []any{map[string]any{"file_id": "10", "file_name": "Movies"}},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"state": false, "errno": 20004})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfg := config.Config{
		STRMDir:     strmDir,
		STRMBaseURL: "http://127.0.0.1:8090",
	}
	lc := lifecycle.NewService(cfg, db)
	svc := NewService(cfg, db, lc, func(cookie string) *pan115.Client {
		return pan115.NewClient(cookie, pan115.WithEndpoints(pan115.Endpoints{WebAPI: srv.URL, ProAPI: srv.URL}))
	}, nil)

	if _, err := db.Exec(ctx,
		`INSERT INTO strm_rules(name, remote_path, remote_folder_id, local_dir, overwrite_policy, enabled, created_at, updated_at)
		 VALUES('MoviesRule','/Movies','10',?,'overwrite',1,?,?)`,
		strmDir, now, now,
	); err != nil {
		t.Fatal(err)
	}
	rule := STRMRule{ID: 1, Name: "MoviesRule", RemotePath: "/Movies", RemoteFolderID: "10", LocalDir: strmDir, OverwritePolicy: "overwrite", Enabled: true}

	// Step 1: initial per-rule scan
	res1, err := svc.RunSTRMRule(ctx, rule)
	if err != nil {
		t.Fatalf("rule scan: %v", err)
	}
	if res1.Created != 1 {
		t.Fatalf("unexpected rule scan result: %+v", res1)
	}
	oldSTRM := filepath.Join(strmDir, "OldMovie.strm")
	if _, err := os.Stat(oldSTRM); err != nil {
		t.Fatalf("expected OldMovie.strm created: %v", err)
	}

	// Step 2: incremental life events (delete f1, add f2)
	phase.Store(1)
	res2, err := svc.Run(ctx, "incremental")
	if err != nil {
		t.Fatalf("incremental run: %v", err)
	}
	if res2.Mode != "incremental" || res2.Deleted != 1 || res2.Created != 1 {
		t.Fatalf("unexpected incremental result: %+v", res2)
	}
	if _, err := os.Stat(oldSTRM); !os.IsNotExist(err) {
		t.Fatalf("expected OldMovie.strm deleted, err=%v", err)
	}
	newSTRM := filepath.Join(strmDir, "NewMovie.strm")
	data, err := os.ReadFile(newSTRM)
	if err != nil {
		t.Fatalf("expected NewMovie.strm created: %v", err)
	}
	if string(data) != "http://127.0.0.1:8090/redirect/p/pc2/NewMovie.mkv" {
		t.Fatalf("unexpected STRM content: %q", string(data))
	}
}

func TestSubtitleDownloadAndLifeEventRenameMoveDelete(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	strmDir := filepath.Join(tmp, "media")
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
		`INSERT INTO accounts(name, client_type, cookie_path, role, enabled, created_at, updated_at) VALUES('Main','web','UID=99_A_1','main',1,?,?)`,
		now, now,
	)
	_, _ = db.Exec(ctx,
		`INSERT INTO strm_rules(name, remote_path, remote_folder_id, local_dir, overwrite_policy, enabled, created_at, updated_at)
         VALUES('Library','/qplay/媒体库','100',?,'overwrite',1,?,?)`,
		strmDir, now, now,
	)

	var subDownloads atomic.Int32
	var phase atomic.Int32
	var signedUA atomic.Value
	signedUA.Store("")
	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/files":
			if r.URL.Query().Get("cid") == "100" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"state": true, "count": 2,
					"data": []any{
						map[string]any{"fid": "vid1", "pid": "100", "n": "OldShow.S01E01.mkv", "pc": "pc_v1", "s": 1024, "sha": "SHAV1"},
						map[string]any{"fid": "sub1", "pid": "100", "n": "OldShow.S01E01.srt", "pc": "pc_s1", "s": 16, "sha": "SHAS1"},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "count": 0, "data": []any{}})
		case "/app/chrome/downurl":
			signedUA.Store(r.Header.Get("User-Agent"))
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"data":  map[string]any{"url": srvURL + "/sub-bytes"},
			})
		case "/sub-bytes":
			wantUA, _ := signedUA.Load().(string)
			if wantUA == "" || r.Header.Get("User-Agent") != wantUA {
				http.Error(w, "ua mismatch", http.StatusForbidden)
				return
			}
			subDownloads.Add(1)
			_, _ = w.Write([]byte("1\n00:00:01 --> 2"))
		case "/behavior/detail":
			switch phase.Load() {
			case 1:
				// Rename both video and subtitle inside /qplay/媒体库/国漫
				_ = json.NewEncoder(w).Encode(map[string]any{
					"state": true,
					"data": map[string]any{
						"count": 2,
						"list": []any{
							map[string]any{"id": 302, "type": 24, "file_id": "sub1", "update_time": 1002},
							map[string]any{"id": 301, "type": 24, "file_id": "vid1", "update_time": 1001},
						},
					},
				})
			case 2:
				// Move both outside /qplay/媒体库 (to /qplay/待整理)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"state": true,
					"data": map[string]any{
						"count": 2,
						"list": []any{
							map[string]any{"id": 402, "type": 6, "file_id": "sub1", "update_time": 2002},
							map[string]any{"id": 401, "type": 6, "file_id": "vid1", "update_time": 2001},
						},
					},
				})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "data": map[string]any{"count": 0, "list": []any{}}})
			}
		case "/files/get_info":
			fid := r.URL.Query().Get("file_id")
			if phase.Load() == 1 {
				if fid == "vid1" {
					_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "data": map[string]any{
						"fid": "vid1", "pid": "101", "n": "NewShow.S01E01.mkv", "pc": "pc_v1", "s": 1024, "sha": "SHAV1",
						"paths": []any{
							map[string]any{"file_id": "10", "file_name": "qplay"},
							map[string]any{"file_id": "100", "file_name": "媒体库"},
							map[string]any{"file_id": "101", "file_name": "国漫"},
						},
					}})
					return
				}
				if fid == "sub1" {
					_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "data": map[string]any{
						"fid": "sub1", "pid": "101", "n": "NewShow.S01E01.srt", "pc": "pc_s1", "s": 16, "sha": "SHAS1",
						"paths": []any{
							map[string]any{"file_id": "10", "file_name": "qplay"},
							map[string]any{"file_id": "100", "file_name": "媒体库"},
							map[string]any{"file_id": "101", "file_name": "国漫"},
						},
					}})
					return
				}
			}
			if phase.Load() == 2 {
				name := "NewShow.S01E01.mkv"
				if fid == "sub1" {
					name = "NewShow.S01E01.srt"
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "data": map[string]any{
					"fid": fid, "pid": "999", "n": name, "pc": "pc_x", "s": 16, "sha": "SHAS1",
					"paths": []any{
						map[string]any{"file_id": "10", "file_name": "qplay"},
						map[string]any{"file_id": "999", "file_name": "待整理"},
					},
				}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"state": false, "errno": 20004})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	cfg := config.Config{STRMDir: strmDir, STRMBaseURL: "http://127.0.0.1:8090"}
	lc := lifecycle.NewService(cfg, db)
	svc := NewService(cfg, db, lc, func(cookie string) *pan115.Client {
		return pan115.NewClient(cookie, pan115.WithEndpoints(pan115.Endpoints{WebAPI: srv.URL, ProAPI: srv.URL}))
	}, nil)

	// 1. RunSTRMRule generates STRM and downloads companion .srt subtitle.
	res1, err := svc.RunSTRMRule(ctx, STRMRule{
		ID: 1, Name: "Library", RemotePath: "/qplay/媒体库", RemoteFolderID: "100",
		LocalDir: strmDir, OverwritePolicy: "overwrite", Enabled: true,
	})
	if err != nil || res1.Created != 1 || res1.Subtitles != 1 {
		t.Fatalf("RunSTRMRule failed: %+v err=%v", res1, err)
	}
	var savedSubs int
	if err := db.QueryRow(ctx, `SELECT subtitles FROM sync_runs WHERE id=?`, res1.RunID).Scan(&savedSubs); err != nil || savedSubs != 1 {
		t.Fatalf("expected sync_runs.subtitles=1, got %d err=%v", savedSubs, err)
	}
	oldSTRM := filepath.Join(strmDir, "OldShow.S01E01.strm")
	oldSub := filepath.Join(strmDir, "OldShow.S01E01.srt")
	if _, err := os.Stat(oldSTRM); err != nil {
		t.Fatalf("expected %s created: %v", oldSTRM, err)
	}
	if _, err := os.Stat(oldSub); err != nil {
		t.Fatalf("expected subtitle %s downloaded: %v", oldSub, err)
	}
	if subDownloads.Load() != 1 {
		t.Fatalf("expected 1 subtitle download, got %d", subDownloads.Load())
	}

	// Save cursor so incremental run picks up phase 1 events.
	if err := svc.SaveCursor(ctx, Cursor{AccountID: 1, Pan115UID: "99", LastEventID: 100, LastEventTime: 100, LastFullAt: now}); err != nil {
		t.Fatal(err)
	}

	// 2. Life event rename/move inside rule -> strips /qplay/媒体库, renames .strm and .srt locally without re-downloading subtitle!
	phase.Store(1)
	if _, err := svc.Run(ctx, "incremental"); err != nil {
		t.Fatalf("incremental rename failed: %v", err)
	}
	newSTRM := filepath.Join(strmDir, "国漫", "NewShow.S01E01.strm")
	newSub := filepath.Join(strmDir, "国漫", "NewShow.S01E01.srt")
	if _, err := os.Stat(oldSTRM); !os.IsNotExist(err) {
		t.Fatalf("expected old STRM removed, err=%v", err)
	}
	if _, err := os.Stat(oldSub); !os.IsNotExist(err) {
		t.Fatalf("expected old subtitle moved, err=%v", err)
	}
	if _, err := os.Stat(newSTRM); err != nil {
		t.Fatalf("expected new STRM at %s: %v", newSTRM, err)
	}
	if _, err := os.Stat(newSub); err != nil {
		t.Fatalf("expected renamed subtitle at %s: %v", newSub, err)
	}
	if subDownloads.Load() != 1 {
		t.Fatalf("expected subtitle moved locally without re-download, got %d downloads", subDownloads.Load())
	}

	// 3. Life event move outside rule -> deletes both local .strm and companion .srt!
	phase.Store(2)
	if _, err := svc.Run(ctx, "incremental"); err != nil {
		t.Fatalf("incremental move-out failed: %v", err)
	}
	if _, err := os.Stat(newSTRM); !os.IsNotExist(err) {
		t.Fatalf("expected new STRM deleted after move out, err=%v", err)
	}
	if _, err := os.Stat(newSub); !os.IsNotExist(err) {
		t.Fatalf("expected subtitle deleted after move out, err=%v", err)
	}
}

func TestRunSTRMRuleOpenAPIFlatScanWithPersistentDirCache(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	strmDir := filepath.Join(tmp, "media")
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
		`INSERT INTO accounts(name, client_type, cookie_path, auth_mode, access_token, role, enabled, created_at, updated_at)
         VALUES('OpenMain','open','','open','tok','main',1,?,?)`,
		now, now,
	)

	var infoCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open/ufile/files":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"count": 1,
				"data": []any{
					map[string]any{"fid": "vid1", "pid": "102", "fn": "Matrix.mkv", "pc": "pc_m1", "fs": 4096, "sha1": "SHAM1", "fc": "1"},
				},
			})
		case "/open/folder/get_info":
			infoCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"data": map[string]any{
					"file_id":       "102",
					"file_name":     "SciFi",
					"file_category": "0",
					"paths": []any{
						map[string]any{"file_id": "0", "file_name": "根目录"},
						map[string]any{"file_id": "100", "file_name": "media"},
						map[string]any{"file_id": "101", "file_name": "movie"},
					},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfg := config.Config{STRMDir: strmDir, STRMBaseURL: "http://127.0.0.1:8090"}
	lc := lifecycle.NewService(cfg, db)
	svc := NewService(cfg, db, lc, func(_ string) *pan115.Client {
		return pan115.NewOpenClient("app", "tok", "", 0, pan115.WithEndpoints(pan115.Endpoints{ProAPI: srv.URL}))
	}, nil)

	rule := STRMRule{
		ID: 1, Name: "Media", RemotePath: "/media", RemoteFolderID: "100",
		LocalDir: strmDir, OverwritePolicy: "overwrite", Enabled: true,
	}

	// First run resolves dir 102 and caches 100/101/102 in SQLite.
	res1, err := svc.RunSTRMRule(ctx, rule)
	if err != nil || res1.Created != 1 || res1.Message != "" {
		t.Fatalf("first flat RunSTRMRule failed: %+v err=%v", res1, err)
	}
	strmPath := filepath.Join(strmDir, "movie", "SciFi", "Matrix.strm")
	if _, err := os.Stat(strmPath); err != nil {
		t.Fatalf("expected %s created: %v", strmPath, err)
	}
	if infoCalls.Load() != 1 {
		t.Fatalf("expected 1 get_info call on cold cache, got %d", infoCalls.Load())
	}

	// Second run hits persistent pan115_dir_cache -> 0 get_info calls.
	res2, err := svc.RunSTRMRule(ctx, rule)
	if err != nil || res2.Skipped != 1 {
		t.Fatalf("second flat RunSTRMRule failed: %+v err=%v", res2, err)
	}
	if infoCalls.Load() != 1 {
		t.Fatalf("expected warm SQLite dir cache with 0 extra get_info calls, got %d", infoCalls.Load())
	}

	// Invalidating parent folder 101 removes both 101 and descendant 102.
	svc.dirCache(1).InvalidateFolder(ctx, "101")
	if _, ok := svc.dirCache(1).GetDir(ctx, "102"); ok {
		t.Fatalf("expected descendant 102 invalidated after ancestor 101 invalidation")
	}
	if _, ok := svc.dirCache(1).GetDir(ctx, "100"); !ok {
		t.Fatalf("expected root 100 kept intact after invalidating child 101")
	}
}

func TestRunScheduledSkipsWithoutWatchDirs(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	db, err := database.Open(filepath.Join(tmp, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	now := database.UTCNow()
	if _, err := db.Exec(ctx,
		`INSERT INTO accounts(name, client_type, cookie_path, role, enabled, created_at, updated_at) VALUES('main','web','UID=100_A1_1; CID=c; SEID=s','main',1,?,?)`,
		now, now,
	); err != nil {
		t.Fatal(err)
	}

	var apiCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		apiCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "/behavior/detail"):
			_, _ = w.Write([]byte(`{"state":true,"data":{"count":0,"list":[]}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfg := config.Config{
		STRMDir:     filepath.Join(tmp, "strm"),
		STRMBaseURL: "http://127.0.0.1:8090",
		SyncEnabled: true,
	}
	lc := lifecycle.NewService(cfg, db)
	svc := NewService(cfg, db, lc, func(cookie string) *pan115.Client {
		return pan115.NewClient(cookie, pan115.WithEndpoints(pan115.Endpoints{WebAPI: srv.URL, ProAPI: srv.URL}))
	}, nil)

	// Without any life_event_rules or strm_rules, scheduled sync must skip without API calls.
	res, err := svc.runScheduled(ctx)
	if err != nil {
		t.Fatalf("runScheduled without watch dirs returned error: %v", err)
	}
	if res.Mode != "" || apiCalls.Load() != 0 {
		t.Fatalf("expected scheduled sync to skip without watch dirs, got res=%+v calls=%d", res, apiCalls.Load())
	}
}

func TestLifeEventWatchDirsWithoutFullSync(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	strmDir := filepath.Join(tmp, "media")
	db, err := database.Open(filepath.Join(tmp, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	now := database.UTCNow()
	if _, err := db.Exec(ctx,
		`INSERT INTO accounts(name, client_type, cookie_path, role, enabled, created_at, updated_at) VALUES('main','web','UID=100_A1_1; CID=c; SEID=s','main',1,?,?)`,
		now, now,
	); err != nil {
		t.Fatal(err)
	}

	// Configure a life-event watch directory (/Watched) AND an unrelated STRM rule (/OtherStrm).
	// Neither has ever had a full sync!
	if _, err := db.Exec(ctx, `
INSERT INTO life_event_rules(name, remote_path, remote_folder_id, local_dir, enabled, created_at, updated_at)
VALUES ('Watched', '/Watched', '100', ?, 1, ?, ?)`,
		filepath.Join(strmDir, "Watched"), now, now,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `
INSERT INTO strm_rules(name, remote_path, remote_folder_id, local_dir, overwrite_policy, enabled, created_at, updated_at)
VALUES ('OtherStrm', '/OtherStrm', '200', ?, 'overwrite', 1, ?, ?)`,
		filepath.Join(strmDir, "OtherStrm"), now, now,
	); err != nil {
		t.Fatal(err)
	}

	// Seed an indexed file OUTSIDE /Watched to verify delete events outside watch dir are ignored.
	otherSTRM := filepath.Join(strmDir, "OtherStrm", "KeepMe.strm")
	if err := os.MkdirAll(filepath.Dir(otherSTRM), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(otherSTRM, []byte("http://127.0.0.1:8090/redirect/p/pc_keep/KeepMe.mkv"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `
INSERT INTO media_files(account_id, file_id, parent_id, pick_code, source_name, original_source_name, source_path, remote_path, size, sha1, modified_at, target_path, strm_path, status, error, fingerprint, last_seen_run, created_at, updated_at)
VALUES(1, 'f_keep', '200', 'pc_keep', 'KeepMe.mkv', 'KeepMe.mkv', '/OtherStrm/KeepMe.mkv', '/OtherStrm/KeepMe.mkv', 100, 'SHA', 1, '/OtherStrm/KeepMe.mkv', ?, 'ready', '', 'fp', 'init', ?, ?)`,
		otherSTRM, now, now,
	); err != nil {
		t.Fatal(err)
	}

	futureTS := time.Now().Unix() + 10
	var phase atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/behavior/detail":
			if phase.Load() == 1 {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"state": true,
					"data": map[string]any{
						"count": 4,
						"list": []any{
							map[string]any{"id": 10, "type": 2, "file_id": "f_watched", "update_time": futureTS},
							map[string]any{"id": 11, "type": 2, "file_id": "f_other", "update_time": futureTS + 1},
							map[string]any{"id": 12, "type": 2, "file_id": "f_root", "update_time": futureTS + 2},
							map[string]any{"id": 13, "type": 22, "file_id": "f_keep", "update_time": futureTS + 3},
						},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "data": map[string]any{"count": 0, "list": []any{}}})
		case "/files/get_info":
			switch r.URL.Query().Get("file_id") {
			case "f_watched":
				_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "data": map[string]any{
					"fid": "f_watched", "pid": "100", "n": "NewFilm.mkv", "pc": "pc_w", "s": 1024, "sha": "SHAW",
					"paths": []any{map[string]any{"file_id": "100", "file_name": "Watched"}},
				}})
			case "f_other":
				_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "data": map[string]any{
					"fid": "f_other", "pid": "200", "n": "Ignored.mkv", "pc": "pc_o", "s": 1024, "sha": "SHAO",
					"paths": []any{map[string]any{"file_id": "200", "file_name": "OtherStrm"}},
				}})
			case "f_root":
				_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "data": map[string]any{
					"fid": "f_root", "pid": "0", "n": "Office.iso", "pc": "pc_r", "s": 1024, "sha": "SHAR",
					"paths": []any{},
				}})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{"state": false, "errno": 20004})
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfg := config.Config{STRMDir: strmDir, STRMBaseURL: "http://127.0.0.1:8090", SyncEnabled: true}
	lc := lifecycle.NewService(cfg, db)
	svc := NewService(cfg, db, lc, func(cookie string) *pan115.Client {
		return pan115.NewClient(cookie, pan115.WithEndpoints(pan115.Endpoints{WebAPI: srv.URL, ProAPI: srv.URL}))
	}, nil)

	// Without ANY prior full sync, first scheduled run initializes cursor to now and runs incremental (never full).
	res1, err := svc.runScheduled(ctx)
	if err != nil {
		t.Fatalf("initial runScheduled failed: %v", err)
	}
	if res1.Mode != "incremental" {
		t.Fatalf("expected incremental mode without prior full sync, got %+v", res1)
	}

	// Subsequent life events: ONLY /Watched should be processed; /OtherStrm, root /, and deletes outside /Watched ignored.
	phase.Store(1)
	res2, err := svc.runScheduled(ctx)
	if err != nil {
		t.Fatalf("second runScheduled failed: %v", err)
	}
	if res2.Mode != "incremental" || res2.Created != 1 || res2.Deleted != 0 {
		t.Fatalf("expected only 1 created (/Watched) and 0 deleted, got %+v", res2)
	}
	if _, err := os.Stat(filepath.Join(strmDir, "Watched", "NewFilm.strm")); err != nil {
		t.Fatalf("expected NewFilm.strm created: %v", err)
	}
	if _, err := os.Stat(filepath.Join(strmDir, "OtherStrm", "Ignored.strm")); !os.IsNotExist(err) {
		t.Fatalf("expected /OtherStrm event ignored when life_event_rules is configured, err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(strmDir, "Office.strm")); !os.IsNotExist(err) {
		t.Fatalf("expected root file skipped, err=%v", err)
	}
	if _, err := os.Stat(otherSTRM); err != nil {
		t.Fatalf("expected delete outside life_event_rules to keep %s: %v", otherSTRM, err)
	}
}

func TestIncrementalSkipsDefaultRootWhenNoRulesConfigured(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	strmDir := filepath.Join(tmp, "media")
	db, err := database.Open(filepath.Join(tmp, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	now := database.UTCNow()
	if _, err := db.Exec(ctx,
		`INSERT INTO accounts(name, client_type, cookie_path, role, enabled, created_at, updated_at) VALUES('main','web','UID=100_A1_1; CID=c; SEID=s','main',1,?,?)`,
		now, now,
	); err != nil {
		t.Fatal(err)
	}

	var getInfoCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/behavior/detail":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"data": map[string]any{
					"count": 1,
					"list":  []any{map[string]any{"id": 10, "type": 2, "file_id": "f_root", "update_time": 1000}},
				},
			})
		case "/files/get_info":
			getInfoCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "data": map[string]any{
				"fid": "f_root", "pid": "0", "n": "Office.iso", "pc": "pc_r", "s": 1024, "sha": "SHAR", "paths": []any{},
			}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfg := config.Config{STRMDir: strmDir, STRMBaseURL: "http://127.0.0.1:8090", SyncEnabled: true}
	lc := lifecycle.NewService(cfg, db)
	svc := NewService(cfg, db, lc, func(cookie string) *pan115.Client {
		return pan115.NewClient(cookie, pan115.WithEndpoints(pan115.Endpoints{WebAPI: srv.URL, ProAPI: srv.URL}))
	}, nil)
	if err := svc.SaveCursor(ctx, Cursor{AccountID: 1, Pan115UID: "100", LastEventID: 1, LastEventTime: 1, LastFullAt: now}); err != nil {
		t.Fatal(err)
	}

	res, err := svc.Run(ctx, "incremental")
	if err != nil {
		t.Fatalf("incremental run failed: %v", err)
	}
	if res.Created != 0 || res.Skipped != 1 || getInfoCalls.Load() != 0 {
		t.Fatalf("expected root event skipped without fetching info, got res=%+v getInfoCalls=%d", res, getInfoCalls.Load())
	}
}

func TestRunLoopHotReloadScheduleConfig(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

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
		`INSERT INTO accounts(name, client_type, cookie_path, role, enabled, created_at, updated_at) VALUES('Main','web','UID=100_A_1','main',1,?,?)`,
		now, now,
	)
	_, _ = db.Exec(ctx,
		`INSERT INTO life_event_rules(name, remote_path, remote_folder_id, local_dir, enabled, created_at, updated_at) VALUES('Watch','/Movies','',?,1,?,?)`,
		filepath.Join(tmp, "strm"), now, now,
	)

	var lifeCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/behavior/detail" {
			lifeCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "data": map[string]any{"count": 0, "list": []any{}}})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	cfg := config.Config{STRMDir: filepath.Join(tmp, "strm"), STRMBaseURL: "http://127.0.0.1:8090", SyncEnabled: false, SyncInterval: 20 * time.Millisecond}
	lc := lifecycle.NewService(cfg, db)
	svc := NewService(cfg, db, lc, func(cookie string) *pan115.Client {
		return pan115.NewClient(cookie, pan115.WithEndpoints(pan115.Endpoints{WebAPI: srv.URL, ProAPI: srv.URL}))
	}, nil)

	done := make(chan struct{})
	go func() {
		defer close(done)
		svc.RunLoop(ctx)
	}()

	time.Sleep(60 * time.Millisecond)
	if n := lifeCalls.Load(); n != 0 {
		t.Fatalf("expected 0 polls while disabled, got %d", n)
	}

	// Enable without restarting RunLoop.
	svc.SetScheduleConfig(true, 20*time.Millisecond)
	deadline := time.Now().Add(time.Second)
	for lifeCalls.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := lifeCalls.Load(); n == 0 {
		t.Fatal("expected RunLoop to start polling after SetScheduleConfig(true, ...)")
	}

	// Disable without restarting RunLoop.
	svc.SetScheduleConfig(false, 20*time.Millisecond)
	time.Sleep(40 * time.Millisecond)
	stoppedAt := lifeCalls.Load()
	time.Sleep(80 * time.Millisecond)
	if after := lifeCalls.Load(); after != stoppedAt {
		t.Fatalf("expected polling to stop after disable, before=%d after=%d", stoppedAt, after)
	}

	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("RunLoop did not stop after context cancel")
	}
}

func TestIncrementalEmptyPollNotPersisted(t *testing.T) {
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

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/behavior/detail" {
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "data": map[string]any{"count": 0, "list": []any{}}})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	cfg := config.Config{STRMDir: filepath.Join(tmp, "strm"), STRMBaseURL: "http://127.0.0.1:8090"}
	lc := lifecycle.NewService(cfg, db)
	svc := NewService(cfg, db, lc, func(cookie string) *pan115.Client {
		return pan115.NewClient(cookie, pan115.WithEndpoints(pan115.Endpoints{WebAPI: srv.URL, ProAPI: srv.URL}))
	}, nil)

	res, err := svc.Run(ctx, "incremental")
	if err != nil {
		t.Fatalf("empty incremental run failed: %v", err)
	}
	if res.LastCheckedAt == "" {
		t.Fatal("expected LastCheckedAt populated on empty incremental poll")
	}
	_, st := svc.Status()
	if st.LastCheckedAt == "" {
		t.Fatal("expected Status().LastCheckedAt populated")
	}
	var count int
	if err := db.QueryRow(ctx, `SELECT COUNT(*) FROM sync_runs`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("expected 0 persisted sync_runs for empty incremental poll, got %d err=%v", count, err)
	}
}

func TestLocalSTRMDirForPath(t *testing.T) {
	base := filepath.Join(t.TempDir(), "strm")
	got := localSTRMDirForPath(base, "/media", "/media/tv/国产剧/新聊斋 (2026) {tmdb-284200}/Season 1/新聊斋.S01E32.mkv")
	want := filepath.Join(base, "tv", "国产剧", "新聊斋 (2026) {tmdb-284200}", "Season 1")
	if got != want {
		t.Fatalf("localSTRMDirForPath() = %q, want %q", got, want)
	}
}

func TestLifeSyncSkipsSelfUploadedAndHandlesManualRename(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	strmDir := filepath.Join(tmp, "strm")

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
		`INSERT INTO accounts(name, client_type, cookie_path, role, enabled, created_at, updated_at) VALUES('Main','web','UID=1','main',1,?,?)`,
		now, now,
	)
	_, _ = db.Exec(ctx,
		`INSERT INTO life_event_rules(name, remote_path, remote_folder_id, local_dir, enabled, created_at, updated_at) VALUES('media','/media','100',?,1,?,?)`,
		strmDir, now, now,
	)
	_, _ = db.Exec(ctx,
		`INSERT INTO event_cursors(account_id, pan115_uid, last_event_id, last_event_time, last_full_at, updated_at) VALUES(1,'',1,1,'',?)`,
		now,
	)

	cfg := config.Config{STRMDir: strmDir, STRMBaseURL: "http://127.0.0.1:8090"}
	lc := lifecycle.NewService(cfg, db)
	uploaded := pan115.PanFile{
		FileID:     "u1",
		ParentID:   "200",
		Name:       "Show.S01E01.mkv",
		PickCode:   "pcu1",
		Size:       1024,
		SHA1:       "AAA",
		ModifiedAt: 1700000000,
		Path:       "/media/tv/Show (2026)/Season 1/Show.S01E01.mkv",
	}
	if created, _, err := lc.UpsertMediaAndSTRMTo(ctx, 1, uploaded, "upload", strmDir, "overwrite", "/media"); err != nil || !created {
		t.Fatalf("seed uploaded media failed: created=%v err=%v", created, err)
	}

	var getInfoCalls atomic.Int32
	var curEvents []map[string]any
	var curName = "Show.S01E01.mkv"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/behavior/detail":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"data":  map[string]any{"count": len(curEvents), "list": curEvents},
			})
		case "/files/get_info":
			getInfoCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"data": map[string]any{
					"file_id":   "u1",
					"file_name": curName,
					"pick_code": "pcu1",
					"size_byte": 1024,
					"sha1":      "AAA",
					"paths": []any{
						map[string]any{"file_id": "0", "file_name": "根目录"},
						map[string]any{"file_id": "100", "file_name": "media"},
						map[string]any{"file_id": "150", "file_name": "tv"},
						map[string]any{"file_id": "200", "file_name": "Season 1"},
					},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	svc := NewService(cfg, db, lc, func(cookie string) *pan115.Client {
		return pan115.NewClient(cookie, pan115.WithEndpoints(pan115.Endpoints{WebAPI: srv.URL, ProAPI: srv.URL}))
	}, nil)

	// 1. Upload life event for self-uploaded file is skipped; ancestors are silently backfilled.
	curEvents = []map[string]any{
		{"id": 10, "type": 2, "file_id": "u1", "file_name": "Show.S01E01.mkv", "update_time": 100},
	}
	res, err := svc.Run(ctx, "incremental")
	if err != nil {
		t.Fatalf("incremental run 1 failed: %v", err)
	}
	if res.Created != 0 || res.Updated != 0 || res.Deleted != 0 || res.Skipped != 1 {
		t.Fatalf("expected self-upload skipped (0/0/0/1), got created=%d updated=%d deleted=%d skipped=%d", res.Created, res.Updated, res.Deleted, res.Skipped)
	}
	if getInfoCalls.Load() != 1 {
		t.Fatalf("expected 1 silent GetFile call to backfill ancestors, got %d", getInfoCalls.Load())
	}
	var ancCnt int
	if err := db.QueryRow(ctx, `SELECT COUNT(*) FROM file_ancestors WHERE account_id=1 AND file_id='u1'`).Scan(&ancCnt); err != nil || ancCnt != 3 {
		t.Fatalf("expected 3 backfilled ancestors, got %d err=%v", ancCnt, err)
	}

	// 2. Second upload life event skips GetFile completely now that ancestors exist.
	curEvents = []map[string]any{
		{"id": 11, "type": 2, "file_id": "u1", "file_name": "Show.S01E01.mkv", "update_time": 101},
	}
	res, err = svc.Run(ctx, "incremental")
	if err != nil {
		t.Fatalf("incremental run 2 failed: %v", err)
	}
	if res.Created != 0 || res.Updated != 0 || res.Skipped != 1 {
		t.Fatalf("expected second self-upload skipped, got created=%d updated=%d skipped=%d", res.Created, res.Updated, res.Skipped)
	}
	if getInfoCalls.Load() != 1 {
		t.Fatalf("expected GetFile skipped when ancestors already exist, got %d calls", getInfoCalls.Load())
	}

	// 3. Manual file_rename (type 24) on the same self-uploaded file IS processed and labeled 重命名.
	curName = "Show.S01E01.REPACK.mkv"
	curEvents = []map[string]any{
		{"id": 12, "type": 24, "file_id": "u1", "file_name": curName, "update_time": 102},
	}
	res, err = svc.Run(ctx, "incremental")
	if err != nil {
		t.Fatalf("incremental run 3 failed: %v", err)
	}
	if res.Updated != 1 {
		t.Fatalf("expected manual file_rename to update STRM (updated=1), got updated=%d skipped=%d", res.Updated, res.Skipped)
	}
	if got := lifeSyncUpdateAction("file_rename"); got != "重命名" {
		t.Fatalf("lifeSyncUpdateAction(file_rename) = %q, want 重命名", got)
	}
}

func TestSubtitleExtensionsConfigurable(t *testing.T) {
	svc := NewService(config.Config{}, nil, nil, nil, nil)
	if !svc.isEligibleSubtitle("a.srt", 10) || !svc.isEligibleSubtitle("a.vtt", 10) {
		t.Fatal("expected default subtitle extensions to allow .srt and .vtt")
	}
	svc.SetSubtitleExtensions(".srt, ass")
	if !svc.isEligibleSubtitle("a.srt", 10) || !svc.isEligibleSubtitle("a.ASS", 10) {
		t.Fatal("expected configured subtitle extensions to allow .srt and .ass")
	}
	if svc.isEligibleSubtitle("a.vtt", 10) {
		t.Fatal("expected .vtt rejected when not in configured subtitle extensions")
	}
	svc.SetSubtitleExtensions("")
	if !svc.isEligibleSubtitle("a.vtt", 10) {
		t.Fatal("expected empty subtitle extension setting to fall back to defaults")
	}
}

func TestSubtitleRateLimitPausesRemainingDownloadsInRun(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	strmDir := filepath.Join(tmp, "media")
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
		`INSERT INTO accounts(name, client_type, cookie_path, role, enabled, created_at, updated_at) VALUES('Main','web','UID=99_A_1','main',1,?,?)`,
		now, now,
	)

	var downurlCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/files":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true, "count": 4,
				"data": []any{
					map[string]any{"fid": "vid1", "pid": "100", "n": "Ep1.mkv", "pc": "pc_v1", "s": 1024, "sha": "SHAV1"},
					map[string]any{"fid": "sub1", "pid": "100", "n": "Ep1.srt", "pc": "pc_s1", "s": 16, "sha": "SHAS1"},
					map[string]any{"fid": "sub2", "pid": "100", "n": "Ep2.srt", "pc": "pc_s2", "s": 16, "sha": "SHAS2"},
					map[string]any{"fid": "sub3", "pid": "100", "n": "Ep3.srt", "pc": "pc_s3", "s": 16, "sha": "SHAS3"},
				},
			})
		case "/app/chrome/downurl":
			downurlCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": false,
				"code":  770004,
				"error": "已达到当前访问上限，请稍后再试",
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cfg := config.Config{STRMDir: strmDir, PublicURL: "http://127.0.0.1:3005"}
	lc := lifecycle.NewService(cfg, db)
	factory := func(cookie string) *pan115.Client {
		return pan115.NewClient("UID=99_A_1", pan115.WithEndpoints(pan115.Endpoints{
			WebAPI: srv.URL,
			ProAPI: srv.URL,
		}))
	}
	svc := NewService(cfg, db, lc, factory, nil)
	res, err := svc.RunSTRMRule(ctx, STRMRule{
		ID:              1,
		Name:            "RLTest",
		RemotePath:      "/tv",
		RemoteFolderID:  "100",
		LocalDir:        strmDir,
		OverwritePolicy: "overwrite",
		Enabled:         true,
	})
	if err != nil {
		t.Fatalf("expected RunSTRMRule to finish video STRM generation despite subtitle rate limit: %v", err)
	}
	if res.Created != 1 {
		t.Fatalf("expected 1 video STRM created, got %d", res.Created)
	}
	if downurlCalls.Load() != 1 {
		t.Fatalf("expected circuit breaker to pause remaining subtitles after first 770004, got %d downurl calls", downurlCalls.Load())
	}
	if res.Subtitles != 0 || res.Message == "" {
		t.Fatalf("expected rate-limit skip message with subtitles=0, got subtitles=%d message=%q", res.Subtitles, res.Message)
	}
}
