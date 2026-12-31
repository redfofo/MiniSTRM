package lifecycle

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"ministrm/internal/config"
	"ministrm/internal/database"
	"ministrm/internal/pan115"
)

func TestUpsertMediaIgnoresModifiedAtOnlyDiffAndBackfillsAncestors(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	strmDir := filepath.Join(tmp, "strm")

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
		`INSERT INTO accounts(name, client_type, cookie_path, role, enabled, created_at, updated_at) VALUES('Main','web','UID=1','main',1,?,?)`,
		now, now,
	); err != nil {
		t.Fatal(err)
	}

	svc := NewService(config.Config{
		STRMDir:     strmDir,
		STRMBaseURL: "http://127.0.0.1:8090",
	}, db)

	// Simulate fresh upload: local mtime, lowercase SHA1, no AncestorIDs.
	uploaded := pan115.PanFile{
		FileID:     "f1",
		ParentID:   "p1",
		Name:       "Show.S01E26.1080p.mkv",
		PickCode:   "pc1",
		Size:       981300000,
		SHA1:       "abcdef123456",
		ModifiedAt: 1700000000,
		Path:       "/media/anime/Show (2024)/Season 1/Show.S01E26.1080p.mkv",
	}
	created, updated, err := svc.UpsertMediaAndSTRMTo(ctx, 1, uploaded, "upload", strmDir, "overwrite", "/media")
	if err != nil || !created || updated {
		t.Fatalf("expected created=true updated=false err=nil, got created=%v updated=%v err=%v", created, updated, err)
	}

	strmPath := filepath.Join(strmDir, "anime", "Show (2024)", "Season 1", "Show.S01E26.1080p.strm")
	oldTime := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(strmPath, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	// Simulate subsequent 115 life-event sync: cloud mtime differs, uppercase SHA1, AncestorIDs populated.
	fromCloud := uploaded
	fromCloud.SHA1 = "ABCDEF123456"
	fromCloud.ModifiedAt = 1700000037
	fromCloud.AncestorIDs = []string{"anc1", "p1"}
	fromCloud.Path = "media/anime/Show (2024)/Season 1/Show.S01E26.1080p.mkv"

	created, updated, err = svc.UpsertMediaAndSTRMTo(ctx, 1, fromCloud, "run-inc", strmDir, "overwrite", "/media")
	if err != nil || created || updated {
		t.Fatalf("expected no-op on ModifiedAt-only diff, got created=%v updated=%v err=%v", created, updated, err)
	}
	info, err := os.Stat(strmPath)
	if err != nil {
		t.Fatal(err)
	}
	if !info.ModTime().Equal(oldTime) {
		t.Fatalf("expected STRM file not rewritten; old=%v new=%v", oldTime, info.ModTime())
	}

	var ancCount int
	if err := db.QueryRow(ctx, `SELECT COUNT(*) FROM file_ancestors WHERE account_id=1 AND file_id='f1'`).Scan(&ancCount); err != nil {
		t.Fatal(err)
	}
	if ancCount != 2 {
		t.Fatalf("expected 2 backfilled ancestors, got %d", ancCount)
	}
	var savedMtime int64
	if err := db.QueryRow(ctx, `SELECT modified_at FROM media_files WHERE account_id=1 AND file_id='f1'`).Scan(&savedMtime); err != nil {
		t.Fatal(err)
	}
	if savedMtime != 1700000037 {
		t.Fatalf("expected modified_at synced to cloud value 1700000037, got %d", savedMtime)
	}

	// Cloud get_info omitting SHA1, Size, PickCode, or ParentID must not trigger a false update or wipe DB values.
	sparseCloud := pan115.PanFile{
		FileID:     "f1",
		Name:       "Show.S01E26.1080p.mkv",
		ModifiedAt: 1700000055,
		Path:       "/media/anime/Show (2024)/Season 1/Show.S01E26.1080p.mkv",
	}
	created, updated, err = svc.UpsertMediaAndSTRMTo(ctx, 1, sparseCloud, "run-inc2", strmDir, "overwrite", "/media")
	if err != nil || created || updated {
		t.Fatalf("expected no-op on sparse cloud metadata, got created=%v updated=%v err=%v", created, updated, err)
	}
	var savedPick, savedSHA1, savedParent string
	var savedSize int64
	if err := db.QueryRow(ctx, `SELECT pick_code, sha1, parent_id, size FROM media_files WHERE account_id=1 AND file_id='f1'`).Scan(&savedPick, &savedSHA1, &savedParent, &savedSize); err != nil {
		t.Fatal(err)
	}
	if savedPick != "pc1" || savedSHA1 != "ABCDEF123456" || savedParent != "p1" || savedSize != 981300000 {
		t.Fatalf("expected existing metadata preserved, got pick=%q sha1=%q parent=%q size=%d", savedPick, savedSHA1, savedParent, savedSize)
	}

	// Re-uploading or touching the same file without AncestorIDs must not wipe existing ancestors.
	noAnc := uploaded
	noAnc.ModifiedAt = 1700000099
	if _, _, err := svc.UpsertMediaAndSTRMTo(ctx, 1, noAnc, "upload", strmDir, "overwrite", "/media"); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(ctx, `SELECT COUNT(*) FROM file_ancestors WHERE account_id=1 AND file_id='f1'`).Scan(&ancCount); err != nil {
		t.Fatal(err)
	}
	if ancCount != 2 {
		t.Fatalf("expected ancestors preserved when item.AncestorIDs is empty, got %d", ancCount)
	}

	// Genuine rename must still report updated=true.
	renamed := fromCloud
	renamed.Name = "Show.S01E26.PROPER.1080p.mkv"
	renamed.Path = "/media/anime/Show (2024)/Season 1/Show.S01E26.PROPER.1080p.mkv"
	created, updated, err = svc.UpsertMediaAndSTRMTo(ctx, 1, renamed, "run-rename", strmDir, "overwrite", "/media")
	if err != nil || created || !updated {
		t.Fatalf("expected rename to report updated=true, got created=%v updated=%v err=%v", created, updated, err)
	}
}

func TestUpsertMediaRejectsEmptyFileID(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	db, err := database.Open(filepath.Join(tmp, "ministrm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	strmDir := filepath.Join(tmp, "strm")
	svc := NewService(config.Config{
		STRMDir:     strmDir,
		STRMBaseURL: "http://127.0.0.1:8090",
	}, db)

	_, _, err = svc.UpsertMediaAndSTRMTo(ctx, 1, pan115.PanFile{
		FileID:   "",
		PickCode: "pc1",
		Name:     "Ep1.mkv",
		Path:     "/media/tv/Show/Ep1.mkv",
	}, "upload", strmDir, "overwrite", "/media")
	if err == nil {
		t.Fatalf("expected error for empty file_id")
	}
	if _, serr := os.Stat(filepath.Join(strmDir, "tv", "Show", "Ep1.strm")); !os.IsNotExist(serr) {
		t.Fatalf("expected no STRM written for empty file_id, stat err=%v", serr)
	}

	_, _, err = svc.UpsertSubtitleFile(ctx, 1, pan115.PanFile{
		FileID:   "",
		PickCode: "pc1",
		Name:     "Ep1.ass",
		Path:     "/media/tv/Show/Ep1.ass",
	}, "upload", strmDir, "overwrite", func(context.Context) ([]byte, error) {
		return []byte("sub"), nil
	}, "/media")
	if err == nil {
		t.Fatalf("expected error for empty subtitle file_id")
	}
}
