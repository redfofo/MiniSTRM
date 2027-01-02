package upload

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"

	"ministrm/internal/cd2"
	"ministrm/internal/config"
	"ministrm/internal/database"
	"ministrm/internal/emby"
	"ministrm/internal/lifecycle"
	"ministrm/internal/notify"
	"ministrm/internal/pan115"
	"ministrm/internal/strm"
)

// ErrAlreadyUploading is returned when a duplicate upload is attempted while the same file is already in flight.
var ErrAlreadyUploading = errors.New("upload already in progress")

// ErrDelayWaiting is returned when a delayed rapid-check job is not yet due for its next check.
var ErrDelayWaiting = errors.New("upload delayed waiting for next rapid check")

// errFallbackUploadNeeded signals rapidWorker to hand an exhausted delayed job to the normal upload queue.
var errFallbackUploadNeeded = errors.New("rapid check missed; fallback upload queued")

// Job represents one row in the upload_jobs table.
type Job struct {
	ID             int64  `json:"id"`
	AccountID      int64  `json:"account_id"`
	TargetType     string `json:"target_type"`
	LocalPath      string `json:"local_path"`
	RemoteRoot     string `json:"remote_root"`
	RemotePath     string `json:"remote_path"`
	Size           int64  `json:"size"`
	SHA1           string `json:"sha1"`
	MTime          int64  `json:"mtime"`
	State          string `json:"state"`
	UploadMode     string `json:"upload_mode"` // "" | "rapid" | "upload"
	Attempt        int    `json:"attempt"`
	RapidChecks    int    `json:"rapid_checks"`
	DelayMaxChecks int    `json:"delay_max_checks"`
	NextCheckAt    string `json:"next_check_at"`
	LocalSTRMPath  string `json:"local_strm_path"`
	FileID         string `json:"file_id"`
	PickCode       string `json:"pick_code"`
	LastError      string `json:"last_error"`
	CompletedAt    string `json:"completed_at"`
	CreatedAt      string `json:"created_at"`
	UpdatedAt      string `json:"updated_at"`
}

// UploadStats counts visible jobs and their file sizes (including rapid hits).
type UploadStats struct {
	Date                string `json:"date"`
	TodayTotal          int    `json:"today_total"`
	TodayRapid          int    `json:"today_rapid"`
	TodayUpload         int    `json:"today_upload"`
	TodayTotalBytes     int64  `json:"today_total_bytes"`
	TodayRapidBytes     int64  `json:"today_rapid_bytes"`
	TodayUploadBytes    int64  `json:"today_upload_bytes"`
	TotalCompleted      int    `json:"total_completed"`
	TotalRapid          int    `json:"total_rapid"`
	TotalUpload         int    `json:"total_upload"`
	TotalCompletedBytes int64  `json:"total_completed_bytes"`
	TotalRapidBytes     int64  `json:"total_rapid_bytes"`
	TotalUploadBytes    int64  `json:"total_upload_bytes"`
	TotalFailed         int    `json:"total_failed"`
}

type pendingCandidate struct {
	rule      config.WatchRule
	localPath string
	size      int64
	mtime     int64
	lastSeen  time.Time
}

// ActiveUpload reports live progress for an in-flight or recently completed upload job.
type ActiveUpload struct {
	Key            string  `json:"key"`
	JobID          int64   `json:"job_id"`
	FileName       string  `json:"file_name"`
	LocalPath      string  `json:"local_path"`
	RemotePath     string  `json:"remote_path"`
	RuleName       string  `json:"rule_name"`
	TargetType     string  `json:"target_type"` // 115 | cd2
	Phase          string  `json:"phase"`       // hashing | checking | rapid_hit | uploading | completing | strm | completed | failed
	BytesDone      int64   `json:"bytes_done"`
	BytesTotal     int64   `json:"bytes_total"`
	SpeedBPS       float64 `json:"speed_bps"`
	Percent        float64 `json:"percent"`
	ETASeconds     int64   `json:"eta_seconds"`
	InstantHit     bool    `json:"instant_hit"`
	StartedAt      string  `json:"started_at"`
	ElapsedSeconds float64 `json:"elapsed_seconds"`
	Error          string  `json:"error,omitempty"`
}

type activeUploadState struct {
	ActiveUpload
	startedAt time.Time
	lastAt    time.Time
	lastBytes int64
	lastLogAt time.Time
	doneAt    time.Time
}

// Service monitors local folders and uploads stable files to configured 115 target paths.
type Service struct {
	cfg           config.Config
	db            *database.DB
	lifecycle     *lifecycle.Service
	clientFactory func(cookiePath string) *pan115.Client
	embyClient    *emby.Client
	notifier      *notify.Notifier
	logger        *slog.Logger

	mu                   sync.Mutex
	folderMu             sync.Mutex
	rules                []config.WatchRule
	candidates           map[string]*pendingCandidate
	queued               map[string]struct{}
	rapidQueued          map[string]struct{}
	inFlight             map[string]struct{}
	inFlightLocal        map[string]int
	dirtyLocal           map[string]config.WatchRule
	active               map[string]*activeUploadState
	folderCache          map[string]string
	folderCacheAccountID int64
	cd2FolderCache       map[string]struct{}
	cd2APIURL            string
	cd2APIToken          string
	cd2UploadImmediately bool
	cd2Client            *cd2.Client
	delayMinBytes        int64
	queue                chan pendingCandidate
	rapidQueue           chan pendingCandidate
	reloadCh             chan struct{}
}

// NewService constructs a local-to-115 upload watcher service.
func NewService(
	cfg config.Config,
	db *database.DB,
	lc *lifecycle.Service,
	clientFactory func(cookiePath string) *pan115.Client,
	logger *slog.Logger,
) *Service {
	if clientFactory == nil {
		clientFactory = func(cookiePath string) *pan115.Client {
			return pan115.NewClient(cookiePath)
		}
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Service{
		cfg:                  cfg,
		db:                   db,
		lifecycle:            lc,
		clientFactory:        clientFactory,
		logger:               logger.With("logger", "ministrm.upload"),
		candidates:           make(map[string]*pendingCandidate),
		queued:               make(map[string]struct{}),
		rapidQueued:          make(map[string]struct{}),
		inFlight:             make(map[string]struct{}),
		inFlightLocal:        make(map[string]int),
		dirtyLocal:           make(map[string]config.WatchRule),
		active:               make(map[string]*activeUploadState),
		folderCache:          make(map[string]string),
		cd2FolderCache:       make(map[string]struct{}),
		cd2APIURL:            strings.TrimRight(strings.TrimSpace(cfg.CD2APIURL), "/"),
		cd2APIToken:          strings.TrimSpace(cfg.CD2APIToken),
		cd2UploadImmediately: cfg.CD2UploadImmediately,
		delayMinBytes:        config.DelayUploadMinBytes,
		queue:                make(chan pendingCandidate, 256),
		rapidQueue:           make(chan pendingCandidate, 256),
		reloadCh:             make(chan struct{}, 1),
	}
}

// SetCD2Config hot-updates CloudDrive2 API connection settings for upload rules targeting "cd2".
func (s *Service) SetCD2Config(apiURL, apiToken string, uploadImmediately bool) {
	norm := strings.TrimRight(strings.TrimSpace(apiURL), "/")
	tok := strings.TrimSpace(apiToken)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cd2APIURL != norm || s.cd2APIToken != tok {
		if s.cd2Client != nil {
			s.cd2Client.CloseIdleConnections()
			s.cd2Client = nil
		}
	}
	if s.cd2APIURL != norm {
		s.cd2FolderCache = make(map[string]struct{})
	}
	s.cd2APIURL = norm
	s.cd2APIToken = tok
	s.cd2UploadImmediately = uploadImmediately
}

func (s *Service) getCD2Client() (*cd2.Client, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cd2Client != nil {
		return s.cd2Client, s.cd2UploadImmediately, nil
	}
	cli, err := cd2.NewClient(s.cd2APIURL, s.cd2APIToken)
	if err != nil {
		return nil, s.cd2UploadImmediately, err
	}
	s.cd2Client = cli
	return cli, s.cd2UploadImmediately, nil
}

func (s *Service) cd2Config() (string, string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cd2APIURL, s.cd2APIToken, s.cd2UploadImmediately
}

// ActiveUploads returns in-flight and recently finished uploads (kept for 15s for UI feedback).
func (s *Service) ActiveUploads() []ActiveUpload {
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]ActiveUpload, 0, len(s.active))
	for k, st := range s.active {
		if !st.doneAt.IsZero() && now.Sub(st.doneAt) > 15*time.Second {
			delete(s.active, k)
			continue
		}
		snap := st.ActiveUpload
		if st.doneAt.IsZero() {
			snap.ElapsedSeconds = max(now.Sub(st.startedAt).Seconds(), 0)
		}
		out = append(out, snap)
	}
	return out
}

func (s *Service) deleteActiveUpload(key string) {
	s.mu.Lock()
	delete(s.active, key)
	s.mu.Unlock()
}

func (s *Service) setActiveUpload(key string, jobID int64, ruleName, targetType, initialPhase, localPath, remotePath string, total int64) {
	now := time.Now()
	if targetType == "" {
		targetType = "115"
	}
	if initialPhase == "" {
		initialPhase = "hashing"
	}
	s.mu.Lock()
	for k, st := range s.active {
		if !st.doneAt.IsZero() && now.Sub(st.doneAt) > 15*time.Second {
			delete(s.active, k)
		}
	}
	s.active[key] = &activeUploadState{
		ActiveUpload: ActiveUpload{
			Key:        key,
			JobID:      jobID,
			FileName:   filepath.Base(localPath),
			LocalPath:  localPath,
			RemotePath: remotePath,
			RuleName:   ruleName,
			TargetType: targetType,
			Phase:      initialPhase,
			BytesTotal: total,
			StartedAt:  now.UTC().Format(time.RFC3339),
		},
		startedAt: now,
		lastAt:    now,
	}
	s.mu.Unlock()
}

func (s *Service) updateActiveUpload(key, phase string, done, total int64, instant bool, errMsg string) {
	now := time.Now()
	var shouldLog bool
	var logPhase string
	var logFile string
	var logPct float64
	var logSpeed float64

	s.mu.Lock()
	st, ok := s.active[key]
	if ok {
		prevPhase := st.Phase
		if phase != prevPhase {
			// Reset speed baseline when switching between hashing and uploading.
			st.lastAt = now
			st.lastBytes = done
			st.SpeedBPS = 0
			shouldLog = true
			logPhase = phase
		} else if (phase == "hashing" || phase == "uploading") && now.Sub(st.lastLogAt) >= 4*time.Second {
			shouldLog = true
			logPhase = phase
		}
		st.Phase = phase
		if total > 0 {
			st.BytesTotal = total
		}
		if done >= 0 {
			dt := now.Sub(st.lastAt).Seconds()
			if dt >= 0.25 && done >= st.lastBytes {
				instSpeed := float64(done-st.lastBytes) / dt
				if st.SpeedBPS <= 0 {
					st.SpeedBPS = instSpeed
				} else {
					st.SpeedBPS = st.SpeedBPS*0.65 + instSpeed*0.35
				}
				st.lastAt = now
				st.lastBytes = done
			}
			st.BytesDone = done
		}
		if st.BytesTotal > 0 {
			pct := float64(st.BytesDone) / float64(st.BytesTotal) * 100
			if pct > 100 {
				pct = 100
			}
			st.Percent = pct
			if st.SpeedBPS > 0 && st.BytesTotal > st.BytesDone {
				st.ETASeconds = int64(float64(st.BytesTotal-st.BytesDone) / st.SpeedBPS)
			} else {
				st.ETASeconds = 0
			}
		}
		if instant {
			st.InstantHit = true
		}
		if errMsg != "" {
			st.Error = errMsg
		}
		st.ElapsedSeconds = max(now.Sub(st.startedAt).Seconds(), 0)
		if phase == "completed" || phase == "failed" {
			st.doneAt = now
			if phase == "completed" {
				st.Percent = 100
				st.BytesDone = st.BytesTotal
				st.ETASeconds = 0
			}
		}
		if shouldLog {
			st.lastLogAt = now
			logFile = st.FileName
			logPct = st.Percent
			logSpeed = st.SpeedBPS
		}
	}
	s.mu.Unlock()

	if shouldLog {
		mbps := logSpeed / (1024 * 1024)
		switch logPhase {
		case "hashing":
			s.logger.Info("秒传校验进度", "file", logFile, "percent", fmt.Sprintf("%.1f%%", logPct), "speed_mb_s", fmt.Sprintf("%.1f", mbps))
		case "checking":
			s.logger.Info("秒传校验完成，正在比对云端", "file", logFile)
		case "rapid_hit":
			s.logger.Info("秒传命中，跳过分片上传", "file", logFile)
		case "uploading":
			s.logger.Info("分片上传进度", "file", logFile, "percent", fmt.Sprintf("%.1f%%", logPct), "speed_mb_s", fmt.Sprintf("%.1f", mbps))
		case "completing":
			s.logger.Info("分片上传完成，正在合并文件", "file", logFile)
		}
	}
}

