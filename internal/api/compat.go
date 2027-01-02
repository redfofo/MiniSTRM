package api

import (
	"archive/zip"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"ministrm/internal/config"
	"ministrm/internal/database"
	"ministrm/internal/notify"
	"ministrm/internal/pan115"
	"ministrm/internal/strm"
	"ministrm/internal/upload"
)

func (s *Server) registerCompatRoutes() {
	// Frontend bootstrap & status endpoints (matching frontend/src/*.ts contracts)
	s.mux.HandleFunc("GET /api/bootstrap", s.requireAdmin(s.handleBootstrap))
	s.mux.HandleFunc("GET /api/emby/status", s.requireAdmin(s.handleEmbyStatus))

	// Account Emby bindings
	s.mux.HandleFunc("GET /api/emby-bindings", s.requireAdmin(s.handleListBindings))
	s.mux.HandleFunc("POST /api/emby-bindings", s.requireAdmin(s.handleCreateBinding))
	s.mux.HandleFunc("DELETE /api/emby-bindings/{embyUserID}", s.requireAdmin(s.handleDeleteBinding))

	// Logs management matching frontend/src/logs.ts
	s.mux.HandleFunc("POST /api/logs/clear", s.requireAdmin(s.handleLogsClear))
	s.mux.HandleFunc("GET /api/logs/download", s.requireAdmin(s.handleLogsDownload))

	// Upload job retry & record cleanup
	s.mux.HandleFunc("POST /api/upload/jobs/retry-failed", s.requireAdmin(s.handleRetryAllFailedUploads))
	s.mux.HandleFunc("POST /api/upload/jobs/{id}/retry", s.requireAdmin(s.handleRetryUploadJob))
	s.mux.HandleFunc("DELETE /api/upload/jobs/{id}", s.requireAdmin(s.handleDeleteUploadJob))
	s.mux.HandleFunc("POST /api/upload/jobs/clear", s.requireAdmin(s.handleClearUploadJobs))
	s.mux.HandleFunc("DELETE /api/sync/runs/{id}", s.requireAdmin(s.handleDeleteSyncRun))
	s.mux.HandleFunc("POST /api/sync/runs/clear", s.requireAdmin(s.handleClearSyncRuns))
	s.mux.HandleFunc("DELETE /api/playback/records/{id}", s.requireAdmin(s.handleDeletePlaybackRecord))
	s.mux.HandleFunc("POST /api/playback/records/clear", s.requireAdmin(s.handleClearPlaybackRecords))
}

