package api

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"ministrm/internal/cd2"
	"ministrm/internal/config"
	"ministrm/internal/database"
	"ministrm/internal/lifecycle"
	"ministrm/internal/notify"
	"ministrm/internal/outbound"
	"ministrm/internal/pan115"
	"ministrm/internal/strm"
	syncsvc "ministrm/internal/sync"
)

// SetLifecycle attaches the lifecycle service for runtime STRM settings updates.
func (s *Server) SetLifecycle(lc *lifecycle.Service) {
	s.lifecycle = lc
}

// SetClientFactory attaches the dual-mode 115 client factory for cloud folder browsing.
func (s *Server) SetClientFactory(factory func(cookieOrRef string) *pan115.Client) {
	s.clientFactory = factory
}

func (s *Server) registerRuleRoutes() {
	// Cloud & local folder pickers
	s.mux.HandleFunc("GET /api/cloud/folders", s.requireAdmin(s.handleListCloudFolders))
	s.mux.HandleFunc("GET /api/cd2/folders", s.requireAdmin(s.handleListCD2Folders))
	s.mux.HandleFunc("POST /api/cd2/test", s.requireAdmin(s.handleTestCD2))
	s.mux.HandleFunc("GET /api/local/folders", s.requireAdmin(s.handleListLocalFolders))

	// Configurable local -> cloud upload watch rules
	s.mux.HandleFunc("GET /api/upload/rules", s.requireAdmin(s.handleListUploadRules))
	s.mux.HandleFunc("POST /api/upload/rules", s.requireAdmin(s.handleCreateUploadRule))
	s.mux.HandleFunc("PUT /api/upload/rules/{id}", s.requireAdmin(s.handleUpdateUploadRule))
	s.mux.HandleFunc("DELETE /api/upload/rules/{id}", s.requireAdmin(s.handleDeleteUploadRule))

	// Configurable cloud -> local STRM generation rules
	s.mux.HandleFunc("GET /api/strm/rules", s.requireAdmin(s.handleListSTRMRules))
	s.mux.HandleFunc("POST /api/strm/rules", s.requireAdmin(s.handleCreateSTRMRule))
	s.mux.HandleFunc("PUT /api/strm/rules/{id}", s.requireAdmin(s.handleUpdateSTRMRule))
	s.mux.HandleFunc("DELETE /api/strm/rules/{id}", s.requireAdmin(s.handleDeleteSTRMRule))
	s.mux.HandleFunc("POST /api/strm/rules/{id}/run", s.requireAdmin(s.handleRunSTRMRule))

	// Configurable cloud -> local life-event watch directories
	s.mux.HandleFunc("GET /api/life-event/rules", s.requireAdmin(s.handleListLifeEventRules))
	s.mux.HandleFunc("POST /api/life-event/rules", s.requireAdmin(s.handleCreateLifeEventRule))
	s.mux.HandleFunc("PUT /api/life-event/rules/{id}", s.requireAdmin(s.handleUpdateLifeEventRule))
	s.mux.HandleFunc("DELETE /api/life-event/rules/{id}", s.requireAdmin(s.handleDeleteLifeEventRule))

	// Runtime settings persistence (STRM base URL, default STRM dir, encoding)
	s.mux.HandleFunc("PUT /api/settings", s.requireAdmin(s.handleSaveSettings))

	// Telegram notification test
	s.mux.HandleFunc("POST /api/notify/telegram/test", s.requireAdmin(s.handleTestTelegramNotify))
}

func (s *Server) handleListCloudFolders(w http.ResponseWriter, r *http.Request) {
	if s.clientFactory == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"detail": "115 client unavailable"})
		return
	}
	cid := strings.TrimSpace(r.URL.Query().Get("cid"))
	if cid == "" {
		cid = "0"
	}
	var accountID int64
	if rawID := strings.TrimSpace(r.URL.Query().Get("account_id")); rawID != "" {
		if n, err := strconv.ParseInt(rawID, 10, 64); err == nil && n > 0 {
			accountID = n
		}
	}
	if accountID == 0 && s.sync != nil {
		if acc, err := s.sync.MainAccount(r.Context()); err == nil && acc != nil {
			accountID = acc.ID
		}
	}
	if accountID == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "请先配置并启用 115 主账号"})
		return
	}
	cli := s.clientFactory(pan115.FormatAccountRef(accountID, pan115.OpFile))
	items, err := cli.ListAllFolder(r.Context(), cid)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"detail": err.Error()})
		return
	}
	dirs := make([]map[string]any, 0)
	for _, it := range items {
		if it.IsDir {
			dirs = append(dirs, map[string]any{
				"id":   it.FileID,
				"name": it.Name,
			})
		}
	}
	sort.Slice(dirs, func(i, j int) bool {
		return strings.ToLower(dirs[i]["name"].(string)) < strings.ToLower(dirs[j]["name"].(string))
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"account_id": accountID,
		"cid":        cid,
		"items":      dirs,
	})
}

