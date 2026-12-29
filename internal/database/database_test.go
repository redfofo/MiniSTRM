package database

import (
	"context"
	"path/filepath"
	"testing"
)

func TestInitializeAndSingleMainAccount(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "ministrm.db")
	db, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()

	if err := db.Initialize(ctx); err != nil {
		t.Fatalf("Initialize: %v", err)
	}

	var version int
	if err := db.QueryRow(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		t.Fatalf("query user_version: %v", err)
	}
	if version != SchemaVersion {
		t.Fatalf("got user_version=%d, want %d", version, SchemaVersion)
	}

	now := UTCNow()
	if _, err := db.Exec(ctx,
		`INSERT INTO accounts(name, client_type, cookie_path, role, created_at, updated_at) VALUES(?,?,?,?,?,?)`,
		"Main", "web", "/tmp/c1", "main", now, now,
	); err != nil {
		t.Fatalf("insert main account: %v", err)
	}
	if _, err := db.Exec(ctx,
		`INSERT INTO accounts(name, client_type, cookie_path, role, created_at, updated_at) VALUES(?,?,?,?,?,?)`,
		"Main2", "web", "/tmp/c2", "main", now, now,
	); err == nil {
		t.Fatal("expected unique main account constraint error, got nil")
	}

	if _, err := db.Exec(ctx,
		`INSERT INTO upload_jobs(local_path, remote_root, remote_path, size, state, created_at, updated_at) VALUES(?,?,?,?,?,?,?)`,
		"/watch/a.mkv", "/Movies", "/Movies/a.mkv", 1024, "pending", now, now,
	); err != nil {
		t.Fatalf("insert upload job: %v", err)
	}
}

func TestInitializeMigratesSyncRunsSubtitlesColumn(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "legacy.db")
	db, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()

	// Create a legacy sync_runs table without the subtitles column.
	if _, err := db.Exec(ctx, `CREATE TABLE sync_runs (
		id TEXT PRIMARY KEY,
		mode TEXT NOT NULL,
		status TEXT NOT NULL,
		scanned INTEGER NOT NULL DEFAULT 0,
		created INTEGER NOT NULL DEFAULT 0,
		updated INTEGER NOT NULL DEFAULT 0,
		skipped INTEGER NOT NULL DEFAULT 0,
		deleted INTEGER NOT NULL DEFAULT 0,
		failed INTEGER NOT NULL DEFAULT 0,
		started_at TEXT NOT NULL,
		finished_at TEXT,
		message TEXT NOT NULL DEFAULT ''
	)`); err != nil {
		t.Fatalf("create legacy sync_runs: %v", err)
	}
	if err := db.Initialize(ctx); err != nil {
		t.Fatalf("Initialize migration: %v", err)
	}
	var subs int
	if _, err := db.Exec(ctx, `INSERT INTO sync_runs(id, mode, status, started_at, subtitles) VALUES('r1','strm:/','completed',?,3)`, UTCNow()); err != nil {
		t.Fatalf("insert with migrated subtitles column: %v", err)
	}
	if err := db.QueryRow(ctx, `SELECT subtitles FROM sync_runs WHERE id='r1'`).Scan(&subs); err != nil || subs != 3 {
		t.Fatalf("expected subtitles=3, got %d err=%v", subs, err)
	}
}
