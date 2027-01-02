package playback

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"strings"
	"sync"
	"time"

	"ministrm/internal/config"
	"ministrm/internal/database"
	"ministrm/internal/emby"
	"ministrm/internal/pan115"
)

const playbackSessionTTL = 12 * time.Hour

// PlaybackError carries an HTTP status code and user-safe message.
type PlaybackError struct {
	StatusCode int
	Message    string
}

func (e *PlaybackError) Error() string { return e.Message }

// Delivery is a resolved playback decision returned to HTTP handlers.
type Delivery struct {
	PickCode string
	FilePath string
	FileName string
	Context  PlaybackRequestContext
	Link     pan115.DownloadLink
	Target   playbackTarget
}

// CanRedirect reports whether the client can follow a 302 directly to the 115 CDN.
func (d Delivery) CanRedirect() bool {
	if d.Link.URL == "" {
		return false
	}
	for k, v := range d.Link.Headers {
		if strings.EqualFold(k, "user-agent") && v == d.Context.UserAgent {
			continue
		}
		return false
	}
	return true
}

// Mode returns the Chinese delivery mode label matching Python MiniSTRM logs.
func (d Delivery) Mode() string {
	if d.Target.IsCopy {
		if d.CanRedirect() {
			return "复制播放"
		}
		return "复制代理"
	}
	if d.CanRedirect() {
		return "115直连"
	}
	return "115代理"
}

type mediaSource struct {
	AccountID   int64
	AccountName string
	CookiePath  string
	DownloadRef string
	FileID      string
	PickCode    string
	Name        string
	Size        int64
	SHA1        string
	RemotePath  string
	SourcePath  string
}

type playbackTarget struct {
	AccountID        int64
	AccountName      string
	CookiePath       string
	DownloadRef      string
	PickCode         string
	IsSub            bool
	IsCopy           bool
	PlaybackIdentity string
}

type cacheEntry struct {
	link      pan115.DownloadLink
	expiresAt time.Time
}

type activeSession struct {
	sourceKey    string
	requiresCopy bool
	lastSeen     time.Time
}

type inflightCall struct {
	done chan struct{}
	link pan115.DownloadLink
	err  error
}

// Binding represents an emby_user_bindings record joined with account metadata.
type Binding struct {
	EmbyUserID string `json:"emby_user_id"`
	AccountID  int64  `json:"account_id"`
	Name       string `json:"name"`
	Enabled    bool   `json:"enabled"`
	CreatedAt  string `json:"created_at"`
	UpdatedAt  string `json:"updated_at"`
}

// PlaybackRecord represents a playback_records history entry.
type PlaybackRecord struct {
	ID           int64  `json:"id"`
	PickCode     string `json:"pick_code"`
	FilePath     string `json:"file_path"`
	Client       string `json:"client"`
	Mode         string `json:"mode"`
	Status       string `json:"status"`
	ResolveMS    int64  `json:"resolve_ms"`
	ReuseCount   int    `json:"reuse_count"`
	EmbyUserID   string `json:"emby_user_id"`
	UserName     string `json:"user_name"`
	ClientIP     string `json:"client_ip"`
	DeviceName   string `json:"device_name"`
	DeviceID     string `json:"device_id"`
	UserAgent    string `json:"user_agent"`
	AccountName  string `json:"account_name"`
	FileSize     int64  `json:"file_size"`
	ViaProxy     bool   `json:"via_proxy"`
	DeliveryMode string `json:"delivery_mode"`
	CreatedAt    string `json:"created_at"`
	LastPlayedAt string `json:"last_played_at"`
}

// PlaybackRecordMeta holds enriched metadata persisted for a playback resolution event.
type PlaybackRecordMeta struct {
	PickCode     string
	FilePath     string
	Client       string
	Mode         string
	LinkURL      string
	ResolveMS    int64
	EmbyUserID   string
	UserName     string
	ClientIP     string
	DeviceName   string
	DeviceID     string
	UserAgent    string
	AccountName  string
	FileSize     int64
	ViaProxy     bool
	DeliveryMode string
}

type keyedLock struct {
	mu   sync.Mutex
	refs int
}

// Service owns multi-account selection, multi-device copy leasing, SHA1 transfer,
// direct-link caching, session tracking, and playback history.
type Service struct {
	cfg           config.Config
	db            *database.DB
	clientFactory func(cookiePath string) *pan115.Client
	embyClient    *emby.Client
	logger        *slog.Logger

	cacheMu sync.Mutex
	cache   map[string]cacheEntry

	inflightMu sync.Mutex
	inflight   map[string]*inflightCall

	sessionMu sync.Mutex
	sessions  map[string]*activeSession

	transferMu    sync.Mutex
	transferLocks map[string]*keyedLock

	cleanupWake chan struct{}
}

