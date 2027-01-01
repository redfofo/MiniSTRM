package syncsvc

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"ministrm/internal/config"
	"ministrm/internal/database"
	"ministrm/internal/lifecycle"
	"ministrm/internal/pan115"
)

func TestOutOfScopeRenameDoesNotDeleteOtherRuleAndSubtitleDeleteWorks(t *testing.T) {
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
INSERT INTO accounts(id, name, client_type, cookie_path, role, temp_folder_path, enabled, auth_mode, created_at, updated_at)
VALUES(1,'main','web','UID=1_A_1','main','/tmp',1,'cookie','t','t')`)
	if err != nil {
		t.Fatal(err)
	}
	// Life-event watches only /A; STRM rule manages /B.
	_, _ = db.Exec(ctx, `INSERT INTO life_event_rules(name, remote_path, remote_folder_id, local_dir, enabled, created_at, updated_at) VALUES('A','/A','cidA',?,1,'t','t')`, filepath.Join(tmp, "a"))
	_, _ = db.Exec(ctx, `INSERT INTO strm_rules(name, remote_path, remote_folder_id, local_dir, overwrite_policy, enabled, created_at, updated_at) VALUES('B','/B','cidB',?,'overwrite',1,'t','t')`, filepath.Join(tmp, "b"))
	// Media indexed under /B.
	_, err = db.Exec(ctx, `
INSERT INTO media_files(account_id, file_id, parent_id, pick_code, source_name, source_path, remote_path, strm_path, status, fingerprint, last_seen_run, updated_at)
VALUES(1,'f_b','cidB','pc_b','Other.mkv','/B/Other.mkv','/B/Other.mkv',?,'ready','fp','r1','t')`, filepath.Join(tmp, "b", "Other.strm"))
	if err != nil {
		t.Fatal(err)
	}
	// Standalone subtitle indexed under /A.
	_, err = db.Exec(ctx, `
INSERT INTO companion_files(account_id, file_id, parent_id, pick_code, source_name, source_path, kind, target_path, status, fingerprint, last_seen_run, updated_at)
VALUES(1,'sub_a','cidA','pc_sub','Ep.srt','/A/Ep.srt','subtitle',?,'ready','fp_sub','r1','t')`, filepath.Join(tmp, "a", "Ep.srt"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(ctx, `INSERT INTO companion_ancestors(account_id, file_id, ancestor_id) VALUES(1,'sub_a','cidA')`)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(ctx, `INSERT INTO event_cursors(account_id, pan115_uid, last_event_id, last_event_time, updated_at) VALUES(1,'1',10,90,'t')`)
	if err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "behavior"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"data": map[string]any{
					"list": []map[string]any{
						{"id": 11, "type": 24, "file_id": "f_b", "file_name": "Other-Renamed.mkv", "update_time": 100},
						{"id": 12, "type": 22, "file_id": "sub_a", "file_name": "Ep.srt", "update_time": 101},
					},
				},
			})
		case strings.Contains(r.URL.Path, "get_info"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"data": map[string]any{
					"file_id":   "f_b",
					"parent_id": "cidB",
					"file_name": "Other-Renamed.mkv",
					"paths":     []map[string]any{{"file_id": "cidB", "file_name": "B"}},
				},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "data": map[string]any{}})
		}
	}))
	defer srv.Close()

	cfg := config.Config{STRMDir: filepath.Join(tmp, "strm")}
	lc := lifecycle.NewService(cfg, db)
	sy := NewService(cfg, db, lc, func(cookie string) *pan115.Client {
		return pan115.NewClient(cookie, pan115.WithEndpoints(pan115.Endpoints{WebAPI: srv.URL, ProAPI: srv.URL}))
	}, nil)

	res, err := sy.Run(ctx, "incremental")
	if err != nil {
		t.Fatalf("incremental run failed: %v", err)
	}
	// /B file must NOT be deleted.
	var bCount int
	_ = db.QueryRow(ctx, `SELECT COUNT(*) FROM media_files WHERE file_id='f_b'`).Scan(&bCount)
	if bCount != 1 {
		t.Fatalf("expected /B media_files row preserved, got count=%d", bCount)
	}
	// /A standalone subtitle MUST be deleted using companion_files.source_path.
	var subCount int
	_ = db.QueryRow(ctx, `SELECT COUNT(*) FROM companion_files WHERE file_id='sub_a'`).Scan(&subCount)
	if subCount != 0 || res.Deleted != 1 {
		t.Fatalf("expected /A subtitle deleted, got subCount=%d res.Deleted=%d", subCount, res.Deleted)
	}
}

func TestProcessPendingSubtitleRetriesClearsOnSuccess(t *testing.T) {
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
	_, _ = db.Exec(ctx, `INSERT INTO accounts(id, name, client_type, cookie_path, role, temp_folder_path, enabled, auth_mode, created_at, updated_at) VALUES(1,'main','web','UID=1_A_1','main','/tmp',1,'cookie','t','t')`)
	localDir := filepath.Join(tmp, "out")
	_, _ = db.Exec(ctx, `
INSERT INTO sync_retry_items(account_id, file_id, item_kind, remote_path, local_dir, strip_prefix, attempts, last_error, next_retry_at, created_at, updated_at)
VALUES(1,'sub_retry','subtitle','/Movies/Ep1.srt',?,'/Movies',1,'http 503','','t','t')`, localDir)

	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "get_info"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"data": map[string]any{
					"file_id":   "sub_retry",
					"parent_id": "10",
					"file_name": "Ep1.srt",
					"pick_code": "pc_srt",
					"file_size": 12,
				},
			})
		case strings.Contains(r.URL.Path, "downurl"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"data":  map[string]any{"url": map[string]any{"url": srvURL + "/file.srt"}},
			})
		case strings.Contains(r.URL.Path, "/file.srt"):
			_, _ = w.Write([]byte("1\n00:00:01\n"))
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "data": map[string]any{}})
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	cfg := config.Config{STRMDir: localDir}
	lc := lifecycle.NewService(cfg, db)
	sy := NewService(cfg, db, lc, func(cookie string) *pan115.Client {
		return pan115.NewClient(cookie, pan115.WithEndpoints(pan115.Endpoints{WebAPI: srv.URL, ProAPI: srv.URL}))
	}, nil)

	n, err := sy.ProcessPendingSubtitleRetries(ctx)
	if err != nil || n != 1 {
		t.Fatalf("expected 1 subtitle retry succeeded, got n=%d err=%v", n, err)
	}
	var left int
	_ = db.QueryRow(ctx, `SELECT COUNT(*) FROM sync_retry_items`).Scan(&left)
	if left != 0 {
		t.Fatalf("expected sync_retry_items empty after success, got %d", left)
	}
}
