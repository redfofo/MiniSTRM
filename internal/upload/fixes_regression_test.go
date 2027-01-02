package upload

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ministrm/internal/config"
	"ministrm/internal/database"
	"ministrm/internal/lifecycle"
	"ministrm/internal/pan115"
)

func TestReplacedFileDuringUploadIsPreserved(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	watchDir := filepath.Join(tmp, "watch")
	if err := os.MkdirAll(watchDir, 0o755); err != nil {
		t.Fatal(err)
	}
	targetFile := filepath.Join(watchDir, "Movie.mkv")
	if err := os.WriteFile(targetFile, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	oldSum := sha1.Sum([]byte("old"))
	oldSHA1 := strings.ToUpper(hex.EncodeToString(oldSum[:]))

	replaced := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "initupload"):
			if !replaced {
				replaced = true
				replacement := filepath.Join(watchDir, ".new.tmp")
				_ = os.WriteFile(replacement, []byte("new-content"), 0o644)
				_ = os.Rename(replacement, targetFile)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state":     true,
				"status":    2,
				"file_id":   "fid_old",
				"pick_code": "pc_old",
				"sha1":      oldSHA1,
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "data": map[string]any{"cid": "100"}})
		}
	}))
	defer srv.Close()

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

	cfg := config.Config{STRMDir: filepath.Join(tmp, "strm"), UploadChunkSize: 1024 * 1024, UploadStableDuration: 50 * time.Millisecond}
	lc := lifecycle.NewService(cfg, db)
	svc := NewService(cfg, db, lc, func(cookie string) *pan115.Client {
		return pan115.NewClient(cookie, pan115.WithEndpoints(pan115.Endpoints{WebAPI: srv.URL, ProAPI: srv.URL, UplbAPI: srv.URL}))
	}, nil)

	rule := config.WatchRule{
		Name:         "Watch",
		LocalDir:     watchDir,
		TargetType:   "115",
		RemotePath:   "/Movies",
		DeleteLocal:  true,
		GenerateSTRM: false,
		IncludeExts:  config.DefaultVideoExts,
	}
	if _, err := svc.ProcessFile(ctx, rule, targetFile); err != nil {
		t.Fatalf("ProcessFile: %v", err)
	}
	got, err := os.ReadFile(targetFile)
	if err != nil {
		t.Fatalf("expected replaced file to survive, got err: %v", err)
	}
	if string(got) != "new-content" {
		t.Fatalf("expected replacement content preserved, got %q", string(got))
	}
}

