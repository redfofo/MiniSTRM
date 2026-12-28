package syncsvc

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"ministrm/internal/config"
	"ministrm/internal/database"
	"ministrm/internal/lifecycle"
	"ministrm/internal/pan115"
)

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
		STRMDir:       strmDir,
		STRMBaseURL:   "http://127.0.0.1:8090",
		LibraryRootID: "10",
	}
	lc := lifecycle.NewService(cfg, db)
	svc := NewService(cfg, db, lc, func(cookie string) *pan115.Client {
		return pan115.NewClient(cookie, pan115.WithEndpoints(pan115.Endpoints{WebAPI: srv.URL, ProAPI: srv.URL}))
	}, nil)

	// Step 1: auto -> full scan
	res1, err := svc.Run(ctx, "auto")
	if err != nil {
		t.Fatalf("full run: %v", err)
	}
	if res1.Mode != "full" || res1.Created != 1 {
		t.Fatalf("unexpected full result: %+v", res1)
	}
	oldSTRM := filepath.Join(strmDir, "OldMovie.strm")
	if _, err := os.Stat(oldSTRM); err != nil {
		t.Fatalf("expected OldMovie.strm created: %v", err)
	}

	// Step 2: auto -> incremental life events (delete f1, add f2)
	phase.Store(1)
	res2, err := svc.Run(ctx, "auto")
	if err != nil {
		t.Fatalf("incremental run: %v", err)
	}
	if res2.Mode != "incremental" || res2.Deleted != 1 || res2.Created != 1 {
		t.Fatalf("unexpected incremental result: %+v", res2)
	}
	if _, err := os.Stat(oldSTRM); !os.IsNotExist(err) {
		t.Fatalf("expected OldMovie.strm deleted, err=%v", err)
	}
	newSTRM := filepath.Join(strmDir, "Movies", "NewMovie.strm")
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
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"data":  map[string]any{"url": srvURL + "/sub-bytes"},
			})
		case "/sub-bytes":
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
	if err != nil || res1.Created != 1 {
		t.Fatalf("RunSTRMRule failed: %+v err=%v", res1, err)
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
