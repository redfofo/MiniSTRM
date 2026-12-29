package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

// SchemaVersion matches MiniSTRM Python's current SQLite schema version.
const SchemaVersion = 16

// UTCNow returns an ISO-8601 UTC timestamp matching Python's datetime.now(UTC).isoformat().
func UTCNow() string {
	return time.Now().UTC().Format(time.RFC3339Nano)
}

// DB wraps SQLite with WAL mode, foreign keys, and a dedicated writer mutex to prevent SQLITE_BUSY.
type DB struct {
	path    string
	sqlDB   *sql.DB
	writeMu sync.Mutex
}

// Open opens or creates the SQLite database with WAL and foreign-key enforcement.
func Open(path string) (*DB, error) {
	if path != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return nil, fmt.Errorf("create db dir: %w", err)
		}
	}
	dsn := path
	if path != ":memory:" {
		dsn = fmt.Sprintf("file:%s?_pragma=journal_mode(WAL)&_pragma=foreign_keys(ON)&_pragma=busy_timeout(30000)", path)
	}
	sqlDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	sqlDB.SetMaxOpenConns(1)
	sqlDB.SetMaxIdleConns(1)
	if _, err := sqlDB.Exec("PRAGMA foreign_keys=ON; PRAGMA busy_timeout=30000;"); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("configure sqlite pragmas: %w", err)
	}
	if path != ":memory:" {
		if _, err := sqlDB.Exec("PRAGMA journal_mode=WAL;"); err != nil {
			_ = sqlDB.Close()
			return nil, fmt.Errorf("enable WAL: %w", err)
		}
	}
	return &DB{path: path, sqlDB: sqlDB}, nil
}

// Close closes the underlying SQLite handle.
func (db *DB) Close() error {
	return db.sqlDB.Close()
}

// Raw exposes the underlying *sql.DB for read queries.
func (db *DB) Raw() *sql.DB {
	return db.sqlDB
}

// WithWrite executes fn while holding the process-level write lock.
func (db *DB) WithWrite(ctx context.Context, fn func(tx *sql.Tx) error) error {
	db.writeMu.Lock()
	defer db.writeMu.Unlock()
	tx, err := db.sqlDB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// Exec executes a single write statement serialized by writeMu.
func (db *DB) Exec(ctx context.Context, query string, args ...any) (sql.Result, error) {
	db.writeMu.Lock()
	defer db.writeMu.Unlock()
	return db.sqlDB.ExecContext(ctx, query, args...)
}

// QueryRow runs a single-row read query.
func (db *DB) QueryRow(ctx context.Context, query string, args ...any) *sql.Row {
	return db.sqlDB.QueryRowContext(ctx, query, args...)
}

// Query runs a multi-row read query.
func (db *DB) Query(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	return db.sqlDB.QueryContext(ctx, query, args...)
}

// Initialize creates all MiniSTRM v16 compatible tables plus the Go upload_jobs table.
func (db *DB) Initialize(ctx context.Context) error {
	db.writeMu.Lock()
	defer db.writeMu.Unlock()

	var currentVersion int
	if err := db.sqlDB.QueryRowContext(ctx, "PRAGMA user_version").Scan(&currentVersion); err != nil {
		return err
	}
	if currentVersion > 0 && currentVersion < SchemaVersion && db.path != ":memory:" {
		if err := db.backupLocked(currentVersion); err != nil {
			return fmt.Errorf("backup pre-migration db: %w", err)
		}
	}
	if _, err := db.sqlDB.ExecContext(ctx, baseSchema); err != nil {
		return fmt.Errorf("apply base schema: %w", err)
	}
	if _, err := db.sqlDB.ExecContext(ctx, uploadSchema); err != nil {
		return fmt.Errorf("apply upload schema: %w", err)
	}
	if currentVersion == 0 {
		if _, err := db.sqlDB.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version=%d;", SchemaVersion)); err != nil {
			return err
		}
	}
	// Additive columns for official 115 Open API accounts & CD2 upload targets (safe for existing v16 DBs).
	for _, ddl := range []string{
		`ALTER TABLE accounts ADD COLUMN auth_mode TEXT NOT NULL DEFAULT 'cookie'`,
		`ALTER TABLE accounts ADD COLUMN app_id TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE accounts ADD COLUMN access_token TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE accounts ADD COLUMN refresh_token TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE accounts ADD COLUMN token_expires_at INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE upload_watch_rules ADD COLUMN target_type TEXT NOT NULL DEFAULT '115'`,
		`ALTER TABLE upload_jobs ADD COLUMN target_type TEXT NOT NULL DEFAULT '115'`,
		`ALTER TABLE upload_jobs ADD COLUMN upload_mode TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE upload_jobs ADD COLUMN completed_at TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE playback_records ADD COLUMN resolve_ms INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE sync_runs ADD COLUMN deleted INTEGER NOT NULL DEFAULT 0`,
	} {
		_, _ = db.sqlDB.ExecContext(ctx, ddl)
	}
	// Remove historical no-op incremental polls so sync history only holds meaningful runs.
	_, _ = db.sqlDB.ExecContext(ctx,
		`DELETE FROM sync_runs WHERE mode='incremental' AND status='completed' AND scanned=0 AND created=0 AND updated=0 AND skipped=0 AND deleted=0 AND failed=0`,
	)
	return nil
}

