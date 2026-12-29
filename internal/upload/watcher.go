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

// Job represents one row in the upload_jobs table.
type Job struct {
	ID         int64  `json:"id"`
	AccountID  int64  `json:"account_id"`
	TargetType string `json:"target_type"`
	LocalPath  string `json:"local_path"`
	RemoteRoot string `json:"remote_root"`
	RemotePath string `json:"remote_path"`
	Size       int64  `json:"size"`
	SHA1       string `json:"sha1"`
	MTime      int64  `json:"mtime"`
	State       string `json:"state"`
	UploadMode  string `json:"upload_mode"` // "" | "rapid" | "upload"
	Attempt     int    `json:"attempt"`
	FileID      string `json:"file_id"`
	PickCode    string `json:"pick_code"`
	LastError   string `json:"last_error"`
	CompletedAt string `json:"completed_at"`
	CreatedAt   string `json:"created_at"`
	UpdatedAt   string `json:"updated_at"`
}

// UploadStats aggregates daily (server local timezone) and cumulative upload vs rapid-hit counts.
type UploadStats struct {
	Date           string `json:"date"`
	TodayTotal     int    `json:"today_total"`
	TodayRapid     int    `json:"today_rapid"`
	TodayUpload    int    `json:"today_upload"`
	TotalCompleted int    `json:"total_completed"`
	TotalRapid     int    `json:"total_rapid"`
	TotalUpload    int    `json:"total_upload"`
	TotalFailed    int    `json:"total_failed"`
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
	inFlight             map[string]struct{}
	inFlightLocal        map[string]int
	active               map[string]*activeUploadState
	folderCache          map[string]string
	cd2FolderCache       map[string]struct{}
	cd2APIURL            string
	cd2APIToken          string
	cd2UploadImmediately bool
	queue                chan pendingCandidate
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
		inFlight:             make(map[string]struct{}),
		inFlightLocal:        make(map[string]int),
		active:               make(map[string]*activeUploadState),
		folderCache:          make(map[string]string),
		cd2FolderCache:       make(map[string]struct{}),
		cd2APIURL:            strings.TrimRight(strings.TrimSpace(cfg.CD2APIURL), "/"),
		cd2APIToken:          strings.TrimSpace(cfg.CD2APIToken),
		cd2UploadImmediately: cfg.CD2UploadImmediately,
		queue:                make(chan pendingCandidate, 256),
		reloadCh:             make(chan struct{}, 1),
	}
}

