package syncsvc

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"ministrm/internal/config"
	"ministrm/internal/database"
	"ministrm/internal/emby"
	"ministrm/internal/lifecycle"
	"ministrm/internal/notify"
	"ministrm/internal/pan115"
	"ministrm/internal/strm"
)

// ClientFactory constructs a pan115 client from an account cookie path/value.
type ClientFactory func(cookiePath string) *pan115.Client

// Account represents a row from the accounts table.
type Account struct {
	ID             int64
	Name           string
	ClientType     string
	CookiePath     string
	AuthMode       string
	HasOpen        bool
	Role           string
	TempFolderPath string
	Enabled        bool
}

// Cursor stores the persisted 115 life-event watermark bound to a specific UID.
type Cursor struct {
	AccountID     int64
	Pan115UID     string
	LastEventID   int64
	LastEventTime int64
	LastFullAt    string
}

// RunResult summarizes a completed or in-progress sync / STRM generation run.
type RunResult struct {
	RunID          string  `json:"run_id"`
	Mode           string  `json:"mode"`
	Status         string  `json:"status"`
	Phase          string  `json:"phase"`
	RuleID         int64   `json:"rule_id,omitempty"`
	RuleName       string  `json:"rule_name,omitempty"`
	RemotePath     string  `json:"remote_path,omitempty"`
	LocalDir       string  `json:"local_dir,omitempty"`
	CurrentFile    string  `json:"current_file,omitempty"`
	CurrentPath    string  `json:"current_path,omitempty"`
	Scanned        int     `json:"scanned"`
	Created        int     `json:"created"`
	Updated        int     `json:"updated"`
	Skipped        int     `json:"skipped"`
	Deleted        int     `json:"deleted"`
	Subtitles      int     `json:"subtitles"`
	Failed         int     `json:"failed"`
	StartedAt      string  `json:"started_at,omitempty"`
	ElapsedSeconds float64 `json:"elapsed_seconds,omitempty"`
	RatePerMin     float64 `json:"rate_per_min,omitempty"`
	LastUpdatedAt  string  `json:"last_updated_at,omitempty"`
	LastCheckedAt  string  `json:"last_checked_at,omitempty"`
	Message        string  `json:"message"`
}

// Service owns full scans and 115 life-event incremental syncs for the enabled main account.
type Service struct {
	cfg           config.Config
	db            *database.DB
	lifecycle     *lifecycle.Service
	clientFactory ClientFactory
	embyClient    *emby.Client
	notifier      *notify.Notifier
	logger        *slog.Logger
	videoExts     map[string]struct{}
	subtitleExts  map[string]struct{}

	mu            sync.Mutex
	running       bool
	status        RunResult
	lastCheckedAt string
	startedTime   time.Time
	minVideoMB   int64
	syncEnabled  bool
	syncInterval time.Duration
	scheduleCh   chan struct{}
}

func normalizeSyncInterval(d time.Duration) time.Duration {
	if d <= 0 {
		return 60 * time.Second
	}
	return d
}

// NewService constructs a SyncService.
func NewService(cfg config.Config, db *database.DB, lc *lifecycle.Service, factory ClientFactory, logger *slog.Logger) *Service {
	if factory == nil {
		factory = func(cookiePath string) *pan115.Client {
			return pan115.NewClient(cookiePath)
		}
	}
	if logger == nil {
		logger = slog.Default()
	}
	exts := make(map[string]struct{}, len(config.DefaultVideoExts))
	for _, e := range config.DefaultVideoExts {
		exts[strings.ToLower(e)] = struct{}{}
	}
	subExts := make(map[string]struct{}, len(config.DefaultSubtitleExts))
	for _, e := range config.DefaultSubtitleExts {
		subExts[strings.ToLower(e)] = struct{}{}
	}
	return &Service{
		cfg:           cfg,
		db:            db,
		lifecycle:     lc,
		clientFactory: factory,
		logger:        logger.With("logger", "ministrm.sync"),
		videoExts:     exts,
		subtitleExts:  subExts,
		syncEnabled:   cfg.SyncEnabled,
		syncInterval:  normalizeSyncInterval(cfg.SyncInterval),
		scheduleCh:    make(chan struct{}, 1),
	}
}

// SetEmbyClient attaches the Emby client for automatic library refresh after STRM updates.
func (s *Service) SetEmbyClient(c *emby.Client) {
	s.embyClient = c
}

// SetNotifier attaches the Telegram notifier for actionable life-event linkage summaries.
func (s *Service) SetNotifier(n *notify.Notifier) {
	s.notifier = n
}

// SetVideoFilter updates video extension allowlist and minimum file size threshold (in MB).
func (s *Service) SetVideoFilter(rawExts string, minSizeMB int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if strings.TrimSpace(rawExts) != "" {
		next := make(map[string]struct{})
		for _, part := range strings.Split(rawExts, ",") {
			ext := strings.ToLower(strings.TrimSpace(part))
			if ext == "" {
				continue
			}
			if !strings.HasPrefix(ext, ".") {
				ext = "." + ext
			}
			next[ext] = struct{}{}
		}
		if len(next) > 0 {
			s.videoExts = next
		}
	}
	if minSizeMB < 0 {
		minSizeMB = 0
	}
	s.minVideoMB = minSizeMB
}

// SetSubtitleExtensions updates the companion subtitle extension allowlist (falling back to defaults when empty).
func (s *Service) SetSubtitleExtensions(rawExts string) {
	next := make(map[string]struct{})
	for _, part := range strings.Split(rawExts, ",") {
		ext := strings.ToLower(strings.TrimSpace(part))
		if ext == "" {
			continue
		}
		if !strings.HasPrefix(ext, ".") {
			ext = "." + ext
		}
		next[ext] = struct{}{}
	}
	if len(next) == 0 {
		for _, e := range config.DefaultSubtitleExts {
			next[strings.ToLower(e)] = struct{}{}
		}
	}
	s.mu.Lock()
	s.subtitleExts = next
	s.mu.Unlock()
}

// SetScheduleConfig hot-updates whether scheduled life-event sync is enabled and its poll interval.
func (s *Service) SetScheduleConfig(enabled bool, interval time.Duration) {
	interval = normalizeSyncInterval(interval)
	s.mu.Lock()
	changed := s.syncEnabled != enabled || s.syncInterval != interval
	s.syncEnabled = enabled
	s.syncInterval = interval
	s.mu.Unlock()
	if changed {
		s.logger.Info("定时生活事件同步配置已更新", "enabled", enabled, "interval", interval)
		s.wakeSchedule()
	}
}

func (s *Service) scheduleConfig() (bool, time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.syncEnabled, normalizeSyncInterval(s.syncInterval)
}

func (s *Service) wakeSchedule() {
	if s.scheduleCh == nil {
		return
	}
	select {
	case s.scheduleCh <- struct{}{}:
	default:
	}
}

// Status returns a snapshot of the most recent or active sync run.
func (s *Service) Status() (bool, RunResult) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res := s.status
	if s.lastCheckedAt != "" {
		res.LastCheckedAt = s.lastCheckedAt
	}
	if s.running && !s.startedTime.IsZero() {
		elapsed := time.Since(s.startedTime).Seconds()
		if elapsed < 0 {
			elapsed = 0
		}
		res.ElapsedSeconds = elapsed
		if elapsed >= 0.5 && res.Scanned > 0 {
			res.RatePerMin = float64(res.Scanned) / elapsed * 60.0
		}
	}
	return s.running, res
}

