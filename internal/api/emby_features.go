package api

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"time"

	"ministrm/internal/config"
	"ministrm/internal/emby"
	"ministrm/internal/notify"
	"ministrm/internal/pan115"
)

const (
	DeleteModeOff   = "off"
	DeleteModeCloud = "cloud"
)

// SetEmbyClient attaches the pooled, cached Emby API client.
func (s *Server) SetEmbyClient(c *emby.Client) {
	s.embyClient = c
}

func (s *Server) registerEmbyFeatureRoutes() {
	// Emby deletion webhook (authenticated by webhook secret, not admin cookie).
	s.mux.HandleFunc("POST /api/webhooks/emby", s.handleEmbyWebhook)

	// Maintenance endpoints
	s.mux.HandleFunc("POST /api/strm/refresh-urls", s.requireAdmin(s.handleRefreshSTRMURLs))
	s.mux.HandleFunc("GET /api/cache/status", s.requireAdmin(s.handleCacheStatus))
	s.mux.HandleFunc("POST /api/cache/clear", s.requireAdmin(s.handleCacheClear))
	s.mux.HandleFunc("POST /api/playback/cleanup", s.requireAdmin(s.handlePlaybackCleanup))
	s.mux.HandleFunc("POST /api/emby/refresh", s.requireAdmin(s.handleEmbyRefresh))
}

func (s *Server) handleRefreshSTRMURLs(w http.ResponseWriter, r *http.Request) {
	if s.lifecycle == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"detail": "lifecycle service unavailable"})
		return
	}
	baseURL, _, encodeContent := s.lifecycle.RuntimeConfig()
	updated, err := s.lifecycle.RefreshPlaybackURLs(r.Context(), baseURL, encodeContent)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"detail": err.Error()})
		return
	}
	if s.embyClient != nil {
		s.embyClient.ClearCaches()
	}
	s.logger.Info("已批量重写存量 STRM", "updated", updated, "base_url", baseURL)
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "updated": updated})
}

func (s *Server) handleCacheStatus(w http.ResponseWriter, _ *http.Request) {
	dlCount := 0
	if s.playback != nil {
		dlCount = s.playback.DirectLinkCacheCount()
	}
	var embyStats emby.CacheStats
	if s.embyClient != nil {
		embyStats = s.embyClient.CacheStats()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"direct_link_entries": dlCount,
		"pickcode_entries":    embyStats.PickCodeEntries,
		"device_user_entries": embyStats.DeviceUserEntries,
	})
}

func (s *Server) handleCacheClear(w http.ResponseWriter, _ *http.Request) {
	dlCleared := 0
	if s.playback != nil {
		dlCleared = s.playback.ClearDirectLinkCache()
	}
	embyCleared := 0
	if s.embyClient != nil {
		embyCleared = s.embyClient.ClearCaches()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success":             true,
		"direct_link_cleared": dlCleared,
		"emby_cache_cleared":  embyCleared,
	})
}

func (s *Server) handlePlaybackCleanup(w http.ResponseWriter, r *http.Request) {
	if s.playback == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"detail": "playback service unavailable"})
		return
	}
	deleted, failed := s.playback.CleanupCopiesNow(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"deleted": deleted,
		"failed":  failed,
	})
}

func (s *Server) handleEmbyRefresh(w http.ResponseWriter, r *http.Request) {
	if s.embyClient == nil || !s.embyClient.Configured() {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "请先配置 Emby 地址和 API Key"})
		return
	}
	if s.lifecycle == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"detail": "lifecycle service unavailable"})
		return
	}
	_, strmDir, _ := s.lifecycle.RuntimeConfig()
	mode := s.embyClient.RefreshDirectories(r.Context(), []string{strmDir})
	writeJSON(w, http.StatusOK, map[string]any{"success": mode != "failed", "mode": mode})
}

func (s *Server) loadSetting(r *http.Request, key string) string {
	var val string
	_ = s.db.QueryRow(r.Context(), `SELECT value FROM app_settings WHERE key=?`, key).Scan(&val)
	return strings.TrimSpace(val)
}