func (s *Server) handleBootstrap(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	accounts := make([]map[string]any, 0)
	if rows, err := s.db.Query(ctx, `
SELECT id, name, client_type, role, temp_folder_path, enabled, auth_mode, (cookie_path<>''), (access_token<>'' OR refresh_token<>''), created_at, updated_at
FROM accounts WHERE enabled=1 OR role<>'main' ORDER BY id`); err == nil {
		for rows.Next() {
			var id int64
			var name, clientType, role, tempPath, authMode, createdAt, updatedAt string
			var enabled, hasCookie, hasOpen int
			if rows.Scan(&id, &name, &clientType, &role, &tempPath, &enabled, &authMode, &hasCookie, &hasOpen, &createdAt, &updatedAt) == nil {
				accounts = append(accounts, map[string]any{
					"id": id, "name": name, "client_type": clientType, "role": role,
					"temp_folder_path": tempPath, "enabled": enabled != 0,
					"auth_mode": authMode, "has_cookie": hasCookie != 0, "has_open": hasOpen != 0,
					"created_at": createdAt, "updated_at": updatedAt,
				})
			}
		}
		_ = rows.Close()
	}

	bindings, _ := s.playback.ListBindings(ctx)
	qrClients := make([]map[string]string, 0, len(pan115.QRClients))
	for k, v := range pan115.QRClients {
		qrClients = append(qrClients, map[string]string{"value": k, "label": v})
	}

	runs := make([]map[string]any, 0)
	if rows, err := s.db.Query(ctx, `
SELECT id, mode, status, scanned, created, updated, skipped, deleted, subtitles, failed, started_at, COALESCE(finished_at,''), message
FROM sync_runs ORDER BY started_at DESC LIMIT 20`); err == nil {
		for rows.Next() {
			var id, mode, status, startedAt, finishedAt, msg string
			var scanned, created, updated, skipped, deleted, subtitles, failed int
			if rows.Scan(&id, &mode, &status, &scanned, &created, &updated, &skipped, &deleted, &subtitles, &failed, &startedAt, &finishedAt, &msg) == nil {
				var elapsed float64
				if startedAt != "" && finishedAt != "" {
					if t0, e0 := time.Parse(time.RFC3339Nano, startedAt); e0 == nil {
						if t1, e1 := time.Parse(time.RFC3339Nano, finishedAt); e1 == nil && !t1.Before(t0) {
							elapsed = t1.Sub(t0).Seconds()
						}
					}
				}
				runs = append(runs, map[string]any{
					"id": id, "mode": mode, "status": status,
					"scanned": scanned, "created": created, "updated": updated,
					"skipped": skipped, "deleted": deleted, "subtitles": subtitles, "failed": failed,
					"started_at": startedAt, "finished_at": finishedAt, "elapsed_seconds": elapsed, "message": msg,
				})
			}
		}
		_ = rows.Close()
	}

	media := make([]map[string]any, 0)
	if rows, err := s.db.Query(ctx, `
SELECT account_id, file_id, pick_code, source_name, remote_path, strm_path, size, status, updated_at
FROM media_files ORDER BY updated_at DESC LIMIT 100`); err == nil {
		for rows.Next() {
			var accountID, size int64
			var fileID, pickCode, name, remotePath, strmPath, status, updatedAt string
			if rows.Scan(&accountID, &fileID, &pickCode, &name, &remotePath, &strmPath, &size, &status, &updatedAt) == nil {
				media = append(media, map[string]any{
					"account_id": accountID, "file_id": fileID, "pick_code": pickCode,
					"source_name": name, "remote_path": remotePath, "strm_path": strmPath,
					"size": size, "status": status, "updated_at": updatedAt,
				})
			}
		}
		_ = rows.Close()
	}

	snap := s.configSnapshot()
	strmBaseURL := snap.STRMBaseURL
	strmDir := snap.STRMDir
	strmEncoded := snap.STRMContentEncoded
	strmTemplate := ""
	if s.lifecycle != nil {
		strmBaseURL, strmDir, strmEncoded = s.lifecycle.RuntimeConfig()
		strmTemplate = s.lifecycle.STRMTemplate()
	}

	allSettings := make(map[string]string, 32)
	if srows, serr := s.db.Query(ctx, `SELECT key, value FROM app_settings`); serr == nil {
		for srows.Next() {
			var k, v string
			if srows.Scan(&k, &v) == nil {
				allSettings[k] = strings.TrimSpace(v)
			}
		}
		_ = srows.Close()
	}
	getSetting := func(key string) string {
		return allSettings[key]
	}
	embyMappings := getSetting("emby_delete_mappings")
	embyDeleteMode := getSetting("emby_delete_mode")
	if embyDeleteMode != DeleteModeCloud {
		embyDeleteMode = DeleteModeOff
	}
	embyWebhookSecret := getSetting("emby_webhook_secret")
	hasWebhookSecret := embyWebhookSecret != ""
	minVideoMB := getSetting("min_video_size_mb")
	if minVideoMB == "" {
		minVideoMB = "0"
	}
	videoExts := getSetting("video_extensions")
	if videoExts == "" {
		videoExts = strings.Join(config.DefaultVideoExts, ",")
	}
	subtitleExts := getSetting("subtitle_extensions")
	if subtitleExts == "" {
		subtitleExts = strings.Join(config.DefaultSubtitleExts, ",")
	}
	settingOr := func(key, fallback string) string {
		if v := getSetting(key); v != "" {
			return v
		}
		return fallback
	}
	boolSetting := func(key string, fallback bool) bool {
		switch strings.ToLower(getSetting(key)) {
		case "true", "1":
			return true
		case "false", "0":
			return false
		default:
			return fallback
		}
	}
	intSetting := func(key string, fallback int) int {
		if n, err := strconv.Atoi(getSetting(key)); err == nil {
			return n
		}
		return fallback
	}

	running, last := s.sync.Status()
	writeJSON(w, http.StatusOK, map[string]any{
		"version":               "0.2.9",
		"accounts":                       accounts,
		"emby_bindings":                  bindings,
		"qr_clients":                     qrClients,
		"strm_template_presets": strm.STRMTemplatePresets,
		"settings": map[string]any{
			"strm_dir":                        strmDir,
			"public_url":                      snap.PublicURL,
			"strm_base_url":                   strmBaseURL,
			"strm_content_encoded":            strmEncoded,
			"strm_url_template":               strmTemplate,
			"min_video_size_mb":               minVideoMB,
			"video_extensions":                videoExts,
			"subtitle_extensions":             subtitleExts,
			"emby_url":                        snap.EmbyUpstream,
			"emby_delete_mappings":            embyMappings,
			"emby_delete_mode":                embyDeleteMode,
			"emby_webhook_secret":             embyWebhookSecret,
			"temp_folder_path":                settingOr("temp_folder_path", snap.TempFolderPath),
			"playback_copy_retention_minutes": intSetting("playback_copy_retention_minutes", snap.PlaybackCopyRetentionMinutes),
			"direct_link_cache_ttl_seconds":   intSetting("direct_link_cache_ttl_seconds", int(snap.DirectLinkCacheTTL.Seconds())),
			"sync_enabled":                    boolSetting("sync_enabled", snap.SyncEnabled),
			"sync_interval_seconds":           intSetting("sync_interval_seconds", int(snap.SyncInterval.Seconds())),
			"upload_stable_seconds":           intSetting("upload_stable_seconds", int(snap.UploadStableDuration.Seconds())),
			"upload_poll_seconds":             intSetting("upload_poll_seconds", int(snap.UploadPollInterval.Seconds())),
			"upload_chunk_size_mb":            intSetting("upload_chunk_size_mb", int(snap.UploadChunkSize/(1024*1024))),
			"cd2_api_url":                     snap.CD2APIURL,
			"cd2_upload_immediately":          snap.CD2UploadImmediately,
			"telegram_enabled":                boolSetting("telegram_enabled", snap.TelegramEnabled),
			"telegram_chat_id":                settingOr("telegram_chat_id", snap.TelegramChatID),
			"telegram_thread_id":              intSetting("telegram_thread_id", int(snap.TelegramThreadID)),
			"telegram_api_base_url": func() string {
				if v := settingOr("telegram_api_base_url", snap.TelegramAPIBaseURL); v != "" {
					return v
				}
				return notify.DefaultTelegramAPIBase
			}(),
			"telegram_batch_seconds":          notify.ClampBatchSeconds(intSetting("telegram_batch_seconds", snap.TelegramBatchSeconds)),
			"telegram_silent":                 boolSetting("telegram_silent", snap.TelegramSilent),
			"trusted_proxy_ips":               settingOr("trusted_proxy_ips", snap.TrustedProxyIPs),
			"system_proxy_enabled":            boolSetting("system_proxy_enabled", snap.SystemProxyEnabled),
			"system_proxy":                    settingOr("system_proxy", snap.SystemProxy),
			"request_timeout_seconds":         intSetting("request_timeout_seconds", int(snap.RequestTimeout.Seconds())),
			"pan115_auth_strategy":            settingOr("pan115_auth_strategy", snap.Pan115AuthStrategy),
			"pan115_upload_auth":              settingOr("pan115_upload_auth", snap.Pan115UploadAuth),
			"pan115_download_auth":            settingOr("pan115_download_auth", snap.Pan115DownloadAuth),
			"pan115_file_auth":                settingOr("pan115_file_auth", snap.Pan115FileAuth),
		},
		"configured_secrets": map[string]bool{
			"emby_api_key":        snap.EmbyAPIKey != "",
			"emby_webhook_secret": hasWebhookSecret,
			"cd2_api_token":       snap.CD2APIToken != "",
			"telegram_bot_token":  snap.TelegramBotToken != "",
		},
		"status": map[string]any{"running": running, "last_run": last},
		"runs":   runs,
		"media":  media,
	})
}