func (db *DB) backupLocked(version int) error {
	backupPath := fmt.Sprintf("%s.v%d.bak", db.path, version)
	if _, err := os.Stat(backupPath); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	_, err := db.sqlDB.Exec("VACUUM INTO ?", backupPath)
	if err != nil {
		return err
	}
	_ = os.Chmod(backupPath, 0o600)
	return nil
}

const baseSchema = `
CREATE TABLE IF NOT EXISTS accounts (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL,
    client_type TEXT NOT NULL,
    cookie_path TEXT NOT NULL DEFAULT '',
    role TEXT NOT NULL DEFAULT 'main' CHECK (role IN ('main', 'sub')),
    temp_folder_path TEXT NOT NULL DEFAULT '/ministrm/临时',
    enabled INTEGER NOT NULL DEFAULT 1,
    last_full_at TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_accounts_single_main
    ON accounts(role) WHERE role='main';

CREATE TABLE IF NOT EXISTS media_files (
    account_id INTEGER NOT NULL,
    file_id TEXT NOT NULL,
    parent_id TEXT NOT NULL,
    pick_code TEXT NOT NULL,
    source_name TEXT NOT NULL,
    original_source_name TEXT NOT NULL DEFAULT '',
    source_path TEXT NOT NULL,
    remote_path TEXT NOT NULL DEFAULT '',
    size INTEGER NOT NULL DEFAULT 0,
    sha1 TEXT NOT NULL DEFAULT '',
    modified_at INTEGER NOT NULL DEFAULT 0,
    media_type TEXT NOT NULL DEFAULT '',
    tmdb_id INTEGER,
    title TEXT NOT NULL DEFAULT '',
    year INTEGER,
    season INTEGER,
    episode INTEGER,
    episode_end INTEGER,
    edition TEXT NOT NULL DEFAULT '',
    quality_profile TEXT NOT NULL DEFAULT '{}',
    quality_source_confidence TEXT NOT NULL DEFAULT 'unknown'
        CHECK (quality_source_confidence IN ('original', 'derived', 'unknown')),
    target_path TEXT NOT NULL DEFAULT '',
    strm_path TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'pending',
    error TEXT NOT NULL DEFAULT '',
    fingerprint TEXT NOT NULL,
    last_seen_run TEXT NOT NULL,
    created_at TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL,
    PRIMARY KEY (account_id, file_id),
    FOREIGN KEY (account_id) REFERENCES accounts(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_media_pick_code ON media_files(pick_code);
CREATE INDEX IF NOT EXISTS idx_media_seen_run ON media_files(last_seen_run);
CREATE INDEX IF NOT EXISTS idx_media_strm_path ON media_files(strm_path);

CREATE TABLE IF NOT EXISTS emby_user_bindings (
    emby_user_id TEXT PRIMARY KEY,
    account_id INTEGER NOT NULL UNIQUE,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    FOREIGN KEY (account_id) REFERENCES accounts(id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS playback_transfers (
    source_account_id INTEGER NOT NULL,
    source_file_id TEXT NOT NULL,
    target_account_id INTEGER NOT NULL,
    source_pick_code TEXT NOT NULL,
    source_name TEXT NOT NULL,
    source_size INTEGER NOT NULL DEFAULT 0,
    source_sha1 TEXT NOT NULL DEFAULT '',
    target_folder_path TEXT NOT NULL DEFAULT '/ministrm/临时',
    target_file_id TEXT NOT NULL,
    target_pick_code TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    PRIMARY KEY (source_account_id, source_file_id, target_account_id),
    FOREIGN KEY (source_account_id) REFERENCES accounts(id) ON DELETE CASCADE,
    FOREIGN KEY (target_account_id) REFERENCES accounts(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_playback_transfers_target
    ON playback_transfers(target_account_id);

CREATE TABLE IF NOT EXISTS main_playback_copies (
    source_account_id INTEGER NOT NULL,
    source_file_id TEXT NOT NULL,
    playback_identity TEXT NOT NULL,
    source_pick_code TEXT NOT NULL,
    source_name TEXT NOT NULL,
    source_size INTEGER NOT NULL DEFAULT 0,
    source_sha1 TEXT NOT NULL DEFAULT '',
    target_folder_path TEXT NOT NULL DEFAULT '/ministrm/临时/复制播放',
    target_file_id TEXT NOT NULL,
    target_pick_code TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    PRIMARY KEY (source_account_id, source_file_id, playback_identity),
    FOREIGN KEY (source_account_id) REFERENCES accounts(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_main_playback_copies_source
    ON main_playback_copies(source_account_id, source_file_id);

CREATE TABLE IF NOT EXISTS file_ancestors (
    account_id INTEGER NOT NULL,
    file_id TEXT NOT NULL,
    ancestor_id TEXT NOT NULL,
    PRIMARY KEY (account_id, file_id, ancestor_id),
    FOREIGN KEY (account_id, file_id) REFERENCES media_files(account_id, file_id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_file_ancestor ON file_ancestors(account_id, ancestor_id);

CREATE TABLE IF NOT EXISTS companion_files (
    account_id INTEGER NOT NULL,
    file_id TEXT NOT NULL,
    parent_id TEXT NOT NULL,
    pick_code TEXT NOT NULL,
    source_name TEXT NOT NULL,
    source_path TEXT NOT NULL,
    size INTEGER NOT NULL DEFAULT 0,
    sha1 TEXT NOT NULL DEFAULT '',
    modified_at INTEGER NOT NULL DEFAULT 0,
    kind TEXT NOT NULL,
    target_path TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'pending',
    error TEXT NOT NULL DEFAULT '',
    fingerprint TEXT NOT NULL,
    last_seen_run TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    PRIMARY KEY (account_id, file_id),
    FOREIGN KEY (account_id) REFERENCES accounts(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_companion_parent ON companion_files(account_id, parent_id);
CREATE INDEX IF NOT EXISTS idx_companion_seen_run ON companion_files(last_seen_run);
CREATE INDEX IF NOT EXISTS idx_companion_target ON companion_files(target_path);

CREATE TABLE IF NOT EXISTS companion_ancestors (
    account_id INTEGER NOT NULL,
    file_id TEXT NOT NULL,
    ancestor_id TEXT NOT NULL,
    PRIMARY KEY (account_id, file_id, ancestor_id),
    FOREIGN KEY (account_id, file_id) REFERENCES companion_files(account_id, file_id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_companion_ancestor ON companion_ancestors(account_id, ancestor_id);

CREATE TABLE IF NOT EXISTS organize_records (
    run_id TEXT NOT NULL,
    account_id INTEGER NOT NULL,
    file_id TEXT NOT NULL,
    pick_code TEXT NOT NULL,
    source_parent_id TEXT NOT NULL,
    source_name TEXT NOT NULL,
    source_path TEXT NOT NULL,
    source_remote_path TEXT NOT NULL DEFAULT '',
    target_remote_path TEXT NOT NULL DEFAULT '',
    remote_path TEXT NOT NULL DEFAULT '',
    size INTEGER NOT NULL DEFAULT 0,
    sha1 TEXT NOT NULL DEFAULT '',
    target_parent_id TEXT NOT NULL DEFAULT '',
    target_name TEXT NOT NULL DEFAULT '',
    target_path TEXT NOT NULL DEFAULT '',
    media_type TEXT NOT NULL DEFAULT '',
    tmdb_id INTEGER,
    title TEXT NOT NULL DEFAULT '',
    year INTEGER,
    season INTEGER,
    episode INTEGER,
    episode_end INTEGER,
    edition TEXT NOT NULL DEFAULT '',
    original_source_name TEXT NOT NULL DEFAULT '',
    quality_profile TEXT NOT NULL DEFAULT '{}',
    quality_source_confidence TEXT NOT NULL DEFAULT 'unknown'
        CHECK (quality_source_confidence IN ('original', 'derived', 'unknown')),
    retirement_file_ids TEXT NOT NULL DEFAULT '[]',
    retirement_snapshots TEXT NOT NULL DEFAULT '{}',
    status TEXT NOT NULL DEFAULT 'planned',
    error TEXT NOT NULL DEFAULT '',
    moved INTEGER NOT NULL DEFAULT 0,
    renamed INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    PRIMARY KEY (run_id, account_id, file_id),
    FOREIGN KEY (account_id) REFERENCES accounts(id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS sync_runs (
    id TEXT PRIMARY KEY,
    mode TEXT NOT NULL,
    status TEXT NOT NULL,
    scanned INTEGER NOT NULL DEFAULT 0,
    created INTEGER NOT NULL DEFAULT 0,
    updated INTEGER NOT NULL DEFAULT 0,
    skipped INTEGER NOT NULL DEFAULT 0,
    deleted INTEGER NOT NULL DEFAULT 0,
    failed INTEGER NOT NULL DEFAULT 0,
    pending INTEGER NOT NULL DEFAULT 0,
    started_at TEXT NOT NULL,
    finished_at TEXT,
    message TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS event_cursors (
    account_id INTEGER PRIMARY KEY,
    pan115_uid TEXT NOT NULL DEFAULT '',
    last_event_id INTEGER NOT NULL DEFAULT 0,
    last_event_time INTEGER NOT NULL DEFAULT 0,
    last_full_at TEXT,
    updated_at TEXT NOT NULL,
    FOREIGN KEY (account_id) REFERENCES accounts(id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS playback_records (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    pick_code TEXT NOT NULL,
    file_path TEXT NOT NULL DEFAULT '',
    remote_path TEXT NOT NULL DEFAULT '',
    title TEXT NOT NULL DEFAULT '',
    source_name TEXT NOT NULL DEFAULT '',
    media_type TEXT NOT NULL DEFAULT '',
    client TEXT NOT NULL DEFAULT '',
    mode TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'resolved',
    link_key TEXT NOT NULL DEFAULT '',
    resolve_ms INTEGER NOT NULL DEFAULT 0,
    reuse_count INTEGER NOT NULL DEFAULT 1,
    created_at TEXT NOT NULL,
    last_played_at TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_playback_records_created_at ON playback_records(created_at);

CREATE TABLE IF NOT EXISTS admin_auth (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    username TEXT NOT NULL UNIQUE,
    password_hash TEXT NOT NULL,
    must_change INTEGER NOT NULL DEFAULT 1,
    updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS auth_sessions (
    token_hash TEXT PRIMARY KEY,
    username TEXT NOT NULL,
    expires_at REAL NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_auth_sessions_expires_at ON auth_sessions(expires_at);

CREATE TABLE IF NOT EXISTS pan115_dir_cache (
    account_id INTEGER NOT NULL,
    folder_id TEXT NOT NULL,
    parent_id TEXT NOT NULL DEFAULT '',
    name TEXT NOT NULL DEFAULT '',
    full_path TEXT NOT NULL DEFAULT '',
    ancestor_ids TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL,
    PRIMARY KEY (account_id, folder_id),
    FOREIGN KEY (account_id) REFERENCES accounts(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_pan115_dir_cache_parent ON pan115_dir_cache(account_id, parent_id);
`