func (s *Server) handleEmbyWebhook(w http.ResponseWriter, r *http.Request) {
	mode := s.loadSetting(r, "emby_delete_mode")
	if mode != DeleteModeCloud {
		writeJSON(w, http.StatusOK, map[string]any{"ignored": true, "reason": "deletion webhook disabled"})
		return
	}
	if secret := s.loadSetting(r, "emby_webhook_secret"); secret != "" {
		provided := strings.TrimSpace(r.Header.Get("X-MiniSTRM-Webhook-Secret"))
		if provided == "" {
			provided = strings.TrimSpace(r.URL.Query().Get("secret"))
		}
		if subtle.ConstantTimeCompare([]byte(provided), []byte(secret)) != 1 {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"detail": "invalid webhook secret"})
			return
		}
	}

	var payload map[string]any
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "invalid json"})
		return
	}
	eventName := ""
	for _, k := range []string{"Event", "event", "NotificationType", "notificationType"} {
		if v, ok := payload[k].(string); ok && strings.TrimSpace(v) != "" {
			eventName = v
			break
		}
	}
	if !emby.IsDeletionEvent(eventName) {
		writeJSON(w, http.StatusOK, map[string]any{"ignored": true, "event": eventName})
		return
	}

	targets := emby.ExtractDeletionTargets(payload)
	if len(targets) == 0 {
		s.logger.Warn("Emby 删除联动未提取到路径", "event", eventName)
		writeJSON(w, http.StatusOK, map[string]any{"ignored": true, "reason": "no paths in payload"})
		return
	}

	var cloudDeleted, cloudFailed, indexDeleted, skipped int
	var deletedItems, failedItems []notify.EmbyDeleteItem
	for _, target := range targets {
		normRaw := strings.ReplaceAll(strings.TrimSpace(target.Path), "\\", "/")
		lowerRaw := strings.ToLower(normRaw)
		cloudCandidate := ""
		if s.embyClient != nil {
			if mapped, ok := s.embyClient.MapEmbyToCloud(normRaw); ok {
				cloudCandidate = mapped
			}
		}

		// Explicit .strm notification -> delete only that single cloud file.
		if strings.HasSuffix(lowerRaw, ".strm") {
			accountID, fileID, matchedCloudPath, status, merr := s.findIndexedMediaForDeletion(r.Context(), normRaw, cloudCandidate, true)
			if status == mediaMatchAmbiguous {
				skipped++
				s.logger.Warn("Emby 删除联动匹配到多个候选文件，已中止以防误删", "event", eventName, "emby_path", normRaw, "mapped_cloud", cloudCandidate, "item_type", target.ItemType)
				continue
			}
			if status == mediaMatchError {
				cloudFailed++
				failedItems = append(failedItems, notify.EmbyDeleteItem{Path: normRaw, ItemType: target.ItemType, Error: merr.Error()})
				s.logger.Warn("Emby 删除联动查询索引失败，已中止删除", "event", eventName, "emby_path", normRaw, "error", merr)
				continue
			}
			if status == mediaMatchNone && cloudCandidate != "" && s.clientFactory != nil {
				if acc, err := s.sync.MainAccount(r.Context()); err == nil && acc != nil {
					cli := s.clientFactory(pan115.FormatAccountRef(acc.ID, pan115.OpFile))
					fid, cp, cStatus, cerr := resolveUniqueCloudFileByStem(r.Context(), cli, cloudCandidate, true)
					if cStatus == mediaMatchAmbiguous {
						skipped++
						s.logger.Warn("Emby 删除联动云端回退匹配到多个候选文件，已中止以防误删", "event", eventName, "emby_path", normRaw, "mapped_cloud", cloudCandidate)
						continue
					}
					if cStatus == mediaMatchError {
						cloudFailed++
						failedItems = append(failedItems, notify.EmbyDeleteItem{Path: cloudCandidate, ItemType: target.ItemType, Error: cerr.Error()})
						continue
					}
					if cStatus == mediaMatchUnique {
						accountID, fileID, matchedCloudPath, status = acc.ID, fid, cp, mediaMatchUnique
					}
				}
			}
			if status != mediaMatchUnique || fileID == "" {
				skipped++
				s.logger.Warn("Emby 删除联动未匹配到 115 文件", "event", eventName, "emby_path", normRaw, "mapped_cloud", cloudCandidate, "item_type", target.ItemType)
				continue
			}
			if s.clientFactory == nil {
				cloudFailed++
				failedItems = append(failedItems, notify.EmbyDeleteItem{Path: matchedCloudPath, ItemType: target.ItemType, Error: "115 client unavailable"})
				s.logger.Warn("Emby 删除联动失败：115 客户端不可用", "event", eventName, "cloud_path", matchedCloudPath)
				continue
			}
			cli := s.clientFactory(pan115.FormatAccountRef(accountID, pan115.OpFile))
			if derr := cli.Delete(r.Context(), fileID); derr != nil && !errors.Is(derr, pan115.ErrNotFound) {
				cloudFailed++
				failedItems = append(failedItems, notify.EmbyDeleteItem{Path: matchedCloudPath, ItemType: target.ItemType, Error: derr.Error()})
				s.logger.Warn("Emby 删除联动删云盘文件失败", "event", eventName, "file_id", fileID, "cloud_path", matchedCloudPath, "error", derr)
				continue
			}
			cloudDeleted++
			deletedItems = append(deletedItems, notify.EmbyDeleteItem{Path: matchedCloudPath, ItemType: target.ItemType})
			s.logger.Info("Emby 删除联动已删除云盘文件", "event", eventName, "emby_path", normRaw, "cloud_path", matchedCloudPath, "file_id", fileID, "item_type", target.ItemType)
			if s.lifecycle != nil {
				if n, lerr := s.lifecycle.DeleteMediaTree(r.Context(), accountID, fileID); lerr == nil && n > 0 {
					indexDeleted += n
				}
			}
			continue
		}

		// Never treat companion/metadata files (.nfo/.jpg/.srt/etc.) as deletable cloud targets.
		itemTypeLower := strings.ToLower(strings.TrimSpace(target.ItemType))
		explicitFolder := target.IsFolder || itemTypeLower == "series" || itemTypeLower == "season" || itemTypeLower == "folder" || itemTypeLower == "boxset"
		if !explicitFolder && isCompanionFilePath(lowerRaw) {
			skipped++
			s.logger.Info("Emby 删除联动跳过附属文件", "event", eventName, "emby_path", normRaw, "item_type", target.ItemType)
			continue
		}

		// Never allow deleting library root/view entries.
		if itemTypeLower == "collectionfolder" || itemTypeLower == "userview" || itemTypeLower == "aggregatefolder" {
			skipped++
			s.logger.Warn("Emby 删除联动拒绝删除媒体库根目录", "event", eventName, "emby_path", normRaw, "item_type", target.ItemType)
			continue
		}

		if cloudCandidate == "" {
			skipped++
			s.logger.Warn("Emby 删除联动路径未命中映射规则", "event", eventName, "emby_path", normRaw, "item_type", target.ItemType)
			continue
		}
		normCloud := config.NormalizeCloudPath(cloudCandidate)
		if !s.isSafeCloudDeleteDir(r.Context(), normCloud) {
			skipped++
			s.logger.Warn("Emby 删除联动拒绝删除受保护目录", "event", eventName, "emby_path", normRaw, "mapped_cloud", normCloud, "item_type", target.ItemType)
			continue
		}

		accountID, folderID, folderErr := s.resolveCloudFolderForDeletion(r.Context(), normCloud)
		if folderErr == nil && folderID != "" {
			if s.clientFactory != nil {
				cli := s.clientFactory(pan115.FormatAccountRef(accountID, pan115.OpFile))
				if derr := cli.Delete(r.Context(), folderID); derr != nil && !errors.Is(derr, pan115.ErrNotFound) {
					cloudFailed++
					failedItems = append(failedItems, notify.EmbyDeleteItem{Path: normCloud, ItemType: target.ItemType, Error: derr.Error()})
					s.logger.Warn("Emby 删除联动删云盘目录失败", "event", eventName, "folder_id", folderID, "cloud_path", normCloud, "item_type", target.ItemType, "error", derr)
					continue
				}
				cloudDeleted++
				deletedItems = append(deletedItems, notify.EmbyDeleteItem{Path: normCloud, ItemType: target.ItemType})
				s.logger.Info("Emby 删除联动已删除云盘目录", "event", eventName, "emby_path", normRaw, "cloud_path", normCloud, "folder_id", folderID, "item_type", target.ItemType)
			}
			indexDeleted += s.deleteIndexedFolderTree(r.Context(), accountID, folderID, normCloud)
			continue
		}

		// If the non-.strm path is not a folder on 115, check whether it uniquely matches a single file by stem
		// (e.g. a single-episode folder whose basename matches the cloud video file stem).
		fileAccID, fileID, matchedCloudPath, fStatus, ferr := s.findIndexedMediaForDeletion(r.Context(), normRaw, normCloud, false)
		if fStatus == mediaMatchAmbiguous {
			skipped++
			s.logger.Warn("Emby 删除联动单文件匹配存在歧义，已中止以防误删", "event", eventName, "emby_path", normRaw, "mapped_cloud", normCloud)
			continue
		}
		if fStatus == mediaMatchError {
			cloudFailed++
			failedItems = append(failedItems, notify.EmbyDeleteItem{Path: normCloud, ItemType: target.ItemType, Error: ferr.Error()})
			continue
		}
		if fStatus == mediaMatchNone && s.clientFactory != nil {
			if acc, err := s.sync.MainAccount(r.Context()); err == nil && acc != nil {
				cli := s.clientFactory(pan115.FormatAccountRef(acc.ID, pan115.OpFile))
				fid, cp, cStatus, cerr := resolveUniqueCloudFileByStem(r.Context(), cli, normCloud, false)
				if cStatus == mediaMatchAmbiguous {
					skipped++
					s.logger.Warn("Emby 删除联动云端回退匹配存在歧义，已中止以防误删", "event", eventName, "emby_path", normRaw, "mapped_cloud", normCloud)
					continue
				}
				if cStatus == mediaMatchError {
					cloudFailed++
					failedItems = append(failedItems, notify.EmbyDeleteItem{Path: normCloud, ItemType: target.ItemType, Error: cerr.Error()})
					continue
				}
				if cStatus == mediaMatchUnique {
					fileAccID, fileID, matchedCloudPath, fStatus = acc.ID, fid, cp, mediaMatchUnique
				}
			}
		}
		if fStatus == mediaMatchUnique && fileID != "" {
			if s.clientFactory != nil {
				cli := s.clientFactory(pan115.FormatAccountRef(fileAccID, pan115.OpFile))
				if derr := cli.Delete(r.Context(), fileID); derr != nil && !errors.Is(derr, pan115.ErrNotFound) {
					cloudFailed++
					failedItems = append(failedItems, notify.EmbyDeleteItem{Path: matchedCloudPath, ItemType: target.ItemType, Error: derr.Error()})
					s.logger.Warn("Emby 删除联动删云盘单文件失败", "event", eventName, "file_id", fileID, "cloud_path", matchedCloudPath, "error", derr)
					continue
				}
				cloudDeleted++
				deletedItems = append(deletedItems, notify.EmbyDeleteItem{Path: matchedCloudPath, ItemType: target.ItemType})
				s.logger.Info("Emby 删除联动已删除云盘单文件", "event", eventName, "emby_path", normRaw, "cloud_path", matchedCloudPath, "file_id", fileID, "item_type", target.ItemType)
			}
			if s.lifecycle != nil {
				if n, lerr := s.lifecycle.DeleteMediaTree(r.Context(), fileAccID, fileID); lerr == nil && n > 0 {
					indexDeleted += n
				}
			}
			continue
		}

		skipped++
		s.logger.Warn("Emby 删除联动未匹配到 115 目录或文件",
			"event", eventName,
			"emby_path", normRaw,
			"mapped_cloud", normCloud,
			"item_type", target.ItemType,
			"is_folder", target.IsFolder,
			"error", folderErr,
		)
	}

	if s.embyClient != nil {
		s.embyClient.ClearCaches()
	}
	if s.notifier != nil && (cloudDeleted > 0 || cloudFailed > 0) {
		s.notifier.EnqueueEmbyDelete(notify.EmbyDeleteEvent{
			EventName:    eventName,
			Deleted:      deletedItems,
			Failed:       failedItems,
			IndexDeleted: indexDeleted,
			OccurredAt:   time.Now(),
		})
	}
	s.logger.Info("Emby 删除联动完成",
		"event", eventName,
		"cloud_deleted", cloudDeleted,
		"cloud_failed", cloudFailed,
		"index_deleted", indexDeleted,
		"skipped", skipped,
	)
	writeJSON(w, http.StatusOK, map[string]any{
		"success":       cloudFailed == 0,
		"cloud_deleted": cloudDeleted,
		"cloud_failed":  cloudFailed,
		"index_deleted": indexDeleted,
		"skipped":       skipped,
	})
}