func (s *Server) handleListLocalFolders(w http.ResponseWriter, r *http.Request) {
	reqPath := strings.TrimSpace(r.URL.Query().Get("path"))
	if reqPath == "" {
		// Provide friendly shortcuts (existing mount roots + "/").
		shortcuts := make([]map[string]string, 0)
		seen := make(map[string]struct{})
		for _, candidate := range []string{"/link", "/strm", s.configSnapshot().STRMDir, "/"} {
			candidate = strings.TrimSpace(candidate)
			if candidate == "" {
				continue
			}
			abs, err := filepath.Abs(candidate)
			if err != nil {
				continue
			}
			if _, ok := seen[abs]; ok {
				continue
			}
			if info, err := os.Stat(abs); err == nil && info.IsDir() {
				seen[abs] = struct{}{}
				name := filepath.Base(abs)
				if abs == "/" {
					name = "/"
				}
				shortcuts = append(shortcuts, map[string]string{"name": name, "path": abs})
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"path": "", "parent": "", "items": shortcuts})
		return
	}
	absPath, err := filepath.Abs(reqPath)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "无效的本地路径"})
		return
	}
	entries, err := os.ReadDir(absPath)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": err.Error()})
		return
	}
	items := make([]map[string]string, 0)
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		items = append(items, map[string]string{
			"name": entry.Name(),
			"path": filepath.Join(absPath, entry.Name()),
		})
	}
	sort.Slice(items, func(i, j int) bool {
		return strings.ToLower(items[i]["name"]) < strings.ToLower(items[j]["name"])
	})
	parent := filepath.Dir(absPath)
	if parent == absPath {
		parent = ""
	}
	writeJSON(w, http.StatusOK, map[string]any{"path": absPath, "parent": parent, "items": items})
}

func (s *Server) handleListCD2Folders(w http.ResponseWriter, r *http.Request) {
	snap := s.configSnapshot()
	apiURL := strings.TrimRight(strings.TrimSpace(snap.CD2APIURL), "/")
	if apiURL == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "请先在系统设置中配置 CloudDrive2 API 地址"})
		return
	}
	targetPath := config.NormalizeCloudPath(r.URL.Query().Get("path"))
	cli, err := cd2.NewClient(apiURL, snap.CD2APIToken)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": err.Error()})
		return
	}
	dirs, err := cli.ListFolders(r.Context(), targetPath, r.URL.Query().Get("refresh") == "1")
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"detail": err.Error()})
		return
	}
	items := make([]map[string]any, 0, len(dirs))
	for _, d := range dirs {
		items = append(items, map[string]any{
			"id":   d.FullPath,
			"name": d.Name,
			"path": d.FullPath,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"path":  targetPath,
		"items": items,
	})
}

