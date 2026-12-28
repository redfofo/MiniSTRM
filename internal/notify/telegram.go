package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultTelegramAPIBase is the official Telegram Bot API endpoint.
	DefaultTelegramAPIBase = "https://api.telegram.org"
	// DefaultBatchSeconds is the default debounce window before sending a merged notification.
	DefaultBatchSeconds = 15
	minBatchSeconds     = 1
	maxBatchSeconds     = 300
)

// Config holds Telegram Bot notification settings.
type Config struct {
	Enabled      bool
	BotToken     string
	ChatID       string
	ThreadID     int64
	APIBaseURL   string
	BatchSeconds int
	Silent       bool
}

// NormalizeAPIBase validates and normalizes a Telegram Bot API base URL.
func NormalizeAPIBase(raw string) (string, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	if trimmed == "" {
		return DefaultTelegramAPIBase, nil
	}
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("Telegram API 地址必须是合法的 http:// 或 https:// URL")
	}
	return trimmed, nil
}

// ClampBatchSeconds ensures the debounce window stays within [1, 300].
func ClampBatchSeconds(sec int) int {
	if sec <= 0 {
		return DefaultBatchSeconds
	}
	if sec < minBatchSeconds {
		return minBatchSeconds
	}
	if sec > maxBatchSeconds {
		return maxBatchSeconds
	}
	return sec
}

// UploadSTRMEvent describes one file that was uploaded AND had its STRM file generated successfully.
type UploadSTRMEvent struct {
	FileName    string
	LocalPath   string
	RemotePath  string
	STRMPath    string
	RuleName    string
	Size        int64
	InstantHit  bool
	FileID      string
	PickCode    string
	CompletedAt time.Time
}

// Notifier batches upload+STRM completion events and delivers rich HTML Telegram notifications.
type Notifier struct {
	logger *slog.Logger

	cfgMu      sync.RWMutex
	cfg        Config
	httpClient *http.Client

	mu       sync.Mutex
	pending  []UploadSTRMEvent
	notifyCh chan struct{}
}

// New constructs a Telegram Notifier.
func New(cfg Config, httpClient *http.Client, logger *slog.Logger) *Notifier {
	if logger == nil {
		logger = slog.Default()
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 15 * time.Second}
	}
	if norm, err := NormalizeAPIBase(cfg.APIBaseURL); err == nil {
		cfg.APIBaseURL = norm
	} else {
		cfg.APIBaseURL = DefaultTelegramAPIBase
	}
	cfg.BatchSeconds = ClampBatchSeconds(cfg.BatchSeconds)
	cfg.BotToken = strings.TrimSpace(cfg.BotToken)
	cfg.ChatID = strings.TrimSpace(cfg.ChatID)
	return &Notifier{
		logger:     logger.With("logger", "ministrm.notify"),
		cfg:        cfg,
		httpClient: httpClient,
		notifyCh:   make(chan struct{}, 1),
	}
}

// SetConfig hot-updates Telegram notification settings.
func (n *Notifier) SetConfig(cfg Config) {
	if norm, err := NormalizeAPIBase(cfg.APIBaseURL); err == nil {
		cfg.APIBaseURL = norm
	} else {
		cfg.APIBaseURL = DefaultTelegramAPIBase
	}
	cfg.BatchSeconds = ClampBatchSeconds(cfg.BatchSeconds)
	cfg.BotToken = strings.TrimSpace(cfg.BotToken)
	cfg.ChatID = strings.TrimSpace(cfg.ChatID)

	n.cfgMu.Lock()
	n.cfg = cfg
	n.cfgMu.Unlock()
}

// SetHTTPClient replaces the outbound HTTP client (e.g. when system proxy settings change).
func (n *Notifier) SetHTTPClient(client *http.Client) {
	if client == nil {
		return
	}
	n.cfgMu.Lock()
	n.httpClient = client
	n.cfgMu.Unlock()
}

// Config returns a snapshot of the active notification config.
func (n *Notifier) Config() Config {
	n.cfgMu.RLock()
	defer n.cfgMu.RUnlock()
	return n.cfg
}

// Enabled reports whether Telegram delivery is enabled and has credentials configured.
func (n *Notifier) Enabled() bool {
	cfg := n.Config()
	return cfg.Enabled && cfg.BotToken != "" && cfg.ChatID != ""
}

// EnqueueUploadSTRM queues a completed upload+STRM event to be merged and sent in a single message.
func (n *Notifier) EnqueueUploadSTRM(ev UploadSTRMEvent) {
	if !n.Enabled() {
		return
	}
	if ev.CompletedAt.IsZero() {
		ev.CompletedAt = time.Now()
	}
	n.mu.Lock()
	n.pending = append(n.pending, ev)
	n.mu.Unlock()
	select {
	case n.notifyCh <- struct{}{}:
	default:
	}
}