func TestListJobsEmptyIsNonNilAndHiddenJobStaysDeduped(t *testing.T) {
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
	cfg := config.Config{STRMDir: filepath.Join(tmp, "strm")}
	svc := NewService(cfg, db, lifecycle.NewService(cfg, db), nil, nil)

	jobs, err := svc.ListJobs(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if jobs == nil {
		t.Fatalf("expected non-nil empty slice from ListJobs")
	}
	raw, _ := json.Marshal(jobs)
	if string(raw) != "[]" {
		t.Fatalf("expected [] JSON, got %s", string(raw))
	}

	watchDir := filepath.Join(tmp, "watch")
	_ = os.MkdirAll(watchDir, 0o755)
	f := filepath.Join(watchDir, "A.mkv")
	_ = os.WriteFile(f, []byte("abc"), 0o644)
	info, _ := os.Stat(f)

	_, err = db.Exec(ctx, `
INSERT INTO upload_jobs(account_id, target_type, local_path, remote_root, remote_path, size, mtime, state, hidden_at, created_at, updated_at)
VALUES(1,'115',?,'/Movies','/Movies/A.mkv',?,?,'completed','2027-01-01T00:00:00Z','t','t')`,
		f, info.Size(), info.ModTime().Unix())
	if err != nil {
		t.Fatal(err)
	}

	// Visible list must exclude hidden rows, while auto-enqueue dedup must still skip them.
	jobs, _ = svc.ListJobs(ctx, 10)
	if len(jobs) != 0 {
		t.Fatalf("expected hidden job excluded from ListJobs, got %d", len(jobs))
	}
	cand := pendingCandidate{
		rule:      config.WatchRule{LocalDir: watchDir, TargetType: "115", RemotePath: "/Movies"},
		localPath: f,
		size:      info.Size(),
		mtime:     info.ModTime().Unix(),
	}
	if !svc.shouldSkipAutoEnqueue(ctx, cand) {
		t.Fatalf("expected hidden completed job to remain deduplicated")
	}
}

func TestCleanupStaleStagingRemovesOrphansAndEmptyDir(t *testing.T) {
	dir := t.TempDir()
	stageDir := filepath.Join(dir, stagingDirName)
	if err := os.MkdirAll(stageDir, 0o700); err != nil {
		t.Fatal(err)
	}
	orphan := filepath.Join(stageDir, "deadbeef.mkv")
	if err := os.WriteFile(orphan, []byte("orphan"), 0o644); err != nil {
		t.Fatal(err)
	}
	if n := cleanupStaleStaging(dir); n != 1 {
		t.Fatalf("expected 1 orphan removed, got %d", n)
	}
	if _, err := os.Stat(stageDir); !os.IsNotExist(err) {
		t.Fatalf("expected empty staging dir removed, got err=%v", err)
	}
}

func TestSameSecondInPlaceOverwriteAndDelayedFilterAndIdentity(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	watchDir := filepath.Join(tmp, "watch")
	if err := os.MkdirAll(watchDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// #2: Same-length in-place overwrite inside the same Unix second must preserve the new file.
	f := filepath.Join(watchDir, "InPlace.mkv")
	oldData := []byte("AAAA-old-content")
	newData := []byte("BBBB-new-content")
	if err := os.WriteFile(f, oldData, 0o644); err != nil {
		t.Fatal(err)
	}
	baseSec := time.Unix(1700000000, 100_000_000)
	if err := os.Chtimes(f, baseSec, baseSec); err != nil {
		t.Fatal(err)
	}
	_, _, activeID, _, cleanup := stageLocalSnapshot(watchDir, f)
	defer cleanup()

	// Overwrite in place with exact same length and later nanosecond in the same second.
	if err := os.WriteFile(f, newData, 0o644); err != nil {
		t.Fatal(err)
	}
	sameSecLater := time.Unix(1700000000, 900_000_000)
	if err := os.Chtimes(f, sameSecLater, sameSecLater); err != nil {
		t.Fatal(err)
	}
	removed, changed, err := removeOriginalIfUnchanged(f, activeID, watchDir)
	if err != nil {
		t.Fatalf("removeOriginalIfUnchanged: %v", err)
	}
	if removed || !changed {
		t.Fatalf("expected in-place overwrite detected and kept, got removed=%v changed=%v", removed, changed)
	}
	got, _ := os.ReadFile(f)
	if string(got) != string(newData) {
		t.Fatalf("expected new content preserved, got %q", string(got))
	}

	// #1: dbRowMatchesFile must reject replacement with same size & same second but different inode/mtime_ns.
	idA, _, err := statFileIdentity(f)
	if err != nil {
		t.Fatal(err)
	}
	f2 := filepath.Join(watchDir, "InPlace2.mkv")
	if err := os.WriteFile(f2, newData, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(f2, sameSecLater, sameSecLater); err != nil {
		t.Fatal(err)
	}
	idB, _, err := statFileIdentity(f2)
	if err != nil {
		t.Fatal(err)
	}
	if dbRowMatchesFile(idA.size, idA.mtime, idA.mtimeNS, idA.ctimeNS, int64(idA.dev), int64(idA.ino), idB) {
		t.Fatal("expected dbRowMatchesFile to reject different inode despite same size and timestamp")
	}

	// #3: enqueueDueDelayed must stop delayed MKV when updated rule only allows .mp4.
	db, err := database.Open(filepath.Join(tmp, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	mkv := filepath.Join(watchDir, "Old.mkv")
	if err := os.WriteFile(mkv, []byte("mkv"), 0o644); err != nil {
		t.Fatal(err)
	}
	now := database.UTCNow()
	past := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339)
	if _, err := db.Exec(ctx, `
INSERT INTO upload_jobs(account_id, target_type, local_path, remote_root, remote_path, size, mtime, state, rule_id, rule_version, rapid_checks, delay_max_checks, next_check_at, created_at, updated_at)
VALUES(1,'115',?,?,?,?,?,'pending',7,1,1,3,?,?,?)`,
		mkv, "/CloudMedia", "/CloudMedia/Old.mkv", 3, 1700000000, past, now, now,
	); err != nil {
		t.Fatal(err)
	}
	svc := NewService(config.Config{}, db, nil, nil, nil)
	svc.rules = []config.WatchRule{{
		ID:            7,
		Enabled:       true,
		TargetType:    "115",
		LocalDir:      watchDir,
		RemotePath:    "/CloudMedia",
		IncludeExts:   []string{".mp4"},
		ConfigVersion: 2,
	}}
	svc.enqueueDueDelayed(ctx)
	var state string
	if err := db.QueryRow(ctx, `SELECT state FROM upload_jobs WHERE local_path=?`, mkv).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != "skipped" {
		t.Fatalf("expected delayed MKV marked skipped after filter update, got %q", state)
	}
}