func (s *Server) handleTestCD2(w http.ResponseWriter, r *http.Request) {
	var body struct {
		APIURL   string `json:"api_url"`
		APIToken string `json:"api_token"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	snap := s.configSnapshot()
	apiURL := strings.TrimSpace(body.APIURL)
	if apiURL == "" {
		apiURL = snap.CD2APIURL
	}
	apiToken := strings.TrimSpace(body.APIToken)
	if apiToken == "" {
		apiToken = snap.CD2APIToken
	}
	cli, err := cd2.NewClient(apiURL, apiToken)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": err.Error()})
		return
	}
	info, err := cli.GetSystemInfo(r.Context())
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"detail": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success":        true,
		"is_login":       info.IsLogin,
		"system_ready":   info.SystemReady,
		"user_name":      info.UserName,
		"full_user_name": info.FullUserName,
		"system_message": info.SystemMessage,
		"has_error":      info.HasError,
	})
}

type uploadRulePayload struct {
	Name                 string `json:"name"`
	LocalDir             string `json:"local_dir"`
	TargetType           string `json:"target_type"`
	RemotePath           string `json:"remote_path"`
	STRMDir              string `json:"strm_dir"`
	DeleteLocal          bool   `json:"delete_local"`
	GenerateSTRM         bool   `json:"generate_strm"`
	IncludeExts          string `json:"include_exts"`
	IgnorePatterns       string `json:"ignore_patterns"`
	DelayUploadEnabled   bool   `json:"delay_upload_enabled"`
	DelayIntervalMinutes int    `json:"delay_interval_minutes"`
	DelayMaxChecks       int    `json:"delay_max_checks"`
	DelayFallbackPolicy  string `json:"delay_fallback_policy"`
	Enabled              *bool  `json:"enabled"`
}

func normalizeUploadDelayParams(enabled bool, interval, maxChecks int, fallback string, targetType string) (bool, int, int, string) {
	if config.NormalizeUploadTargetType(targetType) != "115" {
		enabled = false
	}
	if interval <= 0 {
		interval = 15
	}
	if maxChecks <= 0 {
		maxChecks = 4
	}
	return enabled, interval, maxChecks, config.NormalizeDelayFallbackPolicy(fallback)
}

func (s *Server) handleListUploadRules(w http.ResponseWriter, r *http.Request) {
	rows, err := s.db.Query(r.Context(), `
SELECT id, name, local_dir, target_type, remote_path, strm_dir, delete_local, generate_strm, include_exts, ignore_patterns,
       delay_upload_enabled, delay_interval_minutes, delay_max_checks, delay_fallback_policy, enabled, created_at, updated_at
FROM upload_watch_rules ORDER BY id`)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"detail": err.Error()})
		return
	}
	defer rows.Close()
	items := make([]map[string]any, 0)
	for rows.Next() {
		var id int64
		var name, localDir, targetType, remotePath, strmDir, exts, ignores, fallback, createdAt, updatedAt string
		var del, gen, delayEnabled, delayInterval, delayMaxChecks, enabled int
		if err := rows.Scan(
			&id, &name, &localDir, &targetType, &remotePath, &strmDir, &del, &gen, &exts, &ignores,
			&delayEnabled, &delayInterval, &delayMaxChecks, &fallback, &enabled, &createdAt, &updatedAt,
		); err != nil {
			continue
		}
		if delayInterval <= 0 {
			delayInterval = 15
		}
		if delayMaxChecks <= 0 {
			delayMaxChecks = 4
		}
		items = append(items, map[string]any{
			"id": id, "name": name, "local_dir": localDir,
			"target_type":            config.NormalizeUploadTargetType(targetType),
			"remote_path":            remotePath,
			"strm_dir":               strmDir,
			"delete_local":           del != 0,
			"generate_strm":          gen != 0,
			"include_exts":           exts,
			"ignore_patterns":        ignores,
			"delay_upload_enabled":   delayEnabled != 0,
			"delay_interval_minutes": delayInterval,
			"delay_max_checks":       delayMaxChecks,
			"delay_fallback_policy":  config.NormalizeDelayFallbackPolicy(fallback),
			"enabled":                enabled != 0,
			"created_at":             createdAt,
			"updated_at":             updatedAt,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleCreateUploadRule(w http.ResponseWriter, r *http.Request) {
	var body uploadRulePayload
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "invalid json"})
		return
	}
	localDir := strings.TrimSpace(body.LocalDir)
	if localDir == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "监控本地目录不能为空"})
		return
	}
	targetType := config.NormalizeUploadTargetType(body.TargetType)
	remotePath := config.NormalizeCloudPath(body.RemotePath)
	exts := strings.TrimSpace(body.IncludeExts)
	if exts == "" {
		exts = strings.Join(config.DefaultVideoExts, ",")
	}
	delayEnabled, delayInterval, delayMaxChecks, delayFallback := normalizeUploadDelayParams(
		body.DelayUploadEnabled, body.DelayIntervalMinutes, body.DelayMaxChecks, body.DelayFallbackPolicy, targetType,
	)
	enabled := 1
	if body.Enabled != nil && !*body.Enabled {
		enabled = 0
	}
	now := database.UTCNow()
	res, err := s.db.Exec(r.Context(), `
INSERT INTO upload_watch_rules(
    name, local_dir, target_type, remote_path, strm_dir, delete_local, generate_strm, include_exts, ignore_patterns,
    delay_upload_enabled, delay_interval_minutes, delay_max_checks, delay_fallback_policy, enabled, created_at, updated_at
) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		strings.TrimSpace(body.Name), localDir, targetType, remotePath, strings.TrimSpace(body.STRMDir),
		boolToInt(body.DeleteLocal), boolToInt(body.GenerateSTRM), exts, strings.TrimSpace(body.IgnorePatterns),
		boolToInt(delayEnabled), delayInterval, delayMaxChecks, delayFallback,
		enabled, now, now,
	)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"detail": err.Error()})
		return
	}
	id, _ := res.LastInsertId()
	if s.upload != nil {
		s.upload.ReloadRules()
	}
	writeJSON(w, http.StatusCreated, map[string]any{"id": id, "local_dir": localDir, "target_type": targetType, "remote_path": remotePath})
}