var companionDeleteExts = map[string]struct{}{
	".nfo": {}, ".jpg": {}, ".jpeg": {}, ".png": {}, ".webp": {}, ".tbn": {},
	".gif": {}, ".bmp": {}, ".srt": {}, ".ass": {}, ".ssa": {}, ".sub": {},
	".idx": {}, ".sup": {}, ".vtt": {}, ".xml": {}, ".json": {}, ".txt": {},
	".lrc": {}, ".bif": {}, ".trickplay": {},
}

func isCompanionFilePath(lowerPath string) bool {
	ext := path.Ext(lowerPath)
	_, ok := companionDeleteExts[ext]
	return ok
}

func (s *Server) isSafeCloudDeleteDir(ctx context.Context, cloudDir string) bool {
	norm := config.NormalizeCloudPath(cloudDir)
	if norm == "" || norm == "/" {
		return false
	}
	checkProtected := func(root string) bool {
		r := config.NormalizeCloudPath(root)
		if r == "" || r == "/" {
			return false
		}
		return norm == r || strings.HasPrefix(r, norm+"/")
	}
	if s.embyClient != nil {
		for _, m := range s.embyClient.PathMappings() {
			if checkProtected(m.CloudPrefix) {
				return false
			}
		}
	}
	for _, table := range []string{"strm_rules", "upload_watch_rules", "life_event_rules"} {
		rows, err := s.db.Query(ctx, `SELECT remote_path FROM `+table)
		if err != nil {
			continue
		}
		for rows.Next() {
			var rp string
			if rows.Scan(&rp) == nil && checkProtected(rp) {
				_ = rows.Close()
				return false
			}
		}
		_ = rows.Close()
	}
	return true
}