// SetEmbyClient attaches the Emby client for automatic library refresh after uploading STRM files.
func (s *Service) SetEmbyClient(c *emby.Client) {
	s.embyClient = c
}

// SetNotifier attaches the Telegram notifier for merged upload+STRM completion notifications.
func (s *Service) SetNotifier(n *notify.Notifier) {
	s.notifier = n
}

// LoadRulesFromDB refreshes active watch rules from SQLite.
func (s *Service) LoadRulesFromDB(ctx context.Context) ([]config.WatchRule, error) {
	rows, err := s.db.Query(ctx, `
SELECT id, name, local_dir, target_type, remote_path, strm_dir, delete_local, generate_strm, include_exts, ignore_patterns,
       delay_upload_enabled, delay_interval_minutes, delay_max_checks, delay_fallback_policy, config_version, enabled
FROM upload_watch_rules ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var loaded []config.WatchRule
	for rows.Next() {
		var r config.WatchRule
		var del, gen, delayEnabled, enabled int
		var extsStr, ignoreStr string
		if err := rows.Scan(
			&r.ID, &r.Name, &r.LocalDir, &r.TargetType, &r.RemotePath, &r.STRMDir, &del, &gen, &extsStr, &ignoreStr,
			&delayEnabled, &r.DelayIntervalMinutes, &r.DelayMaxChecks, &r.DelayFallbackPolicy, &r.ConfigVersion, &enabled,
		); err != nil {
			return nil, err
		}
		r.TargetType = config.NormalizeUploadTargetType(r.TargetType)
		r.DeleteLocal = del != 0
		r.GenerateSTRM = gen != 0
		r.DelayUploadEnabled = delayEnabled != 0
		if r.DelayIntervalMinutes <= 0 {
			r.DelayIntervalMinutes = 15
		}
		if r.DelayMaxChecks <= 0 {
			r.DelayMaxChecks = 4
		}
		r.DelayFallbackPolicy = config.NormalizeDelayFallbackPolicy(r.DelayFallbackPolicy)
		r.Enabled = enabled != 0
		r.IncludeExts = splitCSV(extsStr)
		if len(r.IncludeExts) == 0 {
			r.IncludeExts = config.DefaultVideoExts
		}
		r.IgnorePatterns = splitCSV(ignoreStr)
		loaded = append(loaded, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.rules = loaded
	s.mu.Unlock()
	return loaded, nil
}

// ReloadRules signals the running watcher loop to re-read SQLite rules and rebuild fsnotify watches.
func (s *Service) ReloadRules() {
	select {
	case s.reloadCh <- struct{}{}:
	default:
	}
}

func (s *Service) activeRules() []config.WatchRule {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]config.WatchRule, 0, len(s.rules))
	for _, r := range s.rules {
		if r.Enabled && strings.TrimSpace(r.LocalDir) != "" {
			out = append(out, r)
		}
	}
	return out
}

func splitCSV(raw string) []string {
	parts := strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == '，' || r == '\n' })
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if s := strings.TrimSpace(p); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// recoverStuckUploading resets orphaned 'uploading' rows left behind by a crash or restart.
// Interrupted 115 jobs automatically return to 'pending' (preserving resume parts) unless
// they appear to be crash-looping; CD2 uploads become 'failed' because they lack resume state.
func (s *Service) recoverStuckUploading(ctx context.Context) {
	if s.db == nil {
		return
	}
	const maxAutoResumeAttempts = 5
	now := database.UTCNow()
	nowRFC := time.Now().UTC().Format(time.RFC3339)
	// Delayed jobs that still have remaining rapid checks return to 'pending' for rapidWorker.
	res1, err := s.db.Exec(ctx, `
UPDATE upload_jobs
SET state='pending', next_check_at=?, last_error='', updated_at=?
WHERE state='uploading' AND target_type='115' AND delay_max_checks>0 AND rapid_checks<delay_max_checks`,
		nowRFC, now,
	)
	if err != nil {
		s.logger.Warn("恢复中断的延迟检测任务失败", "error", err)
	} else if n, _ := res1.RowsAffected(); n > 0 {
		s.logger.Info("已恢复中断的延迟秒传检测任务", "count", n)
	}
	// Interrupted 115 uploads auto-resume via the upload queue (keeping oss_upload_id & upload_parts).
	// Guard against crash loops by capping non-rapid-check retries.
	res2, err := s.db.Exec(ctx, `
UPDATE upload_jobs
SET state='pending', next_check_at=?, last_error='', updated_at=?
WHERE state='uploading' AND target_type='115' AND (attempt - rapid_checks) < ?`,
		nowRFC, now, maxAutoResumeAttempts,
	)
	if err != nil {
		s.logger.Warn("恢复中断的 115 上传任务失败", "error", err)
	} else if n, _ := res2.RowsAffected(); n > 0 {
		s.logger.Info("已恢复中断的 115 上传任务，将自动续传", "count", n)
	}
	// Remaining interrupted uploads (e.g. CD2 or crash-looping 115 jobs) become 'failed' for manual retry.
	res3, err := s.db.Exec(ctx, `
UPDATE upload_jobs
SET state='failed', next_check_at='', staged_path='', last_error='服务重启，任务中断，可手动重试', updated_at=?
WHERE state='uploading'`,
		now,
	)
	if err != nil {
		s.logger.Warn("标记中断上传任务为失败时出错", "error", err)
	} else if n, _ := res3.RowsAffected(); n > 0 {
		s.logger.Info("已将中断的上传任务重置为失败状态", "count", n)
	}
}

func (s *Service) persistCtx(parent context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(parent), 5*time.Second)
}

// Run starts fsnotify watchers, periodic polling fallback, stability evaluator, and upload workers.
// It stays alive even with zero rules and reloads watches whenever ReloadRules is called.
func (s *Service) Run(ctx context.Context) error {
	_, _ = s.LoadRulesFromDB(ctx)
	s.recoverStuckUploading(ctx)
	// Clear any orphaned hardlink snapshots left behind by an abrupt crash.
	for _, rule := range s.activeRules() {
		if n := cleanupStaleStaging(rule.LocalDir); n > 0 {
			s.logger.Info("已清理启动残留的上传暂存快照", "dir", rule.LocalDir, "removed", n)
		}
	}

	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return fmt.Errorf("create fsnotify watcher: %w", err)
	}
	defer watcher.Close()

	registerAll := func(w *fsnotify.Watcher) {
		for _, rule := range s.activeRules() {
			if err := os.MkdirAll(rule.LocalDir, 0o755); err != nil {
				s.logger.Warn("创建监听目录失败", "dir", rule.LocalDir, "error", err)
				continue
			}
			if err := s.addRecursiveWatch(w, rule); err != nil {
				s.logger.Warn("注册目录监听失败", "dir", rule.LocalDir, "error", err)
			}
			s.scanRule(rule)
		}
	}
	registerAll(watcher)

	var wg sync.WaitGroup
	workers := max(s.cfg.UploadWorkers, 1)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.worker(ctx)
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		s.rapidWorker(ctx)
	}()

	pollInterval := s.cfg.UploadPollInterval
	if pollInterval <= 0 {
		pollInterval = 30 * time.Second
	}
	stableCheck := max(s.cfg.UploadStableDuration/2, 200*time.Millisecond)
	pollTicker := time.NewTicker(pollInterval)
	stableTicker := time.NewTicker(stableCheck)
	delayTicker := time.NewTicker(15 * time.Second)
	defer pollTicker.Stop()
	defer stableTicker.Stop()
	defer delayTicker.Stop()

	// Resume any overdue delayed rapid-check jobs immediately on startup.
	s.enqueueDueDelayed(ctx)

	for {
		select {
		case <-ctx.Done():
			wg.Wait()
			return nil
		case <-s.reloadCh:
			if _, err := s.LoadRulesFromDB(ctx); err != nil {
				s.logger.Warn("重载上传监控规则失败", "error", err)
				continue
			}
			// Reset watcher cleanly so removed directories stop generating events.
			newWatcher, werr := fsnotify.NewWatcher()
			if werr == nil {
				_ = watcher.Close()
				watcher = newWatcher
				registerAll(watcher)
				s.logger.Info("上传监控规则已热重载", "active_rules", len(s.activeRules()))
			}
		case ev, ok := <-watcher.Events:
			if !ok {
				continue
			}
			if ev.Op&(fsnotify.Create|fsnotify.Write|fsnotify.Rename) == 0 {
				continue
			}
			info, err := os.Stat(ev.Name)
			if err != nil {
				continue
			}
			rule, matched := s.matchRule(ev.Name)
			if !matched {
				continue
			}
			if info.IsDir() {
				_ = s.addRecursiveWatch(watcher, rule)
				s.scanDir(rule, ev.Name)
				continue
			}
			s.trackCandidate(rule, ev.Name, info)
		case err, ok := <-watcher.Errors:
			if ok {
				s.logger.Warn("文件监控错误", "error", err)
			}
		case <-pollTicker.C:
			for _, rule := range s.activeRules() {
				s.scanRule(rule)
			}
		case <-delayTicker.C:
			s.enqueueDueDelayed(ctx)
		case <-stableTicker.C:
			s.flushStable(ctx, time.Now())
		}
	}
}

// ListJobs returns recent visible upload jobs for observability/API endpoints.
func (s *Service) ListJobs(ctx context.Context, limit int) ([]Job, error) {
	jobs, _, err := s.ListJobsFiltered(ctx, "", "", limit, 0)
	return jobs, err
}

// ListJobsFiltered returns visible upload jobs matching optional state and search query with pagination.
func (s *Service) ListJobsFiltered(ctx context.Context, state, query string, limit, offset int) ([]Job, int, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	if offset < 0 {
		offset = 0
	}
	conds := []string{"hidden_at=''"}
	var args []any
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "pending", "uploading", "completed", "failed", "skipped":
		conds = append(conds, "state=?")
		args = append(args, strings.ToLower(strings.TrimSpace(state)))
	case "waiting":
		conds = append(conds, "state='pending'")
	case "rapid":
		conds = append(conds, "state='completed' AND upload_mode='rapid'")
	case "upload":
		conds = append(conds, "state='completed' AND upload_mode='upload'")
	}
	if q := strings.TrimSpace(query); q != "" {
		like := "%" + q + "%"
		conds = append(conds, "(remote_path LIKE ? OR local_path LIKE ? OR last_error LIKE ?)")
		args = append(args, like, like, like)
	}
	where := "WHERE " + strings.Join(conds, " AND ")
	var total int
	if err := s.db.QueryRow(ctx, `SELECT COUNT(*) FROM upload_jobs `+where, args...).Scan(&total); err != nil {
		return make([]Job, 0), 0, err
	}
	qArgs := append(append([]any{}, args...), limit, offset)
	rows, err := s.db.Query(ctx, `
SELECT id, account_id, target_type, local_path, remote_root, remote_path, size, sha1, mtime,
       state, upload_mode, attempt, rapid_checks, delay_max_checks, next_check_at, local_strm_path,
       file_id, pick_code, last_error, completed_at, created_at, updated_at
FROM upload_jobs `+where+` ORDER BY updated_at DESC LIMIT ? OFFSET ?`, qArgs...)
	if err != nil {
		return make([]Job, 0), 0, err
	}
	defer rows.Close()
	jobs := make([]Job, 0)
	for rows.Next() {
		var j Job
		if err := rows.Scan(
			&j.ID, &j.AccountID, &j.TargetType, &j.LocalPath, &j.RemoteRoot, &j.RemotePath, &j.Size, &j.SHA1, &j.MTime,
			&j.State, &j.UploadMode, &j.Attempt, &j.RapidChecks, &j.DelayMaxChecks, &j.NextCheckAt, &j.LocalSTRMPath,
			&j.FileID, &j.PickCode, &j.LastError, &j.CompletedAt, &j.CreatedAt, &j.UpdatedAt,
		); err != nil {
			return make([]Job, 0), 0, err
		}
		jobs = append(jobs, j)
	}
	return jobs, total, rows.Err()
}

// Stats computes today's (server local timezone) and cumulative file counts and sizes.
func (s *Service) Stats(ctx context.Context) (UploadStats, error) {
	return s.StatsAt(ctx, time.Now())
}

// StatsAt computes daily (in now's timezone) and cumulative file counts and sizes.
func (s *Service) StatsAt(ctx context.Context, now time.Time) (UploadStats, error) {
	loc := now.Location()
	if loc == nil {
		loc = time.Local
	}
	localNow := now.In(loc)
	startOfDay := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, loc)
	nextDay := time.Date(localNow.Year(), localNow.Month(), localNow.Day()+1, 0, 0, 0, 0, loc)

	stats := UploadStats{Date: startOfDay.Format("2006-01-02")}
	if err := s.db.QueryRow(ctx, `
SELECT
    COALESCE(SUM(CASE WHEN state='completed' THEN 1 ELSE 0 END), 0),
    COALESCE(SUM(CASE WHEN state='completed' AND upload_mode='rapid' THEN 1 ELSE 0 END), 0),
    COALESCE(SUM(CASE WHEN state='completed' AND upload_mode='upload' THEN 1 ELSE 0 END), 0),
    COALESCE(SUM(CASE WHEN state='completed' THEN size ELSE 0 END), 0),
    COALESCE(SUM(CASE WHEN state='completed' AND upload_mode='rapid' THEN size ELSE 0 END), 0),
    COALESCE(SUM(CASE WHEN state='completed' AND upload_mode='upload' THEN size ELSE 0 END), 0),
    COALESCE(SUM(CASE WHEN state='failed' THEN 1 ELSE 0 END), 0)
FROM upload_jobs WHERE hidden_at=''`).Scan(
		&stats.TotalCompleted, &stats.TotalRapid, &stats.TotalUpload,
		&stats.TotalCompletedBytes, &stats.TotalRapidBytes, &stats.TotalUploadBytes,
		&stats.TotalFailed,
	); err != nil {
		return stats, err
	}

	// Query completed jobs from just before UTC startOfDay to avoid RFC3339 fractional-second ordering quirks.
	lowerBound := startOfDay.UTC().Add(-time.Second).Format(time.RFC3339)
	rows, err := s.db.Query(ctx, `
SELECT upload_mode, size, COALESCE(NULLIF(completed_at,''), updated_at)
FROM upload_jobs
WHERE hidden_at='' AND state='completed' AND COALESCE(NULLIF(completed_at,''), updated_at) >= ?`, lowerBound)
	if err != nil {
		return stats, err
	}
	defer rows.Close()
	for rows.Next() {
		var mode, tsRaw string
		var size int64
		if err := rows.Scan(&mode, &size, &tsRaw); err != nil {
			return stats, err
		}
		ts, perr := parseTimestamp(tsRaw)
		if perr != nil {
			continue
		}
		if ts.Before(startOfDay) || !ts.Before(nextDay) {
			continue
		}
		stats.TodayTotal++
		stats.TodayTotalBytes += size
		switch mode {
		case "rapid":
			stats.TodayRapid++
			stats.TodayRapidBytes += size
		case "upload":
			stats.TodayUpload++
			stats.TodayUploadBytes += size
		}
	}
	return stats, rows.Err()
}

func parseTimestamp(raw string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t, nil
	}
	return time.Parse(time.RFC3339, raw)
}

// FindRuleForTarget locates an active watch rule matching remoteRoot and targetType ("115" or "cd2").
func (s *Service) FindRuleForTarget(remoteRoot, targetType string) (config.WatchRule, bool) {
	norm := config.NormalizeCloudPath(remoteRoot)
	wantType := config.NormalizeUploadTargetType(targetType)
	for _, r := range s.activeRules() {
		if config.NormalizeCloudPath(r.RemotePath) == norm && config.NormalizeUploadTargetType(r.TargetType) == wantType {
			return r, true
		}
	}
	return config.WatchRule{}, false
}

// ClearFolderCache clears cached remote 115 folder IDs (e.g. after switching main account).
func (s *Service) ClearFolderCache() {
	s.mu.Lock()
	clear(s.folderCache)
	s.folderCacheAccountID = 0
	s.mu.Unlock()
}

func dbRowMatchesFile(prevSize, prevMTime, prevMTimeNS, prevCTimeNS, prevDev, prevIno int64, cur fileIdentity) bool {
	if prevSize != cur.size || prevMTime != cur.mtime {
		return false
	}
	if prevMTimeNS != 0 && cur.mtimeNS != 0 && prevMTimeNS != cur.mtimeNS {
		return false
	}
	if prevCTimeNS != 0 && cur.hasTime && prevCTimeNS != cur.ctimeNS {
		return false
	}
	if prevDev != 0 && prevIno != 0 && cur.hasID {
		if uint64(prevDev) != cur.dev || uint64(prevIno) != cur.ino {
			return false
		}
	}
	return true
}

func (s *Service) FindRuleByID(ruleID int64, localPath, remoteRoot, targetType string) (config.WatchRule, bool) {
	norm := config.NormalizeCloudPath(remoteRoot)
	wantType := config.NormalizeUploadTargetType(targetType)
	absLocal, localErr := filepath.Abs(localPath)
	if localErr != nil {
		return config.WatchRule{}, false
	}
	for _, r := range s.activeRules() {
		if r.ID != ruleID {
			continue
		}
		if config.NormalizeCloudPath(r.RemotePath) != norm || config.NormalizeUploadTargetType(r.TargetType) != wantType {
			return config.WatchRule{}, false
		}
		absRoot, err := filepath.Abs(r.LocalDir)
		if err != nil {
			return config.WatchRule{}, false
		}
		rel, err := filepath.Rel(absRoot, absLocal)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return config.WatchRule{}, false
		}
		if !shouldInclude(r, localPath) {
			return config.WatchRule{}, false
		}
		return r, true
	}
	return config.WatchRule{}, false
}

// FindRuleForJob locates the active watch rule for a job whose LocalDir contains localPath.
func (s *Service) FindRuleForJob(localPath, remoteRoot, targetType string) (config.WatchRule, bool) {
	norm := config.NormalizeCloudPath(remoteRoot)
	wantType := config.NormalizeUploadTargetType(targetType)
	absLocal, localErr := filepath.Abs(localPath)
	if localErr != nil {
		return config.WatchRule{}, false
	}
	for _, r := range s.activeRules() {
		if config.NormalizeCloudPath(r.RemotePath) != norm || config.NormalizeUploadTargetType(r.TargetType) != wantType {
			continue
		}
		if absRoot, err := filepath.Abs(r.LocalDir); err == nil {
			if rel, err := filepath.Rel(absRoot, absLocal); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				if !shouldInclude(r, localPath) {
					continue
				}
				return r, true
			}
		}
	}
	return config.WatchRule{}, false
}

func (s *Service) shouldDelayRapidCheck(rule config.WatchRule, localPath string, size int64) bool {
	if !rule.DelayUploadEnabled || config.NormalizeUploadTargetType(rule.TargetType) != "115" {
		return false
	}
	minBytes := s.delayMinBytes
	if minBytes <= 0 {
		minBytes = config.DelayUploadMinBytes
	}
	if size <= minBytes {
		return false
	}
	if lifecycle.IsSubtitleFile(localPath) {
		return false
	}
	return true
}

func (s *Service) writeLocalPlaceholderSTRM(rule config.WatchRule, localPath, remotePath string) (string, error) {
	if !rule.GenerateSTRM || s.lifecycle == nil || !isVideoFile(localPath) {
		return "", nil
	}
	targetDir := rule.STRMDir
	if strings.TrimSpace(targetDir) == "" {
		_, targetDir, _ = s.lifecycle.RuntimeConfig()
	}
	stripPrefix := ""
	if strings.TrimSpace(rule.STRMDir) != "" {
		stripPrefix = rule.RemotePath
	}
	localRel := remotePath
	if stripPrefix != "" && stripPrefix != "/" {
		prefix := strings.TrimRight(config.NormalizeCloudPath(stripPrefix), "/")
		if strings.HasPrefix(localRel, prefix+"/") {
			localRel = strings.TrimPrefix(localRel, prefix+"/")
		}
	}
	strmPath, err := strm.TargetSTRMPath(targetDir, localRel)
	if err != nil {
		return "", err
	}
	absLocal, err := filepath.Abs(localPath)
	if err != nil {
		absLocal = localPath
	}
	if err := strm.AtomicWrite(strmPath, absLocal); err != nil {
		return "", err
	}
	if s.embyClient != nil {
		go func() {
			s.embyClient.RefreshDirectories(context.Background(), []string{targetDir})
		}()
	}
	return strmPath, nil
}

// ProcessFile uploads one local file synchronously under rule (used by workers and tests).
// When rule.DelayUploadEnabled is true for 115 files > 10MB, it performs rapid-check scheduling.
func (s *Service) ProcessFile(ctx context.Context, rule config.WatchRule, localPath string) (pan115.UploadResult, error) {
	return s.processFile(ctx, rule, localPath, false, false)
}

// ProcessFileNow skips delayed rapid-check scheduling and immediately runs normal 115 upload
// (one rapid check inside UploadFile, then OSS multipart if not instant-hit).
func (s *Service) ProcessFileNow(ctx context.Context, rule config.WatchRule, localPath string) (pan115.UploadResult, error) {
	return s.processFile(ctx, rule, localPath, true, false)
}

// IsInFlight reports whether localPath currently has an upload or rapid-check running.
func (s *Service) IsInFlight(localPath string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.inFlightLocal[localPath] > 0
}

func (s *Service) processFile(ctx context.Context, rule config.WatchRule, localPath string, forceUploadNow, rapidOnly bool) (pan115.UploadResult, error) {
	// If the caller supplied a persisted rule (ID>0), re-validate it against current active rules.
	if rule.ID > 0 {
		current, ok := s.revalidateRule(rule, localPath)
		if !ok {
			s.logger.Info("规则已禁用、删除或路径不再匹配，跳过任务执行", "rule_id", rule.ID, "local", localPath)
			return pan115.UploadResult{}, nil
		}
		rule = current
	}
	rel, err := filepath.Rel(rule.LocalDir, localPath)
	if err != nil {
		return pan115.UploadResult{}, err
	}
	relSlash := strings.TrimLeft(filepath.ToSlash(rel), "/")
	remoteRoot := config.NormalizeCloudPath(rule.RemotePath)
	remotePath := remoteRoot
	if remoteRoot == "/" {
		remotePath = "/" + relSlash
	} else {
		remotePath = remoteRoot + "/" + relSlash
	}

	flightKey := localPath + "\x00" + remotePath
	if !s.claimInFlight(flightKey, localPath) {
		return pan115.UploadResult{}, ErrAlreadyUploading
	}
	defer s.releaseInFlight(flightKey, localPath)

	stagedPath, preLinkID, origID, info, cleanupStage := stageLocalSnapshot(rule.LocalDir, localPath)
	if info == nil {
		var serr error
		info, serr = os.Stat(localPath)
		if serr != nil {
			cleanupStage()
			return pan115.UploadResult{}, serr
		}
		preLinkID = captureFileIdentity(info)
		origID = preLinkID
	}
	defer func() {
		afterID, unchanged := cleanupStage()
		if stagedPath != "" && unchanged {
			// Refresh ctime_ns after removing our hardlink (unlink decrements st_nlink and updates st_ctime).
			_, _ = s.db.Exec(context.Background(),
				`UPDATE upload_jobs SET ctime_ns=? WHERE local_path=? AND remote_path=? AND state IN ('pending','failed','skipped','completed') AND source_dev=? AND source_ino=? AND size=? AND mtime_ns=?`,
				afterID.ctimeNS, localPath, remotePath, int64(afterID.dev), int64(afterID.ino), afterID.size, afterID.mtimeNS,
			)
		}
	}()
	uploadReadPath := localPath
	if stagedPath != "" {
		uploadReadPath = stagedPath
	}

	if config.NormalizeUploadTargetType(rule.TargetType) == "cd2" {
		return s.processFileCD2(ctx, rule, localPath, uploadReadPath, preLinkID, origID, remoteRoot, remotePath, info)
	}

	// Inspect prior job state (completed, skipped, delayed pending, cached SHA1, resume state).
	var prevState, prevTarget, prevSHA1, prevNextCheckAt, prevLocalSTRM string
	var prevSize, prevMTime, prevMTimeNS, prevCTimeNS, prevDev, prevIno int64
	var prevRapidChecks int
	err = s.db.QueryRow(ctx,
		`SELECT state, target_type, size, mtime, mtime_ns, ctime_ns, source_dev, source_ino, sha1, rapid_checks, next_check_at, local_strm_path FROM upload_jobs WHERE local_path=? AND remote_path=?`,
		localPath, remotePath,
	).Scan(&prevState, &prevTarget, &prevSize, &prevMTime, &prevMTimeNS, &prevCTimeNS, &prevDev, &prevIno, &prevSHA1, &prevRapidChecks, &prevNextCheckAt, &prevLocalSTRM)
	hasPrev := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return pan115.UploadResult{}, err
	}
	sameTarget := hasPrev && config.NormalizeUploadTargetType(prevTarget) == "115"
	sameFile := sameTarget && dbRowMatchesFile(prevSize, prevMTime, prevMTimeNS, prevCTimeNS, prevDev, prevIno, preLinkID)
	// Do not reuse a cached SHA1 from legacy rows that lack high-precision mtime_ns metadata.
	hasTrustedVersion := sameFile && prevMTimeNS != 0
	if sameFile && prevState == "completed" {
		return pan115.UploadResult{Name: filepath.Base(localPath), Size: info.Size()}, nil
	}
	if !forceUploadNow && sameFile && prevState == "skipped" {
		return pan115.UploadResult{Name: filepath.Base(localPath), Size: info.Size()}, nil
	}
	if !sameFile {
		prevSHA1 = ""
		prevRapidChecks = 0
		prevNextCheckAt = ""
		prevLocalSTRM = ""
	} else if !hasTrustedVersion {
		prevSHA1 = ""
	}
	if !forceUploadNow && sameFile && prevState == "pending" && prevNextCheckAt != "" {
		if nextAt, perr := parseTimestamp(prevNextCheckAt); perr == nil && time.Now().Before(nextAt) {
			return pan115.UploadResult{}, ErrDelayWaiting
		}
	}

	useDelay := !forceUploadNow && s.shouldDelayRapidCheck(rule, localPath, info.Size())
	maxChecks := max(rule.DelayMaxChecks, 1)
	interval := time.Duration(max(rule.DelayIntervalMinutes, 1)) * time.Minute
	fallbackPolicy := config.NormalizeDelayFallbackPolicy(rule.DelayFallbackPolicy)
	if !useDelay {
		if rapidOnly {
			return pan115.UploadResult{}, errFallbackUploadNeeded
		}
		maxChecks = 0
	}

	accountID, cookiePath, err := s.mainAccount(ctx)
	if err != nil {
		return pan115.UploadResult{}, err
	}
	now := database.UTCNow()
	_, err = s.db.Exec(ctx, `
INSERT INTO upload_jobs(account_id, target_type, local_path, remote_root, remote_path, size, mtime, mtime_ns, ctime_ns, sha1, state, attempt, rule_id, rule_version, source_dev, source_ino, staged_path, rapid_checks, delay_max_checks, next_check_at, local_strm_path, created_at, updated_at)
VALUES(?,?,?,?,?,?,?,?,?,?,'uploading',1,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(local_path, remote_path) DO UPDATE SET
    account_id=excluded.account_id,
    target_type='115',
    size=excluded.size,
    mtime=excluded.mtime,
    mtime_ns=excluded.mtime_ns,
    ctime_ns=excluded.ctime_ns,
    sha1=excluded.sha1,
    oss_upload_id=CASE WHEN ?=1 THEN upload_jobs.oss_upload_id ELSE '' END,
    oss_bucket=CASE WHEN ?=1 THEN upload_jobs.oss_bucket ELSE '' END,
    oss_object=CASE WHEN ?=1 THEN upload_jobs.oss_object ELSE '' END,
    oss_chunk_size=CASE WHEN ?=1 THEN upload_jobs.oss_chunk_size ELSE 0 END,
    state='uploading',
    upload_mode='',
    completed_at='',
    hidden_at='',
    attempt=upload_jobs.attempt+1,
    rule_id=excluded.rule_id,
    rule_version=excluded.rule_version,
    source_dev=excluded.source_dev,
    source_ino=excluded.source_ino,
    staged_path=excluded.staged_path,
    rapid_checks=excluded.rapid_checks,
    delay_max_checks=excluded.delay_max_checks,
    next_check_at='',
    local_strm_path=excluded.local_strm_path,
    last_error='',
    updated_at=excluded.updated_at`,
		accountID, "115", localPath, remoteRoot, remotePath, info.Size(), info.ModTime().Unix(), origID.mtimeNS, origID.ctimeNS, prevSHA1,
		rule.ID, rule.ConfigVersion, int64(origID.dev), int64(origID.ino), stagedPath,
		prevRapidChecks, maxChecks, "", prevLocalSTRM, now, now,
		boolToInt(sameFile), boolToInt(sameFile), boolToInt(sameFile), boolToInt(sameFile),
	)
	if err != nil {
		return pan115.UploadResult{}, err
	}

	client := s.clientFactory(cookiePath)
	remoteDirParts := strings.Split(strings.Trim(filepath.ToSlash(filepath.Dir(remotePath)), "/"), "/")
	if len(remoteDirParts) == 1 && remoteDirParts[0] == "" {
		remoteDirParts = nil
	}
	parentID, err := s.ensureRemoteDir(ctx, accountID, client, remoteDirParts)
	if err != nil {
		s.notifyUploadFailure(ctx, accountID, rule, localPath, remotePath, err)
		s.markFailed(ctx, localPath, remotePath, err)
		return pan115.UploadResult{}, err
	}

	var jobID int64
	var prevUploadID, prevBucket, prevObject string
	var prevChunkSize int64
	err = s.db.QueryRow(ctx,
		`SELECT id, oss_upload_id, oss_bucket, oss_object, oss_chunk_size FROM upload_jobs WHERE local_path=? AND remote_path=?`,
		localPath, remotePath,
	).Scan(&jobID, &prevUploadID, &prevBucket, &prevObject, &prevChunkSize)
	if err != nil {
		return pan115.UploadResult{}, err
	}
	if !sameFile {
		_, _ = s.db.Exec(ctx, `DELETE FROM upload_parts WHERE job_id=?`, jobID)
	}
	var resume *pan115.UploadResumeState
	currentChunkSize := s.cfg.UploadChunkSize
	if currentChunkSize <= 0 {
		currentChunkSize = pan115.DefaultUploadChunkSize
	}
	if prevUploadID != "" && prevBucket != "" && prevObject != "" && sameFile {
		if prevChunkSize > 0 && prevChunkSize != currentChunkSize {
			s.logger.Warn("检测到上传分片大小变更，放弃旧续传会话并重新开始",
				"job_id", jobID, "old_chunk_size", prevChunkSize, "new_chunk_size", currentChunkSize)
			_, _ = s.db.Exec(ctx, `DELETE FROM upload_parts WHERE job_id=?`, jobID)
			_, _ = s.db.Exec(ctx,
				`UPDATE upload_jobs SET oss_upload_id='', oss_bucket='', oss_object='', oss_chunk_size=0, updated_at=? WHERE id=?`,
				database.UTCNow(), jobID,
			)
		} else {
			parts := make(map[int]string)
			partMeta := make(map[int]pan115.UploadResumePart)
			layoutOK := true
			if rows, rerr := s.db.Query(ctx, `SELECT part_number, etag, size, offset, chunk_size FROM upload_parts WHERE job_id=?`, jobID); rerr == nil {
				for rows.Next() {
					var pn int
					var etag string
					var psize, poff, pcs int64
					if rows.Scan(&pn, &etag, &psize, &poff, &pcs) == nil {
						if pcs > 0 && pcs != currentChunkSize {
							layoutOK = false
							break
						}
						if psize > 0 && pcs == 0 && prevChunkSize == 0 && int64(pn-1)*currentChunkSize+psize > info.Size() {
							layoutOK = false
							break
						}
						parts[pn] = etag
						partMeta[pn] = pan115.UploadResumePart{ETag: etag, Offset: poff, Size: psize, ChunkSize: pcs}
					}
				}
				_ = rows.Close()
			}
			if layoutOK && prevChunkSize == 0 && len(partMeta) > 0 {
				// Legacy resume rows saved before oss_chunk_size existed: infer chunk size from part 1 if present.
				if pm1, ok := partMeta[1]; ok && pm1.Size > 0 && pm1.Size < info.Size() && pm1.Size != currentChunkSize {
					layoutOK = false
				}
			}
			if layoutOK {
				resume = &pan115.UploadResumeState{
					UploadID:       prevUploadID,
					Bucket:         prevBucket,
					Object:         prevObject,
					ChunkSize:      currentChunkSize,
					CompletedParts: parts,
					PartMeta:       partMeta,
				}
			} else {
				s.logger.Warn("检测到旧续传分片布局与当前分片大小不兼容，已重置续传状态",
					"job_id", jobID, "new_chunk_size", currentChunkSize)
				_, _ = s.db.Exec(ctx, `DELETE FROM upload_parts WHERE job_id=?`, jobID)
				_, _ = s.db.Exec(ctx,
					`UPDATE upload_jobs SET oss_upload_id='', oss_bucket='', oss_object='', oss_chunk_size=0, updated_at=? WHERE id=?`,
					database.UTCNow(), jobID,
				)
			}
		}
	}

	activeKey := localPath + "->" + remotePath
	initialPhase := "hashing"
	if prevSHA1 != "" {
		initialPhase = "checking"
	}
	s.setActiveUpload(activeKey, jobID, rule.Name, "115", initialPhase, localPath, remotePath, info.Size())

	knownSHA1 := prevSHA1
	checksDone := prevRapidChecks
	localSTRMPath := prevLocalSTRM
	var res pan115.UploadResult

	if useDelay {
		// On the final check when fallback is "upload", normal workers skip RapidCheckOnly to avoid
		// calling initupload.php twice; rapidWorker still runs RapidCheckOnly so it never blocks on OSS uploads.
		doRapidCheck := checksDone < maxChecks && (rapidOnly || !(checksDone+1 >= maxChecks && fallbackPolicy == "upload"))
		if doRapidCheck {
			res, err = client.UploadFile(ctx, uploadReadPath, parentID, filepath.Base(localPath), pan115.UploadOptions{
				ChunkSize:      s.cfg.UploadChunkSize,
				KnownSHA1:      knownSHA1,
				RapidCheckOnly: true,
				OnPhase: func(phase string, done, total int64) {
					s.updateActiveUpload(activeKey, phase, done, total, phase == "rapid_hit", "")
				},
			})
			if res.SHA1 != "" {
				knownSHA1 = res.SHA1
			}
			if errors.Is(err, pan115.ErrRapidMiss) {
				checksDone++
				if checksDone < maxChecks {
					if localSTRMPath == "" && rule.GenerateSTRM && s.lifecycle != nil && isVideoFile(localPath) {
						if sp, serr := s.writeLocalPlaceholderSTRM(rule, localPath, remotePath); serr != nil {
							s.logger.Warn("首次秒传未命中，生成本地路径 STRM 失败", "local", localPath, "error", serr)
						} else if sp != "" {
							localSTRMPath = sp
							s.logger.Info("首次秒传未命中，已生成本地路径 STRM 并进入延迟检测",
								"local", localPath, "strm", sp, "check", fmt.Sprintf("%d/%d", checksDone, maxChecks))
						}
					}
					nextAtTime := time.Now().Add(interval)
					nextAt := nextAtTime.UTC().Format(time.RFC3339)
					_, _ = s.db.Exec(ctx, `
UPDATE upload_jobs SET state='pending', sha1=?, rapid_checks=?, delay_max_checks=?, next_check_at=?, local_strm_path=?, last_error='', updated_at=?
WHERE id=?`,
						knownSHA1, checksDone, maxChecks, nextAt, localSTRMPath, database.UTCNow(), jobID,
					)
					s.deleteActiveUpload(activeKey)
					s.logger.Info("秒传未命中，等待下次间隔检测",
						"file", filepath.Base(localPath),
						"checks", fmt.Sprintf("%d/%d", checksDone, maxChecks),
						"next_check_at", nextAtTime.Local().Format(time.RFC3339),
					)
					return pan115.UploadResult{Name: filepath.Base(localPath), Size: info.Size(), SHA1: knownSHA1}, nil
				}
				// Reached maxChecks — execute configured fallback policy below.
				err = nil
				if fallbackPolicy != "upload" {
					if localSTRMPath == "" && rule.GenerateSTRM && s.lifecycle != nil && isVideoFile(localPath) {
						if sp, serr := s.writeLocalPlaceholderSTRM(rule, localPath, remotePath); serr == nil && sp != "" {
							localSTRMPath = sp
						}
					}
					if fallbackPolicy == "skip" {
						msg := fmt.Sprintf("秒传检测已达上限（%d 次），未命中，按兜底策略跳过上传并保留本地文件", maxChecks)
						_, _ = s.db.Exec(ctx, `
UPDATE upload_jobs SET state='skipped', sha1=?, rapid_checks=?, delay_max_checks=?, next_check_at='', local_strm_path=?, last_error=?, updated_at=?
WHERE id=?`,
							knownSHA1, checksDone, maxChecks, localSTRMPath, msg, database.UTCNow(), jobID,
						)
						s.deleteActiveUpload(activeKey)
						s.logger.Info("延迟秒传检测达上限，按策略跳过上传", "file", filepath.Base(localPath), "checks", checksDone)
						return pan115.UploadResult{Name: filepath.Base(localPath), Size: info.Size(), SHA1: knownSHA1}, nil
					}
					msg := fmt.Sprintf("秒传检测已达上限（%d 次），未命中，按兜底策略标记为失败", maxChecks)
					ferr := errors.New(msg)
					s.updateActiveUpload(activeKey, "failed", -1, info.Size(), false, msg)
					_, _ = s.db.Exec(ctx, `
UPDATE upload_jobs SET state='failed', sha1=?, rapid_checks=?, delay_max_checks=?, next_check_at='', local_strm_path=?, last_error=?, updated_at=?
WHERE id=?`,
						knownSHA1, checksDone, maxChecks, localSTRMPath, msg, database.UTCNow(), jobID,
					)
					s.notifyUploadFailure(ctx, accountID, rule, localPath, remotePath, ferr)
					return pan115.UploadResult{}, ferr
				}
				if rapidOnly {
					if localSTRMPath == "" && rule.GenerateSTRM && s.lifecycle != nil && isVideoFile(localPath) {
						if sp, serr := s.writeLocalPlaceholderSTRM(rule, localPath, remotePath); serr == nil && sp != "" {
							localSTRMPath = sp
						}
					}
					nowRFC := time.Now().UTC().Format(time.RFC3339)
					_, _ = s.db.Exec(ctx, `
UPDATE upload_jobs SET state='pending', sha1=?, rapid_checks=?, delay_max_checks=?, next_check_at=?, local_strm_path=?, last_error='', updated_at=?
WHERE id=?`,
						knownSHA1, checksDone, maxChecks, nowRFC, localSTRMPath, database.UTCNow(), jobID,
					)
					s.deleteActiveUpload(activeKey)
					s.logger.Info("延迟秒传检测达上限仍未命中，已转交常规上传队列等待空闲通道",
						"file", filepath.Base(localPath), "checks", checksDone)
					return pan115.UploadResult{Name: filepath.Base(localPath), Size: info.Size(), SHA1: knownSHA1}, errFallbackUploadNeeded
				}
				s.logger.Info("延迟秒传检测达上限仍未命中，执行常规上传兜底", "file", filepath.Base(localPath), "checks", checksDone)
			} else if err != nil {
				s.updateActiveUpload(activeKey, "failed", -1, info.Size(), false, err.Error())
				s.notifyUploadFailure(ctx, accountID, rule, localPath, remotePath, err)
				s.markFailed(ctx, localPath, remotePath, err)
				return pan115.UploadResult{}, err
			} else {
				// Rapid hit succeeded!
				checksDone++
			}
		} else {
			// Already reached maxChecks before (e.g. restarted right before fallback).
			if fallbackPolicy == "skip" {
				msg := fmt.Sprintf("秒传检测已达上限（%d 次），未命中，按兜底策略跳过上传并保留本地文件", maxChecks)
				_, _ = s.db.Exec(ctx, `
UPDATE upload_jobs SET state='skipped', sha1=?, rapid_checks=?, delay_max_checks=?, next_check_at='', local_strm_path=?, last_error=?, updated_at=?
WHERE id=?`,
					knownSHA1, checksDone, maxChecks, localSTRMPath, msg, database.UTCNow(), jobID,
				)
				s.deleteActiveUpload(activeKey)
				return pan115.UploadResult{Name: filepath.Base(localPath), Size: info.Size(), SHA1: knownSHA1}, nil
			}
			if fallbackPolicy == "fail" {
				msg := fmt.Sprintf("秒传检测已达上限（%d 次），未命中，按兜底策略标记为失败", maxChecks)
				ferr := errors.New(msg)
				s.updateActiveUpload(activeKey, "failed", -1, info.Size(), false, msg)
				_, _ = s.db.Exec(ctx, `
UPDATE upload_jobs SET state='failed', sha1=?, rapid_checks=?, delay_max_checks=?, next_check_at='', local_strm_path=?, last_error=?, updated_at=?
WHERE id=?`,
					knownSHA1, checksDone, maxChecks, localSTRMPath, msg, database.UTCNow(), jobID,
				)
				s.notifyUploadFailure(ctx, accountID, rule, localPath, remotePath, ferr)
				return pan115.UploadResult{}, ferr
			}
			if rapidOnly {
				nowRFC := time.Now().UTC().Format(time.RFC3339)
				_, _ = s.db.Exec(ctx, `
UPDATE upload_jobs SET state='pending', next_check_at=?, last_error='', updated_at=?
WHERE id=?`,
					nowRFC, database.UTCNow(), jobID,
				)
				s.deleteActiveUpload(activeKey)
				return pan115.UploadResult{Name: filepath.Base(localPath), Size: info.Size(), SHA1: knownSHA1}, errFallbackUploadNeeded
			}
			if checksDone < maxChecks {
				checksDone++
				s.logger.Info("已达延迟秒传检测上限，本次将先校验秒传并在未命中时直接常规上传",
					"file", filepath.Base(localPath),
					"checks", fmt.Sprintf("%d/%d", checksDone, maxChecks),
				)
			} else {
				s.logger.Info("延迟秒传检测达上限仍未命中，执行常规上传兜底",
					"file", filepath.Base(localPath),
					"checks", checksDone,
				)
			}
		}
	}

	if !res.InstantHit {
		res, err = client.UploadFile(ctx, uploadReadPath, parentID, filepath.Base(localPath), pan115.UploadOptions{
			ChunkSize: currentChunkSize,
			KnownSHA1: knownSHA1,
			Resume:    resume,
			OnPhase: func(phase string, done, total int64) {
				s.updateActiveUpload(activeKey, phase, done, total, phase == "rapid_hit", "")
			},
			OnMultipartInit: func(uploadID, bucket, object string) {
				_, _ = s.db.Exec(ctx,
					`UPDATE upload_jobs SET oss_upload_id=?, oss_bucket=?, oss_object=?, oss_chunk_size=?, updated_at=? WHERE id=?`,
					uploadID, bucket, object, currentChunkSize, database.UTCNow(), jobID,
				)
			},
			OnPartDone: func(partNumber int, etag string, size int64) {
				offset := int64(partNumber-1) * currentChunkSize
				_, _ = s.db.Exec(ctx,
					`INSERT INTO upload_parts(job_id, part_number, etag, size, offset, chunk_size) VALUES(?,?,?,?,?,?)
                 ON CONFLICT(job_id, part_number) DO UPDATE SET etag=excluded.etag, size=excluded.size, offset=excluded.offset, chunk_size=excluded.chunk_size`,
					jobID, partNumber, etag, size, offset, currentChunkSize,
				)
			},
		})
	}
	if err != nil {
		s.updateActiveUpload(activeKey, "failed", -1, info.Size(), false, err.Error())
		if shouldResetResumeState(err) {
			_, _ = s.db.Exec(ctx, `DELETE FROM upload_parts WHERE job_id=?`, jobID)
			_, _ = s.db.Exec(ctx,
				`UPDATE upload_jobs SET oss_upload_id='', oss_bucket='', oss_object='', updated_at=? WHERE id=?`,
				database.UTCNow(), jobID,
			)
		}
		s.notifyUploadFailure(ctx, accountID, rule, localPath, remotePath, err)
		s.markFailed(ctx, localPath, remotePath, err)
		return pan115.UploadResult{}, err
	}
	if s.notifier != nil {
		s.notifier.ReportCredentialState(accountID, "", "115 凭据", false, "")
	}

	doneAt := database.UTCNow()
	uploadMode := "upload"
	if res.InstantHit {
		uploadMode = "rapid"
	}

	skipDeleteLocal := false
	strmErrMsg := ""
	nextLocalSTRM := ""
	if rule.GenerateSTRM && isVideoFile(localPath) {
		if s.lifecycle == nil || res.FileID == "" || res.PickCode == "" {
			// Never delete the local file or clear placeholder STRM if we cannot persist a unique file_id and real pick_code URL.
			skipDeleteLocal = true
			nextLocalSTRM = localSTRMPath
			if res.FileID == "" || res.PickCode == "" {
				strmErrMsg = "上传完成但未返回有效的 file_id 或 pick_code，已保留本地文件与原 STRM"
				s.logger.Warn(strmErrMsg, "path", remotePath, "file_id", res.FileID, "pick_code_present", res.PickCode != "")
			}
		} else {
			s.updateActiveUpload(activeKey, "strm", info.Size(), info.Size(), res.InstantHit, "")
			panItem := pan115.PanFile{
				FileID:     res.FileID,
				ParentID:   parentID,
				Name:       res.Name,
				IsDir:      false,
				PickCode:   res.PickCode,
				Size:       res.Size,
				SHA1:       res.SHA1,
				ModifiedAt: info.ModTime().Unix(),
				Path:       remotePath,
			}
			stripPrefix := ""
			if strings.TrimSpace(rule.STRMDir) != "" {
				stripPrefix = rule.RemotePath
			}
			if _, _, serr := s.lifecycle.UpsertMediaAndSTRMTo(ctx, accountID, panItem, "upload", rule.STRMDir, "overwrite", stripPrefix); serr != nil {
				skipDeleteLocal = true
				nextLocalSTRM = localSTRMPath
				strmErrMsg = "STRM 更新失败，已保留本地文件: " + serr.Error()
				s.logger.Warn("上传成功但生成/替换 STRM 失败，已保留本地文件", "path", remotePath, "error", serr)
				if s.notifier != nil {
					s.notifier.EnqueueUploadLinkageFailure(notify.UploadLinkageFailureEvent{
						FileName:   res.Name,
						RemotePath: remotePath,
						RuleName:   rule.Name,
						Stage:      "strm",
						Error:      serr.Error(),
						OccurredAt: time.Now(),
					})
				}
			} else {
				targetDir := rule.STRMDir
				if strings.TrimSpace(targetDir) == "" {
					_, targetDir, _ = s.lifecycle.RuntimeConfig()
				}
				if s.embyClient != nil {
					go func() {
						s.embyClient.RefreshDirectories(context.Background(), []string{targetDir})
					}()
				}
				if s.notifier != nil {
					localRel := remotePath
					if stripPrefix != "" && stripPrefix != "/" {
						prefix := strings.TrimRight(config.NormalizeCloudPath(stripPrefix), "/")
						if strings.HasPrefix(localRel, prefix+"/") {
							localRel = strings.TrimPrefix(localRel, prefix+"/")
						}
					}
					strmPath, _ := strm.TargetSTRMPath(targetDir, localRel)
					s.notifier.EnqueueUploadSTRM(notify.UploadSTRMEvent{
					FileName:    res.Name,
					LocalPath:   localPath,
					RemotePath:  remotePath,
					STRMPath:    strmPath,
					RuleName:    rule.Name,
					Size:        res.Size,
					InstantHit:  res.InstantHit,
					FileID:      res.FileID,
					PickCode:    res.PickCode,
					CompletedAt: time.Now(),
				})
			}
		}
		}
	} else if rule.GenerateSTRM && s.lifecycle != nil && res.FileID != "" && res.PickCode != "" && lifecycle.IsSubtitleFile(localPath) {
		const maxLocalSubtitleBytes = 50 * 1024 * 1024
		panItem := pan115.PanFile{
			FileID:     res.FileID,
			ParentID:   parentID,
			Name:       res.Name,
			IsDir:      false,
			PickCode:   res.PickCode,
			Size:       res.Size,
			SHA1:       res.SHA1,
			ModifiedAt: info.ModTime().Unix(),
			Path:       remotePath,
		}
		stripPrefix := ""
		if strings.TrimSpace(rule.STRMDir) != "" {
			stripPrefix = rule.RemotePath
		}
		targetDir := rule.STRMDir
		if strings.TrimSpace(targetDir) == "" {
			_, targetDir, _ = s.lifecycle.RuntimeConfig()
		}
		localRel := remotePath
		if stripPrefix != "" && stripPrefix != "/" {
			prefix := strings.TrimRight(config.NormalizeCloudPath(stripPrefix), "/")
			if strings.HasPrefix(localRel, prefix+"/") {
				localRel = strings.TrimPrefix(localRel, prefix+"/")
			}
		}
		if tp, perr := strm.TargetCompanionPath(targetDir, localRel); perr == nil {
			if absSrc, e1 := filepath.Abs(localPath); e1 == nil {
				if absDst, e2 := filepath.Abs(tp); e2 == nil && absSrc == absDst {
					skipDeleteLocal = true
				}
			}
		}
		dlFn := func(_ context.Context) ([]byte, error) {
			if info.Size() > maxLocalSubtitleBytes {
				return nil, fmt.Errorf("subtitle exceeds %d bytes", maxLocalSubtitleBytes)
			}
			return os.ReadFile(localPath)
		}
		if created, updated, serr := s.lifecycle.UpsertSubtitleFile(ctx, accountID, panItem, "upload", rule.STRMDir, "overwrite", dlFn, stripPrefix); serr != nil {
			skipDeleteLocal = true
			s.logger.Warn("上传字幕成功但保存到本地 STRM 目录失败，已保留原文件", "path", remotePath, "error", serr)
			if s.notifier != nil {
				s.notifier.EnqueueUploadLinkageFailure(notify.UploadLinkageFailureEvent{
					FileName:   res.Name,
					RemotePath: remotePath,
					RuleName:   rule.Name,
					Stage:      "subtitle",
					Error:      serr.Error(),
					OccurredAt: time.Now(),
				})
			}
		} else {
			if created || updated {
				s.logger.Info("上传字幕已同步到本地 STRM 目录", "name", res.Name, "target_dir", targetDir, "created", created, "updated", updated)
				if s.embyClient != nil {
					go func() {
						s.embyClient.RefreshDirectories(context.Background(), []string{targetDir})
					}()
				}
			}
		}
	}
	pctx, cancelPersist := s.persistCtx(ctx)
	defer cancelPersist()
	persistErr := s.db.WithWrite(pctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(pctx, `DELETE FROM upload_parts WHERE job_id=?`, jobID); err != nil {
			return err
		}
		_, err := tx.ExecContext(pctx, `
UPDATE upload_jobs SET state='completed', upload_mode=?, completed_at=?, sha1=?, rapid_checks=?, next_check_at='', local_strm_path=?, file_id=?, pick_code=?, oss_upload_id='', oss_bucket='', oss_object='', oss_chunk_size=0, staged_path='', last_error=?, updated_at=?
WHERE id=?`,
			uploadMode, doneAt, res.SHA1, checksDone, nextLocalSTRM, res.FileID, res.PickCode, strmErrMsg, doneAt, jobID,
		)
		return err
	})
	if persistErr != nil {
		s.logger.Warn("写入上传完成状态失败，已保留本地文件", "job_id", jobID, "path", remotePath, "error", persistErr)
		skipDeleteLocal = true
	}
	allowDelete := rule.DeleteLocal && !skipDeleteLocal
	if allowDelete && rule.ID > 0 {
		if latest, ok := s.revalidateRule(rule, localPath); !ok || !latest.DeleteLocal {
			s.logger.Info("规则已变更或撤销删除本地权限，已保留本地文件", "rule_id", rule.ID, "path", localPath)
			allowDelete = false
		}
	}
	if allowDelete {
		removed, changed, rerr := removeOriginalIfUnchanged(localPath, origID, rule.LocalDir)
		if changed {
			s.logger.Warn("上传期间本地文件已被替换或修改，已保留新文件并重新排队", "path", localPath)
			if curInfo, serr := os.Stat(localPath); serr == nil && !curInfo.IsDir() {
				s.trackCandidate(rule, localPath, curInfo)
			}
		} else if rerr != nil {
			s.logger.Warn("上传成功但删除本地文件失败", "path", localPath, "error", rerr)
			if s.notifier != nil {
				s.notifier.EnqueueUploadLinkageFailure(notify.UploadLinkageFailureEvent{
					FileName:   res.Name,
					RemotePath: remotePath,
					RuleName:   rule.Name,
					Stage:      "delete_local",
					Error:      rerr.Error(),
					OccurredAt: time.Now(),
				})
			}
		} else if removed {
			s.cleanupEmptyParents(localPath, rule.LocalDir)
		}
	}
	s.updateActiveUpload(activeKey, "completed", info.Size(), info.Size(), res.InstantHit, "")
	s.logger.Info("本地文件上传完成",
		"local", localPath,
		"remote", remotePath,
		"instant_hit", res.InstantHit,
		"file_id", res.FileID,
	)
	return res, nil
}

func (s *Service) processFileCD2(ctx context.Context, rule config.WatchRule, localPath, uploadReadPath string, preLinkID, origID fileIdentity, remoteRoot, remotePath string, info fs.FileInfo) (pan115.UploadResult, error) {
	var prevState, prevTarget string
	var prevSize, prevMTime, prevMTimeNS, prevCTimeNS, prevDev, prevIno int64
	err := s.db.QueryRow(ctx,
		`SELECT state, target_type, size, mtime, mtime_ns, ctime_ns, source_dev, source_ino FROM upload_jobs WHERE local_path=? AND remote_path=?`,
		localPath, remotePath,
	).Scan(&prevState, &prevTarget, &prevSize, &prevMTime, &prevMTimeNS, &prevCTimeNS, &prevDev, &prevIno)
	if err == nil && prevState == "completed" && config.NormalizeUploadTargetType(prevTarget) == "cd2" &&
		dbRowMatchesFile(prevSize, prevMTime, prevMTimeNS, prevCTimeNS, prevDev, prevIno, preLinkID) {
		return pan115.UploadResult{Name: filepath.Base(localPath), Size: info.Size()}, nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return pan115.UploadResult{}, err
	}

	now := database.UTCNow()
	_, err = s.db.Exec(ctx, `
INSERT INTO upload_jobs(account_id, target_type, local_path, remote_root, remote_path, size, mtime, mtime_ns, ctime_ns, state, attempt, rule_id, rule_version, source_dev, source_ino, created_at, updated_at)
VALUES(0,'cd2',?,?,?,?,?,?,?,'uploading',1,?,?,?,?,?,?)
ON CONFLICT(local_path, remote_path) DO UPDATE SET
    account_id=0,
    target_type='cd2',
    size=excluded.size,
    mtime=excluded.mtime,
    mtime_ns=excluded.mtime_ns,
    ctime_ns=excluded.ctime_ns,
    state='uploading',
    upload_mode='',
    completed_at='',
    hidden_at='',
    attempt=upload_jobs.attempt+1,
    rule_id=excluded.rule_id,
    rule_version=excluded.rule_version,
    source_dev=excluded.source_dev,
    source_ino=excluded.source_ino,
    oss_upload_id='',
    oss_bucket='',
    oss_object='',
    oss_chunk_size=0,
    last_error='',
    updated_at=excluded.updated_at`,
		localPath, remoteRoot, remotePath, info.Size(), info.ModTime().Unix(), origID.mtimeNS, origID.ctimeNS,
		rule.ID, rule.ConfigVersion, int64(origID.dev), int64(origID.ino), now, now,
	)
	if err != nil {
		return pan115.UploadResult{}, err
	}

	var jobID int64
	if err := s.db.QueryRow(ctx,
		`SELECT id FROM upload_jobs WHERE local_path=? AND remote_path=?`,
		localPath, remotePath,
	).Scan(&jobID); err != nil {
		return pan115.UploadResult{}, err
	}

	activeKey := "cd2:" + localPath + "->" + remotePath
	s.setActiveUpload(activeKey, jobID, rule.Name, "cd2", "uploading", localPath, remotePath, info.Size())

	client, uploadImmediately, err := s.getCD2Client()
	if err != nil {
		s.updateActiveUpload(activeKey, "failed", -1, info.Size(), false, err.Error())
		s.markFailed(ctx, localPath, remotePath, err)
		return pan115.UploadResult{}, err
	}

	remoteDir := config.NormalizeCloudPath(filepath.ToSlash(filepath.Dir(remotePath)))
	if err := s.ensureCD2Dir(ctx, client, remoteDir); err != nil {
		s.updateActiveUpload(activeKey, "failed", -1, info.Size(), false, err.Error())
		if s.notifier != nil {
			s.notifier.EnqueueUploadFailure(notify.UploadFailureEvent{
				FileName:   filepath.Base(localPath),
				LocalPath:  localPath,
				RemotePath: remotePath,
				RuleName:   rule.Name,
				Error:      err.Error(),
				OccurredAt: time.Now(),
			})
		}
		s.markFailed(ctx, localPath, remotePath, err)
		return pan115.UploadResult{}, err
	}

	cd2Res, err := client.UploadFile(ctx, uploadReadPath, remoteDir, filepath.Base(localPath), cd2.UploadOptions{
		UploadImmediately: uploadImmediately,
		OnPhase: func(phase string, done, total int64) {
			s.updateActiveUpload(activeKey, phase, done, total, false, "")
		},
	})
	if err == nil && info.Size() > 0 && cd2Res.ConfirmedBytes != uint64(info.Size()) {
		err = fmt.Errorf("%w: confirmed=%d expected=%d", cd2.ErrIncompleteUpload, cd2Res.ConfirmedBytes, info.Size())
	}
	if err != nil {
		s.updateActiveUpload(activeKey, "failed", -1, info.Size(), false, err.Error())
		if s.notifier != nil {
			s.notifier.EnqueueUploadFailure(notify.UploadFailureEvent{
				FileName:   filepath.Base(localPath),
				LocalPath:  localPath,
				RemotePath: remotePath,
				RuleName:   rule.Name,
				Error:      err.Error(),
				OccurredAt: time.Now(),
			})
		}
		s.markFailed(ctx, localPath, remotePath, err)
		return pan115.UploadResult{}, err
	}

	doneAt := database.UTCNow()
	pctx, cancelPersist := s.persistCtx(ctx)
	defer cancelPersist()
	_, persistErr := s.db.Exec(pctx, `
UPDATE upload_jobs SET state='completed', target_type='cd2', upload_mode='upload', completed_at=?, file_id=?, pick_code='', staged_path='', last_error='', updated_at=?
WHERE id=?`,
		doneAt, fmt.Sprintf("cd2:%d", cd2Res.FileHandle), doneAt, jobID,
	)
	if persistErr != nil {
		s.logger.Warn("写入 CD2 上传完成状态失败，已保留本地文件", "job_id", jobID, "path", remotePath, "error", persistErr)
	}

	if rule.GenerateSTRM && isVideoFile(localPath) {
		s.logger.Info("CD2 API 上传不包含 115 pick_code，已跳过自动生成 STRM", "remote", remotePath)
	}
	allowDelete := rule.DeleteLocal && persistErr == nil
	if allowDelete && rule.ID > 0 {
		if latest, ok := s.revalidateRule(rule, localPath); !ok || !latest.DeleteLocal {
			s.logger.Info("规则已变更或撤销删除本地权限，已保留本地文件", "rule_id", rule.ID, "path", localPath)
			allowDelete = false
		}
	}
	if allowDelete {
		removed, changed, rerr := removeOriginalIfUnchanged(localPath, origID, rule.LocalDir)
		if changed {
			s.logger.Warn("CD2 上传期间本地文件已被替换或修改，已保留新文件并重新排队", "path", localPath)
			if curInfo, serr := os.Stat(localPath); serr == nil && !curInfo.IsDir() {
				s.trackCandidate(rule, localPath, curInfo)
			}
		} else if rerr != nil {
			s.logger.Warn("CD2 上传成功但删除本地文件失败", "path", localPath, "error", rerr)
		} else if removed {
			s.cleanupEmptyParents(localPath, rule.LocalDir)
		}
	}
	s.updateActiveUpload(activeKey, "completed", info.Size(), info.Size(), false, "")
	s.logger.Info("本地文件已通过 CloudDrive2 API 上传完成",
		"local", localPath,
		"remote", remotePath,
		"bytes", cd2Res.BytesWritten,
		"immediate", uploadImmediately,
	)
	return pan115.UploadResult{
		Name:   filepath.Base(localPath),
		Size:   int64(cd2Res.BytesWritten),
		FileID: fmt.Sprintf("cd2:%d", cd2Res.FileHandle),
	}, nil
}

var seasonDirRE = regexp.MustCompile(`(?i)^(season\s*\d+|s\d{1,3}|specials?|sps?|ovas?|oads?|extras?|featurettes?|第[0-9一二三四五六七八九十百]+季|特别篇|特典)$`)

func isSeasonDirName(name string) bool {
	return seasonDirRE.MatchString(strings.TrimSpace(name))
}

func isStrictSubdir(absRoot, absDir string) bool {
	if absDir == absRoot {
		return false
	}
	rel, err := filepath.Rel(absRoot, absDir)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// cleanupEmptyParents removes the uploaded file's containing directory if empty,
// and if that directory is a season/specials folder (e.g. "Season 1", "SPs", "第1季"),
// also removes its parent show directory if empty. It never climbs further so category
// directories (e.g. /media/movie, /media/tv) and rootDir itself are preserved.
func (s *Service) cleanupEmptyParents(localPath, rootDir string) {
	if strings.TrimSpace(rootDir) == "" {
		return
	}
	absRoot, err := filepath.Abs(filepath.Clean(rootDir))
	if err != nil {
		return
	}
	dir := filepath.Dir(filepath.Clean(localPath))
	removed, ok := s.removeDirIfEmpty(absRoot, dir)
	if !ok || !removed {
		return
	}
	if !isSeasonDirName(filepath.Base(dir)) {
		return
	}
	parent := filepath.Dir(dir)
	if parent == dir {
		return
	}
	_, _ = s.removeDirIfEmpty(absRoot, parent)
}

func (s *Service) removeDirIfEmpty(absRoot, dir string) (removed bool, ok bool) {
	absDir, err := filepath.Abs(dir)
	if err != nil || !isStrictSubdir(absRoot, absDir) {
		return false, false
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return true, true
		}
		return false, false
	}
	if len(entries) > 0 {
		return false, false
	}
	if err := os.Remove(dir); err != nil {
		if os.IsNotExist(err) {
			return true, true
		}
		return false, false
	}
	if s.logger != nil {
		s.logger.Info("已清理上传完成后的空文件夹", "dir", dir)
	}
	return true, true
}

func (s *Service) ensureCD2Dir(ctx context.Context, client *cd2.Client, remoteDir string) error {
	s.folderMu.Lock()
	defer s.folderMu.Unlock()
	s.mu.Lock()
	cacheCopy := make(map[string]struct{}, len(s.cd2FolderCache))
	for k := range s.cd2FolderCache {
		cacheCopy[k] = struct{}{}
	}
	s.mu.Unlock()
	err := client.EnsurePath(ctx, remoteDir, cacheCopy)
	if err == nil {
		s.mu.Lock()
		for k := range cacheCopy {
			s.cd2FolderCache[k] = struct{}{}
		}
		s.mu.Unlock()
	}
	return err
}

func (s *Service) claimInFlight(flightKey, localPath string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.inFlight[flightKey]; exists {
		return false
	}
	s.inFlight[flightKey] = struct{}{}
	s.inFlightLocal[localPath]++
	return true
}

func (s *Service) releaseInFlight(flightKey, localPath string) {
	var dirtyRule config.WatchRule
	var wasDirty bool
	s.mu.Lock()
	delete(s.inFlight, flightKey)
	if n := s.inFlightLocal[localPath]; n <= 1 {
		delete(s.inFlightLocal, localPath)
		if r, ok := s.dirtyLocal[localPath]; ok {
			dirtyRule = r
			wasDirty = true
			delete(s.dirtyLocal, localPath)
		}
	} else {
		s.inFlightLocal[localPath] = n - 1
	}
	s.mu.Unlock()
	if wasDirty {
		if info, err := os.Stat(localPath); err == nil && !info.IsDir() {
			s.trackCandidate(dirtyRule, localPath, info)
		}
	}
}

func shouldResetResumeState(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, pan115.ErrUploadCallbackFailed) {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "OSS complete multipart failed") ||
		strings.Contains(msg, "OSS complete multipart callback failed") ||
		strings.Contains(msg, "115 API error 10002:") ||
		strings.Contains(msg, "NoSuchUpload") ||
		strings.Contains(msg, "InvalidPart") ||
		strings.Contains(msg, "InvalidPartOrder")
}

func (s *Service) isQueuedLocked(path string) bool {
	if _, ok := s.queued[path]; ok {
		return true
	}
	_, ok := s.rapidQueued[path]
	return ok
}

func (s *Service) worker(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case cand := <-s.queue:
			func() {
				defer func() {
					s.mu.Lock()
					delete(s.queued, cand.localPath)
					s.mu.Unlock()
				}()
				if _, err := s.ProcessFile(ctx, cand.rule, cand.localPath); err != nil {
					if errors.Is(err, ErrAlreadyUploading) || errors.Is(err, ErrDelayWaiting) {
						return
					}
					s.logger.Warn("上传任务失败", "local", cand.localPath, "error", err)
				}
			}()
		}
	}
}

func (s *Service) rapidWorker(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case cand := <-s.rapidQueue:
			func() {
				_, err := s.processFile(ctx, cand.rule, cand.localPath, false, true)
				if errors.Is(err, errFallbackUploadNeeded) {
					s.mu.Lock()
					delete(s.rapidQueued, cand.localPath)
					if _, dup := s.queued[cand.localPath]; !dup && s.inFlightLocal[cand.localPath] == 0 {
						select {
						case s.queue <- cand:
							s.queued[cand.localPath] = struct{}{}
						default:
							s.logger.Warn("上传队列已满，兜底上传等待下轮扫描", "local", cand.localPath)
						}
					}
					s.mu.Unlock()
					return
				}
				s.mu.Lock()
				delete(s.rapidQueued, cand.localPath)
				s.mu.Unlock()
				if err != nil && !errors.Is(err, ErrAlreadyUploading) && !errors.Is(err, ErrDelayWaiting) {
					s.logger.Warn("延迟秒传检测失败", "local", cand.localPath, "error", err)
				}
			}()
		}
	}
}

func (s *Service) addRecursiveWatch(watcher *fsnotify.Watcher, rule config.WatchRule) error {
	return filepath.WalkDir(rule.LocalDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if d.Name() == stagingDirName {
				return filepath.SkipDir
			}
			_ = watcher.Add(path)
		}
		return nil
	})
}

func (s *Service) scanRule(rule config.WatchRule) {
	s.scanDir(rule, rule.LocalDir)
}

func (s *Service) scanDir(rule config.WatchRule, root string) {
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if d.Name() == stagingDirName {
				return filepath.SkipDir
			}
			return nil
		}
		// Use os.Stat so symlinked media files report target size/mtime matching flushStable.
		if info, serr := os.Stat(path); serr == nil && !info.IsDir() {
			s.trackCandidate(rule, path, info)
		}
		return nil
	})
}

func (s *Service) trackCandidate(rule config.WatchRule, path string, info fs.FileInfo) {
	if isStagingPath(path) || !shouldInclude(rule, path) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.inFlightLocal[path] > 0 {
		// Record dirty so releaseInFlight re-evaluates this path after the active upload finishes.
		s.dirtyLocal[path] = rule
		delete(s.candidates, path)
		return
	}
	if s.isQueuedLocked(path) {
		delete(s.candidates, path)
		return
	}
	now := time.Now()
	size := info.Size()
	mtime := info.ModTime().Unix()
	if cur, ok := s.candidates[path]; ok {
		if cur.size == size && cur.mtime == mtime {
			return
		}
	}
	s.candidates[path] = &pendingCandidate{
		rule:      rule,
		localPath: path,
		size:      size,
		mtime:     mtime,
		lastSeen:  now,
	}
}

func (s *Service) shouldSkipAutoEnqueue(ctx context.Context, cand pendingCandidate) bool {
	if s.db == nil || config.NormalizeUploadTargetType(cand.rule.TargetType) != "115" {
		return false
	}
	rel, err := filepath.Rel(cand.rule.LocalDir, cand.localPath)
	if err != nil {
		return false
	}
	relSlash := strings.TrimLeft(filepath.ToSlash(rel), "/")
	remoteRoot := config.NormalizeCloudPath(cand.rule.RemotePath)
	remotePath := remoteRoot
	if remoteRoot == "/" {
		remotePath = "/" + relSlash
	} else {
		remotePath = remoteRoot + "/" + relSlash
	}
	var state, targetType, nextCheckAt string
	var prevSize, prevMTime int64
	if err := s.db.QueryRow(ctx,
		`SELECT state, target_type, size, mtime, next_check_at FROM upload_jobs WHERE local_path=? AND remote_path=?`,
		cand.localPath, remotePath,
	).Scan(&state, &targetType, &prevSize, &prevMTime, &nextCheckAt); err != nil {
		return false
	}
	if config.NormalizeUploadTargetType(targetType) != "115" {
		return false
	}
	if prevSize != cand.size || prevMTime != cand.mtime {
		return false
	}
	if state == "completed" || state == "skipped" || state == "failed" {
		return true
	}
	// Delayed jobs with next_check_at are exclusively scheduled by enqueueDueDelayed
	// so they run on the dedicated rapid-check worker instead of blocking behind OSS uploads.
	if state == "pending" && nextCheckAt != "" {
		return true
	}
	return false
}

func (s *Service) enqueueDueDelayed(ctx context.Context) {
	rows, err := s.db.Query(ctx, `
SELECT id, rule_id, local_path, remote_root, target_type, next_check_at, rapid_checks, delay_max_checks
FROM upload_jobs
WHERE state='pending' AND next_check_at<>'' AND target_type='115'`)
	if err != nil {
		return
	}
	type dueRow struct {
		id             int64
		ruleID         int64
		localPath      string
		remoteRoot     string
		targetType     string
		nextRaw        string
		rapidChecks    int
		delayMaxChecks int
	}
	var due []dueRow
	now := time.Now()
	for rows.Next() {
		var r dueRow
		if err := rows.Scan(&r.id, &r.ruleID, &r.localPath, &r.remoteRoot, &r.targetType, &r.nextRaw, &r.rapidChecks, &r.delayMaxChecks); err != nil {
			continue
		}
		nextAt, perr := parseTimestamp(r.nextRaw)
		if perr != nil || !now.Before(nextAt) {
			due = append(due, r)
		}
	}
	_ = rows.Close()

	for _, r := range due {
		if _, serr := os.Stat(r.localPath); serr != nil {
			_, _ = s.db.Exec(ctx,
				`UPDATE upload_jobs SET state='failed', next_check_at='', last_error=?, updated_at=? WHERE id=?`,
				"本地文件不存在，无法继续延迟秒传检测", database.UTCNow(), r.id,
			)
			continue
		}
		var rule config.WatchRule
		var ok bool
		if r.ruleID > 0 {
			rule, ok = s.FindRuleByID(r.ruleID, r.localPath, r.remoteRoot, r.targetType)
		} else {
			rule, ok = s.FindRuleForJob(r.localPath, r.remoteRoot, r.targetType)
		}
		if !ok {
			_, _ = s.db.Exec(ctx,
				`UPDATE upload_jobs SET state='skipped', next_check_at='', last_error=?, updated_at=? WHERE id=?`,
				"关联的监控规则已删除、目标变更或文件不再匹配当前过滤规则，已停止延迟检测", database.UTCNow(), r.id,
			)
			continue
		}
		routeToUpload := r.delayMaxChecks <= 0 || r.rapidChecks >= r.delayMaxChecks
		cand := pendingCandidate{rule: rule, localPath: r.localPath}
		s.mu.Lock()
		if s.isQueuedLocked(r.localPath) || s.inFlightLocal[r.localPath] > 0 {
			s.mu.Unlock()
			continue
		}
		if routeToUpload {
			select {
			case s.queue <- cand:
				s.queued[r.localPath] = struct{}{}
			default:
			}
		} else {
			select {
			case s.rapidQueue <- cand:
				s.rapidQueued[r.localPath] = struct{}{}
			default:
			}
		}
		s.mu.Unlock()
	}
}

func (s *Service) flushStable(ctx context.Context, now time.Time) {
	stableFor := s.cfg.UploadStableDuration
	if stableFor <= 0 {
		stableFor = 10 * time.Second
	}
	var ready []pendingCandidate
	s.mu.Lock()
	for path, cand := range s.candidates {
		if s.inFlightLocal[path] > 0 {
			delete(s.candidates, path)
			continue
		}
		if s.isQueuedLocked(path) {
			delete(s.candidates, path)
			continue
		}
		info, err := os.Stat(path)
		if err != nil {
			delete(s.candidates, path)
			continue
		}
		if info.Size() != cand.size || info.ModTime().Unix() != cand.mtime {
			cand.size = info.Size()
			cand.mtime = info.ModTime().Unix()
			cand.lastSeen = now
			continue
		}
		if now.Sub(cand.lastSeen) >= stableFor {
			ready = append(ready, *cand)
			delete(s.candidates, path)
		}
	}
	s.mu.Unlock()
	for _, cand := range ready {
		if cand.rule.ID > 0 {
			current, ok := s.revalidateRule(cand.rule, cand.localPath)
			if !ok {
				continue
			}
			cand.rule = current
		}
		if s.shouldSkipAutoEnqueue(ctx, cand) {
			continue
		}
		useRapid := s.shouldDelayRapidCheck(cand.rule, cand.localPath, cand.size)
		s.mu.Lock()
		if s.isQueuedLocked(cand.localPath) || s.inFlightLocal[cand.localPath] > 0 {
			s.mu.Unlock()
			continue
		}
		if useRapid {
			select {
			case s.rapidQueue <- cand:
				s.rapidQueued[cand.localPath] = struct{}{}
				s.mu.Unlock()
			default:
				s.mu.Unlock()
				s.logger.Warn("秒传检测队列已满，等待下轮扫描", "local", cand.localPath)
			}
			continue
		}
		select {
		case s.queue <- cand:
			s.queued[cand.localPath] = struct{}{}
			s.mu.Unlock()
		default:
			s.mu.Unlock()
			s.logger.Warn("上传队列已满，等待下轮扫描", "local", cand.localPath)
		}
	}
}

func (s *Service) matchRule(path string) (config.WatchRule, bool) {
	absPath, err := filepath.Abs(path)
	if err != nil {
		return config.WatchRule{}, false
	}
	for _, rule := range s.activeRules() {
		absRoot, err := filepath.Abs(rule.LocalDir)
		if err != nil {
			continue
		}
		rel, err := filepath.Rel(absRoot, absPath)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return rule, true
		}
	}
	return config.WatchRule{}, false
}

func isVideoFile(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	for _, allowed := range config.DefaultVideoExts {
		if ext == allowed {
			return true
		}
	}
	return false
}

func (s *Service) revalidateRule(orig config.WatchRule, localPath string) (config.WatchRule, bool) {
	if orig.ID <= 0 {
		return orig, true
	}
	for _, r := range s.activeRules() {
		if r.ID != orig.ID {
			continue
		}
		if config.NormalizeUploadTargetType(orig.TargetType) != "" &&
			config.NormalizeUploadTargetType(r.TargetType) != config.NormalizeUploadTargetType(orig.TargetType) {
			return config.WatchRule{}, false
		}
		if !shouldInclude(r, localPath) {
			return config.WatchRule{}, false
		}
		absLocal, err := filepath.Abs(localPath)
		if err != nil {
			return config.WatchRule{}, false
		}
		absRoot, err := filepath.Abs(r.LocalDir)
		if err != nil {
			return config.WatchRule{}, false
		}
		rel, err := filepath.Rel(absRoot, absLocal)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return config.WatchRule{}, false
		}
		return r, true
	}
	return config.WatchRule{}, false
}

// EnqueueJob queues a persisted job for background execution (used by retry-all-failed).
func (s *Service) EnqueueJob(rule config.WatchRule, localPath string) bool {
	if rule.ID > 0 {
		current, ok := s.revalidateRule(rule, localPath)
		if !ok {
			return false
		}
		rule = current
	}
	info, err := os.Stat(localPath)
	if err != nil || info.IsDir() {
		return false
	}
	cand := pendingCandidate{rule: rule, localPath: localPath, size: info.Size(), mtime: info.ModTime().Unix()}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.isQueuedLocked(localPath) || s.inFlightLocal[localPath] > 0 {
		return false
	}
	select {
	case s.queue <- cand:
		s.queued[localPath] = struct{}{}
		return true
	default:
		return false
	}
}

func shouldInclude(rule config.WatchRule, path string) bool {
	if isStagingPath(path) {
		return false
	}
	base := strings.ToLower(filepath.Base(path))
	if strings.HasPrefix(base, ".") ||
		strings.HasSuffix(base, ".tmp") ||
		strings.HasSuffix(base, ".part") ||
		strings.HasSuffix(base, ".crdownload") ||
		strings.HasSuffix(base, ".!qb") {
		return false
	}
	for _, pat := range rule.IgnorePatterns {
		if matched, _ := filepath.Match(strings.ToLower(pat), base); matched {
			return false
		}
	}
	if len(rule.IncludeExts) == 0 {
		return true
	}
	ext := strings.ToLower(filepath.Ext(base))
	for _, allowed := range rule.IncludeExts {
		if strings.ToLower(allowed) == ext {
			return true
		}
	}
	if rule.GenerateSTRM && config.NormalizeUploadTargetType(rule.TargetType) == "115" && lifecycle.IsSubtitleFile(base) {
		return true
	}
	return false
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (s *Service) ensureRemoteDir(ctx context.Context, accountID int64, client *pan115.Client, parts []string) (string, error) {
	if len(parts) == 0 {
		return "0", nil
	}
	s.folderMu.Lock()
	defer s.folderMu.Unlock()
	s.mu.Lock()
	if s.folderCacheAccountID != accountID {
		clear(s.folderCache)
		s.folderCacheAccountID = accountID
	}
	cacheCopy := make(map[string]string, len(s.folderCache))
	for k, v := range s.folderCache {
		cacheCopy[k] = v
	}
	s.mu.Unlock()
	cid, err := client.EnsurePath(ctx, "0", parts, cacheCopy)
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	if s.folderCacheAccountID == accountID {
		for k, v := range cacheCopy {
			s.folderCache[k] = v
		}
	}
	s.mu.Unlock()
	return cid, nil
}

func (s *Service) notifyUploadFailure(ctx context.Context, accountID int64, rule config.WatchRule, localPath, remotePath string, err error) {
	if s.notifier == nil || err == nil {
		return
	}
	if pan115.IsAuthError(err) {
		var name string
		_ = s.db.QueryRow(ctx, `SELECT name FROM accounts WHERE id=?`, accountID).Scan(&name)
		s.notifier.ReportCredentialState(accountID, name, "115 凭据", true, err.Error())
	}
	s.notifier.EnqueueUploadFailure(notify.UploadFailureEvent{
		FileName:   filepath.Base(localPath),
		LocalPath:  localPath,
		RemotePath: remotePath,
		RuleName:   rule.Name,
		Error:      err.Error(),
		OccurredAt: time.Now(),
	})
}

func (s *Service) markFailed(ctx context.Context, localPath, remotePath string, err error) {
	_, _ = s.db.Exec(ctx,
		`UPDATE upload_jobs SET state='failed', next_check_at='', last_error=?, updated_at=? WHERE local_path=? AND remote_path=?`,
		err.Error(), database.UTCNow(), localPath, remotePath,
	)
}

func (s *Service) mainAccount(ctx context.Context) (int64, string, error) {
	var id int64
	var cookiePath, authMode string
	var hasOpen int
	err := s.db.QueryRow(ctx,
		`SELECT id, cookie_path, auth_mode, (access_token<>'' OR refresh_token<>'') FROM accounts WHERE role='main' AND enabled=1 LIMIT 1`,
	).Scan(&id, &cookiePath, &authMode, &hasOpen)
	if err != nil {
		return 0, "", fmt.Errorf("enabled main account required for upload: %w", err)
	}
	if authMode != pan115.StrategyCookie || hasOpen != 0 || s.cfg.EffectivePan115Strategy(pan115.OpUpload) != pan115.StrategyAuto {
		return id, pan115.FormatAccountRef(id, pan115.OpUpload), nil
	}
	return id, cookiePath, nil
}