const (
	embyStatusCacheTTL         = 15 * time.Second
	embyStatusNegativeCacheTTL = 5 * time.Second
)

type embyStatusCacheEntry struct {
	payload   map[string]any
	upstream  string
	apiKey    string
	available bool
	checkedAt time.Time
}

type embyStatusCall struct {
	done    chan struct{}
	payload map[string]any
}

func (s *Server) invalidateEmbyStatusCache() {
	s.embyStatusMu.Lock()
	s.embyStatusCache = embyStatusCacheEntry{}
	clear(s.embyStatusFlight)
	s.embyStatusMu.Unlock()
}

func (s *Server) getCachedEmbyStatus(upstream, apiKey string, now time.Time) (map[string]any, bool) {
	s.embyStatusMu.Lock()
	defer s.embyStatusMu.Unlock()
	c := s.embyStatusCache
	if c.payload == nil || c.upstream != upstream || c.apiKey != apiKey {
		return nil, false
	}
	ttl := embyStatusCacheTTL
	if !c.available {
		ttl = embyStatusNegativeCacheTTL
	}
	if now.Sub(c.checkedAt) > ttl {
		return nil, false
	}
	return c.payload, true
}

func (s *Server) setCachedEmbyStatus(upstream, apiKey string, available bool, payload map[string]any, now time.Time) {
	s.embyStatusMu.Lock()
	s.embyStatusCache = embyStatusCacheEntry{
		payload:   payload,
		upstream:  upstream,
		apiKey:    apiKey,
		available: available,
		checkedAt: now,
	}
	s.embyStatusMu.Unlock()
}

