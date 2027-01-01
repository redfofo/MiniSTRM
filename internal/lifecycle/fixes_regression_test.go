package lifecycle

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"ministrm/internal/config"
	"ministrm/internal/database"
	"ministrm/internal/pan115"
)

func TestSkipPolicyDoesNotAdoptExternalSTRM(t *testing.T) {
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
	_, err = db.Exec(ctx, `INSERT INTO accounts(id, name, client_type, cookie_path, role, temp_folder_path, enabled, auth_mode, created_at, updated_at) VALUES(1,'main','web','UID=1_A_1','main','/tmp',1,'cookie','t','t')`)
	if err != nil {
		t.Fatal(err)
	}

	strmDir := filepath.Join(tmp, "strm")
	if err := os.MkdirAll(strmDir, 0o755); err != nil {
		t.Fatal(err)
	}
	external := filepath.Join(strmDir, "Film.strm")
	if err := os.WriteFile(external, []byte("http://external.example/film"), 0o644); err != nil {
		t.Fatal(err)
	}

	lc := NewService(config.Config{STRMDir: strmDir, STRMBaseURL: "http://ministrm:3005"}, db)
	created, updated, err := lc.UpsertMediaAndSTRMTo(ctx, 1, pan115.PanFile{
		FileID: "fid1", PickCode: "pc1", Name: "Film.mkv", Path: "/Movies/Film.mkv", Size: 100,
	}, "run1", strmDir, "skip", "/Movies")
	if err != nil {
		t.Fatalf("UpsertMediaAndSTRMTo: %v", err)
	}
	if created || updated {
		t.Fatalf("expected skip not to report created/updated, got created=%v updated=%v", created, updated)
	}
	var count int
	if err := db.QueryRow(ctx, `SELECT COUNT(*) FROM media_files`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("expected external STRM not to be indexed, got %d rows", count)
	}
	got, _ := os.ReadFile(external)
	if string(got) != "http://external.example/film" {
		t.Fatalf("external STRM was modified: %q", string(got))
	}
}

func TestFailedLocalDeleteQueuedForRetry(t *testing.T) {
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
	_, err = db.Exec(ctx, `INSERT INTO accounts(id, name, client_type, cookie_path, role, temp_folder_path, enabled, auth_mode, created_at, updated_at) VALUES(1,'main','web','UID=1_A_1','main','/tmp',1,'cookie','t','t')`)
	if err != nil {
		t.Fatal(err)
	}

	strmDir := filepath.Join(tmp, "strm")
	// Occupy target STRM path with a non-empty directory so os.Remove fails.
	blocker := filepath.Join(strmDir, "Blocked.strm")
	if err := os.MkdirAll(filepath.Join(blocker, "nested"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `
INSERT INTO media_files(account_id, file_id, parent_id, pick_code, source_name, source_path, remote_path, strm_path, status, fingerprint, last_seen_run, updated_at)
VALUES(1,'f1','0','pc1','Blocked.mkv','/Blocked.mkv','/Blocked.mkv',?,'ready','fp','r1','t')`, blocker); err != nil {
		t.Fatal(err)
	}

	lc := NewService(config.Config{STRMDir: strmDir, STRMBaseURL: "http://ministrm:3005"}, db)
	n, derr := lc.DeleteMediaTree(ctx, 1, "f1")
	if n != 1 || derr == nil {
		t.Fatalf("expected index deleted=1 and non-nil fs delete error, got n=%d err=%v", n, derr)
	}
	var pending int
	if err := db.QueryRow(ctx, `SELECT COUNT(*) FROM pending_local_deletes WHERE target_path=?`, blocker).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != 1 {
		t.Fatalf("expected 1 pending_local_deletes row, got %d", pending)
	}

	// Remove blocker contents so retry succeeds.
	if err := os.RemoveAll(filepath.Join(blocker, "nested")); err != nil {
		t.Fatal(err)
	}
	// Reset expected_size check by updating to match current directory stat.
	info, _ := os.Stat(blocker)
	_, _ = db.Exec(ctx, `UPDATE pending_local_deletes SET expected_size=?, expected_mtime=? WHERE target_path=?`, info.Size(), info.ModTime().Unix(), blocker)
	removed, err := lc.RetryPendingLocalDeletes(ctx)
	if err != nil || removed != 1 {
		t.Fatalf("RetryPendingLocalDeletes: removed=%d err=%v", removed, err)
	}
	if err := db.QueryRow(ctx, `SELECT COUNT(*) FROM pending_local_deletes`).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != 0 {
		t.Fatalf("expected pending_local_deletes empty after retry, got %d", pending)
	}
}