// SetCD2Config hot-updates CloudDrive2 API connection settings for upload rules targeting "cd2".
func (s *Service) SetCD2Config(apiURL, apiToken string, uploadImmediately bool) {
	norm := strings.TrimRight(strings.TrimSpace(apiURL), "/")
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cd2APIURL != norm {
		s.cd2FolderCache = make(map[string]struct{})
	}
	s.cd2APIURL = norm
	s.cd2APIToken = strings.TrimSpace(apiToken)
	s.cd2UploadImmediately = uploadImmediately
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

func (s *Service) setActiveUpload(key string, jobID int64, ruleName, targetType, initialPhase, localPath, remotePath string, total int64) {
	now := time.Now()
	if targetType == "" {
		targetType = "115"
	}
	if initialPhase == "" {
		initialPhase = "hashing"
	}
	s.mu.Lock()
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
SELECT id, name, local_dir, target_type, remote_path, strm_dir, delete_local, generate_strm, include_exts, ignore_patterns, enabled
FROM upload_watch_rules ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var loaded []config.WatchRule
	for rows.Next() {
		var r config.WatchRule
		var del, gen, enabled int
		var extsStr, ignoreStr string
		if err := rows.Scan(&r.ID, &r.Name, &r.LocalDir, &r.TargetType, &r.RemotePath, &r.STRMDir, &del, &gen, &extsStr, &ignoreStr, &enabled); err != nil {
			return nil, err
		}
		r.TargetType = config.NormalizeUploadTargetType(r.TargetType)
		r.DeleteLocal = del != 0
		r.GenerateSTRM = gen != 0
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

// Run starts fsnotify watchers, periodic polling fallback, stability evaluator, and upload workers.
// It stays alive even with zero rules and reloads watches whenever ReloadRules is called.
func (s *Service) Run(ctx context.Context) error {
	_, _ = s.LoadRulesFromDB(ctx)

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

	pollInterval := s.cfg.UploadPollInterval
	if pollInterval <= 0 {
		pollInterval = 30 * time.Second
	}
	stableCheck := max(s.cfg.UploadStableDuration/2, 200*time.Millisecond)
	pollTicker := time.NewTicker(pollInterval)
	stableTicker := time.NewTicker(stableCheck)
	defer pollTicker.Stop()
	defer stableTicker.Stop()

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
		case <-stableTicker.C:
			s.flushStable(time.Now())
		}
	}
}

// ListJobs returns recent upload jobs for observability/API endpoints.
func (s *Service) ListJobs(ctx context.Context, limit int) ([]Job, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := s.db.Query(ctx, `
SELECT id, account_id, target_type, local_path, remote_root, remote_path, size, sha1, mtime,
       state, upload_mode, attempt, file_id, pick_code, last_error, completed_at, created_at, updated_at
FROM upload_jobs ORDER BY updated_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var jobs []Job
	for rows.Next() {
		var j Job
		if err := rows.Scan(
			&j.ID, &j.AccountID, &j.TargetType, &j.LocalPath, &j.RemoteRoot, &j.RemotePath, &j.Size, &j.SHA1, &j.MTime,
			&j.State, &j.UploadMode, &j.Attempt, &j.FileID, &j.PickCode, &j.LastError, &j.CompletedAt, &j.CreatedAt, &j.UpdatedAt,
		); err != nil {
			return nil, err
		}
		jobs = append(jobs, j)
	}
	return jobs, rows.Err()
}

// Stats computes today's (server local timezone) and cumulative upload / rapid-hit counts.
func (s *Service) Stats(ctx context.Context) (UploadStats, error) {
	return s.StatsAt(ctx, time.Now())
}

// StatsAt computes daily (in now's timezone) and cumulative upload / rapid-hit counts.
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
    COALESCE(SUM(CASE WHEN state='failed' THEN 1 ELSE 0 END), 0)
FROM upload_jobs`).Scan(&stats.TotalCompleted, &stats.TotalRapid, &stats.TotalUpload, &stats.TotalFailed); err != nil {
		return stats, err
	}

	// Query completed jobs from just before UTC startOfDay to avoid RFC3339 fractional-second ordering quirks.
	lowerBound := startOfDay.UTC().Add(-time.Second).Format(time.RFC3339)
	rows, err := s.db.Query(ctx, `
SELECT upload_mode, COALESCE(NULLIF(completed_at,''), updated_at)
FROM upload_jobs
WHERE state='completed' AND COALESCE(NULLIF(completed_at,''), updated_at) >= ?`, lowerBound)
	if err != nil {
		return stats, err
	}
	defer rows.Close()
	for rows.Next() {
		var mode, tsRaw string
		if err := rows.Scan(&mode, &tsRaw); err != nil {
			continue
		}
		ts, perr := parseTimestamp(tsRaw)
		if perr != nil {
			continue
		}
		if ts.Before(startOfDay) || !ts.Before(nextDay) {
			continue
		}
		stats.TodayTotal++
		switch mode {
		case "rapid":
			stats.TodayRapid++
		case "upload":
			stats.TodayUpload++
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

// ProcessFile uploads one local file synchronously under rule (used by workers and tests).
func (s *Service) ProcessFile(ctx context.Context, rule config.WatchRule, localPath string) (pan115.UploadResult, error) {
	info, err := os.Stat(localPath)
	if err != nil {
		return pan115.UploadResult{}, err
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

	if config.NormalizeUploadTargetType(rule.TargetType) == "cd2" {
		return s.processFileCD2(ctx, rule, localPath, remoteRoot, remotePath, info)
	}

	// Skip files already uploaded with the same size and mtime.
	var prevState string
	var prevSize, prevMTime int64
	err = s.db.QueryRow(ctx,
		`SELECT state, size, mtime FROM upload_jobs WHERE local_path=? AND remote_path=?`,
		localPath, remotePath,
	).Scan(&prevState, &prevSize, &prevMTime)
	if err == nil && prevState == "completed" && prevSize == info.Size() && prevMTime == info.ModTime().Unix() {
		return pan115.UploadResult{Name: filepath.Base(localPath), Size: info.Size()}, nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return pan115.UploadResult{}, err
	}

	accountID, cookiePath, err := s.mainAccount(ctx)
	if err != nil {
		return pan115.UploadResult{}, err
	}
	now := database.UTCNow()
	_, err = s.db.Exec(ctx, `
INSERT INTO upload_jobs(account_id, target_type, local_path, remote_root, remote_path, size, mtime, state, attempt, created_at, updated_at)
VALUES(?,?,?,?,?,?,?,'uploading',1,?,?)
ON CONFLICT(local_path, remote_path) DO UPDATE SET
    account_id=excluded.account_id,
    target_type='115',
    size=excluded.size,
    mtime=excluded.mtime,
    state='uploading',
    upload_mode='',
    completed_at='',
    attempt=upload_jobs.attempt+1,
    last_error='',
    updated_at=excluded.updated_at`,
		accountID, "115", localPath, remoteRoot, remotePath, info.Size(), info.ModTime().Unix(), now, now,
	)
	if err != nil {
		return pan115.UploadResult{}, err
	}

	client := s.clientFactory(cookiePath)
	remoteDirParts := strings.Split(strings.Trim(filepath.ToSlash(filepath.Dir(remotePath)), "/"), "/")
	if len(remoteDirParts) == 1 && remoteDirParts[0] == "" {
		remoteDirParts = nil
	}
	parentID, err := s.ensureRemoteDir(ctx, client, remoteDirParts)
	if err != nil {
		s.notifyUploadFailure(ctx, accountID, rule, localPath, remotePath, err)
		s.markFailed(ctx, localPath, remotePath, err)
		return pan115.UploadResult{}, err
	}

	var jobID int64
	var prevUploadID, prevBucket, prevObject string
	err = s.db.QueryRow(ctx,
		`SELECT id, oss_upload_id, oss_bucket, oss_object FROM upload_jobs WHERE local_path=? AND remote_path=?`,
		localPath, remotePath,
	).Scan(&jobID, &prevUploadID, &prevBucket, &prevObject)
	if err != nil {
		return pan115.UploadResult{}, err
	}
	var resume *pan115.UploadResumeState
	if prevUploadID != "" && prevBucket != "" && prevObject != "" && prevSize == info.Size() && prevMTime == info.ModTime().Unix() {
		parts := make(map[int]string)
		if rows, rerr := s.db.Query(ctx, `SELECT part_number, etag FROM upload_parts WHERE job_id=?`, jobID); rerr == nil {
			for rows.Next() {
				var pn int
				var etag string
				if rows.Scan(&pn, &etag) == nil {
					parts[pn] = etag
				}
			}
			_ = rows.Close()
		}
		resume = &pan115.UploadResumeState{
			UploadID:       prevUploadID,
			Bucket:         prevBucket,
			Object:         prevObject,
			CompletedParts: parts,
		}
	}

	activeKey := localPath + "->" + remotePath
	s.setActiveUpload(activeKey, jobID, rule.Name, "115", "hashing", localPath, remotePath, info.Size())

	res, err := client.UploadFile(ctx, localPath, parentID, filepath.Base(localPath), pan115.UploadOptions{
		ChunkSize: s.cfg.UploadChunkSize,
		Resume:    resume,
		OnPhase: func(phase string, done, total int64) {
			s.updateActiveUpload(activeKey, phase, done, total, phase == "rapid_hit", "")
		},
		OnMultipartInit: func(uploadID, bucket, object string) {
			_, _ = s.db.Exec(ctx,
				`UPDATE upload_jobs SET oss_upload_id=?, oss_bucket=?, oss_object=?, updated_at=? WHERE id=?`,
				uploadID, bucket, object, database.UTCNow(), jobID,
			)
		},
		OnPartDone: func(partNumber int, etag string, size int64) {
			_, _ = s.db.Exec(ctx,
				`INSERT INTO upload_parts(job_id, part_number, etag, size) VALUES(?,?,?,?)
                 ON CONFLICT(job_id, part_number) DO UPDATE SET etag=excluded.etag, size=excluded.size`,
				jobID, partNumber, etag, size,
			)
		},
	})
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
	_, _ = s.db.Exec(ctx, `DELETE FROM upload_parts WHERE job_id=?`, jobID)
	_, _ = s.db.Exec(ctx, `
UPDATE upload_jobs SET state='completed', upload_mode=?, completed_at=?, sha1=?, file_id=?, pick_code=?, oss_upload_id='', oss_bucket='', oss_object='', last_error='', updated_at=?
WHERE id=?`,
		uploadMode, doneAt, res.SHA1, res.FileID, res.PickCode, doneAt, jobID,
	)

	skipDeleteLocal := false
	if rule.GenerateSTRM && s.lifecycle != nil && res.PickCode != "" && isVideoFile(localPath) {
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
			s.logger.Warn("上传成功但生成 STRM 失败", "path", remotePath, "error", serr)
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
	} else if rule.GenerateSTRM && s.lifecycle != nil && res.PickCode != "" && lifecycle.IsSubtitleFile(localPath) {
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
	if rule.DeleteLocal && !skipDeleteLocal {
		if rerr := os.Remove(localPath); rerr != nil {
			s.logger.Warn("上传成功但删除本地文件失败", "path", localPath, "error", rerr)
			if s.notifier != nil && !os.IsNotExist(rerr) {
				s.notifier.EnqueueUploadLinkageFailure(notify.UploadLinkageFailureEvent{
					FileName:   res.Name,
					RemotePath: remotePath,
					RuleName:   rule.Name,
					Stage:      "delete_local",
					Error:      rerr.Error(),
					OccurredAt: time.Now(),
				})
			}
		} else {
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

func (s *Service) processFileCD2(ctx context.Context, rule config.WatchRule, localPath, remoteRoot, remotePath string, info fs.FileInfo) (pan115.UploadResult, error) {
	var prevState, prevTarget string
	var prevSize, prevMTime int64
	err := s.db.QueryRow(ctx,
		`SELECT state, target_type, size, mtime FROM upload_jobs WHERE local_path=? AND remote_path=?`,
		localPath, remotePath,
	).Scan(&prevState, &prevTarget, &prevSize, &prevMTime)
	if err == nil && prevState == "completed" && config.NormalizeUploadTargetType(prevTarget) == "cd2" &&
		prevSize == info.Size() && prevMTime == info.ModTime().Unix() {
		return pan115.UploadResult{Name: filepath.Base(localPath), Size: info.Size()}, nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return pan115.UploadResult{}, err
	}

	apiURL, apiToken, uploadImmediately := s.cd2Config()
	now := database.UTCNow()
	_, err = s.db.Exec(ctx, `
INSERT INTO upload_jobs(account_id, target_type, local_path, remote_root, remote_path, size, mtime, state, attempt, created_at, updated_at)
VALUES(0,'cd2',?,?,?,?,?,'uploading',1,?,?)
ON CONFLICT(local_path, remote_path) DO UPDATE SET
    account_id=0,
    target_type='cd2',
    size=excluded.size,
    mtime=excluded.mtime,
    state='uploading',
    upload_mode='',
    completed_at='',
    attempt=upload_jobs.attempt+1,
    oss_upload_id='',
    oss_bucket='',
    oss_object='',
    last_error='',
    updated_at=excluded.updated_at`,
		localPath, remoteRoot, remotePath, info.Size(), info.ModTime().Unix(), now, now,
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

	client, err := cd2.NewClient(apiURL, apiToken)
	if err != nil {
		s.updateActiveUpload(activeKey, "failed", -1, info.Size(), false, err.Error())
		s.markFailed(ctx, localPath, remotePath, err)
		return pan115.UploadResult{}, err
	}

	remoteDir := config.NormalizeCloudPath(filepath.ToSlash(filepath.Dir(remotePath)))
	if err := s.ensureCD2Dir(ctx, client, remoteDir); err != nil {
		s.updateActiveUpload(activeKey, "failed", -1, info.Size(), false, err.Error())
		s.markFailed(ctx, localPath, remotePath, err)
		return pan115.UploadResult{}, err
	}

	cd2Res, err := client.UploadFile(ctx, localPath, remoteDir, filepath.Base(localPath), cd2.UploadOptions{
		UploadImmediately: uploadImmediately,
		OnPhase: func(phase string, done, total int64) {
			s.updateActiveUpload(activeKey, phase, done, total, false, "")
		},
	})
	if err != nil {
		s.updateActiveUpload(activeKey, "failed", -1, info.Size(), false, err.Error())
		s.markFailed(ctx, localPath, remotePath, err)
		return pan115.UploadResult{}, err
	}

	doneAt := database.UTCNow()
	_, _ = s.db.Exec(ctx, `
UPDATE upload_jobs SET state='completed', target_type='cd2', upload_mode='upload', completed_at=?, file_id=?, pick_code='', last_error='', updated_at=?
WHERE id=?`,
		doneAt, fmt.Sprintf("cd2:%d", cd2Res.FileHandle), doneAt, jobID,
	)

	if rule.GenerateSTRM && isVideoFile(localPath) {
		s.logger.Info("CD2 API 上传不包含 115 pick_code，已跳过自动生成 STRM", "remote", remotePath)
	}
	if rule.DeleteLocal {
		if rerr := os.Remove(localPath); rerr != nil {
			s.logger.Warn("CD2 上传成功但删除本地文件失败", "path", localPath, "error", rerr)
		} else {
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
	s.mu.Lock()
	for k := range cacheCopy {
		s.cd2FolderCache[k] = struct{}{}
	}
	s.mu.Unlock()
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
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.inFlight, flightKey)
	if n := s.inFlightLocal[localPath]; n <= 1 {
		delete(s.inFlightLocal, localPath)
	} else {
		s.inFlightLocal[localPath] = n - 1
	}
}

func shouldResetResumeState(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "OSS complete multipart failed") ||
		strings.Contains(msg, "NoSuchUpload") ||
		strings.Contains(msg, "InvalidPart") ||
		strings.Contains(msg, "InvalidPartOrder")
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
					if errors.Is(err, ErrAlreadyUploading) {
						return
					}
					s.logger.Warn("上传任务失败", "local", cand.localPath, "error", err)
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
		if err != nil || d.IsDir() {
			return nil
		}
		if info, serr := d.Info(); serr == nil {
			s.trackCandidate(rule, path, info)
		}
		return nil
	})
}

func (s *Service) trackCandidate(rule config.WatchRule, path string, info fs.FileInfo) {
	if !shouldInclude(rule, path) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.inFlightLocal[path] > 0 {
		delete(s.candidates, path)
		return
	}
	if _, q := s.queued[path]; q {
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

func (s *Service) flushStable(now time.Time) {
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
		if _, q := s.queued[path]; q {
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
		s.mu.Lock()
		if _, dup := s.queued[cand.localPath]; dup || s.inFlightLocal[cand.localPath] > 0 {
			s.mu.Unlock()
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

func shouldInclude(rule config.WatchRule, path string) bool {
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

func (s *Service) ensureRemoteDir(ctx context.Context, client *pan115.Client, parts []string) (string, error) {
	if len(parts) == 0 {
		return "0", nil
	}
	s.folderMu.Lock()
	defer s.folderMu.Unlock()
	s.mu.Lock()
	cacheCopy := make(map[string]string, len(s.folderCache))
	for k, v := range s.folderCache {
		cacheCopy[k] = v
	}
	s.mu.Unlock()
	cid, err := client.EnsurePath(ctx, "0", parts, cacheCopy)
	s.mu.Lock()
	for k, v := range cacheCopy {
		s.folderCache[k] = v
	}
	s.mu.Unlock()
	if err != nil {
		return "", err
	}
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
		`UPDATE upload_jobs SET state='failed', last_error=?, updated_at=? WHERE local_path=? AND remote_path=?`,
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