const uploadSchema = `
CREATE TABLE IF NOT EXISTS upload_jobs (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    account_id INTEGER NOT NULL DEFAULT 0,
    local_path TEXT NOT NULL,
    remote_root TEXT NOT NULL,
    remote_path TEXT NOT NULL,
    size INTEGER NOT NULL DEFAULT 0,
    sha1 TEXT NOT NULL DEFAULT '',
    mtime INTEGER NOT NULL DEFAULT 0,
    state TEXT NOT NULL DEFAULT 'pending'
        CHECK (state IN ('pending', 'uploading', 'completed', 'failed', 'skipped')),
    attempt INTEGER NOT NULL DEFAULT 0,
    file_id TEXT NOT NULL DEFAULT '',
    pick_code TEXT NOT NULL DEFAULT '',
    oss_upload_id TEXT NOT NULL DEFAULT '',
    oss_bucket TEXT NOT NULL DEFAULT '',
    oss_object TEXT NOT NULL DEFAULT '',
    last_error TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    UNIQUE(local_path, remote_path)
);
CREATE INDEX IF NOT EXISTS idx_upload_jobs_state ON upload_jobs(state, updated_at);

CREATE TABLE IF NOT EXISTS upload_parts (
    job_id INTEGER NOT NULL,
    part_number INTEGER NOT NULL,
    etag TEXT NOT NULL,
    size INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (job_id, part_number),
    FOREIGN KEY (job_id) REFERENCES upload_jobs(id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS upload_watch_rules (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL DEFAULT '',
    local_dir TEXT NOT NULL,
    remote_path TEXT NOT NULL,
    strm_dir TEXT NOT NULL DEFAULT '',
    delete_local INTEGER NOT NULL DEFAULT 0,
    generate_strm INTEGER NOT NULL DEFAULT 1,
    include_exts TEXT NOT NULL DEFAULT '',
    ignore_patterns TEXT NOT NULL DEFAULT '',
    enabled INTEGER NOT NULL DEFAULT 1,
    last_full_at TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS strm_rules (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL DEFAULT '',
    remote_path TEXT NOT NULL,
    remote_folder_id TEXT NOT NULL DEFAULT '',
    local_dir TEXT NOT NULL,
    overwrite_policy TEXT NOT NULL DEFAULT 'overwrite'
        CHECK (overwrite_policy IN ('overwrite', 'skip')),
    enabled INTEGER NOT NULL DEFAULT 1,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS life_event_rules (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL DEFAULT '',
    remote_path TEXT NOT NULL,
    remote_folder_id TEXT NOT NULL DEFAULT '',
    local_dir TEXT NOT NULL,
    enabled INTEGER NOT NULL DEFAULT 1,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS app_settings (
    key TEXT PRIMARY KEY,
    value TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
`
