package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"

	"ministrm/internal/config"
	"ministrm/internal/database"
	"ministrm/internal/lifecycle"
	"ministrm/internal/pan115"
	"ministrm/internal/playback"
	syncsvc "ministrm/internal/sync"
	"ministrm/internal/upload"
)

func TestAmbiguousSTRMDeletionAbortsAndEmptyListsReturnArrays(t *testing.T) {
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
	_, err = db.Exec(ctx, `INSERT INTO accounts(id, name, client_type, cookie_path, role, temp_folder_path, enabled, auth_mode, pan115_uid, created_at, updated_at) VALUES(1,'main','web','UID=100_A_1','main','/tmp',1,'cookie','100','t','t')`)
	if err != nil {
		t.Fatal(err)
	}
	// Two files share the same Film.strm path.
	_, err = db.Exec(ctx, `
INSERT INTO media_files(account_id, file_id, parent_id, pick_code, source_name, source_path, remote_path, strm_path, status, fingerprint, last_seen_run, updated_at)
VALUES
(1,'f_mkv','0','pc_mkv','Film.mkv','/Movies/Film.mkv','/Movies/Film.mkv','/media/Film.strm','ready','fp1','r1','t'),
(1,'f_mp4','0','pc_mp4','Film.mp4','/Movies/Film.mp4','/Movies/Film.mp4','/media/Film.strm','ready','fp2','r1','t')`)
	if err != nil {
		t.Fatal(err)
	}

	cfg := config.Config{STRMDir: filepath.Join(tmp, "strm")}
	lc := lifecycle.NewService(cfg, db)
	srv, err := NewServer(cfg, db, nil, nil, playback.NewService(cfg, db, nil, nil), syncsvc.NewService(cfg, db, lc, nil, nil), upload.NewService(cfg, db, lc, nil, nil), nil)
	if err != nil {
		t.Fatal(err)
	}

	_, _, _, status, merr := srv.findIndexedMediaForDeletion(ctx, "/media/Film.strm", "/Movies/Film.strm", true)
	if merr != nil || status != mediaMatchAmbiguous {
		t.Fatalf("expected mediaMatchAmbiguous, got status=%v err=%v", status, merr)
	}

	// Empty upload jobs and playback records must serialize items as [] (not null).
	for _, ep := range []string{"/api/upload/jobs", "/api/playback/records"} {
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, ep, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: expected 200, got %d %s", ep, rec.Code, rec.Body.String())
		}
		var body map[string]json.RawMessage
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if string(body["items"]) != "[]" {
			t.Fatalf("%s: expected items=[], got %s", ep, string(body["items"]))
		}
	}
}

func TestConfigSnapshotAndClearSecretRaceFreeAndAccountUIDMismatchRejected(t *testing.T) {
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
	_, err = db.Exec(ctx, `
INSERT INTO accounts(id, name, client_type, cookie_path, role, temp_folder_path, enabled, auth_mode, access_token, refresh_token, pan115_uid, created_at, updated_at)
VALUES(1,'main','web','UID=100_A_1','main','/tmp',1,'cookie_first','tok','ref','100','t','t')`)
	if err != nil {
		t.Fatal(err)
	}

	cfg := config.Config{STRMDir: filepath.Join(tmp, "strm"), EmbyAPIKey: "initial-key"}
	lc := lifecycle.NewService(cfg, db)
	srv, err := NewServer(cfg, db, nil, nil, playback.NewService(cfg, db, nil, nil), syncsvc.NewService(cfg, db, lc, nil, nil), nil, pan115.NewQRLoginManager(nil, ""))
	if err != nil {
		t.Fatal(err)
	}

	// Reject merging UID 200 Cookie into existing UID 100 main account that has OpenAPI tokens.
	payload := `{"name":"main","client_type":"web","cookie":"UID=200_B_2; CID=x; SEID=y","role":"main"}`
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/accounts", bytes.NewBufferString(payload)))
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 for UID mismatch merge, got %d %s", rec.Code, rec.Body.String())
	}

	// Concurrent configSnapshot + clear_emby_api_key must be race-free under -race.
	var wg sync.WaitGroup
	stop := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
				_ = srv.configSnapshot()
			}
		}
	}()
	for range 10 {
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, httptest.NewRequest(http.MethodPut, "/api/settings", bytes.NewBufferString(`{"values":{"clear_emby_api_key":true}}`)))
	}
	close(stop)
	wg.Wait()

	// Explicit switch_account=true must replace UID 100 -> 200 and clear old OpenAPI credentials/cache/cursor.
	_, _ = db.Exec(ctx, `INSERT INTO event_cursors(account_id, pan115_uid, last_event_id, last_event_time, updated_at) VALUES(1,'100',9,99,'t')`)
	_, _ = db.Exec(ctx, `INSERT INTO pan115_dir_cache(account_id, folder_id, parent_id, name, full_path, ancestor_ids, updated_at) VALUES(1,'d1','0','A','/A','','t')`)
	switchPayload := `{"name":"main2","client_type":"web","cookie":"UID=200_B_2; CID=x; SEID=y","role":"main","switch_account":true}`
	srec := httptest.NewRecorder()
	srv.ServeHTTP(srec, httptest.NewRequest(http.MethodPost, "/api/accounts", bytes.NewBufferString(switchPayload)))
	if srec.Code != http.StatusOK {
		t.Fatalf("expected 200 for explicit switch_account, got %d %s", srec.Code, srec.Body.String())
	}
	var uid, accessTok string
	if err := db.QueryRow(ctx, `SELECT pan115_uid, access_token FROM accounts WHERE id=1`).Scan(&uid, &accessTok); err != nil {
		t.Fatal(err)
	}
	if uid != "200" || accessTok != "" {
		t.Fatalf("expected switched uid=200 and cleared access_token, got uid=%q tok=%q", uid, accessTok)
	}
	var cursors, caches int
	_ = db.QueryRow(ctx, `SELECT COUNT(*) FROM event_cursors WHERE account_id=1`).Scan(&cursors)
	_ = db.QueryRow(ctx, `SELECT COUNT(*) FROM pan115_dir_cache WHERE account_id=1`).Scan(&caches)
	if cursors != 0 || caches != 0 {
		t.Fatalf("expected cursors and dir_cache cleared after switch, got cursors=%d caches=%d", cursors, caches)
	}
}
