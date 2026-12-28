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
