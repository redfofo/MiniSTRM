package database

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

// SchemaVersion is the SQLite PRAGMA user_version written for new databases.
const SchemaVersion = 19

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
		u := url.URL{
			Scheme:   "file",
			Opaque:   url.PathEscape(filepath.ToSlash(path)),
			RawQuery: "_pragma=journal_mode(WAL)&_pragma=foreign_keys(ON)&_pragma=busy_timeout(30000)",
		}
		// Keep path separators unescaped for SQLite file URIs while escaping ?, #, %, etc.
		u.Opaque = strings.ReplaceAll(u.Opaque, "%2F", "/")
		dsn = u.String()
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

// Initialize creates all required SQLite tables.
func (db *DB) Initialize(ctx context.Context) error {
	db.writeMu.Lock()
	defer db.writeMu.Unlock()

	var currentVersion int
	if err := db.sqlDB.QueryRowContext(ctx, "PRAGMA user_version").Scan(&currentVersion); err != nil {
		return err
	}
	if _, err := db.sqlDB.ExecContext(ctx, baseSchema); err != nil {
		return fmt.Errorf("apply base schema: %w", err)
	}
	if _, err := db.sqlDB.ExecContext(ctx, uploadSchema); err != nil {
		return fmt.Errorf("apply upload schema: %w", err)
	}
	if err := ensureColumn(ctx, db.sqlDB, "sync_runs", "subtitles", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return fmt.Errorf("migrate sync_runs.subtitles: %w", err)
	}
	if err := ensureColumn(ctx, db.sqlDB, "upload_watch_rules", "delay_upload_enabled", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return fmt.Errorf("migrate upload_watch_rules.delay_upload_enabled: %w", err)
	}
	if err := ensureColumn(ctx, db.sqlDB, "upload_watch_rules", "delay_interval_minutes", "INTEGER NOT NULL DEFAULT 15"); err != nil {
		return fmt.Errorf("migrate upload_watch_rules.delay_interval_minutes: %w", err)
	}
	if err := ensureColumn(ctx, db.sqlDB, "upload_watch_rules", "delay_max_checks", "INTEGER NOT NULL DEFAULT 4"); err != nil {
		return fmt.Errorf("migrate upload_watch_rules.delay_max_checks: %w", err)
	}
	if err := ensureColumn(ctx, db.sqlDB, "upload_watch_rules", "delay_fallback_policy", "TEXT NOT NULL DEFAULT 'upload'"); err != nil {
		return fmt.Errorf("migrate upload_watch_rules.delay_fallback_policy: %w", err)
	}
	if err := ensureColumn(ctx, db.sqlDB, "upload_jobs", "rapid_checks", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return fmt.Errorf("migrate upload_jobs.rapid_checks: %w", err)
	}
	if err := ensureColumn(ctx, db.sqlDB, "upload_jobs", "delay_max_checks", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return fmt.Errorf("migrate upload_jobs.delay_max_checks: %w", err)
	}
	if err := ensureColumn(ctx, db.sqlDB, "upload_jobs", "next_check_at", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return fmt.Errorf("migrate upload_jobs.next_check_at: %w", err)
	}
	if err := ensureColumn(ctx, db.sqlDB, "upload_jobs", "local_strm_path", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return fmt.Errorf("migrate upload_jobs.local_strm_path: %w", err)
	}
	if err := ensureColumn(ctx, db.sqlDB, "accounts", "pan115_uid", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return fmt.Errorf("migrate accounts.pan115_uid: %w", err)
	}
	if err := ensureColumn(ctx, db.sqlDB, "upload_watch_rules", "config_version", "INTEGER NOT NULL DEFAULT 1"); err != nil {
		return fmt.Errorf("migrate upload_watch_rules.config_version: %w", err)
	}
	if err := ensureColumn(ctx, db.sqlDB, "upload_jobs", "rule_id", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return fmt.Errorf("migrate upload_jobs.rule_id: %w", err)
	}
	if err := ensureColumn(ctx, db.sqlDB, "upload_jobs", "rule_version", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return fmt.Errorf("migrate upload_jobs.rule_version: %w", err)
	}
	if err := ensureColumn(ctx, db.sqlDB, "upload_jobs", "oss_chunk_size", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return fmt.Errorf("migrate upload_jobs.oss_chunk_size: %w", err)
	}
	if err := ensureColumn(ctx, db.sqlDB, "upload_jobs", "source_dev", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return fmt.Errorf("migrate upload_jobs.source_dev: %w", err)
	}
	if err := ensureColumn(ctx, db.sqlDB, "upload_jobs", "source_ino", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return fmt.Errorf("migrate upload_jobs.source_ino: %w", err)
	}
	if err := ensureColumn(ctx, db.sqlDB, "upload_jobs", "staged_path", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return fmt.Errorf("migrate upload_jobs.staged_path: %w", err)
	}
	if err := ensureColumn(ctx, db.sqlDB, "upload_jobs", "hidden_at", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return fmt.Errorf("migrate upload_jobs.hidden_at: %w", err)
	}
	if err := ensureColumn(ctx, db.sqlDB, "upload_jobs", "delete_pending", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return fmt.Errorf("migrate upload_jobs.delete_pending: %w", err)
	}
	if err := ensureColumn(ctx, db.sqlDB, "upload_parts", "offset", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return fmt.Errorf("migrate upload_parts.offset: %w", err)
	}
	if err := ensureColumn(ctx, db.sqlDB, "upload_parts", "chunk_size", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return fmt.Errorf("migrate upload_parts.chunk_size: %w", err)
	}
	if err := ensureColumn(ctx, db.sqlDB, "admin_auth", "bootstrap_pending", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return fmt.Errorf("migrate admin_auth.bootstrap_pending: %w", err)
	}
	if err := ensureColumn(ctx, db.sqlDB, "main_playback_copies", "cleanup_pending", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return fmt.Errorf("migrate main_playback_copies.cleanup_pending: %w", err)
	}
	if err := ensureColumn(ctx, db.sqlDB, "main_playback_copies", "source_pan115_uid", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return fmt.Errorf("migrate main_playback_copies.source_pan115_uid: %w", err)
	}
	if err := ensureColumn(ctx, db.sqlDB, "upload_jobs", "mtime_ns", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return fmt.Errorf("migrate upload_jobs.mtime_ns: %w", err)
	}
	if err := ensureColumn(ctx, db.sqlDB, "upload_jobs", "ctime_ns", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return fmt.Errorf("migrate upload_jobs.ctime_ns: %w", err)
	}
	for _, col := range []struct{ name, def string }{
		{"emby_user_id", "TEXT NOT NULL DEFAULT ''"},
		{"user_name", "TEXT NOT NULL DEFAULT ''"},
		{"client_ip", "TEXT NOT NULL DEFAULT ''"},
		{"device_name", "TEXT NOT NULL DEFAULT ''"},
		{"device_id", "TEXT NOT NULL DEFAULT ''"},
		{"user_agent", "TEXT NOT NULL DEFAULT ''"},
		{"account_name", "TEXT NOT NULL DEFAULT ''"},
		{"file_size", "INTEGER NOT NULL DEFAULT 0"},
		{"via_proxy", "INTEGER NOT NULL DEFAULT 0"},
		{"delivery_mode", "TEXT NOT NULL DEFAULT ''"},
	} {
		if err := ensureColumn(ctx, db.sqlDB, "playback_records", col.name, col.def); err != nil {
			return fmt.Errorf("migrate playback_records.%s: %w", col.name, err)
		}
	}
	if currentVersion < SchemaVersion {
		if _, err := db.sqlDB.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version=%d;", SchemaVersion)); err != nil {
			return err
		}
	}
	return nil
}