// NewService constructs a PlaybackService.
func NewService(cfg config.Config, db *database.DB, factory func(string) *pan115.Client, logger *slog.Logger) *Service {
	if factory == nil {
		factory = func(cookiePath string) *pan115.Client {
			return pan115.NewClient(cookiePath)
		}
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Service{
		cfg:           cfg,
		db:            db,
		clientFactory: factory,
		logger:        logger.With("logger", "ministrm.playback"),
		cache:         make(map[string]cacheEntry),
		inflight:      make(map[string]*inflightCall),
		sessions:      make(map[string]*activeSession),
		transferLocks: make(map[string]*keyedLock),
		cleanupWake:   make(chan struct{}, 1),
	}
}

// SetEmbyClient attaches the Emby API client used for DeviceId -> Emby UserId resolution.
func (s *Service) SetEmbyClient(c *emby.Client) {
	s.embyClient = c
}

// DirectLinkCacheCount returns the number of unexpired direct-link cache entries.
func (s *Service) DirectLinkCacheCount() int {
	now := time.Now()
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	count := 0
	for k, ent := range s.cache {
		if now.After(ent.expiresAt) {
			delete(s.cache, k)
			continue
		}
		count++
	}
	return count
}

// ClearDirectLinkCache clears all cached 115 direct links.
func (s *Service) ClearDirectLinkCache() int {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	n := len(s.cache)
	s.cache = make(map[string]cacheEntry)
	return n
}

// CleanupCopiesNow immediately deletes all temporary main playback copies from 115 and SQLite.
func (s *Service) CleanupCopiesNow(ctx context.Context) (int, int) {
	rows, err := s.db.Query(ctx, `
SELECT a.cookie_path, a.auth_mode, (a.access_token<>'' OR a.refresh_token<>''), c.source_account_id, c.source_file_id, c.playback_identity, c.target_file_id, c.target_folder_path
FROM main_playback_copies c JOIN accounts a ON a.id=c.source_account_id`)
	if err != nil {
		return 0, 0
	}
	type copyRow struct {
		ref          string
		srcAcct      int64
		srcFile      string
		identity     string
		targetID     string
		targetFolder string
	}
	var list []copyRow
	for rows.Next() {
		var cookiePath, authMode, srcFile, identity, targetID, targetFolder string
		var hasOpen int
		var srcAcct int64
		if rows.Scan(&cookiePath, &authMode, &hasOpen, &srcAcct, &srcFile, &identity, &targetID, &targetFolder) == nil {
			list = append(list, copyRow{
				ref:          s.accountRef(srcAcct, authMode, cookiePath, hasOpen != 0, pan115.OpFile),
				srcAcct:      srcAcct,
				srcFile:      srcFile,
				identity:     identity,
				targetID:     targetID,
				targetFolder: targetFolder,
			})
		}
	}
	_ = rows.Close()
	deleted, failed := 0, 0
	for _, r := range list {
		release := s.acquireTransferLock(fmt.Sprintf("copy:%d:%s:%s", r.srcAcct, r.srcFile, r.identity))
		cli := s.clientFactory(r.ref)
		if r.targetID != "" {
			if err := cli.Delete(ctx, r.targetID); err != nil && !errors.Is(err, pan115.ErrNotFound) {
				release()
				failed++
				continue
			}
		}
		s.cleanupEmptyCopyFolder(ctx, cli, r.targetFolder)
		_, _ = s.db.Exec(ctx,
			`DELETE FROM main_playback_copies WHERE source_account_id=? AND source_file_id=? AND playback_identity=?`,
			r.srcAcct, r.srcFile, r.identity,
		)
		release()
		deleted++
	}
	return deleted, failed
}

// DecideDelivery resolves the playback target account/copy, fetches/caches the 115 link,
// and optionally records playback history.
func (s *Service) DecideDelivery(ctx context.Context, pickCode, filePath string, pctx PlaybackRequestContext, forceRefresh, record bool) (Delivery, error) {
	source, err := s.lookupMediaSource(ctx, pickCode)
	if err != nil {
		return Delivery{}, err
	}
	if source == nil {
		return Delivery{}, &PlaybackError{StatusCode: 404, Message: "media pickcode is not indexed"}
	}

	// If Emby UserId is missing but DeviceId is present and sub-account bindings exist,
	// resolve the active Emby user from /emby/Sessions so sub-account routing works reliably.
	if pctx.EmbyUserID == "" && pctx.Identity.EmbyDeviceID != "" && s.embyClient != nil {
		var hasBinding int
		if err := s.db.QueryRow(ctx, `SELECT 1 FROM emby_user_bindings LIMIT 1`).Scan(&hasBinding); err == nil && hasBinding == 1 {
			if resolved := s.embyClient.ResolveDeviceUser(ctx, pctx.Identity.EmbyDeviceID); resolved != "" {
				pctx.EmbyUserID = resolved
			}
		}
	}

	resolveStart := time.Now()
	var lastErr error
	for attempt := range 2 {
		target, err := s.resolveTarget(ctx, *source, pctx.EmbyUserID, pctx.PlaySessionID)
		if err != nil {
			s.logger.Error("115 播放副本准备失败",
				"pickcode", pickCode,
				"file", source.Name,
				"account_id", source.AccountID,
				"client", pctx.ClientName,
				"emby_user_id", pctx.EmbyUserID,
				"attempt", attempt+1,
				"error", err,
			)
			return Delivery{}, &PlaybackError{StatusCode: 502, Message: fmt.Sprintf("115 播放副本准备失败: %v", err)}
		}
		link, err := s.resolveDirectLink(ctx, target, pctx.UserIdentity, pctx.UserAgent, forceRefresh)
		if err != nil {
			lastErr = err
			s.logger.Warn("115 直链获取失败",
				"pickcode", pickCode,
				"file", source.Name,
				"account_id", target.AccountID,
				"is_sub", target.IsSub,
				"is_copy", target.IsCopy,
				"client", pctx.ClientName,
				"attempt", attempt+1,
				"duration_ms", time.Since(resolveStart).Milliseconds(),
				"error", err,
			)
			if (target.IsSub || target.IsCopy) && attempt == 0 && shouldInvalidateTransferError(err) {
				_ = s.invalidateTransfer(ctx, *source, target)
				forceRefresh = true
				continue
			}
			return Delivery{}, &PlaybackError{StatusCode: 502, Message: "115 直链获取失败"}
		}
		resolveMS := time.Since(resolveStart).Milliseconds()
		delivery := Delivery{
			PickCode: pickCode,
			FilePath: filePath,
			FileName: source.Name,
			Context:  pctx,
			Link:     link,
			Target:   target,
		}
		if record {
			userID := strings.TrimSpace(pctx.EmbyUserID)
			userName := ""
			if s.embyClient != nil {
				lookupCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
				if userID == "" && strings.TrimSpace(pctx.Identity.EmbyDeviceID) != "" {
					userID = s.embyClient.ResolveDeviceUser(lookupCtx, pctx.Identity.EmbyDeviceID)
				}
				if userID != "" {
					userName = s.embyClient.ResolveUserName(lookupCtx, userID)
				}
				cancel()
			}
			deliveryMode := "emby_fetch"
			if pctx.ViaProxy {
				if delivery.CanRedirect() {
					deliveryMode = "cdn_redirect"
				} else {
					deliveryMode = "ministrm_proxy"
				}
			}
			accountName := target.AccountName
			if accountName == "" {
				accountName = source.AccountName
			}
			_ = s.RecordPlaybackWithMeta(ctx, PlaybackRecordMeta{
				PickCode:     pickCode,
				FilePath:     filePath,
				Client:       pctx.ClientName,
				Mode:         delivery.Mode(),
				LinkURL:      link.URL,
				ResolveMS:    resolveMS,
				EmbyUserID:   userID,
				UserName:     userName,
				ClientIP:     pctx.Identity.ClientIP,
				DeviceName:   pctx.Identity.EmbyDeviceName,
				DeviceID:     pctx.Identity.EmbyDeviceID,
				UserAgent:    pctx.UserAgent,
				AccountName:  accountName,
				FileSize:     source.Size,
				ViaProxy:     pctx.ViaProxy,
				DeliveryMode: deliveryMode,
			})
		}
		return delivery, nil
	}
	return Delivery{}, &PlaybackError{StatusCode: 502, Message: fmt.Sprintf("115 直链获取失败: %v", lastErr)}
}

// RecoverDelivery first tries refreshing the direct link for the existing copy/transfer.
// Only if that fails (or the refreshed URL matches the rejected one) does it mark the old copy
// for deferred cleanup and re-resolve a fresh target.
func (s *Service) RecoverDelivery(ctx context.Context, prev Delivery) (Delivery, error) {
	if prev.Target.IsSub || prev.Target.IsCopy {
		if refreshed, rerr := s.DecideDelivery(ctx, prev.PickCode, prev.FilePath, prev.Context, true, false); rerr == nil && refreshed.Link.URL != "" && refreshed.Link.URL != prev.Link.URL {
			return refreshed, nil
		}
		if source, err := s.lookupMediaSource(ctx, prev.PickCode); err == nil && source != nil {
			_ = s.invalidateTransfer(ctx, *source, prev.Target)
		}
	}
	return s.DecideDelivery(ctx, prev.PickCode, prev.FilePath, prev.Context, true, false)
}

// NoteEmbySessionEvent updates or releases an active multi-device session lease.
func (s *Service) NoteEmbySessionEvent(playSessionID string, stopped bool) {
	id := strings.TrimSpace(playSessionID)
	if id == "" {
		return
	}
	s.sessionMu.Lock()
	defer s.sessionMu.Unlock()
	if stopped {
		delete(s.sessions, id)
		return
	}
	if sess, ok := s.sessions[id]; ok {
		sess.lastSeen = time.Now()
	}
}

func (s *Service) resolveTarget(ctx context.Context, source mediaSource, embyUserID, playSessionID string) (playbackTarget, error) {
	if embyUserID != "" {
		var subID int64
		var subName, subCookie, subTemp, subAuth string
		var subEnabled, subHasOpen int
		err := s.db.QueryRow(ctx, `
SELECT a.id, a.name, a.cookie_path, a.auth_mode, (a.access_token<>'' OR a.refresh_token<>''), a.temp_folder_path, a.enabled
FROM emby_user_bindings b JOIN accounts a ON a.id=b.account_id
WHERE b.emby_user_id=? AND a.role='sub' LIMIT 1`, embyUserID,
		).Scan(&subID, &subName, &subCookie, &subAuth, &subHasOpen, &subTemp, &subEnabled)
		if err == nil && subEnabled != 0 {
			subFileRef := s.accountRef(subID, subAuth, subCookie, subHasOpen != 0, pan115.OpFile)
			subDownloadRef := s.accountRef(subID, subAuth, subCookie, subHasOpen != 0, pan115.OpDownload)
			target, terr := s.ensureSubTransfer(ctx, source, subID, subFileRef, subDownloadRef, subTemp)
			if terr == nil {
				target.AccountName = subName
			}
			return target, terr
		}
	}

	// Main account: first active session uses original source; concurrent additional sessions get a copy.
	if s.admitMainSession(source, playSessionID) {
		target, cerr := s.ensureMainCopy(ctx, source, playSessionIdentity(playSessionID))
		if cerr == nil {
			target.AccountName = source.AccountName
		}
		return target, cerr
	}
	return playbackTarget{
		AccountID:   source.AccountID,
		AccountName: source.AccountName,
		CookiePath:  source.CookiePath,
		DownloadRef: source.DownloadRef,
		PickCode:    source.PickCode,
	}, nil
}

func (s *Service) admitMainSession(source mediaSource, playSessionID string) bool {
	sessionID := strings.TrimSpace(playSessionID)
	if sessionID == "" {
		return false
	}
	now := time.Now()
	sourceKey := fmt.Sprintf("%d:%s", source.AccountID, source.FileID)
	s.sessionMu.Lock()
	defer s.sessionMu.Unlock()
	for k, v := range s.sessions {
		if now.Sub(v.lastSeen) > playbackSessionTTL {
			delete(s.sessions, k)
		}
	}
	if existing, ok := s.sessions[sessionID]; ok {
		existing.lastSeen = now
		if existing.sourceKey == sourceKey {
			return existing.requiresCopy
		}
	}
	// Check if any other active session already occupies the original main source file.
	occupied := false
	for k, v := range s.sessions {
		if k != sessionID && v.sourceKey == sourceKey && !v.requiresCopy {
			occupied = true
			break
		}
	}
	s.sessions[sessionID] = &activeSession{
		sourceKey:    sourceKey,
		requiresCopy: occupied,
		lastSeen:     now,
	}
	return occupied
}

func (s *Service) ensureMainCopy(ctx context.Context, source mediaSource, identity string) (playbackTarget, error) {
	release := s.acquireTransferLock(fmt.Sprintf("copy:%d:%s:%s", source.AccountID, source.FileID, identity))
	defer release()

	tempRoot := config.NormalizeCloudPath(s.cfg.TempFolderPath)
	prefix := fmt.Sprintf("%s/复制播放/%s-", tempRoot, identity[:min(len(identity), 16)])

	var cachedFileID, cachedPick, cachedFolder, cSrcPick, cSrcName, cSrcSHA1 string
	var cSrcSize int64
	err := s.db.QueryRow(ctx, `
SELECT target_file_id, target_pick_code, target_folder_path,
       source_pick_code, source_name, source_size, source_sha1
FROM main_playback_copies
WHERE source_account_id=? AND source_file_id=? AND playback_identity=? AND cleanup_pending=0`,
		source.AccountID, source.FileID, identity,
	).Scan(&cachedFileID, &cachedPick, &cachedFolder, &cSrcPick, &cSrcName, &cSrcSize, &cSrcSHA1)
	if err == nil &&
		cSrcPick == source.PickCode &&
		cSrcName == source.Name &&
		cSrcSize == source.Size &&
		cSrcSHA1 == source.SHA1 &&
		strings.HasPrefix(cachedFolder, prefix) &&
		cachedPick != "" {
		_, _ = s.db.Exec(ctx,
			`UPDATE main_playback_copies SET updated_at=? WHERE source_account_id=? AND source_file_id=? AND playback_identity=?`,
			database.UTCNow(), source.AccountID, source.FileID, identity,
		)
		return playbackTarget{
			AccountID:        source.AccountID,
			CookiePath:       source.CookiePath,
			DownloadRef:      source.DownloadRef,
			PickCode:         cachedPick,
			IsCopy:           true,
			PlaybackIdentity: identity,
		}, nil
	}

	sum := sha256.Sum256([]byte(source.FileID))
	sourceHash := hex.EncodeToString(sum[:])[:16]
	folderPath := fmt.Sprintf("%s%x/%s", prefix, time.Now().UnixNano(), sourceHash)
	parts := strings.Split(strings.Trim(folderPath, "/"), "/")

	client := s.clientFactory(source.CookiePath)
	parentID, err := client.EnsurePath(ctx, "0", parts, nil)
	if err != nil {
		return playbackTarget{}, err
	}
	copied, err := client.Copy(ctx, source.FileID, source.Name, parentID)
	if err != nil {
		return playbackTarget{}, err
	}
	sourceUID := pan115.ExtractUIDFromCookie(source.CookiePath)
	now := database.UTCNow()
	_, err = s.db.Exec(ctx, `
INSERT INTO main_playback_copies(
    source_account_id, source_file_id, playback_identity,
    source_pick_code, source_name, source_size, source_sha1,
    target_folder_path, target_file_id, target_pick_code, source_pan115_uid, updated_at
) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(source_account_id, source_file_id, playback_identity) DO UPDATE SET
    source_pick_code=excluded.source_pick_code,
    source_name=excluded.source_name,
    source_size=excluded.source_size,
    source_sha1=excluded.source_sha1,
    target_folder_path=excluded.target_folder_path,
    target_file_id=excluded.target_file_id,
    target_pick_code=excluded.target_pick_code,
    source_pan115_uid=excluded.source_pan115_uid,
    updated_at=excluded.updated_at`,
		source.AccountID, source.FileID, identity,
		source.PickCode, source.Name, source.Size, source.SHA1,
		folderPath, copied.FileID, copied.PickCode, sourceUID, now,
	)
	if err != nil {
		return playbackTarget{}, err
	}
	select {
	case s.cleanupWake <- struct{}{}:
	default:
	}
	return playbackTarget{
		AccountID:        source.AccountID,
		CookiePath:       source.CookiePath,
		DownloadRef:      source.DownloadRef,
		PickCode:         copied.PickCode,
		IsCopy:           true,
		PlaybackIdentity: identity,
	}, nil
}

func (s *Service) ensureSubTransfer(ctx context.Context, source mediaSource, subID int64, subCookie, subDownloadRef, subTemp string) (playbackTarget, error) {
	release := s.acquireTransferLock(fmt.Sprintf("sub:%d:%s:%d", source.AccountID, source.FileID, subID))
	defer release()

	tempPath := config.NormalizeCloudPath(subTemp)
	if tempPath == "/" {
		tempPath = "/ministrm/临时"
	}
	var cachedPick, cachedFolder, cSrcPick, cSrcName, cSrcSHA1 string
	var cSrcSize int64
	err := s.db.QueryRow(ctx, `
SELECT target_pick_code, target_folder_path, source_pick_code, source_name, source_size, source_sha1
FROM playback_transfers
WHERE source_account_id=? AND source_file_id=? AND target_account_id=?`,
		source.AccountID, source.FileID, subID,
	).Scan(&cachedPick, &cachedFolder, &cSrcPick, &cSrcName, &cSrcSize, &cSrcSHA1)
	if err == nil &&
		cSrcPick == source.PickCode &&
		cSrcName == source.Name &&
		cSrcSize == source.Size &&
		cSrcSHA1 == source.SHA1 &&
		cachedFolder == tempPath &&
		cachedPick != "" {
		return playbackTarget{
			AccountID:   subID,
			CookiePath:  subCookie,
			DownloadRef: subDownloadRef,
			PickCode:    cachedPick,
			IsSub:       true,
		}, nil
	}

	sourceClient := s.clientFactory(source.CookiePath)
	targetClient := s.clientFactory(subCookie)
	parts := strings.Split(strings.Trim(tempPath, "/"), "/")
	parentID, err := targetClient.EnsurePath(ctx, "0", parts, nil)
	if err != nil {
		return playbackTarget{}, err
	}
	saved, err := targetClient.InstantSave(ctx, sourceClient, pan115.PanFile{
		FileID:   source.FileID,
		Name:     source.Name,
		PickCode: source.PickCode,
		Size:     source.Size,
		SHA1:     source.SHA1,
	}, parentID)
	if err != nil {
		return playbackTarget{}, err
	}
	now := database.UTCNow()
	_, err = s.db.Exec(ctx, `
INSERT INTO playback_transfers(
    source_account_id, source_file_id, target_account_id,
    source_pick_code, source_name, source_size, source_sha1,
    target_folder_path, target_file_id, target_pick_code, updated_at
) VALUES(?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(source_account_id, source_file_id, target_account_id) DO UPDATE SET
    source_pick_code=excluded.source_pick_code,
    source_name=excluded.source_name,
    source_size=excluded.source_size,
    source_sha1=excluded.source_sha1,
    target_folder_path=excluded.target_folder_path,
    target_file_id=excluded.target_file_id,
    target_pick_code=excluded.target_pick_code,
    updated_at=excluded.updated_at`,
		source.AccountID, source.FileID, subID,
		source.PickCode, source.Name, source.Size, source.SHA1,
		tempPath, saved.FileID, saved.PickCode, now,
	)
	if err != nil {
		return playbackTarget{}, err
	}
	return playbackTarget{
		AccountID:   subID,
		CookiePath:  subCookie,
		DownloadRef: subDownloadRef,
		PickCode:    saved.PickCode,
		IsSub:       true,
	}, nil
}

func (s *Service) invalidateTransfer(ctx context.Context, source mediaSource, target playbackTarget) error {
	if target.IsCopy {
		// Preserve target_file_id for background cleanup instead of hard-deleting it before remote removal succeeds.
		var targetFileID string
		err := s.db.QueryRow(ctx,
			`SELECT target_file_id FROM main_playback_copies WHERE source_account_id=? AND source_file_id=? AND playback_identity=? AND cleanup_pending=0`,
			source.AccountID, source.FileID, target.PlaybackIdentity,
		).Scan(&targetFileID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		parkedIdentity := target.PlaybackIdentity + "#cleanup#" + targetFileID
		_, err = s.db.Exec(ctx,
			`UPDATE main_playback_copies SET playback_identity=?, cleanup_pending=1, updated_at=? WHERE source_account_id=? AND source_file_id=? AND playback_identity=? AND target_file_id=?`,
			parkedIdentity, database.UTCNow(), source.AccountID, source.FileID, target.PlaybackIdentity, targetFileID,
		)
		return err
	}
	_, err := s.db.Exec(ctx,
		`DELETE FROM playback_transfers WHERE source_account_id=? AND source_file_id=? AND target_account_id=?`,
		source.AccountID, source.FileID, target.AccountID,
	)
	return err
}

func (s *Service) resolveDirectLink(ctx context.Context, target playbackTarget, userIdentity, userAgent string, forceRefresh bool) (pan115.DownloadLink, error) {
	if userIdentity == "" {
		userIdentity = "anonymous"
	}
	cacheKey := fmt.Sprintf("%d|%s|%s|%s", target.AccountID, target.PickCode, userIdentity, userAgent)
	s.cacheMu.Lock()
	if forceRefresh {
		delete(s.cache, cacheKey)
	} else if entry, ok := s.cache[cacheKey]; ok && time.Now().Before(entry.expiresAt) {
		s.cacheMu.Unlock()
		return entry.link, nil
	}
	s.cacheMu.Unlock()

	s.inflightMu.Lock()
	if !forceRefresh {
		if call, ok := s.inflight[cacheKey]; ok {
			s.inflightMu.Unlock()
			select {
			case <-call.done:
				return call.link, call.err
			case <-ctx.Done():
				return pan115.DownloadLink{}, ctx.Err()
			}
		}
	}
	flightKey := cacheKey
	if forceRefresh {
		flightKey = cacheKey + "\x00refresh"
		if call, ok := s.inflight[flightKey]; ok {
			s.inflightMu.Unlock()
			select {
			case <-call.done:
				return call.link, call.err
			case <-ctx.Done():
				return pan115.DownloadLink{}, ctx.Err()
			}
		}
	}
	call := &inflightCall{done: make(chan struct{})}
	s.inflight[flightKey] = call
	s.inflightMu.Unlock()

	dlRef := target.DownloadRef
	if dlRef == "" {
		dlRef = target.CookiePath
	}
	reqTimeout := s.cfg.RequestTimeout
	if reqTimeout <= 0 {
		reqTimeout = 30 * time.Second
	}
	fetchCtx, cancelFetch := context.WithTimeout(context.WithoutCancel(ctx), reqTimeout+10*time.Second)
	link, err := s.clientFactory(dlRef).DownloadLink(fetchCtx, target.PickCode, userAgent)
	cancelFetch()
	if err == nil {
		ttl := s.cfg.DirectLinkCacheTTL
		if ttl <= 0 {
			ttl = 10 * time.Minute
		}
		s.cacheMu.Lock()
		maxSize := s.cfg.DirectLinkCacheMaxSize
		if maxSize <= 0 {
			maxSize = 512
		}
		if len(s.cache) >= maxSize {
			now := time.Now()
			for k, ent := range s.cache {
				if !now.Before(ent.expiresAt) {
					delete(s.cache, k)
				}
			}
			if len(s.cache) >= maxSize {
				for k := range s.cache {
					delete(s.cache, k)
					break
				}
			}
		}
		s.cache[cacheKey] = cacheEntry{link: link, expiresAt: time.Now().Add(ttl)}
		s.cacheMu.Unlock()
	}
	call.link, call.err = link, err
	close(call.done)

	s.inflightMu.Lock()
	delete(s.inflight, flightKey)
	s.inflightMu.Unlock()
	return link, err
}

func (s *Service) accountRef(id int64, authMode, cookiePath string, hasOpen bool, op string) string {
	if authMode != pan115.StrategyCookie || hasOpen || s.cfg.EffectivePan115Strategy(op) != pan115.StrategyAuto {
		return pan115.FormatAccountRef(id, op)
	}
	return cookiePath
}

func (s *Service) lookupMediaSource(ctx context.Context, pickCode string) (*mediaSource, error) {
	var src mediaSource
	var authMode string
	var hasOpen int
	err := s.db.QueryRow(ctx, `
SELECT a.id, a.name, a.cookie_path, a.auth_mode, (a.access_token<>'' OR a.refresh_token<>''), m.file_id, m.pick_code, m.source_name, m.size, m.sha1, m.remote_path, m.source_path
FROM media_files m JOIN accounts a ON a.id=m.account_id
WHERE a.enabled=1 AND a.role='main' AND m.pick_code=? LIMIT 1`, pickCode,
	).Scan(&src.AccountID, &src.AccountName, &src.CookiePath, &authMode, &hasOpen, &src.FileID, &src.PickCode, &src.Name, &src.Size, &src.SHA1, &src.RemotePath, &src.SourcePath)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rawCookie := src.CookiePath
	src.CookiePath = s.accountRef(src.AccountID, authMode, rawCookie, hasOpen != 0, pan115.OpFile)
	src.DownloadRef = s.accountRef(src.AccountID, authMode, rawCookie, hasOpen != 0, pan115.OpDownload)
	return &src, nil
}

// RecordPlayback inserts a playback history row with basic fields.
func (s *Service) RecordPlayback(ctx context.Context, pickCode, filePath, clientName, mode, linkURL string, resolveMS int64) error {
	return s.RecordPlaybackWithMeta(ctx, PlaybackRecordMeta{
		PickCode:  pickCode,
		FilePath:  filePath,
		Client:    clientName,
		Mode:      mode,
		LinkURL:   linkURL,
		ResolveMS: resolveMS,
	})
}

// RecordPlaybackWithMeta inserts a playback history row, or merges into the latest matching row when the
// same cached direct link (link_key) is reused for the same pick_code, client, mode, user, IP, and entry path.
func (s *Service) RecordPlaybackWithMeta(ctx context.Context, m PlaybackRecordMeta) error {
	now := database.UTCNow()
	ms := max(m.ResolveMS, 0)
	var linkKey string
	if strings.TrimSpace(m.LinkURL) != "" {
		sum := sha256.Sum256([]byte(m.LinkURL))
		linkKey = hex.EncodeToString(sum[:8])
	}
	viaProxy := 0
	if m.ViaProxy {
		viaProxy = 1
	}
	return s.db.WithWrite(ctx, func(tx *sql.Tx) error {
		if linkKey != "" {
			var existingID int64
			err := tx.QueryRowContext(ctx, `
SELECT id FROM playback_records
WHERE pick_code=? AND client=? AND mode=? AND link_key=?
  AND emby_user_id=? AND client_ip=? AND via_proxy=?
ORDER BY id DESC LIMIT 1`,
				m.PickCode, m.Client, m.Mode, linkKey, m.EmbyUserID, m.ClientIP, viaProxy,
			).Scan(&existingID)
			if err == nil {
				_, uerr := tx.ExecContext(ctx, `
UPDATE playback_records
SET reuse_count = reuse_count + 1,
    last_played_at = ?,
    resolve_ms = CASE WHEN resolve_ms = 0 AND ? > 0 THEN ? ELSE resolve_ms END,
    file_path = CASE WHEN file_path = '' AND ? <> '' THEN ? ELSE file_path END,
    user_name = CASE WHEN user_name = '' AND ? <> '' THEN ? ELSE user_name END,
    device_name = CASE WHEN device_name = '' AND ? <> '' THEN ? ELSE device_name END,
    device_id = CASE WHEN device_id = '' AND ? <> '' THEN ? ELSE device_id END,
    user_agent = CASE WHEN user_agent = '' AND ? <> '' THEN ? ELSE user_agent END,
    account_name = CASE WHEN account_name = '' AND ? <> '' THEN ? ELSE account_name END,
    file_size = CASE WHEN file_size = 0 AND ? > 0 THEN ? ELSE file_size END,
    delivery_mode = CASE WHEN delivery_mode = '' AND ? <> '' THEN ? ELSE delivery_mode END
WHERE id = ?`,
					now,
					ms, ms,
					m.FilePath, m.FilePath,
					m.UserName, m.UserName,
					m.DeviceName, m.DeviceName,
					m.DeviceID, m.DeviceID,
					m.UserAgent, m.UserAgent,
					m.AccountName, m.AccountName,
					m.FileSize, m.FileSize,
					m.DeliveryMode, m.DeliveryMode,
					existingID,
				)
				return uerr
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `
INSERT INTO playback_records(
    pick_code, file_path, remote_path, client, mode, status, link_key, resolve_ms, reuse_count,
    emby_user_id, user_name, client_ip, device_name, device_id, user_agent, account_name, file_size, via_proxy, delivery_mode,
    created_at, last_played_at
)
VALUES(?,?,?,?,?,'resolved',?,?,1,?,?,?,?,?,?,?,?,?,?,?,?)`,
			m.PickCode, m.FilePath, m.FilePath, m.Client, m.Mode, linkKey, ms,
			m.EmbyUserID, m.UserName, m.ClientIP, m.DeviceName, m.DeviceID, m.UserAgent, m.AccountName, m.FileSize, viaProxy, m.DeliveryMode,
			now, now,
		)
		return err
	})
}

// ListBindings returns all Emby user -> sub-account bindings.
func (s *Service) ListBindings(ctx context.Context) ([]Binding, error) {
	rows, err := s.db.Query(ctx, `
SELECT b.emby_user_id, b.account_id, a.name, a.enabled, b.created_at, b.updated_at
FROM emby_user_bindings b JOIN accounts a ON a.id=b.account_id
ORDER BY b.emby_user_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Binding
	for rows.Next() {
		var b Binding
		var enabled int
		if err := rows.Scan(&b.EmbyUserID, &b.AccountID, &b.Name, &enabled, &b.CreatedAt, &b.UpdatedAt); err != nil {
			return nil, err
		}
		b.Enabled = enabled != 0
		out = append(out, b)
	}
	return out, rows.Err()
}

// BindEmbyUser binds an Emby user ID to an enabled sub-account.
func (s *Service) BindEmbyUser(ctx context.Context, embyUserID string, accountID int64) (Binding, error) {
	uid := strings.TrimSpace(embyUserID)
	if uid == "" {
		return Binding{}, &PlaybackError{StatusCode: 400, Message: "emby_user_id is required"}
	}
	var name, role string
	var enabled int
	err := s.db.QueryRow(ctx, `SELECT name, role, enabled FROM accounts WHERE id=?`, accountID).Scan(&name, &role, &enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return Binding{}, &PlaybackError{StatusCode: 404, Message: "account not found"}
	}
	if err != nil {
		return Binding{}, err
	}
	if role != "sub" {
		return Binding{}, &PlaybackError{StatusCode: 400, Message: "Emby user can only bind to a sub-account"}
	}
	if enabled == 0 {
		return Binding{}, &PlaybackError{StatusCode: 400, Message: "cannot bind to a disabled sub-account"}
	}
	now := database.UTCNow()
	_, err = s.db.Exec(ctx, `
INSERT INTO emby_user_bindings(emby_user_id, account_id, created_at, updated_at)
VALUES(?,?,?,?)
ON CONFLICT(emby_user_id) DO UPDATE SET account_id=excluded.account_id, updated_at=excluded.updated_at`,
		uid, accountID, now, now,
	)
	if err != nil {
		return Binding{}, err
	}
	return Binding{EmbyUserID: uid, AccountID: accountID, Name: name, Enabled: true, CreatedAt: now, UpdatedAt: now}, nil
}

// UnbindEmbyUser deletes an Emby user binding.
func (s *Service) UnbindEmbyUser(ctx context.Context, embyUserID string) error {
	res, err := s.db.Exec(ctx, `DELETE FROM emby_user_bindings WHERE emby_user_id=?`, strings.TrimSpace(embyUserID))
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return &PlaybackError{StatusCode: 404, Message: "binding not found"}
	}
	return nil
}

// ListRecords returns recent playback records.
func (s *Service) ListRecords(ctx context.Context, limit int) ([]PlaybackRecord, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := s.db.Query(ctx, `
SELECT id, pick_code, file_path, client, mode, status, resolve_ms, reuse_count,
       emby_user_id, user_name, client_ip, device_name, device_id, user_agent, account_name, file_size, via_proxy, delivery_mode,
       created_at, last_played_at
FROM playback_records ORDER BY last_played_at DESC, id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]PlaybackRecord, 0)
	for rows.Next() {
		var r PlaybackRecord
		var viaProxy int
		if err := rows.Scan(
			&r.ID, &r.PickCode, &r.FilePath, &r.Client, &r.Mode, &r.Status, &r.ResolveMS, &r.ReuseCount,
			&r.EmbyUserID, &r.UserName, &r.ClientIP, &r.DeviceName, &r.DeviceID, &r.UserAgent, &r.AccountName, &r.FileSize, &viaProxy, &r.DeliveryMode,
			&r.CreatedAt, &r.LastPlayedAt,
		); err != nil {
			return nil, err
		}
		r.ViaProxy = viaProxy != 0
		out = append(out, r)
	}
	return out, rows.Err()
}

// RunCopyCleanup deletes expired main-account playback copies on a background loop.
func (s *Service) RunCopyCleanup(ctx context.Context) {
	for {
		if err := s.CleanupExpiredCopies(ctx); err != nil {
			s.logger.Warn("复制播放过期清理失败", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-s.cleanupWake:
		case <-time.After(5 * time.Minute):
		}
	}
}

// CleanupExpiredCopies removes due main_playback_copies from 115 and SQLite,
// while protecting copies whose Emby playback session is still actively reporting progress.
func (s *Service) CleanupExpiredCopies(ctx context.Context) error {
	retention := time.Duration(max(s.cfg.PlaybackCopyRetentionMinutes, 1)) * time.Minute
	cutoff := time.Now().UTC().Add(-retention).Format(time.RFC3339Nano)
	activeIdentities := s.activeCopyIdentities(retention)
	type copyRow struct {
		accountID    int64
		fileID       string
		identity     string
		targetID     string
		targetFolder string
		ref          string
	}
	var due []copyRow
	rows, err := s.db.Query(ctx, `
SELECT c.source_account_id, c.source_file_id, c.playback_identity, c.target_file_id, c.target_folder_path,
       c.cleanup_pending, c.source_pan115_uid, a.cookie_path, a.auth_mode, a.pan115_uid, (a.access_token<>'' OR a.refresh_token<>'')
FROM main_playback_copies c JOIN accounts a ON a.id=c.source_account_id
WHERE a.role='main' AND (c.cleanup_pending=1 OR c.updated_at<=?) ORDER BY c.updated_at`, cutoff)
	if err != nil {
		return err
	}
	for rows.Next() {
		var r copyRow
		var cookiePath, authMode, copyUID, acctUID string
		var hasOpen, cleanupPending int
		if err := rows.Scan(&r.accountID, &r.fileID, &r.identity, &r.targetID, &r.targetFolder, &cleanupPending, &copyUID, &cookiePath, &authMode, &acctUID, &hasOpen); err != nil {
			_ = rows.Close()
			return err
		}
		if acctUID == "" {
			acctUID = pan115.ExtractUIDFromCookie(cookiePath)
		}
		if copyUID != "" && acctUID != "" && copyUID != acctUID {
			s.logger.Warn("跳过跨主账号播放副本清理，UID 不一致",
				"account_id", r.accountID, "target_file_id", r.targetID, "copy_uid", copyUID, "account_uid", acctUID)
			continue
		}
		if cleanupPending == 0 {
			if _, active := activeIdentities[r.identity]; active {
				continue
			}
		}
		r.ref = s.accountRef(r.accountID, authMode, cookiePath, hasOpen != 0, pan115.OpFile)
		due = append(due, r)
	}
	_ = rows.Close()
	for _, r := range due {
		release := s.acquireTransferLock(fmt.Sprintf("copy:%d:%s:%s", r.accountID, r.fileID, r.identity))
		// Re-check expiration under the lock so concurrent ensureMainCopy renewals are never deleted.
		var curUpdated string
		var curPending int
		if err := s.db.QueryRow(ctx,
			`SELECT updated_at, cleanup_pending FROM main_playback_copies WHERE source_account_id=? AND source_file_id=? AND playback_identity=? AND target_file_id=?`,
			r.accountID, r.fileID, r.identity, r.targetID,
		).Scan(&curUpdated, &curPending); err != nil || (curPending == 0 && curUpdated > cutoff) {
			release()
			continue
		}
		if curPending == 0 {
			if _, active := s.activeCopyIdentities(retention)[r.identity]; active {
				release()
				continue
			}
		}
		cli := s.clientFactory(r.ref)
		if r.targetID != "" {
			if err := cli.Delete(ctx, r.targetID); err != nil && !errors.Is(err, pan115.ErrNotFound) {
				release()
				s.logger.Warn("删除过期播放副本失败", "target_file_id", r.targetID, "error", err)
				continue
			}
		}
		s.cleanupEmptyCopyFolder(ctx, cli, r.targetFolder)
		_, _ = s.db.Exec(ctx,
			`DELETE FROM main_playback_copies WHERE source_account_id=? AND source_file_id=? AND playback_identity=? AND target_file_id=?`,
			r.accountID, r.fileID, r.identity, r.targetID,
		)
		release()
	}
	return nil
}

func shouldInvalidateTransferError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if errors.Is(err, pan115.ErrNotFound) {
		return true
	}
	if pan115.IsRateLimitError(err) {
		return false
	}
	var apiErr *pan115.APIError
	if errors.As(err, &apiErr) {
		switch apiErr.Code {
		case 20004, 20005, 50001, 50003:
			return true
		case 770004, 405:
			return false
		}
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "not found") ||
		strings.Contains(msg, "不存在") ||
		strings.Contains(msg, "已删除")
}

func (s *Service) activeCopyIdentities(retention time.Duration) map[string]struct{} {
	now := time.Now()
	out := make(map[string]struct{})
	s.sessionMu.Lock()
	defer s.sessionMu.Unlock()
	for sid, sess := range s.sessions {
		if sess.requiresCopy && now.Sub(sess.lastSeen) < retention {
			out[playSessionIdentity(sid)] = struct{}{}
		}
	}
	return out
}

func (s *Service) cleanupEmptyCopyFolder(ctx context.Context, cli *pan115.Client, folderPath string) {
	tempRoot := config.NormalizeCloudPath(s.cfg.TempFolderPath)
	copyRoot := tempRoot + "/复制播放"
	if tempRoot == "/" {
		copyRoot = "/复制播放"
	}
	cur := config.NormalizeCloudPath(folderPath)
	// Walk at most 2 levels up ({copyRoot}/{identity}-{ns}/{sourceHash}), never touching copyRoot itself.
	for range 2 {
		if !strings.HasPrefix(cur, copyRoot+"/") {
			return
		}
		cid, err := cli.ResolvePath(ctx, cur)
		if err != nil || cid == "" || cid == "0" {
			return
		}
		items, err := cli.ListAllFolder(ctx, cid)
		if err != nil || len(items) > 0 {
			return
		}
		if err := cli.Delete(ctx, cid); err != nil && !errors.Is(err, pan115.ErrNotFound) {
			s.logger.Debug("清理播放副本空目录失败", "folder_path", cur, "error", err)
			return
		}
		cur = path.Dir(cur)
	}
}

func (s *Service) acquireTransferLock(key string) func() {
	s.transferMu.Lock()
	entry, ok := s.transferLocks[key]
	if !ok {
		entry = &keyedLock{}
		s.transferLocks[key] = entry
	}
	entry.refs++
	s.transferMu.Unlock()

	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		s.transferMu.Lock()
		entry.refs--
		if entry.refs == 0 {
			delete(s.transferLocks, key)
		}
		s.transferMu.Unlock()
	}
}

func playSessionIdentity(playSessionID string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(playSessionID)))
	return hex.EncodeToString(sum[:])
}
