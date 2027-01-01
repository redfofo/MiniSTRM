package lifecycle

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"ministrm/internal/config"
	"ministrm/internal/database"
	"ministrm/internal/pan115"
	"ministrm/internal/strm"
)

var subtitleExtensions = map[string]struct{}{
	".srt": {}, ".ass": {}, ".ssa": {}, ".sub": {}, ".idx": {}, ".vtt": {}, ".sup": {}, ".lrc": {},
}

// IsSubtitleFile reports whether name has a supported subtitle extension.
func IsSubtitleFile(name string) bool {
	_, ok := subtitleExtensions[strings.ToLower(filepath.Ext(name))]
	return ok
}

// Service owns media_files, file_ancestors, and managed STRM file mutations together.
type Service struct {
	cfg config.Config
	db  *database.DB

	mu            sync.RWMutex
	fileMu        sync.Mutex // serializes disk write+DB commit and DB delete+disk unlink
	strmBaseURL   string
	strmDir       string
	encodeContent bool
	strmTemplate  string
}

// NewService constructs a MediaLifecycle service.
func NewService(cfg config.Config, db *database.DB) *Service {
	return &Service{
		cfg:           cfg,
		db:            db,
		strmBaseURL:   cfg.EffectiveSTRMBaseURL(),
		strmDir:       cfg.STRMDir,
		encodeContent: cfg.STRMContentEncoded,
	}
}

// SetRuntimeConfig updates STRM output base URL, default root dir, and URL encoding at runtime.
func (s *Service) SetRuntimeConfig(baseURL, strmDir string, encodeContent bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if strings.TrimSpace(baseURL) != "" {
		s.strmBaseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	}
	if strings.TrimSpace(strmDir) != "" {
		s.strmDir = strings.TrimSpace(strmDir)
	}
	s.encodeContent = encodeContent
}

// SetSTRMTemplate updates the custom STRM content template at runtime.
func (s *Service) SetSTRMTemplate(tpl string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.strmTemplate = strings.TrimSpace(tpl)
}

// STRMTemplate returns the active custom STRM content template (empty means default query format).
func (s *Service) STRMTemplate() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.strmTemplate
}

// RuntimeConfig returns the effective (baseURL, strmDir, encodeContent).
func (s *Service) RuntimeConfig() (string, string, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.strmBaseURL, s.strmDir, s.encodeContent
}