// Run runs the debounce/batch flush loop until ctx is cancelled, flushing any remaining events on shutdown.
func (n *Notifier) Run(ctx context.Context) {
	var timer *time.Timer
	var timerCh <-chan time.Time
	var firstAt time.Time

	stopTimer := func() {
		if timer == nil {
			return
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer = nil
		timerCh = nil
	}

	armTimer := func() {
		cfg := n.Config()
		debounce := time.Duration(ClampBatchSeconds(cfg.BatchSeconds)) * time.Second
		maxWait := min(max(debounce*4, 60*time.Second), 10*time.Minute)
		now := time.Now()
		if firstAt.IsZero() {
			firstAt = now
		}
		remaining := maxWait - now.Sub(firstAt)
		if remaining <= 0 {
			remaining = 10 * time.Millisecond
		}
		wait := min(debounce, remaining)
		if timer == nil {
			timer = time.NewTimer(wait)
			timerCh = timer.C
		} else {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(wait)
		}
	}

	for {
		select {
		case <-ctx.Done():
			stopTimer()
			flushCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = n.FlushNow(flushCtx)
			cancel()
			return
		case <-n.notifyCh:
			armTimer()
		case <-timerCh:
			stopTimer()
			firstAt = time.Time{}
			if err := n.FlushNow(ctx); err != nil {
				n.logger.Warn("Telegram 批量通知发送失败", "error", err)
			}
		}
	}
}

// FlushNow immediately merges and sends all currently queued upload+STRM events.
func (n *Notifier) FlushNow(ctx context.Context) error {
	n.mu.Lock()
	if len(n.pending) == 0 {
		n.mu.Unlock()
		return nil
	}
	batch := n.pending
	n.pending = nil
	n.mu.Unlock()

	cfg := n.Config()
	if !cfg.Enabled || cfg.BotToken == "" || cfg.ChatID == "" {
		return nil
	}
	messages := FormatUploadSTRMMessages(batch)
	var firstErr error
	for _, msg := range messages {
		if err := n.sendHTML(ctx, cfg, msg); err != nil {
			n.logger.Warn("Telegram 通知发送失败", "files", len(batch), "error", err)
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	if firstErr == nil {
		n.logger.Info("已发送 Telegram 上传通知", "files", len(batch), "messages", len(messages))
	}
	return firstErr
}

// SendTest sends a rich HTML test notification demonstrating grouped show formatting.
// If override is non-nil, blank BotToken falls back to the currently saved BotToken.
func (n *Notifier) SendTest(ctx context.Context, override *Config) error {
	cfg := n.Config()
	if override != nil {
		if strings.TrimSpace(override.BotToken) != "" {
			cfg.BotToken = strings.TrimSpace(override.BotToken)
		}
		if strings.TrimSpace(override.ChatID) != "" {
			cfg.ChatID = strings.TrimSpace(override.ChatID)
		}
		if override.APIBaseURL != "" {
			norm, err := NormalizeAPIBase(override.APIBaseURL)
			if err != nil {
				return err
			}
			cfg.APIBaseURL = norm
		}
		cfg.ThreadID = override.ThreadID
		cfg.Silent = override.Silent
	}
	if cfg.BotToken == "" {
		return errors.New("请先填写 Telegram Bot Token")
	}
	if cfg.ChatID == "" {
		return errors.New("请先填写 Telegram Chat ID")
	}
	now := time.Now()
	sample := []UploadSTRMEvent{
		{
			FileName:    "Demo.Show.S01E01.2160p.WEB-DL.mkv",
			RemotePath:  "/剧集/Demo Show (2026)/Season 1/Demo.Show.S01E01.2160p.WEB-DL.mkv",
			STRMPath:    "/strm/剧集/Demo Show (2026)/Season 1/Demo.Show.S01E01.2160p.WEB-DL.strm",
			RuleName:    "测试规则",
			Size:        2 * 1024 * 1024 * 1024,
			InstantHit:  true,
			CompletedAt: now,
		},
		{
			FileName:    "Demo.Show.S01E02.2160p.WEB-DL.mkv",
			RemotePath:  "/剧集/Demo Show (2026)/Season 1/Demo.Show.S01E02.2160p.WEB-DL.mkv",
			STRMPath:    "/strm/剧集/Demo Show (2026)/Season 1/Demo.Show.S01E02.2160p.WEB-DL.strm",
			RuleName:    "测试规则",
			Size:        2150 * 1024 * 1024,
			InstantHit:  false,
			CompletedAt: now,
		},
	}
	rendered := FormatUploadSTRMMessages(sample)
	text := "<b>🔔 MiniSTRM Telegram 测试通知</b>\n\n" + rendered[0]
	return n.sendHTML(ctx, cfg, text)
}

func (n *Notifier) sendHTML(ctx context.Context, cfg Config, htmlText string) error {
	apiBase := cfg.APIBaseURL
	if apiBase == "" {
		apiBase = DefaultTelegramAPIBase
	}
	endpoint := fmt.Sprintf("%s/bot%s/sendMessage", strings.TrimRight(apiBase, "/"), cfg.BotToken)
	payload := map[string]any{
		"chat_id":              cfg.ChatID,
		"text":                 htmlText,
		"parse_mode":           "HTML",
		"disable_notification": cfg.Silent,
		"link_preview_options": map[string]any{"is_disabled": true},
	}
	if cfg.ThreadID > 0 {
		payload["message_thread_id"] = cfg.ThreadID
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return sanitizeTokenErr(err, cfg.BotToken)
	}
	req.Header.Set("Content-Type", "application/json")

	n.cfgMu.RLock()
	client := n.httpClient
	n.cfgMu.RUnlock()

	resp, err := client.Do(req)
	if err != nil {
		return sanitizeTokenErr(err, cfg.BotToken)
	}
	defer resp.Body.Close()
	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))

	var tgResp struct {
		OK          bool   `json:"ok"`
		Description string `json:"description"`
		ErrorCode   int    `json:"error_code"`
	}
	if err := json.Unmarshal(respBytes, &tgResp); err == nil {
		if !tgResp.OK {
			if tgResp.Description != "" {
				return fmt.Errorf("Telegram API 错误 (%d): %s", resp.StatusCode, tgResp.Description)
			}
			return fmt.Errorf("Telegram API 返回失败 (HTTP %d)", resp.StatusCode)
		}
		return nil
	}
	if resp.StatusCode >= 400 {
		return fmt.Errorf("Telegram API HTTP %d", resp.StatusCode)
	}
	return nil
}

func sanitizeTokenErr(err error, token string) error {
	if err == nil || token == "" {
		return err
	}
	return errors.New(strings.ReplaceAll(err.Error(), token, "***"))
}
