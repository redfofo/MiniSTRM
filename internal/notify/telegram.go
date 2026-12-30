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

	mu                  sync.Mutex
	pending             []UploadSTRMEvent
	pendingUploadFails  []UploadFailureEvent
	pendingLinkageFails []UploadLinkageFailureEvent
	pendingEmbyDeletes  []EmbyDeleteEvent
	pendingLifeSyncs    []LifeSyncEvent
	credInvalidState    map[string]bool
	notifyCh            chan struct{}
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
		logger:           logger.With("logger", "ministrm.notify"),
		cfg:              cfg,
		httpClient:       httpClient,
		credInvalidState: make(map[string]bool),
		notifyCh:         make(chan struct{}, 1),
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
	n.signalFlush()
}

// EnqueueUploadFailure queues a failed 115 upload event to be batched and sent.
func (n *Notifier) EnqueueUploadFailure(ev UploadFailureEvent) {
	if !n.Enabled() {
		return
	}
	if ev.OccurredAt.IsZero() {
		ev.OccurredAt = time.Now()
	}
	n.mu.Lock()
	n.pendingUploadFails = append(n.pendingUploadFails, ev)
	n.mu.Unlock()
	n.signalFlush()
}

// EnqueueUploadLinkageFailure queues a post-upload linkage failure (STRM generation or DeleteLocal).
func (n *Notifier) EnqueueUploadLinkageFailure(ev UploadLinkageFailureEvent) {
	if !n.Enabled() {
		return
	}
	if ev.OccurredAt.IsZero() {
		ev.OccurredAt = time.Now()
	}
	n.mu.Lock()
	n.pendingLinkageFails = append(n.pendingLinkageFails, ev)
	n.mu.Unlock()
	n.signalFlush()
}

// EnqueueEmbyDelete queues an actionable Emby-to-115 deletion linkage event (deleted and/or failed).
func (n *Notifier) EnqueueEmbyDelete(ev EmbyDeleteEvent) {
	if !n.Enabled() || (len(ev.Deleted) == 0 && len(ev.Failed) == 0) {
		return
	}
	if ev.OccurredAt.IsZero() {
		ev.OccurredAt = time.Now()
	}
	n.mu.Lock()
	n.pendingEmbyDeletes = append(n.pendingEmbyDeletes, ev)
	n.mu.Unlock()
	n.signalFlush()
}

// EnqueueLifeSync queues an incremental 115 life-event linkage summary if it has real changes or failures.
func (n *Notifier) EnqueueLifeSync(ev LifeSyncEvent) {
	if !n.Enabled() || !ev.HasActionableContent() {
		return
	}
	if ev.OccurredAt.IsZero() {
		ev.OccurredAt = time.Now()
	}
	n.mu.Lock()
	n.pendingLifeSyncs = append(n.pendingLifeSyncs, ev)
	n.mu.Unlock()
	n.signalFlush()
}

// ReportCredentialState tracks per-(account, credential) validity and sends one Telegram alert
// on transition to invalid. Calling with invalid=false resets the state so a future failure alerts again.
func (n *Notifier) ReportCredentialState(accountID int64, accountName, credential string, invalid bool, reason string) {
	key := fmt.Sprintf("%d:%s", accountID, strings.TrimSpace(credential))
	n.mu.Lock()
	if n.credInvalidState == nil {
		n.credInvalidState = make(map[string]bool)
	}
	wasInvalid := n.credInvalidState[key]
	if !invalid {
		delete(n.credInvalidState, key)
		n.mu.Unlock()
		return
	}
	if wasInvalid {
		n.mu.Unlock()
		return
	}
	if !n.Enabled() {
		n.mu.Unlock()
		return
	}
	n.credInvalidState[key] = true
	n.mu.Unlock()
	ev := AccountAuthAlertEvent{
		AccountID:   accountID,
		AccountName: accountName,
		Credential:  credential,
		Reason:      reason,
		OccurredAt:  time.Now(),
	}
	richMsg := FormatAccountAuthAlertRichMessage(ev)
	fallbackMsg := FormatAccountAuthAlertMessage(ev)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		cfg := n.Config()
		if !cfg.Enabled || cfg.BotToken == "" || cfg.ChatID == "" {
			return
		}
		if err := n.sendRichOrFallback(ctx, cfg, richMsg, fallbackMsg); err != nil {
			n.logger.Warn("Telegram 凭据失效通知发送失败", "account_id", accountID, "credential", credential, "error", err)
		}
	}()
}