// UpsertMediaAndSTRMTo writes the STRM file into targetSTRMDir (or the default STRM dir when empty),
// honoring overwritePolicy ("overwrite" or "skip").
func (s *Service) UpsertMediaAndSTRMTo(
	ctx context.Context,
	accountID int64,
	item pan115.PanFile,
	runID string,
	targetSTRMDir string,
	overwritePolicy string,
	stripCloudPrefix ...string,
) (bool, bool, error) {
	if strings.TrimSpace(item.FileID) == "" {
		return false, false, errors.New("cannot upsert media with empty file_id")
	}
	baseURL, defaultSTRMDir, encodeContent := s.RuntimeConfig()
	if strings.TrimSpace(targetSTRMDir) == "" {
		targetSTRMDir = defaultSTRMDir
	}
	remotePath := item.Path
	if remotePath == "" {
		remotePath = item.Name
	}
	if !strings.HasPrefix(remotePath, "/") {
		remotePath = "/" + remotePath
	}
	localRel := remotePath
	if len(stripCloudPrefix) > 0 && stripCloudPrefix[0] != "" && stripCloudPrefix[0] != "/" {
		prefix := strings.TrimRight(config.NormalizeCloudPath(stripCloudPrefix[0]), "/")
		if strings.HasPrefix(localRel, prefix+"/") {
			localRel = strings.TrimPrefix(localRel, prefix+"/")
		}
	}
	strmPath, err := strm.TargetSTRMPath(targetSTRMDir, localRel)
	if err != nil {
		return false, false, err
	}
	fp := strm.MediaFingerprint(item)
	urlContent := strm.RenderPlaybackURL(s.STRMTemplate(), baseURL, item.FileID, item.PickCode, remotePath, encodeContent)

	var existingFP, existingSTRM, existingPick, existingParent, existingName, existingSHA1 string
	var existingSize int64
	err = s.db.QueryRow(ctx,
		`SELECT fingerprint, strm_path, pick_code, parent_id, source_name, sha1, size FROM media_files WHERE account_id=? AND file_id=?`,
		accountID, item.FileID,
	).Scan(&existingFP, &existingSTRM, &existingPick, &existingParent, &existingName, &existingSHA1, &existingSize)
	exists := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, false, err
	}

	// Compare content-affecting metadata so local-vs-cloud ModifiedAt differences or omitted
	// cloud fields (e.g. life-event sync following a fresh upload) do not rewrite identical STRM
	// files or report false updates.
	if exists {
		if item.PickCode == "" && existingPick != "" {
			item.PickCode = existingPick
		}
		if item.ParentID == "" && existingParent != "" {
			item.ParentID = existingParent
		}
		if item.Size <= 0 && existingSize > 0 {
			item.Size = existingSize
		}
		if item.SHA1 == "" && existingSHA1 != "" {
			item.SHA1 = existingSHA1
		}
		urlContent = strm.RenderPlaybackURL(s.STRMTemplate(), baseURL, item.FileID, item.PickCode, remotePath, encodeContent)
		fp = strm.MediaFingerprint(item)
	}
	metaChanged := !exists ||
		existingSTRM != strmPath ||
		existingPick != item.PickCode ||
		existingParent != item.ParentID ||
		existingName != item.Name ||
		existingSize != item.Size ||
		!strings.EqualFold(existingSHA1, item.SHA1)
	needWrite := metaChanged
	if !needWrite {
		if b, rerr := os.ReadFile(strmPath); rerr != nil || strings.TrimSpace(string(b)) != urlContent {
			needWrite = true
		}
	}
	if overwritePolicy == "skip" {
		if _, serr := os.Stat(strmPath); serr == nil {
			if !exists {
				// Never adopt or index a pre-existing external STRM file under skip policy.
				return false, false, nil
			}
			needWrite = false
		}
	}
	s.fileMu.Lock()
	defer s.fileMu.Unlock()
	if needWrite {
		if err := strm.AtomicWrite(strmPath, urlContent); err != nil {
			return false, false, err
		}
	}

	now := database.UTCNow()
	err = s.db.WithWrite(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
INSERT INTO media_files(
    account_id, file_id, parent_id, pick_code, source_name, original_source_name,
    source_path, remote_path, size, sha1, modified_at, target_path, strm_path,
    status, error, fingerprint, last_seen_run, created_at, updated_at
) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,'ready','',?,?,?,?)
ON CONFLICT(account_id, file_id) DO UPDATE SET
    parent_id=excluded.parent_id,
    pick_code=excluded.pick_code,
    source_name=excluded.source_name,
    source_path=excluded.source_path,
    remote_path=excluded.remote_path,
    size=excluded.size,
    sha1=excluded.sha1,
    modified_at=excluded.modified_at,
    target_path=excluded.target_path,
    strm_path=excluded.strm_path,
    status='ready',
    error='',
    fingerprint=excluded.fingerprint,
    last_seen_run=excluded.last_seen_run,
    updated_at=excluded.updated_at`,
			accountID, item.FileID, item.ParentID, item.PickCode, item.Name, item.Name,
			remotePath, remotePath, item.Size, item.SHA1, item.ModifiedAt, remotePath, strmPath,
			fp, runID, now, now,
		)
		if err != nil {
			return err
		}
		if len(item.AncestorIDs) > 0 || item.ParentID == "0" || metaChanged {
			if _, err := tx.ExecContext(ctx,
				`DELETE FROM file_ancestors WHERE account_id=? AND file_id=?`,
				accountID, item.FileID,
			); err != nil {
				return err
			}
			for _, ancID := range item.AncestorIDs {
				if ancID == "" || ancID == "0" {
					continue
				}
				if _, err := tx.ExecContext(ctx,
					`INSERT OR IGNORE INTO file_ancestors(account_id, file_id, ancestor_id) VALUES(?,?,?)`,
					accountID, item.FileID, ancID,
				); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return false, false, err
	}
	if exists && existingSTRM != "" && existingSTRM != strmPath {
		s.deleteSTRMIfUnreferenced(ctx, existingSTRM)
	}
	if !exists {
		return true, false, nil
	}
	if needWrite {
		return false, true, nil
	}
	return false, false, nil
}

// UpsertSubtitleFile downloads (or moves/renames on path change) a subtitle companion file
// alongside STRM output and persists companion_files + companion_ancestors.
// Returns (created, updated, error).
func (s *Service) UpsertSubtitleFile(
	ctx context.Context,
	accountID int64,
	item pan115.PanFile,
	runID string,
	targetSTRMDir string,
	overwritePolicy string,
	downloadFn func(context.Context) ([]byte, error),
	stripCloudPrefix ...string,
) (bool, bool, error) {
	if strings.TrimSpace(item.FileID) == "" {
		return false, false, errors.New("cannot upsert subtitle with empty file_id")
	}
	_, defaultSTRMDir, _ := s.RuntimeConfig()
	if strings.TrimSpace(targetSTRMDir) == "" {
		targetSTRMDir = defaultSTRMDir
	}
	remotePath := item.Path
	if remotePath == "" {
		remotePath = item.Name
	}
	if !strings.HasPrefix(remotePath, "/") {
		remotePath = "/" + remotePath
	}
	localRel := remotePath
	if len(stripCloudPrefix) > 0 && stripCloudPrefix[0] != "" && stripCloudPrefix[0] != "/" {
		prefix := strings.TrimRight(config.NormalizeCloudPath(stripCloudPrefix[0]), "/")
		if strings.HasPrefix(localRel, prefix+"/") {
			localRel = strings.TrimPrefix(localRel, prefix+"/")
		}
	}
	targetPath, err := strm.TargetCompanionPath(targetSTRMDir, localRel)
	if err != nil {
		return false, false, err
	}
	fp := strm.MediaFingerprint(item)

	var existingFP, existingTarget, existingSHA1 string
	var existingSize int64
	err = s.db.QueryRow(ctx,
		`SELECT fingerprint, target_path, sha1, size FROM companion_files WHERE account_id=? AND file_id=?`,
		accountID, item.FileID,
	).Scan(&existingFP, &existingTarget, &existingSHA1, &existingSize)
	exists := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, false, err
	}

	_, statErr := os.Stat(targetPath)
	fileExists := statErr == nil
	sameContent := exists && existingSHA1 != "" && existingSHA1 == item.SHA1 && existingSize == item.Size

	needDownload := !exists || !fileExists || (existingFP != fp && !sameContent)
	movedLocally := false
	if exists && existingTarget != "" && existingTarget != targetPath && sameContent {
		if _, oerr := os.Stat(existingTarget); oerr == nil {
			if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err == nil {
				if err := os.Rename(existingTarget, targetPath); err == nil {
					needDownload = false
					movedLocally = true
					strm.RemoveEmptyParentDirs(existingTarget, targetSTRMDir)
				}
			}
		}
	}
	if overwritePolicy == "skip" && fileExists && !exists {
		needDownload = false
	}

	s.fileMu.Lock()
	defer s.fileMu.Unlock()
	if needDownload {
		if downloadFn == nil {
			return false, false, errors.New("subtitle downloader unavailable")
		}
		data, derr := downloadFn(ctx)
		if derr != nil {
			return false, false, derr
		}
		if err := strm.AtomicWriteBytes(targetPath, data); err != nil {
			return false, false, err
		}
	}

	now := database.UTCNow()
	err = s.db.WithWrite(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
INSERT INTO companion_files(
    account_id, file_id, parent_id, pick_code, source_name, source_path,
    size, sha1, modified_at, kind, target_path, status, error,
    fingerprint, last_seen_run, updated_at
) VALUES(?,?,?,?,?,?,?,?,?,'subtitle',?,'ready','',?,?,?)
ON CONFLICT(account_id, file_id) DO UPDATE SET
    parent_id=excluded.parent_id,
    pick_code=excluded.pick_code,
    source_name=excluded.source_name,
    source_path=excluded.source_path,
    size=excluded.size,
    sha1=excluded.sha1,
    modified_at=excluded.modified_at,
    target_path=excluded.target_path,
    status='ready',
    error='',
    fingerprint=excluded.fingerprint,
    last_seen_run=excluded.last_seen_run,
    updated_at=excluded.updated_at`,
			accountID, item.FileID, item.ParentID, item.PickCode, item.Name, remotePath,
			item.Size, item.SHA1, item.ModifiedAt, targetPath,
			fp, runID, now,
		)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM companion_ancestors WHERE account_id=? AND file_id=?`,
			accountID, item.FileID,
		); err != nil {
			return err
		}
		for _, ancID := range item.AncestorIDs {
			if ancID == "" || ancID == "0" {
				continue
			}
			if _, err := tx.ExecContext(ctx,
				`INSERT OR IGNORE INTO companion_ancestors(account_id, file_id, ancestor_id) VALUES(?,?,?)`,
				accountID, item.FileID, ancID,
			); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return false, false, err
	}
	if exists && existingTarget != "" && existingTarget != targetPath && !movedLocally {
		s.deleteCompanionIfUnreferenced(ctx, existingTarget)
	}
	if !exists {
		return true, false, nil
	}
	if needDownload || movedLocally {
		return false, true, nil
	}
	return false, false, nil
}

// DeleteMediaTree removes a media file, companion subtitle files, or all indexed descendants
// of a folder, deleting local files only after database references are gone and unshared.
func (s *Service) DeleteMediaTree(ctx context.Context, accountID int64, fileOrFolderID string) (int, error) {
	s.fileMu.Lock()
	defer s.fileMu.Unlock()
	var targets []struct {
		fileID   string
		strmPath string
	}
	rows, err := s.db.Query(ctx, `