func (s *Server) resolveCloudFolderForDeletion(ctx context.Context, normCloud string) (int64, string, error) {
	if s.sync == nil || s.clientFactory == nil {
		return 0, "", errors.New("115 client unavailable")
	}
	acc, err := s.sync.MainAccount(ctx)
	if err != nil || acc == nil {
		return 0, "", fmt.Errorf("main account unavailable: %w", err)
	}
	cli := s.clientFactory(pan115.FormatAccountRef(acc.ID, pan115.OpFile))
	folderID, err := cli.ResolvePath(ctx, normCloud)
	if err != nil {
		return acc.ID, "", err
	}
	return acc.ID, folderID, nil
}

func (s *Server) deleteIndexedFolderTree(ctx context.Context, accountID int64, folderID, normCloud string) int {
	if s.lifecycle == nil {
		return 0
	}
	deleted := 0
	if folderID != "" {
		if n, err := s.lifecycle.DeleteMediaTree(ctx, accountID, folderID); err == nil {
			deleted += n
		}
	}
	prefix := normCloud + "/"
	rows, err := s.db.Query(ctx,
		`SELECT file_id, remote_path FROM media_files WHERE account_id=? AND remote_path LIKE ? ESCAPE '\'`,
		accountID, escapeSQLiteLike(prefix)+"%",
	)
	if err != nil {
		return deleted
	}
	var childIDs []string
	for rows.Next() {
		var fid, rp string
		if rows.Scan(&fid, &rp) == nil && strings.HasPrefix(rp, prefix) {
			childIDs = append(childIDs, fid)
		}
	}
	_ = rows.Close()
	for _, fid := range childIDs {
		if n, err := s.lifecycle.DeleteMediaTree(ctx, accountID, fid); err == nil {
			deleted += n
		}
	}
	return deleted
}