func (s *Server) handleUpdateUploadRule(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "invalid rule id"})
		return
	}
	var body uploadRulePayload
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "invalid json"})
		return
	}
	localDir := strings.TrimSpace(body.LocalDir)
	if localDir == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "监控本地目录不能为空"})
		return
	}
	targetType := config.NormalizeUploadTargetType(body.TargetType)
	remotePath := config.NormalizeCloudPath(body.RemotePath)
	exts := strings.TrimSpace(body.IncludeExts)
	if exts == "" {
		exts = strings.Join(config.DefaultVideoExts, ",")
	}
	delayEnabled, delayInterval, delayMaxChecks, delayFallback := normalizeUploadDelayParams(
		body.DelayUploadEnabled, body.DelayIntervalMinutes, body.DelayMaxChecks, body.DelayFallbackPolicy, targetType,
	)
	enabled := 1
	if body.Enabled != nil && !*body.Enabled {
		enabled = 0
	}
	res, err := s.db.Exec(r.Context(), `
UPDATE upload_watch_rules
SET name=?, local_dir=?, target_type=?, remote_path=?, strm_dir=?, delete_local=?, generate_strm=?, include_exts=?, ignore_patterns=?,
    delay_upload_enabled=?, delay_interval_minutes=?, delay_max_checks=?, delay_fallback_policy=?, config_version=config_version+1, enabled=?, updated_at=?
WHERE id=?`,
		strings.TrimSpace(body.Name), localDir, targetType, remotePath, strings.TrimSpace(body.STRMDir),
		boolToInt(body.DeleteLocal), boolToInt(body.GenerateSTRM), exts, strings.TrimSpace(body.IgnorePatterns),
		boolToInt(delayEnabled), delayInterval, delayMaxChecks, delayFallback,
		enabled, database.UTCNow(), id,
	)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"detail": err.Error()})
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeJSON(w, http.StatusNotFound, map[string]any{"detail": "rule not found"})
		return
	}
	if s.upload != nil {
		s.upload.ReloadRules()
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "id": id})
}

func (s *Server) handleDeleteUploadRule(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "invalid rule id"})
		return
	}
	res, err := s.db.Exec(r.Context(), `DELETE FROM upload_watch_rules WHERE id=?`, id)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"detail": err.Error()})
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeJSON(w, http.StatusNotFound, map[string]any{"detail": "rule not found"})
		return
	}
	if s.upload != nil {
		s.upload.ReloadRules()
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true})
}

type strmRulePayload struct {
	Name            string `json:"name"`
	RemotePath      string `json:"remote_path"`
	RemoteFolderID  string `json:"remote_folder_id"`
	LocalDir        string `json:"local_dir"`
	OverwritePolicy string `json:"overwrite_policy"`
	Enabled         *bool  `json:"enabled"`
}

func (s *Server) handleListSTRMRules(w http.ResponseWriter, r *http.Request) {
	rows, err := s.db.Query(r.Context(), `
SELECT id, name, remote_path, remote_folder_id, local_dir, overwrite_policy, enabled, created_at, updated_at
FROM strm_rules ORDER BY id`)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"detail": err.Error()})
		return
	}
	defer rows.Close()
	items := make([]map[string]any, 0)
	for rows.Next() {
		var id int64
		var name, remotePath, folderID, localDir, policy, createdAt, updatedAt string
		var enabled int
		if err := rows.Scan(&id, &name, &remotePath, &folderID, &localDir, &policy, &enabled, &createdAt, &updatedAt); err != nil {
			continue
		}
		items = append(items, map[string]any{
			"id": id, "name": name, "remote_path": remotePath, "remote_folder_id": folderID,
			"local_dir": localDir, "overwrite_policy": policy, "enabled": enabled != 0,
			"created_at": createdAt, "updated_at": updatedAt,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleCreateSTRMRule(w http.ResponseWriter, r *http.Request) {
	var body strmRulePayload
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "invalid json"})
		return
	}
	localDir := strings.TrimSpace(body.LocalDir)
	if localDir == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "目标本地目录不能为空"})
		return
	}
	remotePath := config.NormalizeCloudPath(body.RemotePath)
	policy := body.OverwritePolicy
	if policy != "skip" {
		policy = "overwrite"
	}
	enabled := 1
	if body.Enabled != nil && !*body.Enabled {
		enabled = 0
	}
	now := database.UTCNow()
	res, err := s.db.Exec(r.Context(), `
INSERT INTO strm_rules(name, remote_path, remote_folder_id, local_dir, overwrite_policy, enabled, created_at, updated_at)
VALUES(?,?,?,?,?,?,?,?)`,
		strings.TrimSpace(body.Name), remotePath, strings.TrimSpace(body.RemoteFolderID),
		localDir, policy, enabled, now, now,
	)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"detail": err.Error()})
		return
	}
	id, _ := res.LastInsertId()
	writeJSON(w, http.StatusCreated, map[string]any{"id": id, "remote_path": remotePath, "local_dir": localDir})
}

func (s *Server) handleUpdateSTRMRule(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "invalid rule id"})
		return
	}
	var body strmRulePayload
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "invalid json"})
		return
	}
	localDir := strings.TrimSpace(body.LocalDir)
	if localDir == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "目标本地目录不能为空"})
		return
	}
	remotePath := config.NormalizeCloudPath(body.RemotePath)
	policy := body.OverwritePolicy
	if policy != "skip" {
		policy = "overwrite"
	}
	enabled := 1
	if body.Enabled != nil && !*body.Enabled {
		enabled = 0
	}
	folderID := strings.TrimSpace(body.RemoteFolderID)
	res, err := s.db.Exec(r.Context(), `
UPDATE strm_rules
SET name=?, remote_path=?, remote_folder_id=?, local_dir=?, overwrite_policy=?, enabled=?, updated_at=?
WHERE id=?`,
		strings.TrimSpace(body.Name), remotePath, folderID,
		localDir, policy, enabled, database.UTCNow(), id,
	)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"detail": err.Error()})
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeJSON(w, http.StatusNotFound, map[string]any{"detail": "rule not found"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "id": id})
}