SELECT m.file_id, m.strm_path
FROM media_files m
WHERE m.account_id=? AND (
    m.file_id=?
    OR EXISTS (
        SELECT 1 FROM file_ancestors a
        WHERE a.account_id=m.account_id AND a.file_id=m.file_id AND a.ancestor_id=?
    )
)`, accountID, fileOrFolderID, fileOrFolderID)
	if err != nil {
		return 0, err
	}
	for rows.Next() {
		var t struct {
			fileID   string
			strmPath string
		}
		if err := rows.Scan(&t.fileID, &t.strmPath); err != nil {
			_ = rows.Close()
			return 0, err
		}
		targets = append(targets, t)
	}
	_ = rows.Close()

	var companions []struct {
		fileID     string
		targetPath string
	}
	crows, err := s.db.Query(ctx, `
SELECT c.file_id, c.target_path
FROM companion_files c
WHERE c.account_id=? AND (
    c.file_id=?
    OR EXISTS (
        SELECT 1 FROM companion_ancestors a
        WHERE a.account_id=c.account_id AND a.file_id=c.file_id AND a.ancestor_id=?
    )
)`, accountID, fileOrFolderID, fileOrFolderID)
	if err == nil {
		for crows.Next() {
			var c struct {
				fileID     string
				targetPath string
			}
			if crows.Scan(&c.fileID, &c.targetPath) == nil {
				companions = append(companions, c)
			}
		}
		_ = crows.Close()
	}

	if len(targets) == 0 && len(companions) == 0 {
		return 0, nil
	}

	err = s.db.WithWrite(ctx, func(tx *sql.Tx) error {
		now := database.UTCNow()
		for _, t := range targets {
			if t.strmPath != "" {
				var sz int64 = -1
				var mt int64
				if info, serr := os.Stat(t.strmPath); serr == nil {
					sz = info.Size()
					mt = info.ModTime().Unix()
				}
				if _, err := tx.ExecContext(ctx, `