type mediaMatchStatus int

const (
	mediaMatchNone mediaMatchStatus = iota
	mediaMatchUnique
	mediaMatchAmbiguous
	mediaMatchError
)

func (s *Server) findIndexedMediaForDeletion(ctx context.Context, embyPath, mappedCloudPath string, stripExt bool) (accountID int64, fileID, remotePath string, status mediaMatchStatus, retErr error) {
	type candidate struct {
		accountID  int64
		fileID     string
		remotePath string
	}
	// 1. If the actual .strm file exists on disk, prefer matching its explicit pick_code/file_id.
	if stripExt && embyPath != "" {
		if rawBytes, rerr := os.ReadFile(embyPath); rerr == nil {
			if pickCode, fid := extractSTRMIdentifiers(string(rawBytes)); pickCode != "" || fid != "" {
				var rows *sql.Rows
				var qerr error
				if fid != "" {
					rows, qerr = s.db.Query(ctx, `SELECT account_id, file_id, remote_path FROM media_files WHERE file_id=?`, fid)
				} else {
					rows, qerr = s.db.Query(ctx, `SELECT account_id, file_id, remote_path FROM media_files WHERE pick_code=?`, pickCode)
				}
				if qerr != nil {
					return 0, "", "", mediaMatchError, qerr
				}
				var matches []candidate
				for rows.Next() {
					var c candidate
					if serr := rows.Scan(&c.accountID, &c.fileID, &c.remotePath); serr != nil {
						_ = rows.Close()
						return 0, "", "", mediaMatchError, serr
					}
					matches = append(matches, c)
				}
				if rerr := rows.Err(); rerr != nil {
					_ = rows.Close()
					return 0, "", "", mediaMatchError, rerr
				}
				_ = rows.Close()
				if len(matches) == 1 {
					return matches[0].accountID, matches[0].fileID, matches[0].remotePath, mediaMatchUnique, nil
				}
				if len(matches) > 1 {
					return 0, "", "", mediaMatchAmbiguous, nil
				}
			}
		}
	}
	// 2. Mapped 115 path stem match — abort if more than one candidate matches.
	if mappedCloudPath != "" {
		stem := mappedCloudPath
		if stripExt {
			stem = strings.TrimSuffix(mappedCloudPath, path.Ext(mappedCloudPath))
		}
		rows, err := s.db.Query(ctx,
			`SELECT account_id, file_id, remote_path FROM media_files WHERE remote_path LIKE ? ESCAPE '\'`,
			escapeSQLiteLike(stem)+".%",
		)
		if err != nil {
			return 0, "", "", mediaMatchError, err
		}
		var matches []candidate
		for rows.Next() {
			var c candidate
			if serr := rows.Scan(&c.accountID, &c.fileID, &c.remotePath); serr != nil {
				_ = rows.Close()
				return 0, "", "", mediaMatchError, serr
			}
			if strings.EqualFold(strings.TrimSuffix(c.remotePath, path.Ext(c.remotePath)), stem) {
				matches = append(matches, c)
			}
		}
		if rerr := rows.Err(); rerr != nil {
			_ = rows.Close()
			return 0, "", "", mediaMatchError, rerr
		}
		_ = rows.Close()
		if len(matches) == 1 {
			return matches[0].accountID, matches[0].fileID, matches[0].remotePath, mediaMatchUnique, nil
		}
		if len(matches) > 1 {
			return 0, "", "", mediaMatchAmbiguous, nil
		}
	}
	// 3. Exact indexed strm_path match — never pick LIMIT 1 when ambiguous.
	if stripExt && embyPath != "" {
		rows, err := s.db.Query(ctx,
			`SELECT account_id, file_id, remote_path FROM media_files WHERE strm_path=?`,
			embyPath,
		)
		if err != nil {
			return 0, "", "", mediaMatchError, err
		}
		var matches []candidate
		for rows.Next() {
			var c candidate
			if serr := rows.Scan(&c.accountID, &c.fileID, &c.remotePath); serr != nil {
				_ = rows.Close()
				return 0, "", "", mediaMatchError, serr
			}
			matches = append(matches, c)
		}
		if rerr := rows.Err(); rerr != nil {
			_ = rows.Close()
			return 0, "", "", mediaMatchError, rerr
		}
		_ = rows.Close()
		if len(matches) == 1 {
			return matches[0].accountID, matches[0].fileID, matches[0].remotePath, mediaMatchUnique, nil
		}
		if len(matches) > 1 {
			return 0, "", "", mediaMatchAmbiguous, nil
		}
	}
	return 0, "", "", mediaMatchNone, nil
}