func (s *Server) handleDeleteSTRMRule(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "invalid rule id"})
		return
	}
	res, err := s.db.Exec(r.Context(), `DELETE FROM strm_rules WHERE id=?`, id)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"detail": err.Error()})
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeJSON(w, http.StatusNotFound, map[string]any{"detail": "rule not found"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true})
}

func (s *Server) handleRunSTRMRule(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "invalid rule id"})
		return
	}
	var rule syncsvc.STRMRule
	var enabled int
	err = s.db.QueryRow(r.Context(), `
SELECT id, name, remote_path, remote_folder_id, local_dir, overwrite_policy, enabled
FROM strm_rules WHERE id=?`, id,
	).Scan(&rule.ID, &rule.Name, &rule.RemotePath, &rule.RemoteFolderID, &rule.LocalDir, &rule.OverwritePolicy, &enabled)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"detail": "STRM 规则不存在"})
		return
	}
	rule.Enabled = enabled != 0
	res, err := s.sync.StartSTRMRuleAsync(rule)
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]any{"detail": err.Error(), "result": res})
		return
	}
	writeJSON(w, http.StatusAccepted, res)
}

type lifeEventRulePayload struct {
	Name           string `json:"name"`
	RemotePath     string `json:"remote_path"`
	RemoteFolderID string `json:"remote_folder_id"`
	LocalDir       string `json:"local_dir"`
	Enabled        *bool  `json:"enabled"`
}

func (s *Server) handleListLifeEventRules(w http.ResponseWriter, r *http.Request) {
	rows, err := s.db.Query(r.Context(), `
SELECT id, name, remote_path, remote_folder_id, local_dir, enabled, created_at, updated_at
FROM life_event_rules ORDER BY id`)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"detail": err.Error()})
		return
	}
	defer rows.Close()
	items := make([]map[string]any, 0)
	for rows.Next() {
		var id int64
		var name, remotePath, folderID, localDir, createdAt, updatedAt string
		var enabled int
		if err := rows.Scan(&id, &name, &remotePath, &folderID, &localDir, &enabled, &createdAt, &updatedAt); err != nil {
			continue
		}
		items = append(items, map[string]any{
			"id": id, "name": name, "remote_path": remotePath, "remote_folder_id": folderID,
			"local_dir": localDir, "enabled": enabled != 0,
			"created_at": createdAt, "updated_at": updatedAt,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleCreateLifeEventRule(w http.ResponseWriter, r *http.Request) {
	var body lifeEventRulePayload
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "invalid json"})
		return
	}
	localDir := strings.TrimSpace(body.LocalDir)
	if localDir == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "目标本地 STRM 目录不能为空"})
		return
	}
	remotePath := config.NormalizeCloudPath(body.RemotePath)
	enabled := 1
	if body.Enabled != nil && !*body.Enabled {
		enabled = 0
	}
	now := database.UTCNow()
	res, err := s.db.Exec(r.Context(), `
INSERT INTO life_event_rules(name, remote_path, remote_folder_id, local_dir, enabled, created_at, updated_at)
VALUES(?,?,?,?,?,?,?)`,
		strings.TrimSpace(body.Name), remotePath, strings.TrimSpace(body.RemoteFolderID),
		localDir, enabled, now, now,
	)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"detail": err.Error()})
		return
	}
	id, _ := res.LastInsertId()
	writeJSON(w, http.StatusCreated, map[string]any{"id": id, "remote_path": remotePath, "local_dir": localDir})
}

func (s *Server) handleUpdateLifeEventRule(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "invalid rule id"})
		return
	}
	var body lifeEventRulePayload
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "invalid json"})
		return
	}
	localDir := strings.TrimSpace(body.LocalDir)
	if localDir == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "目标本地 STRM 目录不能为空"})
		return
	}
	remotePath := config.NormalizeCloudPath(body.RemotePath)
	enabled := 1
	if body.Enabled != nil && !*body.Enabled {
		enabled = 0
	}
	res, err := s.db.Exec(r.Context(), `
UPDATE life_event_rules
SET name=?, remote_path=?, remote_folder_id=?, local_dir=?, enabled=?, updated_at=?
WHERE id=?`,
		strings.TrimSpace(body.Name), remotePath, strings.TrimSpace(body.RemoteFolderID),
		localDir, enabled, database.UTCNow(), id,
	)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"detail": err.Error()})
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeJSON(w, http.StatusNotFound, map[string]any{"detail": "rule not found"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "id": id})
}

func (s *Server) handleDeleteLifeEventRule(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "invalid rule id"})
		return
	}
	res, err := s.db.Exec(r.Context(), `DELETE FROM life_event_rules WHERE id=?`, id)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"detail": err.Error()})
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeJSON(w, http.StatusNotFound, map[string]any{"detail": "rule not found"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true})
}