INSERT INTO pending_local_deletes(target_path, kind, expected_size, expected_mtime, attempts, last_error, created_at, updated_at)
VALUES(?,?,?,?,0,'',?,?)
ON CONFLICT(target_path, kind) DO UPDATE SET expected_size=excluded.expected_size, expected_mtime=excluded.expected_mtime, updated_at=excluded.updated_at`,
					t.strmPath, "strm", sz, mt, now, now,
				); err != nil {
					return err
				}
			}
			if _, err := tx.ExecContext(ctx,
				`DELETE FROM media_files WHERE account_id=? AND file_id=?`,
				accountID, t.fileID,
			); err != nil {
				return err
			}
		}
		for _, c := range companions {
			if c.targetPath != "" {
				var sz int64 = -1
				var mt int64
				if info, serr := os.Stat(c.targetPath); serr == nil {
					sz = info.Size()
					mt = info.ModTime().Unix()
				}
				if _, err := tx.ExecContext(ctx, `
INSERT INTO pending_local_deletes(target_path, kind, expected_size, expected_mtime, attempts, last_error, created_at, updated_at)
VALUES(?,?,?,?,0,'',?,?)
ON CONFLICT(target_path, kind) DO UPDATE SET expected_size=excluded.expected_size, expected_mtime=excluded.expected_mtime, updated_at=excluded.updated_at`,
					c.targetPath, "companion", sz, mt, now, now,
				); err != nil {
					return err
				}
			}
			if _, err := tx.ExecContext(ctx,
				`DELETE FROM companion_files WHERE account_id=? AND file_id=?`,
				accountID, c.fileID,
			); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	var firstDelErr error
	for _, t := range targets {
		if t.strmPath != "" {
			if derr := s.deleteSTRMIfUnreferenced(ctx, t.strmPath); derr != nil && firstDelErr == nil {
				firstDelErr = derr
			}
		}
	}
	for _, c := range companions {
		if c.targetPath != "" {
			if derr := s.deleteCompanionIfUnreferenced(ctx, c.targetPath); derr != nil && firstDelErr == nil {
				firstDelErr = derr
			}
		}
	}
	return len(targets) + len(companions), firstDelErr
}

func (s *Service) deleteSTRMIfUnreferenced(ctx context.Context, strmPath string) error {
	var count int
	if err := s.db.QueryRow(ctx, `SELECT COUNT(*) FROM media_files WHERE strm_path=?`, strmPath).Scan(&count); err != nil {
		return err
	}
	if count > 0 {
		_, _ = s.db.Exec(ctx, `DELETE FROM pending_local_deletes WHERE target_path=? AND kind='strm'`, strmPath)
		return nil
	}
	err := os.Remove(strmPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		_, _ = s.db.Exec(ctx, `