func (s *Server) handleEmbyStatus(w http.ResponseWriter, r *http.Request) {
	snap := s.configSnapshot()
	if snap.EmbyUpstream == "" {
		writeJSON(w, http.StatusOK, map[string]any{
			"configured": false, "available": false, "version": "", "api_key_valid": nil, "item_counts": nil,
		})
		return
	}
	force := r.URL.Query().Get("refresh") == "1" || strings.EqualFold(r.URL.Query().Get("refresh"), "true")
	if !force {
		if cached, ok := s.getCachedEmbyStatus(snap.EmbyUpstream, snap.EmbyAPIKey, time.Now()); ok {
			writeJSON(w, http.StatusOK, cached)
			return
		}
	}
	flightKey := snap.EmbyUpstream + "\x00" + snap.EmbyAPIKey
	s.embyStatusMu.Lock()
	if s.embyStatusFlight == nil {
		s.embyStatusFlight = make(map[string]*embyStatusCall)
	}
	if existing, ok := s.embyStatusFlight[flightKey]; ok && !force {
		s.embyStatusMu.Unlock()
		select {
		case <-existing.done:
			if r.Context().Err() != nil {
				return
			}
			writeJSON(w, http.StatusOK, existing.payload)
		case <-r.Context().Done():
		}
		return
	}
	call := &embyStatusCall{done: make(chan struct{})}
	s.embyStatusFlight[flightKey] = call
	s.embyStatusMu.Unlock()

	defer func() {
		s.embyStatusMu.Lock()
		if s.embyStatusFlight[flightKey] == call {
			delete(s.embyStatusFlight, flightKey)
		}
		s.embyStatusMu.Unlock()
		close(call.done)
	}()

	// Use a detached short timeout context so a single client disconnecting never aborts
	// the upstream probe or poisons the shared status cache with available=false.
	probeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	cli := &http.Client{Timeout: 5 * time.Second}
	req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, snap.EmbyUpstream+"/System/Info/Public", nil)
	if err != nil {
		payload := map[string]any{"configured": true, "available": false, "version": "", "api_key_valid": nil}
		call.payload = payload
		if r.Context().Err() == nil && probeCtx.Err() != context.Canceled {
			s.setCachedEmbyStatus(snap.EmbyUpstream, snap.EmbyAPIKey, false, payload, time.Now())
		}
		writeJSON(w, http.StatusOK, payload)
		return
	}
	resp, err := cli.Do(req)
	if err != nil {
		payload := map[string]any{"configured": true, "available": false, "version": "", "api_key_valid": nil}
		call.payload = payload
		if !errors.Is(err, context.Canceled) {
			s.setCachedEmbyStatus(snap.EmbyUpstream, snap.EmbyAPIKey, false, payload, time.Now())
		}
		if r.Context().Err() == nil {
			writeJSON(w, http.StatusOK, payload)
		}
		return
	}
	defer resp.Body.Close()
	var info map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&info)
	ver, _ := info["Version"].(string)
	available := resp.StatusCode < 400

	var apiKeyValid any
	var itemCounts any
	var userCount any
	var subCanceled bool
	if snap.EmbyAPIKey != "" && available {
		var wg sync.WaitGroup
		var flagMu sync.Mutex
		wg.Add(2)
		go func() {
			defer wg.Done()
			creq, cerr := http.NewRequestWithContext(probeCtx, http.MethodGet, snap.EmbyUpstream+"/Items/Counts", nil)
			if cerr != nil {
				return
			}
			creq.Header.Set("X-Emby-Token", snap.EmbyAPIKey)
			cresp, cerr := cli.Do(creq)
			if cerr != nil {
				if errors.Is(cerr, context.Canceled) {
					flagMu.Lock()
					subCanceled = true
					flagMu.Unlock()
				}
				return
			}
			defer cresp.Body.Close()
			if cresp.StatusCode < 400 {
				apiKeyValid = true
				var counts map[string]any
				if json.NewDecoder(cresp.Body).Decode(&counts) == nil {
					itemCounts = counts
				}
			} else {
				apiKeyValid = false
			}
		}()
		go func() {
			defer wg.Done()
			ureq, uerr := http.NewRequestWithContext(probeCtx, http.MethodGet, snap.EmbyUpstream+"/Users", nil)
			if uerr != nil {
				return
			}
			ureq.Header.Set("X-Emby-Token", snap.EmbyAPIKey)
			uresp, uerr := cli.Do(ureq)
			if uerr != nil {
				if errors.Is(uerr, context.Canceled) {
					flagMu.Lock()
					subCanceled = true
					flagMu.Unlock()
				}
				return
			}
			defer uresp.Body.Close()
			if uresp.StatusCode < 400 {
				var users []map[string]any
				if json.NewDecoder(uresp.Body).Decode(&users) == nil {
					userCount = len(users)
				}
			}
		}()
		wg.Wait()
	}
	payload := map[string]any{
		"configured": true, "available": available, "version": ver, "api_key_valid": apiKeyValid, "item_counts": itemCounts, "user_count": userCount,
	}
	call.payload = payload
	if !subCanceled && probeCtx.Err() != context.Canceled {
		s.setCachedEmbyStatus(snap.EmbyUpstream, snap.EmbyAPIKey, available, payload, time.Now())
	}
	if r.Context().Err() == nil {
		writeJSON(w, http.StatusOK, payload)
	}
}