func (s *Server) handleSaveSettings(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Values map[string]any `json:"values"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Values == nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "invalid json"})
		return
	}
	now := database.UTCNow()
	allowed := map[string]bool{
		"strm_base_url":                   true,
		"strm_dir":                        true,
		"strm_content_encoded":            true,
		"strm_url_template":               true,
		"min_video_size_mb":               true,
		"video_extensions":                true,
		"subtitle_extensions":             true,
		"emby_url":                        true,
		"emby_api_key":                    true,
		"emby_delete_mappings":            true,
		"emby_delete_mode":                true,
		"emby_webhook_secret":             true,
		"direct_link_cache_ttl_seconds":   true,
		"playback_copy_retention_minutes": true,
		"temp_folder_path":                true,
		"sync_enabled":                    true,
		"sync_interval_seconds":           true,
		"upload_stable_seconds":           true,
		"upload_poll_seconds":             true,
		"upload_chunk_size_mb":            true,
		"cd2_api_url":                     true,
		"cd2_api_token":                   true,
		"cd2_upload_immediately":          true,
		"telegram_enabled":                true,
		"telegram_bot_token":              true,
		"telegram_chat_id":                true,
		"telegram_thread_id":              true,
		"telegram_api_base_url":           true,
		"telegram_batch_seconds":          true,
		"telegram_silent":                 true,
		"pan115_auth_strategy":            true,
		"pan115_upload_auth":              true,
		"pan115_download_auth":            true,
		"pan115_file_auth":                true,
		"system_proxy_enabled":            true,
		"system_proxy":                    true,
		"trusted_proxy_ips":               true,
		"request_timeout_seconds":         true,
	}
	for _, k := range []string{"pan115_auth_strategy", "pan115_upload_auth", "pan115_download_auth", "pan115_file_auth"} {
		if raw, ok := body.Values[k].(string); ok {
			if _, err := pan115.NormalizeAuthStrategy(raw); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"detail": err.Error()})
				return
			}
		}
	}
	if rawProxy, ok := body.Values["system_proxy"].(string); ok && strings.TrimSpace(rawProxy) != "" {
		if _, err := config.NormalizeProxyURL(rawProxy); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"detail": err.Error()})
			return
		}
	}
	if rawTrusted, ok := body.Values["trusted_proxy_ips"].(string); ok && strings.TrimSpace(rawTrusted) != "" {
		if _, err := config.ParseTrustedProxyPrefixes(rawTrusted); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"detail": err.Error()})
			return
		}
	}
	if rawMode, ok := body.Values["emby_delete_mode"].(string); ok {
		m := strings.TrimSpace(rawMode)
		if m != "" && m != DeleteModeOff && m != DeleteModeCloud {
			writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "emby_delete_mode 必须是 off / cloud"})
			return
		}
	}
	if rawTpl, ok := body.Values["strm_url_template"].(string); ok {
		if err := strm.ValidateURLTemplate(rawTpl); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"detail": err.Error()})
			return
		}
	}
	if rawEmby, ok := body.Values["emby_url"].(string); ok {
		trimmed := strings.TrimRight(strings.TrimSpace(rawEmby), "/")
		if trimmed != "" {
			u, err := url.Parse(trimmed)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "Emby 地址必须是合法的 http:// 或 https:// URL"})
				return
			}
		}
	}
	if rawCD2, ok := body.Values["cd2_api_url"].(string); ok && strings.TrimSpace(rawCD2) != "" {
		if _, err := cd2.NormalizeBaseURL(rawCD2); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"detail": err.Error()})
			return
		}
	}
	if rawTG, ok := body.Values["telegram_api_base_url"].(string); ok && strings.TrimSpace(rawTG) != "" {
		if _, err := notify.NormalizeAPIBase(rawTG); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"detail": err.Error()})
			return
		}
	}
	clearTG, _ := body.Values["clear_telegram_bot_token"].(bool)
	clearCD2, _ := body.Values["clear_cd2_api_token"].(bool)
	clearKey, _ := body.Values["clear_emby_api_key"].(bool)
	clearSecret, _ := body.Values["clear_emby_webhook_secret"].(bool)
	// Persist all setting changes atomically in one transaction before publishing the new runtime config snapshot.
	if err := s.db.WithWrite(r.Context(), func(tx *sql.Tx) error {
		if clearTG {
			if _, err := tx.ExecContext(r.Context(), `DELETE FROM app_settings WHERE key='telegram_bot_token'`); err != nil {
				return err
			}
		}
		if clearCD2 {
			if _, err := tx.ExecContext(r.Context(), `DELETE FROM app_settings WHERE key='cd2_api_token'`); err != nil {
				return err
			}
		}
		if clearKey {
			if _, err := tx.ExecContext(r.Context(), `DELETE FROM app_settings WHERE key='emby_api_key'`); err != nil {
				return err
			}
		}
		if clearSecret {
			if _, err := tx.ExecContext(r.Context(), `DELETE FROM app_settings WHERE key='emby_webhook_secret'`); err != nil {
				return err
			}
		}
		for k, v := range body.Values {
			if !allowed[k] {
				continue
			}
			var strVal string
			switch val := v.(type) {
			case bool:
				if val {
					strVal = "true"
				} else {
					strVal = "false"
				}
			case float64:
				strVal = strconv.FormatInt(int64(val), 10)
			case string:
				strVal = strings.TrimSpace(val)
			default:
				continue
			}
			if (k == "emby_api_key" || k == "emby_webhook_secret" || k == "cd2_api_token" || k == "telegram_bot_token") && strVal == "" {
				// Blank secret leaves existing saved value untouched.
				continue
			}
			if k == "strm_base_url" || k == "emby_url" || k == "cd2_api_url" || k == "telegram_api_base_url" {
				strVal = strings.TrimRight(strVal, "/")
			}
			if k == "telegram_batch_seconds" {
				if n, err := strconv.Atoi(strVal); err == nil {
					strVal = strconv.Itoa(notify.ClampBatchSeconds(n))
				} else {
					strVal = strconv.Itoa(notify.DefaultBatchSeconds)
				}
			}
			if k == "temp_folder_path" && strVal != "" {
				strVal = config.NormalizeCloudPath(strVal)
			}
			if _, err := tx.ExecContext(r.Context(), `
INSERT INTO app_settings(key, value, updated_at) VALUES(?,?,?)
ON CONFLICT(key) DO UPDATE SET value=excluded.value, updated_at=excluded.updated_at`,
				k, strVal, now,
			); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"detail": err.Error()})
		return
	}
	// Apply updated values to runtime config + lifecycle + Emby proxy/client immediately.
	if v, ok := body.Values["emby_url"].(string); ok {
		if err := s.applyEmbyUpstream(v); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"detail": err.Error()})
			return
		}
	}
	s.cfgMu.Lock()
	if clearTG {
		s.cfg.TelegramBotToken = ""
	}
	if clearCD2 {
		s.cfg.CD2APIToken = ""
	}
	if clearKey {
		s.cfg.EmbyAPIKey = ""
	}
	baseURL := s.cfg.EffectiveSTRMBaseURL()
	strmDir := s.cfg.STRMDir
	encoded := s.cfg.STRMContentEncoded
	s.cfgMu.Unlock()
	if s.lifecycle != nil {
		baseURL, strmDir, encoded = s.lifecycle.RuntimeConfig()
	}
	s.cfgMu.Lock()
	if v, ok := body.Values["strm_base_url"].(string); ok && strings.TrimSpace(v) != "" {
		baseURL = strings.TrimRight(strings.TrimSpace(v), "/")
		s.cfg.STRMBaseURL = baseURL
	}
	if v, ok := body.Values["strm_dir"].(string); ok && strings.TrimSpace(v) != "" {
		strmDir = strings.TrimSpace(v)
		s.cfg.STRMDir = strmDir
	}
	if v, ok := body.Values["strm_content_encoded"].(bool); ok {
		encoded = v
		s.cfg.STRMContentEncoded = v
	}
	if v, ok := body.Values["emby_api_key"].(string); ok && strings.TrimSpace(v) != "" {
		s.cfg.EmbyAPIKey = strings.TrimSpace(v)
	}
	if v, ok := body.Values["cd2_api_url"].(string); ok {
		s.cfg.CD2APIURL = strings.TrimRight(strings.TrimSpace(v), "/")
	}
	if v, ok := body.Values["cd2_api_token"].(string); ok && strings.TrimSpace(v) != "" {
		s.cfg.CD2APIToken = strings.TrimSpace(v)
	}
	if v, ok := body.Values["cd2_upload_immediately"].(bool); ok {
		s.cfg.CD2UploadImmediately = v
	}
	if v, ok := body.Values["telegram_enabled"].(bool); ok {
		s.cfg.TelegramEnabled = v
	}
	if v, ok := body.Values["telegram_bot_token"].(string); ok && strings.TrimSpace(v) != "" {
		s.cfg.TelegramBotToken = strings.TrimSpace(v)
	}
	if v, ok := body.Values["telegram_chat_id"].(string); ok {
		s.cfg.TelegramChatID = strings.TrimSpace(v)
	}
	if v, ok := body.Values["telegram_thread_id"].(float64); ok && int64(v) >= 0 {
		s.cfg.TelegramThreadID = int64(v)
	}
	if v, ok := body.Values["telegram_api_base_url"].(string); ok {
		if norm, err := notify.NormalizeAPIBase(v); err == nil {
			s.cfg.TelegramAPIBaseURL = norm
		}
	}
	if v, ok := body.Values["telegram_batch_seconds"].(float64); ok {
		s.cfg.TelegramBatchSeconds = notify.ClampBatchSeconds(int(v))
	}
	if v, ok := body.Values["telegram_silent"].(bool); ok {
		s.cfg.TelegramSilent = v
	}
	proxyChanged := false
	if v, ok := body.Values["system_proxy_enabled"].(bool); ok {
		if s.cfg.SystemProxyEnabled != v {
			proxyChanged = true
		}
		s.cfg.SystemProxyEnabled = v
	}
	if v, ok := body.Values["system_proxy"].(string); ok {
		trimmed := strings.TrimSpace(v)
		if s.cfg.SystemProxy != trimmed {
			proxyChanged = true
		}
		s.cfg.SystemProxy = trimmed
	}
	if v, ok := body.Values["sync_enabled"].(bool); ok {
		s.cfg.SyncEnabled = v
	}
	if v, ok := body.Values["sync_interval_seconds"].(float64); ok && int(v) > 0 {
		s.cfg.SyncInterval = time.Duration(int(v)) * time.Second
	}
	cfgSnap := s.cfg
	s.cfgMu.Unlock()
	if s.notifier != nil {
		s.notifier.SetConfig(notify.Config{
			Enabled:      cfgSnap.TelegramEnabled,
			BotToken:     cfgSnap.TelegramBotToken,
			ChatID:       cfgSnap.TelegramChatID,
			ThreadID:     cfgSnap.TelegramThreadID,
			APIBaseURL:   cfgSnap.TelegramAPIBaseURL,
			BatchSeconds: cfgSnap.TelegramBatchSeconds,
			Silent:       cfgSnap.TelegramSilent,
		})
		if proxyChanged {
			if cli, err := outbound.NewClient(cfgSnap, true); err == nil {
				s.notifier.SetHTTPClient(cli)
			}
		}
	}
	if s.upload != nil {
		s.upload.SetCD2Config(cfgSnap.CD2APIURL, cfgSnap.CD2APIToken, cfgSnap.CD2UploadImmediately)
	}
	if s.embyClient != nil {
		mappings := s.loadSetting(r, "emby_delete_mappings")
		s.embyClient.SetConfig(cfgSnap.EmbyUpstream, cfgSnap.EmbyAPIKey, mappings)
	}
	s.invalidateEmbyStatusCache()
	if s.sync != nil {
		rawExts := s.loadSetting(r, "video_extensions")
		var minMB int64
		if n, err := strconv.ParseInt(s.loadSetting(r, "min_video_size_mb"), 10, 64); err == nil && n >= 0 {
			minMB = n
		}
		s.sync.SetVideoFilter(rawExts, minMB)
		s.sync.SetSubtitleExtensions(s.loadSetting(r, "subtitle_extensions"))
		s.sync.SetScheduleConfig(cfgSnap.SyncEnabled, cfgSnap.SyncInterval)
	}
	if s.lifecycle != nil {
		s.lifecycle.SetRuntimeConfig(baseURL, strmDir, encoded)
		if v, ok := body.Values["strm_url_template"].(string); ok {
			s.lifecycle.SetSTRMTemplate(v)
		}
	}
	tpl := ""
	if s.lifecycle != nil {
		tpl = s.lifecycle.STRMTemplate()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success":                 true,
		"strm_base_url":           baseURL,
		"strm_dir":                strmDir,
		"strm_content_encoded":    encoded,
		"strm_url_template":       tpl,
		"emby_url":                      cfgSnap.EmbyUpstream,
		"emby_api_key_configured":       cfgSnap.EmbyAPIKey != "",
		"cd2_api_url":                   cfgSnap.CD2APIURL,
		"cd2_api_token_configured":      cfgSnap.CD2APIToken != "",
		"cd2_upload_immediately":        cfgSnap.CD2UploadImmediately,
		"telegram_enabled":              cfgSnap.TelegramEnabled,
		"telegram_bot_token_configured": cfgSnap.TelegramBotToken != "",
		"telegram_chat_id":              cfgSnap.TelegramChatID,
		"telegram_thread_id":            cfgSnap.TelegramThreadID,
		"telegram_api_base_url":         cfgSnap.TelegramAPIBaseURL,
		"telegram_batch_seconds":        notify.ClampBatchSeconds(cfgSnap.TelegramBatchSeconds),
		"telegram_silent":               cfgSnap.TelegramSilent,
		"sync_enabled":                  cfgSnap.SyncEnabled,
		"sync_interval_seconds":         int(cfgSnap.SyncInterval.Seconds()),
	})
}

func (s *Server) handleTestTelegramNotify(w http.ResponseWriter, r *http.Request) {
	if s.notifier == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"detail": "Telegram notifier unavailable"})
		return
	}
	var body struct {
		BotToken   string `json:"bot_token"`
		ChatID     string `json:"chat_id"`
		ThreadID   int64  `json:"thread_id"`
		APIBaseURL string `json:"api_base_url"`
		Silent     bool   `json:"silent"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	override := &notify.Config{
		BotToken:   body.BotToken,
		ChatID:     body.ChatID,
		ThreadID:   body.ThreadID,
		APIBaseURL: body.APIBaseURL,
		Silent:     body.Silent,
	}
	if err := s.notifier.SendTest(r.Context(), override); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"detail": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true})
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