func (n *Notifier) signalFlush() {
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

// FlushNow immediately merges and sends all currently queued notification events.
func (n *Notifier) FlushNow(ctx context.Context) error {
	n.mu.Lock()
	if len(n.pending) == 0 && len(n.pendingUploadFails) == 0 && len(n.pendingLinkageFails) == 0 &&
		len(n.pendingEmbyDeletes) == 0 && len(n.pendingLifeSyncs) == 0 {
		n.mu.Unlock()
		return nil
	}
	batch := n.pending
	uploadFails := n.pendingUploadFails
	linkageFails := n.pendingLinkageFails
	embyDeletes := n.pendingEmbyDeletes
	lifeSyncs := n.pendingLifeSyncs
	n.pending = nil
	n.pendingUploadFails = nil
	n.pendingLinkageFails = nil
	n.pendingEmbyDeletes = nil
	n.pendingLifeSyncs = nil
	n.mu.Unlock()

	cfg := n.Config()
	if !cfg.Enabled || cfg.BotToken == "" || cfg.ChatID == "" {
		return nil
	}

	var firstErr error
	sendRichAll := func(kind string, count int, richMsgs, fallbackMsgs []string) {
		if len(richMsgs) == 0 && len(fallbackMsgs) == 0 {
			return
		}
		var kindErr error
		sentCount := 0
		usedFallback := false
		for i, rmsg := range richMsgs {
			fallback, err := n.sendRichHTML(ctx, cfg, rmsg)
			if err == nil {
				sentCount++
				continue
			}
			if fallback && i == 0 && len(fallbackMsgs) > 0 {
				usedFallback = true
				n.logger.Info("sendRichMessage 不可用，已回退到 HTML sendMessage", "kind", kind, "reason", err)
				break
			}
			n.logger.Warn("Telegram 通知发送失败", "kind", kind, "count", count, "error", err)
			if kindErr == nil {
				kindErr = err
			}
			if firstErr == nil {
				firstErr = err
			}
		}
		if usedFallback {
			sentCount = 0
			kindErr = nil
			for _, msg := range fallbackMsgs {
				if err := n.sendHTML(ctx, cfg, msg); err != nil {
					n.logger.Warn("Telegram 通知发送失败", "kind", kind, "count", count, "error", err)
					if kindErr == nil {
						kindErr = err
					}
					if firstErr == nil {
						firstErr = err
					}
				} else {
					sentCount++
				}
			}
		}
		if kindErr == nil {
			n.logger.Info("已发送 Telegram 通知", "kind", kind, "count", count, "messages", sentCount, "rich", !usedFallback)
		}
	}

	if len(batch) > 0 {
		sendRichAll("upload_strm", len(batch), FormatUploadSTRMRichMessages(batch), FormatUploadSTRMMessages(batch))
	}
	if len(uploadFails) > 0 {
		sendRichAll("upload_failed", len(uploadFails), FormatUploadFailureRichMessages(uploadFails), FormatUploadFailureMessages(uploadFails))
	}
	if len(linkageFails) > 0 {
		sendRichAll("upload_linkage_failed", len(linkageFails), FormatUploadLinkageFailureRichMessages(linkageFails), FormatUploadLinkageFailureMessages(linkageFails))
	}
	if len(embyDeletes) > 0 {
		sendRichAll("emby_delete", len(embyDeletes), FormatEmbyDeleteRichMessages(embyDeletes), FormatEmbyDeleteMessages(embyDeletes))
	}
	if len(lifeSyncs) > 0 {
		richMsg := FormatLifeSyncRichMessage(lifeSyncs)
		fallbackMsg := FormatLifeSyncMessage(lifeSyncs)
		if richMsg != "" || fallbackMsg != "" {
			var rSlice, fSlice []string
			if richMsg != "" {
				rSlice = []string{richMsg}
			}
			if fallbackMsg != "" {
				fSlice = []string{fallbackMsg}
			}
			sendRichAll("life_sync", len(lifeSyncs), rSlice, fSlice)
		}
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
	richRendered := FormatUploadSTRMRichMessages(sample)
	fallbackRendered := FormatUploadSTRMMessages(sample)
	richText := "<b>🔔 MiniSTRM Telegram 测试通知</b>\n\n" + richRendered[0]
	fallbackText := "<b>🔔 MiniSTRM Telegram 测试通知</b>\n\n" + fallbackRendered[0]
	return n.sendRichOrFallback(ctx, cfg, richText, fallbackText)
}

func (n *Notifier) sendRichOrFallback(ctx context.Context, cfg Config, richHTML, fallbackHTML string) error {
	fallback, err := n.sendRichHTML(ctx, cfg, richHTML)
	if err == nil {
		return nil
	}
	if fallback && fallbackHTML != "" {
		n.logger.Info("sendRichMessage 不可用，已回退到 HTML sendMessage", "reason", err)
		return n.sendHTML(ctx, cfg, fallbackHTML)
	}
	return err
}

func (n *Notifier) sendRichHTML(ctx context.Context, cfg Config, richHTML string) (shouldFallback bool, err error) {
	apiBase := cfg.APIBaseURL
	if apiBase == "" {
		apiBase = DefaultTelegramAPIBase
	}
	endpoint := fmt.Sprintf("%s/bot%s/sendRichMessage", strings.TrimRight(apiBase, "/"), cfg.BotToken)
	payload := map[string]any{
		"chat_id":              cfg.ChatID,
		"rich_message":         map[string]any{"html": richHTML},
		"disable_notification": cfg.Silent,
	}
	if cfg.ThreadID > 0 {
		payload["message_thread_id"] = cfg.ThreadID
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return false, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return false, sanitizeTokenErr(err, cfg.BotToken)
	}
	req.Header.Set("Content-Type", "application/json")

	n.cfgMu.RLock()
	client := n.httpClient
	n.cfgMu.RUnlock()

	resp, err := client.Do(req)
	if err != nil {
		return false, sanitizeTokenErr(err, cfg.BotToken)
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
			desc := tgResp.Description
			errCode := tgResp.ErrorCode
			if errCode == 0 {
				errCode = resp.StatusCode
			}
			fallback := isRichUnsupportedError(errCode, desc)
			if desc != "" {
				return fallback, fmt.Errorf("Telegram API 错误 (%d): %s", errCode, desc)
			}
			return fallback, fmt.Errorf("Telegram API 返回失败 (HTTP %d)", resp.StatusCode)
		}
		return false, nil
	}
	if resp.StatusCode >= 400 {
		return resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed || resp.StatusCode == http.StatusNotImplemented,
			fmt.Errorf("Telegram API HTTP %d", resp.StatusCode)
	}
	return false, nil
}

func isRichUnsupportedError(code int, desc string) bool {
	if code == http.StatusNotFound || code == http.StatusMethodNotAllowed || code == http.StatusNotImplemented {
		return true
	}
	if code == http.StatusBadRequest {
		low := strings.ToLower(desc)
		if strings.Contains(low, "not found") ||
			strings.Contains(low, "unknown method") ||
			strings.Contains(low, "rich_message") ||
			strings.Contains(low, "unsupported") ||
			strings.Contains(low, "can't parse") {
			return true
		}
	}
	return false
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