func (s *Server) handleLogsClear(w http.ResponseWriter, _ *http.Request) {
	if s.logs != nil {
		s.logs.Clear()
	}
	writeJSON(w, http.StatusOK, map[string]bool{"success": true})
}

func (s *Server) handleLogsDownload(w http.ResponseWriter, _ *http.Request) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	if s.logs != nil {
		fw, err := zw.Create("live-logs.jsonl")
		if err == nil {
			for _, e := range s.logs.After(0) {
				b, _ := json.Marshal(e)
				_, _ = fw.Write(append(b, '\n'))
			}
		}
	}
	mw, err := zw.Create("meta.json")
	if err == nil {
		meta, _ := json.Marshal(map[string]any{
			"version":      "0.2.9",
			"exported_at":  time.Now().UTC().Format(time.RFC3339),
			"runtime":      "go",
		})
		_, _ = mw.Write(meta)
	}
	_ = zw.Close()
	filename := fmt.Sprintf("ministrm-diagnostics-%s.zip", time.Now().UTC().Format("20060102-150405"))
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	_, _ = w.Write(buf.Bytes())
}

func (s *Server) handleRetryUploadJob(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "invalid job id"})
		return
	}
	var body struct {
		Force bool `json:"force"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}
	var ruleID int64
	var localPath, remoteRoot, targetType string
	err = s.db.QueryRow(r.Context(),
		`SELECT rule_id, local_path, remote_root, target_type FROM upload_jobs WHERE id=?`, id,
	).Scan(&ruleID, &localPath, &remoteRoot, &targetType)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"detail": "upload job not found"})
		return
	}
	if s.upload == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"detail": "upload service unavailable"})
		return
	}
	var rule config.WatchRule
	var ok bool
	if ruleID > 0 {
		rule, ok = s.upload.FindRuleByID(ruleID, localPath, remoteRoot, targetType)
	} else {
		rule, ok = s.upload.FindRuleForJob(localPath, remoteRoot, targetType)
	}
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "no matching watch rule for remote_root"})
		return
	}
	if body.Force {
		if s.upload.IsInFlight(localPath) {
			writeJSON(w, http.StatusConflict, map[string]any{"detail": "任务正在上传中，请勿重复提交"})
			return
		}
		go func() {
			if _, perr := s.upload.ProcessFileNow(context.Background(), rule, localPath); perr != nil && !errors.Is(perr, upload.ErrAlreadyUploading) {
				s.logger.Warn("手动立即上传失败", "job_id", id, "local", localPath, "error", perr)
			}
		}()
		writeJSON(w, http.StatusAccepted, map[string]any{"queued": true, "id": id})
		return
	}
	res, err := s.upload.ProcessFile(r.Context(), rule, localPath)
	if err != nil {
		if errors.Is(err, upload.ErrAlreadyUploading) {
			writeJSON(w, http.StatusConflict, map[string]any{"detail": "任务正在上传中，请勿重复提交"})
			return
		}
		if errors.Is(err, upload.ErrDelayWaiting) {
			writeJSON(w, http.StatusConflict, map[string]any{"detail": "任务仍在延迟检测等待中，如需跳过等待请点击「立即上传」"})
			return
		}
		writeJSON(w, http.StatusBadGateway, map[string]any{"detail": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleRetryAllFailedUploads(w http.ResponseWriter, r *http.Request) {
	if s.upload == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"detail": "upload service unavailable"})
		return
	}
	rows, err := s.db.Query(r.Context(),
		`SELECT id, rule_id, local_path, remote_root, target_type FROM upload_jobs WHERE hidden_at='' AND state='failed' ORDER BY updated_at ASC`,
	)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"detail": err.Error()})
		return
	}
	type failedRow struct {
		id         int64
		ruleID     int64
		localPath  string
		remoteRoot string
		targetType string
	}
	var items []failedRow
	for rows.Next() {
		var it failedRow
		if rows.Scan(&it.id, &it.ruleID, &it.localPath, &it.remoteRoot, &it.targetType) == nil {
			items = append(items, it)
		}
	}
	_ = rows.Close()
	accepted, skipped, failed := 0, 0, 0
	for _, it := range items {
		var rule config.WatchRule
		var ok bool
		if it.ruleID > 0 {
			rule, ok = s.upload.FindRuleByID(it.ruleID, it.localPath, it.remoteRoot, it.targetType)
		} else {
			rule, ok = s.upload.FindRuleForJob(it.localPath, it.remoteRoot, it.targetType)
		}
		if !ok {
			skipped++
			continue
		}
		if s.upload.IsInFlight(it.localPath) {
			skipped++
			continue
		}
		if s.upload.EnqueueJob(rule, it.localPath) {
			accepted++
		} else {
			failed++
		}
	}
	writeJSON(w, http.StatusAccepted, map[string]any{
		"ok":       true,
		"total":    len(items),
		"accepted": accepted,
		"skipped":  skipped,
		"failed":   failed,
	})
}

func (s *Server) handleDeleteUploadJob(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "invalid job id"})
		return
	}
	var state, localPath, hiddenAt string
	err = s.db.QueryRow(r.Context(), `SELECT state, local_path, hidden_at FROM upload_jobs WHERE id=?`, id).Scan(&state, &localPath, &hiddenAt)
	if errors.Is(err, sql.ErrNoRows) || hiddenAt != "" {
		writeJSON(w, http.StatusNotFound, map[string]any{"detail": "upload job not found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"detail": err.Error()})
		return
	}
	if s.upload != nil && s.upload.IsInFlight(localPath) {
		writeJSON(w, http.StatusConflict, map[string]any{"detail": "任务正在执行中，暂不支持删除"})
		return
	}
	if state != "failed" && state != "completed" && state != "skipped" {
		writeJSON(w, http.StatusConflict, map[string]any{"detail": "进行中的任务暂不支持删除"})
		return
	}
	// Soft-hide instead of deleting so deduplication state stays intact for unchanged local files.
	now := database.UTCNow()
	res, err := s.db.Exec(r.Context(), `UPDATE upload_jobs SET hidden_at=? WHERE id=? AND hidden_at='' AND state IN ('failed','completed','skipped')`, now, id)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"detail": err.Error()})
		return
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		writeJSON(w, http.StatusConflict, map[string]any{"detail": "任务状态已变更，请刷新后重试"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted": n})
}

func (s *Server) handleClearUploadJobs(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Scope string `json:"scope"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "invalid json"})
		return
	}
	scope := strings.ToLower(strings.TrimSpace(body.Scope))
	if scope == "" {
		scope = "failed"
	}
	now := database.UTCNow()
	var query string
	switch scope {
	case "failed":
		query = `UPDATE upload_jobs SET hidden_at=? WHERE hidden_at='' AND state='failed'`
	case "completed":
		query = `UPDATE upload_jobs SET hidden_at=? WHERE hidden_at='' AND state='completed'`
	case "skipped":
		query = `UPDATE upload_jobs SET hidden_at=? WHERE hidden_at='' AND state='skipped'`
	case "all":
		query = `UPDATE upload_jobs SET hidden_at=? WHERE hidden_at='' AND state IN ('failed','completed','skipped')`
	default:
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "invalid scope"})
		return
	}
	res, err := s.db.Exec(r.Context(), query, now)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"detail": err.Error()})
		return
	}
	n, _ := res.RowsAffected()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted": n})
}

