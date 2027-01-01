package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"ministrm/internal/config"
	"ministrm/internal/database"
	"ministrm/internal/lifecycle"
	"ministrm/internal/observability"
	"ministrm/internal/pan115"
	"ministrm/internal/playback"
	syncsvc "ministrm/internal/sync"
	"ministrm/internal/upload"
)

func TestRecordsCleanupEndpoints(t *testing.T) {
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

	// Seed upload_jobs: 1 uploading, 2 failed, 1 completed.
	for _, row := range []struct {
		local, state string
	}{
		{"/link/u1.mkv", "uploading"},
		{"/link/f1.mkv", "failed"},
		{"/link/f2.mkv", "failed"},
		{"/link/c1.mkv", "completed"},
	} {
		if _, err := db.Exec(ctx,
			`INSERT INTO upload_jobs(local_path, remote_root, remote_path, size, state, attempt, created_at, updated_at)
			 VALUES(?, '/media', '/media/a.mkv', 100, ?, 1, ?, ?)`,
			row.local, row.state, now, now,
		); err != nil {
			t.Fatal(err)
		}
	}
	// Seed sync_runs: 1 running, 1 completed.
	for _, row := range []struct {
		id, status string
	}{
		{"run-active", "running"},
		{"run-done", "completed"},
	} {
		if _, err := db.Exec(ctx,
			`INSERT INTO sync_runs(id, mode, status, scanned, created, updated, skipped, deleted, failed, started_at, message)
			 VALUES(?, 'incremental', ?, 1, 0, 0, 1, 0, 0, ?, '')`,
			row.id, row.status, now,
		); err != nil {
			t.Fatal(err)
		}
	}
	// Seed playback_records: 2 rows.
	for _, pc := range []string{"pc1", "pc2"} {
		if _, err := db.Exec(ctx,
			`INSERT INTO playback_records(pick_code, file_path, remote_path, client, mode, status, link_key, resolve_ms, reuse_count, created_at, last_played_at)
			 VALUES(?, '/a.mkv', '/a.mkv', 'Lenna', '115直连', 'resolved', 'lk', 100, 1, ?, ?)`,
			pc, now, now,
		); err != nil {
			t.Fatal(err)
		}
	}

	cfg := config.Config{Port: 3005, PublicURL: "http://127.0.0.1:3005", RequestTimeout: 5 * time.Second}
	lc := lifecycle.NewService(cfg, db)
	pb := playback.NewService(cfg, db, nil, nil)
	sy := syncsvc.NewService(cfg, db, lc, nil, nil)
	up := upload.NewService(cfg, db, lc, nil, nil)
	srv, err := NewServer(cfg, db, observability.NewLiveLogBuffer(50), nil, pb, sy, up, pan115.NewQRLoginManager(nil, ""))
	if err != nil {
		t.Fatal(err)
	}

	count := func(q string) int {
		var n int
		if err := db.QueryRow(ctx, q).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	decodeDeleted := func(rec *httptest.ResponseRecorder) int {
		var body struct {
			OK      bool `json:"ok"`
			Deleted int  `json:"deleted"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || !body.OK {
			t.Fatalf("unexpected body: %s (err=%v)", rec.Body.String(), err)
		}
		return body.Deleted
	}

	// Uploading job cannot be deleted.
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/upload/jobs/1", nil))
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 for active upload job delete, got %d %s", rec.Code, rec.Body.String())
	}
	// Delete one failed upload job (#2).
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/upload/jobs/2", nil))
	if rec.Code != http.StatusOK || decodeDeleted(rec) != 1 {
		t.Fatalf("expected single upload delete ok, got %d %s", rec.Code, rec.Body.String())
	}
	// Clear remaining failed upload jobs (#3); running (#1) and completed (#4) remain.
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/upload/jobs/clear", bytes.NewBufferString(`{"scope":"failed"}`)))
	if rec.Code != http.StatusOK || decodeDeleted(rec) != 1 {
		t.Fatalf("expected clear failed=1, got %d %s", rec.Code, rec.Body.String())
	}
	if got := count(`SELECT COUNT(*) FROM upload_jobs WHERE hidden_at=''`); got != 2 {
		t.Fatalf("expected 2 visible upload_jobs left (uploading+completed), got %d", got)
	}
	// Clear all finished removes completed (#4) from visible list, leaves uploading (#1) and preserves rows for dedup.
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/upload/jobs/clear", bytes.NewBufferString(`{"scope":"all"}`)))
	if rec.Code != http.StatusOK || decodeDeleted(rec) != 1 || count(`SELECT COUNT(*) FROM upload_jobs WHERE hidden_at=''`) != 1 {
		t.Fatalf("expected clear all finished to keep uploading job visible, got %d %s", rec.Code, rec.Body.String())
	}

	// Running sync run cannot be deleted; clear removes completed only.
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/sync/runs/run-active", nil))
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 for active sync run delete, got %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/sync/runs/clear", nil))
	if rec.Code != http.StatusOK || decodeDeleted(rec) != 1 || count(`SELECT COUNT(*) FROM sync_runs`) != 1 {
		t.Fatalf("expected clear sync_runs to keep running row, got %d %s", rec.Code, rec.Body.String())
	}

	// Delete one playback record then clear the rest.
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/playback/records/1", nil))
	if rec.Code != http.StatusOK || decodeDeleted(rec) != 1 {
		t.Fatalf("expected single playback delete ok, got %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/playback/records/clear", nil))
	if rec.Code != http.StatusOK || decodeDeleted(rec) != 1 || count(`SELECT COUNT(*) FROM playback_records`) != 0 {
		t.Fatalf("expected clear playback_records=0, got %d %s", rec.Code, rec.Body.String())
	}
}