// Run executes incremental life-event sync ("incremental") for the enabled main account.
// Per-directory initial/full scans are performed via RunSTRMRule instead of scanning the 115 root.
func (s *Service) Run(ctx context.Context, mode string) (RunResult, error) {
	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		return RunResult{}, fmt.Errorf("sync already running")
	}
	s.running = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.running = false
		s.mu.Unlock()
	}()

	account, err := s.MainAccount(ctx)
	if err != nil {
		return RunResult{}, err
	}
	if account == nil {
		return RunResult{}, fmt.Errorf("no enabled main 115 account configured")
	}
	if account.AuthMode != pan115.StrategyCookie || account.HasOpen || s.cfg.EffectivePan115Strategy(pan115.OpFile) != pan115.StrategyAuto {
		account.CookiePath = pan115.FormatAccountRef(account.ID, pan115.OpFile)
	}
	client := s.clientFactory(account.CookiePath)
	uid := client.UserID()
	if uid == "" {
		if sum, serr := client.AccountSummary(ctx); serr == nil && sum.UID != "" {
			uid = sum.UID
		}
	}
	cursor, err := s.LoadCursor(ctx, account.ID)
	if err != nil {
		return RunResult{}, err
	}
	resolvedMode := mode
	if resolvedMode == "" {
		resolvedMode = "incremental"
	}
	if resolvedMode != "incremental" {
		return RunResult{}, fmt.Errorf("不支持的同步模式 %q，仅支持 incremental（按目录扫描请使用 STRM 规则）", mode)
	}
	if !client.SupportsLifeEvents() {
		return RunResult{}, fmt.Errorf("当前凭据不支持 115 生活事件同步；请配置 STRM 规则按目录扫描，或提供有效的 Cookie")
	}
	if resolvedMode == "incremental" && (cursor == nil || (cursor.LastEventTime == 0 && cursor.LastEventID == 0 && cursor.LastFullAt == "") || (uid != "" && cursor.Pan115UID != "" && cursor.Pan115UID != uid)) {
		// Initialize a fresh incremental cursor starting from now without scanning history or running full sync.
		baseline := Cursor{
			AccountID:     account.ID,
			Pan115UID:     uid,
			LastEventID:   0,
			LastEventTime: time.Now().Unix(),
			LastFullAt:    "",
		}
		if serr := s.SaveCursor(ctx, baseline); serr != nil {
			return RunResult{}, serr
		}
		cursor = &baseline
	}

	runID := newRunID()
	startedAt := database.UTCNow()
	s.setStarted()
	res := RunResult{
		RunID:      runID,
		Mode:       resolvedMode,
		Status:     "running",
		Phase:      "scanning",
		RemotePath: "/",
		LocalDir:   s.cfg.STRMDir,
		StartedAt:  startedAt,
	}
	s.setStatus(res)
	persistRun := resolvedMode != "incremental"
	if persistRun {
		_, _ = s.db.Exec(ctx,
			`INSERT INTO sync_runs(id, mode, status, started_at) VALUES(?,?,'running',?)`,
			runID, resolvedMode, startedAt,
		)
	}

	var runErr error
	if cursor == nil {
		cursor = &Cursor{AccountID: account.ID, Pan115UID: uid}
	}
	runErr = s.runIncremental(ctx, client, *account, *cursor, &res)

	if runErr != nil {
		res.Status = "failed"
		res.Phase = "failed"
		res.Message = runErr.Error()
	} else {
		res.Status = "completed"
		res.Phase = "completed"
		res.Message = ""
	}
	res.ElapsedSeconds = s.elapsedSinceStart()
	finishedAt := database.UTCNow()
	res.LastUpdatedAt = finishedAt
	if resolvedMode == "incremental" {
		s.mu.Lock()
		s.lastCheckedAt = finishedAt
		s.mu.Unlock()
		res.LastCheckedAt = finishedAt
	}
	shouldPersist := persistRun || runErr != nil || res.Scanned > 0 || res.Created > 0 || res.Updated > 0 || res.Deleted > 0 || res.Subtitles > 0 || res.Failed > 0
	if shouldPersist {
		if persistRun {
			_, _ = s.db.Exec(ctx, `
UPDATE sync_runs SET status=?, scanned=?, created=?, updated=?, skipped=?, deleted=?, subtitles=?, failed=?, finished_at=?, message=?
WHERE id=?`,
				res.Status, res.Scanned, res.Created, res.Updated, res.Skipped, res.Deleted, res.Subtitles, res.Failed, finishedAt, res.Message, runID,
			)
		} else {
			_, _ = s.db.Exec(ctx, `
INSERT INTO sync_runs(id, mode, status, scanned, created, updated, skipped, deleted, subtitles, failed, started_at, finished_at, message)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
				runID, resolvedMode, res.Status, res.Scanned, res.Created, res.Updated, res.Skipped, res.Deleted, res.Subtitles, res.Failed, startedAt, finishedAt, res.Message,
			)
		}
		s.pruneSyncRuns(ctx)
	}
	s.setStatus(res)
	return res, runErr
}

const maxSyncRunsRetained = 500

func (s *Service) pruneSyncRuns(ctx context.Context) {
	_, _ = s.db.Exec(ctx, `
DELETE FROM sync_runs WHERE id NOT IN (
    SELECT id FROM sync_runs ORDER BY started_at DESC LIMIT ?
)`, maxSyncRunsRetained)
}

// RunLoop periodically runs incremental life-event sync for configured watch directories.
// It never triggers a full scan automatically and does not require a prior full sync.
// It stays alive when disabled so SetScheduleConfig can enable, disable, or retune polling without restart.
func (s *Service) RunLoop(ctx context.Context) {
	if s.scheduleCh == nil {
		s.mu.Lock()
		if s.scheduleCh == nil {
			s.scheduleCh = make(chan struct{}, 1)
		}
		s.mu.Unlock()
	}
	for {
		enabled, interval := s.scheduleConfig()
		if !enabled {
			select {
			case <-ctx.Done():
				return
			case <-s.scheduleCh:
				continue
			}
		}
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-s.scheduleCh:
			timer.Stop()
			continue
		case <-timer.C:
			if stillEnabled, _ := s.scheduleConfig(); !stillEnabled {
				continue
			}
			if _, err := s.runScheduled(ctx); err != nil {
				s.logger.Warn("定时生活事件同步跳过或失败", "error", err)
			}
		}
	}
}

func (s *Service) runScheduled(ctx context.Context) (RunResult, error) {
	account, err := s.MainAccount(ctx)
	if err != nil {
		return RunResult{}, err
	}
	if account == nil {
		return RunResult{}, nil
	}
	lifeRules, err := s.loadEnabledLifeEventRules(ctx)
	if err != nil {
		return RunResult{}, fmt.Errorf("加载生活事件监控规则失败: %w", err)
	}
	strmRules, err := s.loadEnabledSTRMRules(ctx)
	if err != nil {
		return RunResult{}, fmt.Errorf("加载 STRM 规则失败: %w", err)
	}
	if len(lifeRules) == 0 && len(strmRules) == 0 {
		return RunResult{}, nil
	}
	if account.AuthMode != pan115.StrategyCookie || account.HasOpen || s.cfg.EffectivePan115Strategy(pan115.OpFile) != pan115.StrategyAuto {
		account.CookiePath = pan115.FormatAccountRef(account.ID, pan115.OpFile)
	}
	client := s.clientFactory(account.CookiePath)
	if !client.SupportsLifeEvents() {
		return RunResult{}, nil
	}
	return s.Run(ctx, "incremental")
}

// STRMRule describes a configured cloud-to-local STRM generation mapping.
type STRMRule struct {
	ID              int64  `json:"id"`
	Name            string `json:"name"`
	RemotePath      string `json:"remote_path"`
	RemoteFolderID  string `json:"remote_folder_id"`
	LocalDir        string `json:"local_dir"`
	OverwritePolicy string `json:"overwrite_policy"`
	Enabled         bool   `json:"enabled"`
}

// StartSTRMRuleAsync validates state, inserts the running sync_runs row synchronously,
// and executes the full rule scan in a background goroutine decoupled from the caller's HTTP context.
func (s *Service) StartSTRMRuleAsync(rule STRMRule) (RunResult, error) {
	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		return RunResult{}, fmt.Errorf("sync already running")
	}
	s.running = true
	s.mu.Unlock()

	bgCtx := context.Background()
	account, err := s.MainAccount(bgCtx)
	if err != nil {
		s.mu.Lock()
		s.running = false
		s.mu.Unlock()
		return RunResult{}, err
	}
	if account == nil {
		s.mu.Lock()
		s.running = false
		s.mu.Unlock()
		return RunResult{}, fmt.Errorf("no enabled main 115 account configured")
	}

	remoteBase := config.NormalizeCloudPath(rule.RemotePath)
	runID := newRunID()
	startedAt := database.UTCNow()
	s.setStarted()
	modeLabel := "strm:" + remoteBase
	res := RunResult{
		RunID:      runID,
		Mode:       modeLabel,
		Status:     "running",
		Phase:      "scanning",
		RuleID:     rule.ID,
		RuleName:   rule.Name,
		RemotePath: remoteBase,
		LocalDir:   rule.LocalDir,
		StartedAt:  startedAt,
	}
	s.setStatus(res)
	if _, derr := s.db.Exec(bgCtx,
		`INSERT INTO sync_runs(id, mode, status, started_at) VALUES(?,?,'running',?)`,
		runID, modeLabel, startedAt,
	); derr != nil {
		s.mu.Lock()
		s.running = false
		s.mu.Unlock()
		return RunResult{}, derr
	}
	go func() {
		defer func() {
			s.mu.Lock()
			s.running = false
			s.mu.Unlock()
		}()
		_, _ = s.runSTRMRuleLocked(bgCtx, rule, *account, res, true)
	}()
	return res, nil
}

// RunSTRMRule scans rule.RemotePath / rule.RemoteFolderID and writes .strm files under rule.LocalDir.
func (s *Service) RunSTRMRule(ctx context.Context, rule STRMRule) (RunResult, error) {
	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		return RunResult{}, fmt.Errorf("sync already running")
	}
	s.running = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.running = false
		s.mu.Unlock()
	}()

	account, err := s.MainAccount(ctx)
	if err != nil {
		return RunResult{}, err
	}
	if account == nil {
		return RunResult{}, fmt.Errorf("no enabled main 115 account configured")
	}
	return s.runSTRMRuleLocked(ctx, rule, *account, RunResult{}, false)
}

func (s *Service) runSTRMRuleLocked(ctx context.Context, rule STRMRule, account Account, preset RunResult, hasPreset bool) (RunResult, error) {
	if account.AuthMode != pan115.StrategyCookie || account.HasOpen || s.cfg.EffectivePan115Strategy(pan115.OpFile) != pan115.StrategyAuto {
		account.CookiePath = pan115.FormatAccountRef(account.ID, pan115.OpFile)
	}
	remoteBase := config.NormalizeCloudPath(rule.RemotePath)
	runID := preset.RunID
	startedAt := preset.StartedAt
	modeLabel := "strm:" + remoteBase
	res := preset
	if !hasPreset {
		runID = newRunID()
		startedAt = database.UTCNow()
		s.setStarted()
		res = RunResult{
			RunID:      runID,
			Mode:       modeLabel,
			Status:     "running",
			Phase:      "scanning",
			RuleID:     rule.ID,
			RuleName:   rule.Name,
			RemotePath: remoteBase,
			LocalDir:   rule.LocalDir,
			StartedAt:  startedAt,
		}
		s.setStatus(res)
		_, _ = s.db.Exec(ctx,
			`INSERT INTO sync_runs(id, mode, status, started_at) VALUES(?,?,'running',?)`,
			runID, modeLabel, startedAt,
		)
	}
	failRun := func(err error) (RunResult, error) {
		res.Status = "failed"
		res.Phase = "failed"
		res.Message = err.Error()
		res.ElapsedSeconds = s.elapsedSinceStart()
		res.LastUpdatedAt = database.UTCNow()
		finishedAt := database.UTCNow()
		pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if _, uerr := s.db.Exec(pctx, `
UPDATE sync_runs SET status=?, scanned=?, created=?, updated=?, skipped=?, deleted=?, subtitles=?, failed=?, finished_at=?, message=?
WHERE id=?`,
			res.Status, res.Scanned, res.Created, res.Updated, res.Skipped, res.Deleted, res.Subtitles, res.Failed, finishedAt, res.Message, runID,
		); uerr != nil {
			s.logger.Warn("更新扫描终态失败", "run", shortID(runID), "error", uerr)
		}
		s.setStatus(res)
		return res, err
	}

	client := s.clientFactory(account.CookiePath)
	uid := client.UserID()
	if uid == "" {
		if sum, serr := client.AccountSummary(ctx); serr == nil && sum.UID != "" {
			uid = sum.UID
		}
	}
	baselineTime := time.Now().Unix()

	rootID := strings.TrimSpace(rule.RemoteFolderID)
	if rootID == "" {
		if remoteBase == "/" {
			rootID = "0"
		} else {
			resolved, rerr := client.ResolvePath(ctx, remoteBase)
			if rerr != nil {
				return failRun(fmt.Errorf("解析云盘目录 %s 失败: %w", remoteBase, rerr))
			}
			rootID = resolved
		}
	}
	if rule.ID > 0 && strings.TrimSpace(rule.RemoteFolderID) == "" && rootID != "" {
		_, _ = s.db.Exec(ctx, `UPDATE strm_rules SET remote_folder_id=?, updated_at=? WHERE id=?`, rootID, database.UTCNow(), rule.ID)
	}
	policy := rule.OverwritePolicy
	if policy != "skip" {
		policy = "overwrite"
	}

	seen := make(map[string]struct{})
	lastLogAt := time.Now()
	subRateLimited := false
	subSkippedRateLimit := 0
	s.logger.Info("STRM 规则扫描开始", "run", shortID(runID), "rule", rule.Name, "remote", remoteBase, "cid", rootID, "local", rule.LocalDir, "policy", policy)
	runErr := s.walkTree(ctx, client, account.ID, rootID, &res, func(item pan115.PanFile) error {
		if _, dup := seen[item.FileID]; dup {
			return nil
		}
		seen[item.FileID] = struct{}{}
		if !s.isEligibleVideo(item.Name, item.Size) {
			if s.isEligibleSubtitle(item.Name, item.Size) {
				if subRateLimited {
					subSkippedRateLimit++
					return nil
				}
				relPath := strings.TrimLeft(strings.ReplaceAll(item.Path, "\\", "/"), "/")
				if relPath == "" {
					relPath = item.Name
				}
				if remoteBase != "/" {
					item.Path = remoteBase + "/" + relPath
				} else {
					item.Path = "/" + relPath
				}
				changed, rl, serr := s.syncSubtitle(ctx, account.ID, item, runID, rule.LocalDir, policy, remoteBase)
				if changed {
					res.Subtitles++
					s.setStatus(res)
				}
				if serr != nil && !rl {
					s.recordSyncRetry(ctx, account.ID, item, "subtitle", rule.LocalDir, remoteBase, serr)
				}
				if rl {
					subRateLimited = true
					s.logger.Warn("触发 115 持续限流，已暂停本轮剩余字幕下载，请稍后重新运行规则补齐", "run", shortID(runID), "rule", rule.Name)
				}
			}
			return nil
		}
		relPath := strings.TrimLeft(strings.ReplaceAll(item.Path, "\\", "/"), "/")
		if relPath == "" {
			relPath = item.Name
		}
		if remoteBase != "/" {
			item.Path = remoteBase + "/" + relPath
		} else {
			item.Path = "/" + relPath
		}
		res.Scanned++
		res.Phase = "processing"
		res.Message = ""
		res.CurrentFile = item.Name
		res.CurrentPath = item.Path
		res.LastUpdatedAt = database.UTCNow()
		created, updated, uerr := s.lifecycle.UpsertMediaAndSTRMTo(ctx, account.ID, item, runID, rule.LocalDir, policy, remoteBase)
		if uerr != nil {
			res.Failed++
			s.logger.Warn("STRM 写入失败", "file_id", item.FileID, "name", item.Name, "error", uerr)
			s.setStatus(res)
			return nil
		}
		switch {
		case created:
			res.Created++
		case updated:
			res.Updated++
		default:
			res.Skipped++
		}
		s.setStatus(res)
		if res.Scanned == 1 || res.Scanned%10 == 0 || time.Since(lastLogAt) >= 2*time.Second {
			lastLogAt = time.Now()
			s.logger.Info("STRM 生成进度",
				"run", shortID(runID),
				"rule", rule.Name,
				"scanned", res.Scanned,
				"created", res.Created,
				"updated", res.Updated,
				"skipped", res.Skipped,
				"subtitles", res.Subtitles,
				"failed", res.Failed,
				"current", item.Name,
			)
		}
		return nil
	})

	if runErr != nil {
		res.Status = "failed"
		res.Phase = "failed"
		res.Message = runErr.Error()
		s.logger.Error("STRM 规则扫描失败", "run", shortID(runID), "remote", remoteBase, "scanned", res.Scanned, "created", res.Created, "error", runErr)
	} else if res.Failed > 0 {
		res.Status = "failed"
		res.Phase = "failed"
		res.Message = fmt.Sprintf("有 %d 个文件生成 STRM 失败", res.Failed)
		runErr = fmt.Errorf("%s", res.Message)
		s.logger.Warn("STRM 规则扫描部分失败", "run", shortID(runID), "remote", remoteBase, "scanned", res.Scanned, "created", res.Created, "failed", res.Failed)
	} else {
		res.Status = "completed"
		res.Phase = "completed"
		res.Message = ""
		if subSkippedRateLimit > 0 {
			res.Message = fmt.Sprintf("因 115 限流跳过 %d 个字幕，稍后重跑规则可补齐", subSkippedRateLimit)
			s.logger.Warn("本轮因 115 限流跳过了部分字幕下载，稍后重跑规则可补齐", "run", shortID(runID), "remote", remoteBase, "skipped_subtitles", subSkippedRateLimit)
		}
		s.logger.Info("STRM 规则扫描完成", "run", shortID(runID), "remote", remoteBase, "scanned", res.Scanned, "created", res.Created, "updated", res.Updated, "skipped", res.Skipped, "subtitles", res.Subtitles)
	}
	res.ElapsedSeconds = s.elapsedSinceStart()
	res.LastUpdatedAt = database.UTCNow()
	if s.embyClient != nil && (res.Created > 0 || res.Updated > 0) {
		targetDir := rule.LocalDir
		go func() {
			s.embyClient.RefreshDirectories(context.Background(), []string{targetDir})
		}()
	}
	finishedAt := database.UTCNow()
	pctx, cancelPersist := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancelPersist()
	if runErr == nil && res.Failed == 0 {
		if existing, cerr := s.LoadCursor(pctx, account.ID); cerr == nil {
			if existing == nil || (existing.LastEventTime == 0 && existing.LastEventID == 0 && existing.LastFullAt == "") || (uid != "" && existing.Pan115UID != "" && existing.Pan115UID != uid) {
				if serr := s.SaveCursor(pctx, Cursor{
					AccountID:     account.ID,
					Pan115UID:     uid,
					LastEventID:   0,
					LastEventTime: baselineTime,
					LastFullAt:    finishedAt,
				}); serr != nil {
					s.logger.Warn("保存增量基线游标失败", "account", account.Name, "error", serr)
				}
			}
		}
	}
	if _, uerr := s.db.Exec(pctx, `
UPDATE sync_runs SET status=?, scanned=?, created=?, updated=?, skipped=?, deleted=?, subtitles=?, failed=?, finished_at=?, message=?
WHERE id=?`,
		res.Status, res.Scanned, res.Created, res.Updated, res.Skipped, res.Deleted, res.Subtitles, res.Failed, finishedAt, res.Message, runID,
	); uerr != nil {
		s.logger.Warn("更新扫描终态失败", "run", shortID(runID), "error", uerr)
	}
	s.pruneSyncRuns(pctx)
	s.setStatus(res)
	return res, runErr
}

func (s *Service) runIncremental(ctx context.Context, client *pan115.Client, account Account, cursor Cursor, res *RunResult) error {
	events, err := client.LifeEvents(ctx, cursor.LastEventID, cursor.LastEventTime, time.Second)
	if err != nil {
		if s.notifier != nil && pan115.IsAuthError(err) {
			s.notifier.ReportCredentialState(account.ID, account.Name, "115 凭据", true, err.Error())
		}
		return err
	}
	if s.notifier != nil {
		s.notifier.ReportCredentialState(account.ID, account.Name, "115 凭据", false, "")
	}
	// Apply deletes first so replaced files at the same path clear before successors write.
	sort.SliceStable(events, func(i, j int) bool {
		return events[i].IsDelete() && !events[j].IsDelete()
	})
	lifeRules, err := s.loadEnabledLifeEventRules(ctx)
	if err != nil {
		return fmt.Errorf("加载生活事件监控规则失败: %w", err)
	}
	strmRules, err := s.loadEnabledSTRMRules(ctx)
	if err != nil {
		return fmt.Errorf("加载 STRM 规则失败: %w", err)
	}
	// Prefer explicit life-event watch directories; fall back to enabled STRM rules.
	activeRules := lifeRules
	if len(activeRules) == 0 {
		activeRules = strmRules
	}
	warnedNoScope := false
	changedDirs := make(map[string]struct{})
	newestID := cursor.LastEventID
	newestTime := cursor.LastEventTime
	handled := make(map[string]struct{})
	var syncItems []notify.LifeSyncItem
	recordItem := func(action, itemPath, detail, errMsg string) {
		syncItems = append(syncItems, notify.LifeSyncItem{
			Action: action,
			Path:   itemPath,
			Detail: detail,
			Error:  errMsg,
		})
	}
	lookupIndexedPath := func(fileID string) string {
		var rp string
		_ = s.db.QueryRow(ctx, `SELECT remote_path FROM media_files WHERE account_id=? AND file_id=?`, account.ID, fileID).Scan(&rp)
		return rp
	}

	for _, ev := range events {
		if ev.ID > newestID {
			newestID = ev.ID
		}
		if ev.UpdateTime > newestTime {
			newestTime = ev.UpdateTime
		}
		if ev.FileID == "" {
			continue
		}
		res.Scanned++
		if ev.IsDelete() {
			if len(activeRules) > 0 {
				inScope, serr := s.isIndexedUnderRulesErr(ctx, account.ID, ev.FileID, activeRules)
				if serr != nil {
					res.Failed++
					recordItem("失败", ev.FileName, "检查删除归属范围失败", serr.Error())
					s.logger.Warn("检查删除事件范围失败", "file_id", ev.FileID, "error", serr)
					continue
				}
				if !inScope {
					res.Skipped++
					continue
				}
			}
			indexedPath := lookupIndexedPath(ev.FileID)
			if indexedPath == "" {
				indexedPath = ev.FileName
			}
			s.dirCache(account.ID).InvalidateFolder(ctx, ev.FileID)
			delDirs := s.lookupMediaTreeDirs(ctx, account.ID, ev.FileID)
			n, derr := s.lifecycle.DeleteMediaTree(ctx, account.ID, ev.FileID)
			if derr != nil {
				res.Failed++
				recordItem("失败", indexedPath, "删除本地文件失败", derr.Error())
				s.logger.Warn("事件删除失败", "file_id", ev.FileID, "event", ev.EventName, "error", derr)
				continue
			}
			if n > 0 {
				res.Deleted += n
				detail := ""
				if n > 1 {
					detail = fmt.Sprintf("联动清理 %d 个条目", n)
				}
				recordItem("删除", indexedPath, detail, "")
				s.logger.Info("生活事件同步删除本地文件", "event", ev.EventName, "file_id", ev.FileID, "removed", n)
				if len(delDirs) > 0 {
					for _, d := range delDirs {
						changedDirs[d] = struct{}{}
					}
				} else if s.cfg.STRMDir != "" {
					changedDirs[s.cfg.STRMDir] = struct{}{}
				}
			}
			continue
		}
		// Never apply add/update events without configured life-event watch directories or STRM rules.
		if len(activeRules) == 0 {
			if !warnedNoScope {
				warnedNoScope = true
				s.logger.Info("增量事件已跳过：未配置生活事件监控目录或 STRM 规则")
			}
			res.Skipped++
			continue
		}
		if isUploadLikeLifeEvent(ev) && s.isSelfUploadedAndReady(ctx, account.ID, ev.FileID) {
			if !s.hasFileAncestors(ctx, account.ID, ev.FileID) {
				if item, gerr := client.GetFile(ctx, ev.FileID); gerr == nil && item != nil && len(item.AncestorIDs) > 0 {
					s.backfillFileAncestors(ctx, account.ID, ev.FileID, item.AncestorIDs)
				}
			}
			res.Skipped++
			s.logger.Debug("跳过本项目已上传并入库的文件生活事件", "event", ev.EventName, "file_id", ev.FileID)
			continue
		}
		if ev.Type == 20 {
			s.dirCache(account.ID).InvalidateFolder(ctx, ev.FileID)
		}
		item, gerr := client.GetFile(ctx, ev.FileID)
		if gerr != nil {
			if errors.Is(gerr, pan115.ErrNotFound) {
				s.logger.Info("事件文件不可查询，保留现有 STRM", "file_id", ev.FileID, "event", ev.EventName)
				continue
			}
			res.Failed++
			recordItem("失败", ev.FileName, "查询文件信息失败", gerr.Error())
			s.logger.Warn("事件查询文件失败", "file_id", ev.FileID, "event", ev.EventName, "error", gerr)
			continue
		}
		if item.IsDir {
			s.dirCache(account.ID).InvalidateFolder(ctx, item.FileID)
		}
		updateAction := lifeSyncUpdateAction(ev.EventName)

		// When watch directories (or STRM rules) are configured, route rename/move/add events using matching rules;
		// only items previously indexed under activeRules and now moved outside are deleted.
		rule, matched := matchSTRMRule(*item, activeRules)
		if !matched {
			if strings.TrimSpace(item.Path) == "" && len(item.AncestorIDs) == 0 {
				s.logger.Warn("生活事件缺少路径与祖先信息，已跳过越界清理以防误删", "file_id", item.FileID, "event", ev.EventName)
				continue
			}
			wasInScope, serr := s.isIndexedUnderRulesErr(ctx, account.ID, item.FileID, activeRules)
			if serr != nil {
				res.Failed++
				recordItem("失败", item.Path, "检查原有归属范围失败", serr.Error())
				s.logger.Warn("检查移出事件原有归属失败", "file_id", item.FileID, "error", serr)
				continue
			}
			if !wasInScope {
				res.Skipped++
				continue
			}
			delDirs := s.lookupMediaTreeDirs(ctx, account.ID, item.FileID)
			n, derr := s.lifecycle.DeleteMediaTree(ctx, account.ID, item.FileID)
			if derr != nil {
				res.Failed++
				recordItem("失败", item.Path, "移出监控目录清理失败", derr.Error())
				s.logger.Warn("移出监控目录清理失败", "file_id", item.FileID, "path", item.Path, "error", derr)
				continue
			}
			if n > 0 {
				res.Deleted += n
				detail := ""
				if n > 1 {
					detail = fmt.Sprintf("联动清理 %d 个条目", n)
				}
				recordItem("移出清理", item.Path, detail, "")
				s.logger.Info("生活事件移出监控目录，已清理本地文件", "event", ev.EventName, "file_id", item.FileID, "path", item.Path, "removed", n)
				if len(delDirs) > 0 {
					for _, d := range delDirs {
						changedDirs[d] = struct{}{}
					}
				} else {
					for _, r := range activeRules {
						changedDirs[r.LocalDir] = struct{}{}
					}
				}
			}
			continue
		}
		if item.IsDir {
			prefix := strings.TrimRight(item.Path, "/")
			err := client.WalkTree(ctx, item.FileID, func(child pan115.PanFile) error {
				if _, dup := handled[child.FileID]; dup {
					return nil
				}
				if prefix != "" {
					child.Path = prefix + "/" + strings.TrimLeft(child.Path, "/")
				}
				child.AncestorIDs = append(append([]string{}, item.AncestorIDs...), child.AncestorIDs...)
				if s.isEligibleSubtitle(child.Name, child.Size) {
					handled[child.FileID] = struct{}{}
					changed, rl, serr := s.syncSubtitle(ctx, account.ID, child, res.RunID, rule.LocalDir, "overwrite", rule.RemotePath)
					if changed {
						res.Subtitles++
						if d := localSTRMDirForPath(rule.LocalDir, rule.RemotePath, child.Path); d != "" {
							changedDirs[d] = struct{}{}
						}
					}
					if serr != nil {
						res.Failed++
						recordItem("失败", child.Path, "字幕同步失败", serr.Error())
						if !rl {
							s.recordSyncRetry(ctx, account.ID, child, "subtitle", rule.LocalDir, rule.RemotePath, serr)
						}
					}
					return nil
				}
				if !s.isEligibleVideo(child.Name, child.Size) {
					return nil
				}
				handled[child.FileID] = struct{}{}
				if act, uerr := s.applyUpsertToAction(ctx, account.ID, child, rule.LocalDir, "overwrite", rule.RemotePath, res); uerr != nil {
					recordItem("失败", child.Path, "写入 STRM 失败", uerr.Error())
				} else if act == "created" {
					recordItem("新增", child.Path, "", "")
					if d := localSTRMDirForPath(rule.LocalDir, rule.RemotePath, child.Path); d != "" {
						changedDirs[d] = struct{}{}
					}
				} else if act == "updated" {
					recordItem(updateAction, child.Path, "", "")
					if d := localSTRMDirForPath(rule.LocalDir, rule.RemotePath, child.Path); d != "" {
						changedDirs[d] = struct{}{}
					}
				}
				return nil
			})
			if err != nil {
				res.Failed++
				recordItem("失败", item.Path, "展开目录失败", err.Error())
				s.logger.Warn("事件目录展开失败", "file_id", item.FileID, "error", err)
			}
			continue
		}
		if _, dup := handled[item.FileID]; dup {
			continue
		}
		if s.isEligibleSubtitle(item.Name, item.Size) {
			handled[item.FileID] = struct{}{}
			changed, rl, serr := s.syncSubtitle(ctx, account.ID, *item, res.RunID, rule.LocalDir, "overwrite", rule.RemotePath)
			if changed {
				res.Subtitles++
				if d := localSTRMDirForPath(rule.LocalDir, rule.RemotePath, item.Path); d != "" {
					changedDirs[d] = struct{}{}
				}
			}
			if serr != nil {
				res.Failed++
				recordItem("失败", item.Path, "字幕同步失败", serr.Error())
				if !rl {
					s.recordSyncRetry(ctx, account.ID, *item, "subtitle", rule.LocalDir, rule.RemotePath, serr)
				}
			}
			continue
		}
		if !s.isEligibleVideo(item.Name, item.Size) {
			res.Skipped++
			continue
		}
		handled[item.FileID] = struct{}{}
		if act, uerr := s.applyUpsertToAction(ctx, account.ID, *item, rule.LocalDir, "overwrite", rule.RemotePath, res); uerr != nil {
			recordItem("失败", item.Path, "写入 STRM 失败", uerr.Error())
		} else if act == "created" {
			recordItem("新增", item.Path, "", "")
			if d := localSTRMDirForPath(rule.LocalDir, rule.RemotePath, item.Path); d != "" {
				changedDirs[d] = struct{}{}
			}
		} else if act == "updated" {
			recordItem(updateAction, item.Path, "", "")
			if d := localSTRMDirForPath(rule.LocalDir, rule.RemotePath, item.Path); d != "" {
				changedDirs[d] = struct{}{}
			}
		}
	}

	hasChanges := res.Created > 0 || res.Updated > 0 || res.Deleted > 0 || res.Subtitles > 0
	var dirs []string
	if len(changedDirs) > 0 && hasChanges {
		dirs = make([]string, 0, len(changedDirs))
		for d := range changedDirs {
			dirs = append(dirs, d)
		}
		sort.Strings(dirs)
	}
	syncEv := notify.LifeSyncEvent{
		Created:    res.Created,
		Updated:    res.Updated,
		Deleted:    res.Deleted,
		Failed:     res.Failed,
		Items:      syncItems,
		EmbyDirs:   dirs,
		OccurredAt: time.Now(),
	}
	if s.embyClient != nil && len(dirs) > 0 {
		go func(ev notify.LifeSyncEvent) {
			ev.EmbyRefreshMode = s.embyClient.RefreshDirectories(context.Background(), dirs)
			if s.notifier != nil && ev.HasActionableContent() {
				s.notifier.EnqueueLifeSync(ev)
			}
		}(syncEv)
	} else if s.notifier != nil && syncEv.HasActionableContent() {
		s.notifier.EnqueueLifeSync(syncEv)
	}

	// Preserve previous cursor if any event failed so it is retried next cycle.
	if res.Failed > 0 {
		return fmt.Errorf("增量事件有 %d 条处理失败，游标未推进", res.Failed)
	}
	cursor.LastEventID = newestID
	cursor.LastEventTime = newestTime
	return s.SaveCursor(ctx, cursor)
}

func isUploadLikeLifeEvent(ev pan115.LifeEvent) bool {
	if ev.IsDelete() {
		return false
	}
	switch ev.EventName {
	case "upload_file", "upload_image_file":
		return true
	case "":
		return ev.Type == 1 || ev.Type == 2
	default:
		return false
	}
}

func (s *Service) isSelfUploadedAndReady(ctx context.Context, accountID int64, fileID string) bool {
	var strmPath, status, lastSeenRun string
	err := s.db.QueryRow(ctx,
		`SELECT strm_path, status, last_seen_run FROM media_files WHERE account_id=? AND file_id=?`,
		accountID, fileID,
	).Scan(&strmPath, &status, &lastSeenRun)
	if err != nil || status != "ready" || strings.TrimSpace(strmPath) == "" {
		return false
	}
	if _, serr := os.Stat(strmPath); serr != nil {
		return false
	}
	if lastSeenRun == "upload" {
		return true
	}
	var cnt int
	if err := s.db.QueryRow(ctx,
		`SELECT COUNT(*) FROM upload_jobs WHERE account_id=? AND file_id=? AND state='completed'`,
		accountID, fileID,
	).Scan(&cnt); err == nil && cnt > 0 {
		return true
	}
	return false
}

func (s *Service) hasFileAncestors(ctx context.Context, accountID int64, fileID string) bool {
	var cnt int
	if err := s.db.QueryRow(ctx,
		`SELECT COUNT(*) FROM file_ancestors WHERE account_id=? AND file_id=?`,
		accountID, fileID,
	).Scan(&cnt); err != nil {
		return false
	}
	return cnt > 0
}

func (s *Service) backfillFileAncestors(ctx context.Context, accountID int64, fileID string, ancestorIDs []string) {
	if len(ancestorIDs) == 0 {
		return
	}
	_ = s.db.WithWrite(ctx, func(tx *sql.Tx) error {
		for _, ancID := range ancestorIDs {
			if ancID == "" || ancID == "0" {
				continue
			}
			if _, err := tx.ExecContext(ctx,
				`INSERT OR IGNORE INTO file_ancestors(account_id, file_id, ancestor_id) VALUES(?,?,?)`,
				accountID, fileID, ancID,
			); err != nil {
				return err
			}
		}
		return nil
	})
}

func lifeSyncUpdateAction(eventName string) string {
	switch eventName {
	case "folder_rename", "file_rename", "rename_file":
		return "重命名"
	case "move_file", "move_image_file":
		return "移动"
	default:
		return "更新"
	}
}

func (s *Service) lookupMediaTreeDirs(ctx context.Context, accountID int64, fileOrFolderID string) []string {
	seen := make(map[string]struct{})
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" {
			return
		}
		d := filepath.Dir(p)
		if d == "" || d == "." {
			return
		}
		seen[d] = struct{}{}
	}
	if rows, err := s.db.Query(ctx, `
SELECT m.strm_path
FROM media_files m
WHERE m.account_id=? AND (
    m.file_id=?
    OR EXISTS (
        SELECT 1 FROM file_ancestors a
        WHERE a.account_id=m.account_id AND a.file_id=m.file_id AND a.ancestor_id=?
    )
)`, accountID, fileOrFolderID, fileOrFolderID); err == nil {
		for rows.Next() {
			var p string
			if rows.Scan(&p) == nil {
				add(p)
			}
		}
		_ = rows.Close()
	}
	if crows, err := s.db.Query(ctx, `
SELECT c.target_path
FROM companion_files c
WHERE c.account_id=? AND (
    c.file_id=?
    OR EXISTS (
        SELECT 1 FROM companion_ancestors a
        WHERE a.account_id=c.account_id AND a.file_id=c.file_id AND a.ancestor_id=?
    )
)`, accountID, fileOrFolderID, fileOrFolderID); err == nil {
		for crows.Next() {
			var p string
			if crows.Scan(&p) == nil {
				add(p)
			}
		}
		_ = crows.Close()
	}
	if len(seen) == 0 {
		return nil
	}
	dirs := make([]string, 0, len(seen))
	for d := range seen {
		dirs = append(dirs, d)
	}
	sort.Strings(dirs)
	return dirs
}

func localSTRMDirForPath(targetDir, stripPrefix, remotePath string) string {
	targetDir = strings.TrimSpace(targetDir)
	if targetDir == "" {
		return ""
	}
	localRel := strings.TrimSpace(remotePath)
	if localRel == "" {
		return targetDir
	}
	if !strings.HasPrefix(localRel, "/") {
		localRel = "/" + localRel
	}
	if stripPrefix != "" && stripPrefix != "/" {
		prefix := strings.TrimRight(config.NormalizeCloudPath(stripPrefix), "/")
		if strings.HasPrefix(localRel, prefix+"/") {
			localRel = strings.TrimPrefix(localRel, prefix+"/")
		}
	}
	if strmPath, err := strm.TargetSTRMPath(targetDir, localRel); err == nil {
		return filepath.Dir(strmPath)
	}
	return targetDir
}

const maxSubtitleBytes = 50 * 1024 * 1024

func (s *Service) syncSubtitle(ctx context.Context, accountID int64, item pan115.PanFile, runID, targetDir, policy, stripPrefix string) (bool, bool, error) {
	if item.PickCode == "" {
		return false, false, nil
	}
	dlFn := func(dctx context.Context) ([]byte, error) {
		dlClient := s.clientFactory(pan115.FormatAccountRef(accountID, pan115.OpDownload))
		ua := dlClient.UserAgent()
		link, err := dlClient.DownloadLink(dctx, item.PickCode, ua)
		if err != nil {
			return nil, err
		}
		if link.URL == "" {
			return nil, fmt.Errorf("empty subtitle download URL")
		}
		req, err := http.NewRequestWithContext(dctx, http.MethodGet, link.URL, nil)
		if err != nil {
			return nil, err
		}
		if ua != "" {
			req.Header.Set("User-Agent", ua)
		}
		for k, v := range link.Headers {
			if v != "" {
				req.Header.Set(k, v)
			}
		}
		hc := &http.Client{Timeout: 30 * time.Second}
		resp, err := hc.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 400 {
			return nil, fmt.Errorf("subtitle HTTP %d", resp.StatusCode)
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, maxSubtitleBytes+1))
		if err != nil {
			return nil, err
		}
		if len(data) > maxSubtitleBytes {
			return nil, fmt.Errorf("subtitle exceeds %d bytes", maxSubtitleBytes)
		}
		return data, nil
	}
	created, updated, err := s.lifecycle.UpsertSubtitleFile(ctx, accountID, item, runID, targetDir, policy, dlFn, stripPrefix)
	if err != nil {
		s.logger.Warn("字幕同步失败", "file_id", item.FileID, "name", item.Name, "error", err)
		return false, pan115.IsRateLimitError(err), err
	}
	if created || updated {
		s.logger.Info("字幕已同步到本地 STRM 目录", "name", item.Name, "created", created, "updated", updated)
		return true, false, nil
	}
	return false, false, nil
}

func (s *Service) recordSyncRetry(ctx context.Context, accountID int64, item pan115.PanFile, kind, localDir, stripPrefix string, syncErr error) {
	now := database.UTCNow()
	nextAt := time.Now().UTC().Add(2 * time.Minute).Format(time.RFC3339)
	_, _ = s.db.Exec(ctx, `
INSERT INTO sync_retry_items(account_id, file_id, item_kind, remote_path, local_dir, strip_prefix, attempts, last_error, next_retry_at, created_at, updated_at)
VALUES(?,?,?,?,?,?,1,?,?,?,?)
ON CONFLICT(account_id, file_id, item_kind) DO UPDATE SET
    remote_path=excluded.remote_path,
    local_dir=excluded.local_dir,
    strip_prefix=excluded.strip_prefix,
    attempts=sync_retry_items.attempts+1,
    last_error=excluded.last_error,
    next_retry_at=excluded.next_retry_at,
    updated_at=excluded.updated_at`,
		accountID, item.FileID, kind, item.Path, localDir, stripPrefix, syncErr.Error(), nextAt, now, now,
	)
}

// ProcessPendingSubtitleRetries retries due subtitle download failures recorded in sync_retry_items.
func (s *Service) ProcessPendingSubtitleRetries(ctx context.Context) (int, error) {
	const maxAttempts = 10
	nowRFC := time.Now().UTC().Format(time.RFC3339)
	rows, err := s.db.Query(ctx, `
SELECT id, account_id, file_id, remote_path, local_dir, strip_prefix, attempts
FROM sync_retry_items
WHERE item_kind='subtitle' AND (next_retry_at='' OR next_retry_at<=?)
ORDER BY id LIMIT 20`, nowRFC)
	if err != nil {
		return 0, err
	}
	type retryRow struct {
		id          int64
		accountID   int64
		fileID      string
		remotePath  string
		localDir    string
		stripPrefix string
		attempts    int
	}
	var items []retryRow
	for rows.Next() {
		var r retryRow
		if rows.Scan(&r.id, &r.accountID, &r.fileID, &r.remotePath, &r.localDir, &r.stripPrefix, &r.attempts) == nil {
			items = append(items, r)
		}
	}
	_ = rows.Close()
	if len(items) == 0 {
		return 0, nil
	}
	succeeded := 0
	for _, it := range items {
		if ctx.Err() != nil {
			return succeeded, ctx.Err()
		}
		if it.attempts >= maxAttempts {
			_, _ = s.db.Exec(ctx, `DELETE FROM sync_retry_items WHERE id=?`, it.id)
			continue
		}
		cli := s.clientFactory(pan115.FormatAccountRef(it.accountID, pan115.OpFile))
		file, gerr := cli.GetFile(ctx, it.fileID)
		if errors.Is(gerr, pan115.ErrNotFound) {
			_, _ = s.db.Exec(ctx, `DELETE FROM sync_retry_items WHERE id=?`, it.id)
			continue
		}
		if gerr != nil {
			backoff := time.Duration(min(it.attempts+1, 12)) * 5 * time.Minute
			nextAt := time.Now().UTC().Add(backoff).Format(time.RFC3339)
			_, _ = s.db.Exec(ctx, `UPDATE sync_retry_items SET attempts=attempts+1, last_error=?, next_retry_at=?, updated_at=? WHERE id=?`,
				gerr.Error(), nextAt, database.UTCNow(), it.id)
			continue
		}
		if strings.TrimSpace(it.remotePath) != "" {
			file.Path = it.remotePath
		}
		changed, rl, serr := s.syncSubtitle(ctx, it.accountID, *file, "retry", it.localDir, "overwrite", it.stripPrefix)
		if serr == nil {
			_, _ = s.db.Exec(ctx, `DELETE FROM sync_retry_items WHERE id=?`, it.id)
			succeeded++
			if changed && s.embyClient != nil && it.localDir != "" {
				targetDir := it.localDir
				go func() {
					s.embyClient.RefreshDirectories(context.Background(), []string{targetDir})
				}()
			}
			continue
		}
		backoff := time.Duration(min(it.attempts+1, 12)) * 5 * time.Minute
		nextAt := time.Now().UTC().Add(backoff).Format(time.RFC3339)
		_, _ = s.db.Exec(ctx, `UPDATE sync_retry_items SET attempts=attempts+1, last_error=?, next_retry_at=?, updated_at=? WHERE id=?`,
			serr.Error(), nextAt, database.UTCNow(), it.id)
		if rl {
			break
		}
	}
	return succeeded, nil
}

func (s *Service) loadEnabledSTRMRules(ctx context.Context) ([]STRMRule, error) {
	rows, err := s.db.Query(ctx,
		`SELECT id, name, remote_path, remote_folder_id, local_dir, overwrite_policy, enabled FROM strm_rules WHERE enabled=1`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []STRMRule
	for rows.Next() {
		var r STRMRule
		var en int
		if err := rows.Scan(&r.ID, &r.Name, &r.RemotePath, &r.RemoteFolderID, &r.LocalDir, &r.OverwritePolicy, &en); err == nil {
			r.Enabled = en != 0
			out = append(out, r)
		}
	}
	return out, rows.Err()
}

func (s *Service) loadEnabledLifeEventRules(ctx context.Context) ([]STRMRule, error) {
	rows, err := s.db.Query(ctx,
		`SELECT id, name, remote_path, remote_folder_id, local_dir, enabled FROM life_event_rules WHERE enabled=1`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []STRMRule
	for rows.Next() {
		var r STRMRule
		var en int
		if err := rows.Scan(&r.ID, &r.Name, &r.RemotePath, &r.RemoteFolderID, &r.LocalDir, &en); err == nil {
			r.OverwritePolicy = "overwrite"
			r.Enabled = en != 0
			out = append(out, r)
		}
	}
	return out, rows.Err()
}

func (s *Service) isIndexedUnderRules(ctx context.Context, accountID int64, fileID string, rules []STRMRule) bool {
	matched, err := s.isIndexedUnderRulesErr(ctx, accountID, fileID, rules)
	return err == nil && matched
}

func (s *Service) isIndexedUnderRulesErr(ctx context.Context, accountID int64, fileID string, rules []STRMRule) (bool, error) {
	if len(rules) == 0 {
		return true, nil
	}
	var remotePath string
	isCompanion := false
	err := s.db.QueryRow(ctx,
		`SELECT remote_path FROM media_files WHERE account_id=? AND file_id=?`,
		accountID, fileID,
	).Scan(&remotePath)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			return false, err
		}
		// Check media_files whose ancestor matches fileID (folder delete/move).
		rows, qerr := s.db.Query(ctx,
			`SELECT m.remote_path FROM media_files m
			 JOIN file_ancestors a ON a.account_id=m.account_id AND a.file_id=m.file_id
			 WHERE a.account_id=? AND a.ancestor_id=? LIMIT 20`,
			accountID, fileID,
		)
		if qerr != nil {
			return false, qerr
		}
		for rows.Next() {
			var rp string
			if serr := rows.Scan(&rp); serr != nil {
				_ = rows.Close()
				return false, serr
			}
			if _, ok := matchSTRMRule(pan115.PanFile{Path: rp}, rules); ok {
				_ = rows.Close()
				return true, nil
			}
		}
		if rerr := rows.Err(); rerr != nil {
			_ = rows.Close()
			return false, rerr
		}
		_ = rows.Close()

		// Check companion_files whose ancestor matches fileID (subtitle-only folder delete/move).
		crows, cqerr := s.db.Query(ctx,
			`SELECT c.source_path FROM companion_files c
			 JOIN companion_ancestors a ON a.account_id=c.account_id AND a.file_id=c.file_id
			 WHERE a.account_id=? AND a.ancestor_id=? LIMIT 20`,
			accountID, fileID,
		)
		if cqerr != nil {
			return false, cqerr
		}
		for crows.Next() {
			var rp string
			if serr := crows.Scan(&rp); serr != nil {
				_ = crows.Close()
				return false, serr
			}
			if _, ok := matchSTRMRule(pan115.PanFile{Path: rp}, rules); ok {
				_ = crows.Close()
				return true, nil
			}
		}
		if rerr := crows.Err(); rerr != nil {
			_ = crows.Close()
			return false, rerr
		}
		_ = crows.Close()

		// Check standalone companion file (subtitle delete/move). Note column is source_path.
		cerr := s.db.QueryRow(ctx,
			`SELECT source_path FROM companion_files WHERE account_id=? AND file_id=?`,
			accountID, fileID,
		).Scan(&remotePath)
		if cerr != nil {
			if errors.Is(cerr, sql.ErrNoRows) {
				return false, nil
			}
			return false, cerr
		}
		isCompanion = true
	}
	ancTable := "file_ancestors"
	if isCompanion {
		ancTable = "companion_ancestors"
	}
	var ancs []string
	rows, qerr := s.db.Query(ctx, `SELECT ancestor_id FROM `+ancTable+` WHERE account_id=? AND file_id=?`, accountID, fileID)
	if qerr != nil {
		return false, qerr
	}
	for rows.Next() {
		var aid string
		if serr := rows.Scan(&aid); serr != nil {
			_ = rows.Close()
			return false, serr
		}
		ancs = append(ancs, aid)
	}
	if rerr := rows.Err(); rerr != nil {
		_ = rows.Close()
		return false, rerr
	}
	_ = rows.Close()
	_, matched := matchSTRMRule(pan115.PanFile{FileID: fileID, Path: remotePath, AncestorIDs: ancs}, rules)
	return matched, nil
}

func matchSTRMRule(item pan115.PanFile, rules []STRMRule) (STRMRule, bool) {
	normPath := config.NormalizeCloudPath(item.Path)
	var best STRMRule
	bestLen := -1
	for _, r := range rules {
		rp := config.NormalizeCloudPath(r.RemotePath)
		pathMatched := rp == "/" || normPath == rp || strings.HasPrefix(normPath, rp+"/")
		idMatched := false
		if r.RemoteFolderID != "" && r.RemoteFolderID != "0" {
			if item.FileID == r.RemoteFolderID {
				idMatched = true
			} else {
				for _, anc := range item.AncestorIDs {
					if anc == r.RemoteFolderID {
						idMatched = true
						break
					}
				}
			}
		}
		if pathMatched || idMatched {
			if len(rp) > bestLen {
				best = r
				bestLen = len(rp)
			}
		}
	}
	return best, bestLen >= 0
}

func (s *Service) applyUpsertToAction(ctx context.Context, accountID int64, item pan115.PanFile, targetDir, policy, stripPrefix string, res *RunResult) (string, error) {
	created, updated, err := s.lifecycle.UpsertMediaAndSTRMTo(ctx, accountID, item, res.RunID, targetDir, policy, stripPrefix)
	if err != nil {
		res.Failed++
		s.logger.Warn("事件写入 STRM 失败", "file_id", item.FileID, "path", item.Path, "error", err)
		return "failed", err
	}
	switch {
	case created:
		res.Created++
		return "created", nil
	case updated:
		res.Updated++
		return "updated", nil
	default:
		res.Skipped++
		return "skipped", nil
	}
}

// MainAccount loads the singleton enabled main 115 account.
func (s *Service) MainAccount(ctx context.Context) (*Account, error) {
	var a Account
	var enabled, hasOpen int
	err := s.db.QueryRow(ctx, `
SELECT id, name, client_type, cookie_path, auth_mode, (access_token<>'' OR refresh_token<>''), role, temp_folder_path, enabled
FROM accounts WHERE role='main' AND enabled=1 LIMIT 1`,
	).Scan(&a.ID, &a.Name, &a.ClientType, &a.CookiePath, &a.AuthMode, &hasOpen, &a.Role, &a.TempFolderPath, &enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	a.HasOpen = hasOpen != 0
	a.Enabled = enabled != 0
	return &a, nil
}

// LoadCursor fetches the saved event cursor for accountID.
func (s *Service) LoadCursor(ctx context.Context, accountID int64) (*Cursor, error) {
	var c Cursor
	var lastFull sql.NullString
	err := s.db.QueryRow(ctx, `
SELECT account_id, pan115_uid, last_event_id, last_event_time, last_full_at
FROM event_cursors WHERE account_id=?`, accountID,
	).Scan(&c.AccountID, &c.Pan115UID, &c.LastEventID, &c.LastEventTime, &lastFull)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	c.LastFullAt = lastFull.String
	return &c, nil
}

// SaveCursor persists the event cursor watermark.
func (s *Service) SaveCursor(ctx context.Context, c Cursor) error {
	now := database.UTCNow()
	_, err := s.db.Exec(ctx, `
INSERT INTO event_cursors(account_id, pan115_uid, last_event_id, last_event_time, last_full_at, updated_at)
VALUES(?,?,?,?,?,?)
ON CONFLICT(account_id) DO UPDATE SET
    pan115_uid=excluded.pan115_uid,
    last_event_id=excluded.last_event_id,
    last_event_time=excluded.last_event_time,
    last_full_at=COALESCE(NULLIF(excluded.last_full_at,''), event_cursors.last_full_at),
    updated_at=excluded.updated_at`,
		c.AccountID, c.Pan115UID, c.LastEventID, c.LastEventTime, c.LastFullAt, now,
	)
	return err
}

func (s *Service) isEligibleSubtitle(name string, sizeBytes int64) bool {
	if sizeBytes > maxSubtitleBytes {
		return false
	}
	ext := strings.ToLower(filepath.Ext(name))
	s.mu.Lock()
	_, ok := s.subtitleExts[ext]
	s.mu.Unlock()
	return ok
}

func (s *Service) isEligibleVideo(name string, sizeBytes int64) bool {
	ext := strings.ToLower(filepath.Ext(name))
	s.mu.Lock()
	_, ok := s.videoExts[ext]
	minBytes := s.minVideoMB * 1024 * 1024
	s.mu.Unlock()
	if !ok {
		return false
	}
	if minBytes > 0 && sizeBytes > 0 && sizeBytes < minBytes {
		return false
	}
	return true
}

func (s *Service) setStarted() {
	s.mu.Lock()
	s.startedTime = time.Now()
	s.mu.Unlock()
}

func (s *Service) elapsedSinceStart() float64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.startedTime.IsZero() {
		return 0
	}
	d := time.Since(s.startedTime).Seconds()
	if d < 0 {
		return 0
	}
	return d
}

func (s *Service) setStatus(res RunResult) {
	s.mu.Lock()
	s.status = res
	s.mu.Unlock()
}

func newRunID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (s *Service) walkTree(ctx context.Context, client *pan115.Client, accountID int64, rootID string, res *RunResult, fn func(pan115.PanFile) error) error {
	if !client.IsOpenMode() {
		return client.WalkTree(ctx, rootID, fn)
	}
	s.logger.Info("启用 OpenAPI 穿透扫描模式", "run", shortID(res.RunID), "root_id", rootID)
	lastLogAt := time.Now()
	opts := pan115.FlatScanOptions{
		DirCache: s.dirCache(accountID),
		ShouldInclude: func(item pan115.PanFile) bool {
			if s.isEligibleVideo(item.Name, item.Size) {
				return true
			}
			return s.isEligibleSubtitle(item.Name, item.Size)
		},
		OnProgress: func(phase string, done, total, cached int) {
			if phase == "listing" {
				res.Phase = "scanning"
				res.Message = fmt.Sprintf("穿透拉取文件列表：%d / %d", done, total)
			} else {
				res.Phase = "resolving"
				res.Message = fmt.Sprintf("解析目录路径：%d / %d（缓存命中 %d）", done, total, cached)
			}
			res.LastUpdatedAt = database.UTCNow()
			s.setStatus(*res)
			if done == total || time.Since(lastLogAt) >= 3*time.Second {
				lastLogAt = time.Now()
				s.logger.Info("穿透扫描进度",
					"run", shortID(res.RunID),
					"phase", phase,
					"done", done,
					"total", total,
					"cached", cached,
				)
			}
		},
	}
	return client.WalkTreeFlat(ctx, rootID, opts, fn)
}

type sqlDirCache struct {
	db        *database.DB
	accountID int64
}

func (s *Service) dirCache(accountID int64) sqlDirCache {
	return sqlDirCache{db: s.db, accountID: accountID}
}

func (c sqlDirCache) GetDir(ctx context.Context, folderID string) (pan115.DirMeta, bool) {
	var dm pan115.DirMeta
	var ancRaw string
	err := c.db.QueryRow(ctx,
		`SELECT folder_id, parent_id, name, full_path, ancestor_ids FROM pan115_dir_cache WHERE account_id=? AND folder_id=?`,
		c.accountID, folderID,
	).Scan(&dm.FolderID, &dm.ParentID, &dm.Name, &dm.FullPath, &ancRaw)
	if err != nil {
		return pan115.DirMeta{}, false
	}
	if ancRaw != "" {
		dm.AncestorIDs = strings.Split(ancRaw, ",")
	}
	return dm, true
}

func (c sqlDirCache) PutDirs(ctx context.Context, dirs []pan115.DirMeta) error {
	if len(dirs) == 0 {
		return nil
	}
	now := database.UTCNow()
	return c.db.WithWrite(ctx, func(tx *sql.Tx) error {
		for _, dm := range dirs {
			if dm.FolderID == "" || dm.FolderID == "0" {
				continue
			}
			_, err := tx.ExecContext(ctx, `
INSERT INTO pan115_dir_cache(account_id, folder_id, parent_id, name, full_path, ancestor_ids, updated_at)
VALUES(?,?,?,?,?,?,?)
ON CONFLICT(account_id, folder_id) DO UPDATE SET
    parent_id=excluded.parent_id,
    name=excluded.name,
    full_path=excluded.full_path,
    ancestor_ids=excluded.ancestor_ids,
    updated_at=excluded.updated_at`,
				c.accountID, dm.FolderID, dm.ParentID, dm.Name, dm.FullPath, strings.Join(dm.AncestorIDs, ","), now,
			)
			if err != nil {
				return err
			}
		}
		return nil
	})
}

func (c sqlDirCache) InvalidateFolder(ctx context.Context, folderID string) {
	if folderID == "" || folderID == "0" {
		return
	}
	pattern := "%," + folderID + ",%"
	_, _ = c.db.Exec(ctx,
		`DELETE FROM pan115_dir_cache WHERE account_id=? AND (folder_id=? OR (',' || ancestor_ids || ',') LIKE ?)`,
		c.accountID, folderID, pattern,
	)
}

func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}