func (s *Server) handleDeleteSyncRun(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "invalid run id"})
		return
	}
	var status string
	err := s.db.QueryRow(r.Context(), `SELECT status FROM sync_runs WHERE id=?`, id).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		writeJSON(w, http.StatusNotFound, map[string]any{"detail": "sync run not found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"detail": err.Error()})
		return
	}
	if status == "running" {
		writeJSON(w, http.StatusConflict, map[string]any{"detail": "运行中的同步记录暂不支持删除"})
		return
	}
	res, err := s.db.Exec(r.Context(), `DELETE FROM sync_runs WHERE id=? AND status<>'running'`, id)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"detail": err.Error()})
		return
	}
	n, _ := res.RowsAffected()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted": n})
}

func (s *Server) handleClearSyncRuns(w http.ResponseWriter, r *http.Request) {
	res, err := s.db.Exec(r.Context(), `DELETE FROM sync_runs WHERE status<>'running'`)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"detail": err.Error()})
		return
	}
	n, _ := res.RowsAffected()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted": n})
}

func (s *Server) handleDeletePlaybackRecord(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "invalid record id"})
		return
	}
	res, err := s.db.Exec(r.Context(), `DELETE FROM playback_records WHERE id=?`, id)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"detail": err.Error()})
		return
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		writeJSON(w, http.StatusNotFound, map[string]any{"detail": "playback record not found"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted": n})
}

func (s *Server) handleClearPlaybackRecords(w http.ResponseWriter, r *http.Request) {
	res, err := s.db.Exec(r.Context(), `DELETE FROM playback_records`)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"detail": err.Error()})
		return
	}
	n, _ := res.RowsAffected()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted": n})
}