func ensureColumn(ctx context.Context, sqlDB *sql.DB, table, column, definition string) error {
	rows, err := sqlDB.QueryContext(ctx, fmt.Sprintf("PRAGMA table_info(%s)", table))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, colType string
		var notNull, pk int
		var dflt any
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			return err
		}
		if name == column {
			return nil
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	_, err = sqlDB.ExecContext(ctx, fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", table, column, definition))
	return err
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
    auth_mode TEXT NOT NULL DEFAULT 'cookie',
    app_id TEXT NOT NULL DEFAULT '',
    access_token TEXT NOT NULL DEFAULT '',
    refresh_token TEXT NOT NULL DEFAULT '',
    token_expires_at INTEGER NOT NULL DEFAULT 0,
    pan115_uid TEXT NOT NULL DEFAULT '',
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
CREATE INDEX IF NOT EXISTS idx_media_updated_at ON media_files(updated_at DESC);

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
    cleanup_pending INTEGER NOT NULL DEFAULT 0,
    source_pan115_uid TEXT NOT NULL DEFAULT '',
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
    cleanup_pending INTEGER NOT NULL DEFAULT 0,
    source_pan115_uid TEXT NOT NULL DEFAULT '',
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

CREATE TABLE IF NOT EXISTS sync_runs (
    id TEXT PRIMARY KEY,
    mode TEXT NOT NULL,
    status TEXT NOT NULL,
    scanned INTEGER NOT NULL DEFAULT 0,
    created INTEGER NOT NULL DEFAULT 0,
    updated INTEGER NOT NULL DEFAULT 0,
    skipped INTEGER NOT NULL DEFAULT 0,
    deleted INTEGER NOT NULL DEFAULT 0,
    subtitles INTEGER NOT NULL DEFAULT 0,
    failed INTEGER NOT NULL DEFAULT 0,
    started_at TEXT NOT NULL,
    finished_at TEXT,
    message TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_sync_runs_started_at ON sync_runs(started_at DESC);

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
    client TEXT NOT NULL DEFAULT '',
    mode TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'resolved',
    link_key TEXT NOT NULL DEFAULT '',
    resolve_ms INTEGER NOT NULL DEFAULT 0,
    reuse_count INTEGER NOT NULL DEFAULT 1,
    emby_user_id TEXT NOT NULL DEFAULT '',
    user_name TEXT NOT NULL DEFAULT '',
    client_ip TEXT NOT NULL DEFAULT '',
    device_name TEXT NOT NULL DEFAULT '',
    device_id TEXT NOT NULL DEFAULT '',
    user_agent TEXT NOT NULL DEFAULT '',
    account_name TEXT NOT NULL DEFAULT '',
    file_size INTEGER NOT NULL DEFAULT 0,
    via_proxy INTEGER NOT NULL DEFAULT 0,
    delivery_mode TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    last_played_at TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_playback_records_created_at ON playback_records(created_at);
CREATE INDEX IF NOT EXISTS idx_playback_records_link_key ON playback_records(link_key, pick_code, client, mode);

CREATE TABLE IF NOT EXISTS admin_auth (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    username TEXT NOT NULL UNIQUE,
    password_hash TEXT NOT NULL,
    must_change INTEGER NOT NULL DEFAULT 1,
    bootstrap_pending INTEGER NOT NULL DEFAULT 0,
    updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS pending_local_deletes (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    target_path TEXT NOT NULL,
    kind TEXT NOT NULL DEFAULT 'strm',
    expected_size INTEGER NOT NULL DEFAULT -1,
    expected_mtime INTEGER NOT NULL DEFAULT 0,
    attempts INTEGER NOT NULL DEFAULT 0,
    last_error TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    UNIQUE(target_path, kind)
);

CREATE TABLE IF NOT EXISTS sync_retry_items (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    account_id INTEGER NOT NULL,
    file_id TEXT NOT NULL,
    item_kind TEXT NOT NULL DEFAULT 'subtitle',
    remote_path TEXT NOT NULL DEFAULT '',
    local_dir TEXT NOT NULL DEFAULT '',
    strip_prefix TEXT NOT NULL DEFAULT '',
    attempts INTEGER NOT NULL DEFAULT 0,
    last_error TEXT NOT NULL DEFAULT '',
    next_retry_at TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    UNIQUE(account_id, file_id, item_kind)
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

CREATE TABLE IF NOT EXISTS active_playback_routes (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    play_session_id TEXT NOT NULL DEFAULT '',
    item_id TEXT NOT NULL DEFAULT '',
    user_id TEXT NOT NULL DEFAULT '',
    device_id TEXT NOT NULL DEFAULT '',
    client_ip TEXT NOT NULL DEFAULT '',
    mode TEXT NOT NULL,
    seen_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_active_playback_routes_seen ON active_playback_routes(seen_at);
`

const uploadSchema = `
CREATE TABLE IF NOT EXISTS upload_jobs (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    account_id INTEGER NOT NULL DEFAULT 0,
    target_type TEXT NOT NULL DEFAULT '115',
    local_path TEXT NOT NULL,
    remote_root TEXT NOT NULL,
    remote_path TEXT NOT NULL,
    size INTEGER NOT NULL DEFAULT 0,
    sha1 TEXT NOT NULL DEFAULT '',
    mtime INTEGER NOT NULL DEFAULT 0,
    mtime_ns INTEGER NOT NULL DEFAULT 0,
    ctime_ns INTEGER NOT NULL DEFAULT 0,
    state TEXT NOT NULL DEFAULT 'pending'
        CHECK (state IN ('pending', 'uploading', 'completed', 'failed', 'skipped')),
    upload_mode TEXT NOT NULL DEFAULT '',
    attempt INTEGER NOT NULL DEFAULT 0,
    rule_id INTEGER NOT NULL DEFAULT 0,
    rule_version INTEGER NOT NULL DEFAULT 0,
    file_id TEXT NOT NULL DEFAULT '',
    pick_code TEXT NOT NULL DEFAULT '',
    oss_upload_id TEXT NOT NULL DEFAULT '',
    oss_bucket TEXT NOT NULL DEFAULT '',
    oss_object TEXT NOT NULL DEFAULT '',
    oss_chunk_size INTEGER NOT NULL DEFAULT 0,
    source_dev INTEGER NOT NULL DEFAULT 0,
    source_ino INTEGER NOT NULL DEFAULT 0,
    staged_path TEXT NOT NULL DEFAULT '',
    hidden_at TEXT NOT NULL DEFAULT '',
    delete_pending INTEGER NOT NULL DEFAULT 0,
    rapid_checks INTEGER NOT NULL DEFAULT 0,
    delay_max_checks INTEGER NOT NULL DEFAULT 0,
    next_check_at TEXT NOT NULL DEFAULT '',
    local_strm_path TEXT NOT NULL DEFAULT '',
    last_error TEXT NOT NULL DEFAULT '',
    completed_at TEXT NOT NULL DEFAULT '',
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
    offset INTEGER NOT NULL DEFAULT 0,
    chunk_size INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (job_id, part_number),
    FOREIGN KEY (job_id) REFERENCES upload_jobs(id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS upload_watch_rules (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL DEFAULT '',
    local_dir TEXT NOT NULL,
    target_type TEXT NOT NULL DEFAULT '115',
    remote_path TEXT NOT NULL,
    strm_dir TEXT NOT NULL DEFAULT '',
    delete_local INTEGER NOT NULL DEFAULT 0,
    generate_strm INTEGER NOT NULL DEFAULT 1,
    include_exts TEXT NOT NULL DEFAULT '',
    ignore_patterns TEXT NOT NULL DEFAULT '',
    delay_upload_enabled INTEGER NOT NULL DEFAULT 0,
    delay_interval_minutes INTEGER NOT NULL DEFAULT 15,
    delay_max_checks INTEGER NOT NULL DEFAULT 4,
    delay_fallback_policy TEXT NOT NULL DEFAULT 'upload',
    config_version INTEGER NOT NULL DEFAULT 1,
    enabled INTEGER NOT NULL DEFAULT 1,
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