UPDATE pending_local_deletes SET attempts=attempts+1, last_error=?, updated_at=?
WHERE target_path=? AND kind='strm'`, err.Error(), database.UTCNow(), strmPath)
		return err
	}
	_, _ = s.db.Exec(ctx, `DELETE FROM pending_local_deletes WHERE target_path=? AND kind='strm'`, strmPath)
	_, root, _ := s.RuntimeConfig()
	strm.RemoveEmptyParentDirs(strmPath, root)
	return nil
}

func (s *Service) deleteCompanionIfUnreferenced(ctx context.Context, targetPath string) error {
	var count int
	if err := s.db.QueryRow(ctx, `SELECT COUNT(*) FROM companion_files WHERE target_path=?`, targetPath).Scan(&count); err != nil {
		return err
	}
	if count > 0 {
		_, _ = s.db.Exec(ctx, `DELETE FROM pending_local_deletes WHERE target_path=? AND kind='companion'`, targetPath)
		return nil
	}
	err := os.Remove(targetPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		_, _ = s.db.Exec(ctx, `
UPDATE pending_local_deletes SET attempts=attempts+1, last_error=?, updated_at=?
WHERE target_path=? AND kind='companion'`, err.Error(), database.UTCNow(), targetPath)
		return err
	}
	_, _ = s.db.Exec(ctx, `DELETE FROM pending_local_deletes WHERE target_path=? AND kind='companion'`, targetPath)
	_, root, _ := s.RuntimeConfig()
	strm.RemoveEmptyParentDirs(targetPath, root)
	return nil
}

// RetryPendingLocalDeletes retries durable local STRM/companion deletions that previously failed.
func (s *Service) RetryPendingLocalDeletes(ctx context.Context) (int, error) {
	rows, err := s.db.Query(ctx, `SELECT target_path, kind, expected_size, expected_mtime FROM pending_local_deletes ORDER BY id`)
	if err != nil {
		return 0, err
	}
	type item struct {
		path  string
		kind  string
		size  int64
		mtime int64
	}
	var items []item
	for rows.Next() {
		var it item
		if rows.Scan(&it.path, &it.kind, &it.size, &it.mtime) == nil {
			items = append(items, it)
		}
	}
	_ = rows.Close()
	removed := 0
	for _, it := range items {
		// Re-check reference counts before deleting.
		table := "media_files"
		col := "strm_path"
		if it.kind == "companion" {
			table = "companion_files"
			col = "target_path"
		}
		var count int
		if err := s.db.QueryRow(ctx, `SELECT COUNT(*) FROM `+table+` WHERE `+col+`=?`, it.path).Scan(&count); err != nil {
			continue
		}
		if count > 0 {
			_, _ = s.db.Exec(ctx, `DELETE FROM pending_local_deletes WHERE target_path=? AND kind=?`, it.path, it.kind)
			continue
		}
		info, serr := os.Stat(it.path)
		if errors.Is(serr, os.ErrNotExist) {
			_, _ = s.db.Exec(ctx, `DELETE FROM pending_local_deletes WHERE target_path=? AND kind=?`, it.path, it.kind)
			removed++
			continue
		}
		if serr != nil {
			continue
		}
		// Never delete a path replaced by a different file.
		if it.size >= 0 && (info.Size() != it.size || info.ModTime().Unix() != it.mtime) {
			_, _ = s.db.Exec(ctx, `DELETE FROM pending_local_deletes WHERE target_path=? AND kind=?`, it.path, it.kind)
			continue
		}
		if rerr := os.Remove(it.path); rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
			_, _ = s.db.Exec(ctx, `UPDATE pending_local_deletes SET attempts=attempts+1, last_error=?, updated_at=? WHERE target_path=? AND kind=?`,
				rerr.Error(), database.UTCNow(), it.path, it.kind)
			continue
		}
		_, _ = s.db.Exec(ctx, `DELETE FROM pending_local_deletes WHERE target_path=? AND kind=?`, it.path, it.kind)
		_, root, _ := s.RuntimeConfig()
		strm.RemoveEmptyParentDirs(it.path, root)
		removed++
	}
	return removed, nil
}

// RefreshPlaybackURLs rewrites managed STRM files with the configured base URL/encoding,
// rolling back modified files if any write fails.
func (s *Service) RefreshPlaybackURLs(ctx context.Context, baseURL string, encodeContent bool) (int, error) {
	type record struct {
		strmPath   string
		remotePath string
		fileID     string
		pickCode   string
	}
	var records []record
	rows, err := s.db.Query(ctx,
		`SELECT strm_path, COALESCE(NULLIF(remote_path,''), source_path, target_path, source_name), file_id, pick_code FROM media_files WHERE status='ready' AND strm_path<>''`,
	)
	if err != nil {
		return 0, err
	}
	for rows.Next() {
		var r record
		if err := rows.Scan(&r.strmPath, &r.remotePath, &r.fileID, &r.pickCode); err != nil {
			_ = rows.Close()
			return 0, err
		}
		records = append(records, r)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, err
	}
	_ = rows.Close()

	type rollbackItem struct {
		path string
		prev string
	}
	var rewritten []rollbackItem
	for _, r := range records {
		if r.pickCode == "" {
			continue
		}
		prevBytes, err := os.ReadFile(r.strmPath)
		if err != nil {
			continue
		}
		next := strm.RenderPlaybackURL(s.STRMTemplate(), baseURL, r.fileID, r.pickCode, r.remotePath, encodeContent)
		if strings.TrimSpace(string(prevBytes)) == next {
			continue
		}
		if err := strm.AtomicWrite(r.strmPath, next); err != nil {
			for i := len(rewritten) - 1; i >= 0; i-- {
				_ = strm.AtomicWrite(rewritten[i].path, rewritten[i].prev)
			}
			return 0, err
		}
		rewritten = append(rewritten, rollbackItem{path: r.strmPath, prev: string(prevBytes)})
	}
	return len(rewritten), nil
}