func extractSTRMIdentifiers(raw string) (pickCode, fileID string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", ""
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", ""
	}
	q := u.Query()
	pickCode = strings.TrimSpace(q.Get("pickcode"))
	if pickCode == "" {
		pickCode = strings.TrimSpace(q.Get("pick_code"))
	}
	fileID = strings.TrimSpace(q.Get("file_id"))
	if fileID == "" {
		fileID = strings.TrimSpace(q.Get("fid"))
	}
	return pickCode, fileID
}

func isAllowedVideoExtension(name string) bool {
	ext := strings.ToLower(path.Ext(name))
	for _, allowed := range config.DefaultVideoExts {
		if ext == allowed {
			return true
		}
	}
	return false
}

func resolveUniqueCloudFileByStem(ctx context.Context, cli *pan115.Client, mappedCloudPath string, stripExt bool) (string, string, mediaMatchStatus, error) {
	norm := config.NormalizeCloudPath(mappedCloudPath)
	dir := path.Dir(norm)
	base := path.Base(norm)
	stem := base
	if stripExt {
		stem = strings.TrimSuffix(base, path.Ext(base))
	}
	if stem == "" || stem == "." || stem == "/" {
		return "", "", mediaMatchNone, nil
	}
	dirID, err := cli.ResolvePath(ctx, dir)
	if err != nil {
		if errors.Is(err, pan115.ErrNotFound) {
			return "", "", mediaMatchNone, nil
		}
		return "", "", mediaMatchError, err
	}
	items, err := cli.ListAllFolder(ctx, dirID)
	if err != nil {
		return "", "", mediaMatchError, err
	}
	var matched []pan115.PanFile
	for _, it := range items {
		if it.IsDir || !isAllowedVideoExtension(it.Name) {
			continue
		}
		if strings.EqualFold(strings.TrimSuffix(it.Name, path.Ext(it.Name)), stem) {
			matched = append(matched, it)
		}
	}
	if len(matched) == 1 {
		return matched[0].FileID, path.Join(dir, matched[0].Name), mediaMatchUnique, nil
	}
	if len(matched) > 1 {
		return "", "", mediaMatchAmbiguous, nil
	}
	return "", "", mediaMatchNone, nil
}

func escapeSQLiteLike(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, "%", `\%`)
	s = strings.ReplaceAll(s, "_", `\_`)
	return s
}
