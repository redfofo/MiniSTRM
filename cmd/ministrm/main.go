package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"ministrm/internal/api"
	"ministrm/internal/auth"
	"ministrm/internal/config"
	"ministrm/internal/database"
	"ministrm/internal/emby"
	"ministrm/internal/httpmw"
	"ministrm/internal/lifecycle"
	"ministrm/internal/notify"
	"ministrm/internal/observability"
	"ministrm/internal/outbound"
	"ministrm/internal/pan115"
	"ministrm/internal/playback"
	"ministrm/internal/proxy"
	syncsvc "ministrm/internal/sync"
	"ministrm/internal/upload"
)

func main() {
	logBuf := observability.NewLiveLogBuffer(2000)
	logger := observability.NewLogger(os.Stdout, logBuf, slog.LevelInfo)

	cfg, err := config.Load()
	if err != nil {
		logger.Error("配置加载失败", "error", err)
		os.Exit(1)
	}
	if err := cfg.EnsureDirectories(); err != nil {
		logger.Error("目录初始化失败", "error", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	db, err := database.Open(cfg.DBPath)
	if err != nil {
		logger.Error("数据库打开失败", "error", err)
		os.Exit(1)
	}
	defer db.Close()
	if err := db.Initialize(ctx); err != nil {
		logger.Error("数据库初始化失败", "error", err)
		os.Exit(1)
	}
	authMgr := auth.NewManager(db)
	if bootstrapPW, err := authMgr.Initialize(ctx); err != nil {
		logger.Error("管理员认证初始化失败", "error", err)
		os.Exit(1)
	} else if bootstrapPW != "" {
		pwPath, werr := auth.WriteInitialPassword(cfg.ConfigDir, bootstrapPW)
		if werr != nil {
			logger.Error("写入初始密码文件失败", "error", werr)
			os.Exit(1)
		}
		if merr := authMgr.MarkBootstrapDone(ctx); merr != nil {
			logger.Error("标记初始管理员密码完成失败", "error", merr)
			os.Exit(1)
		}
		logger.Warn("初始管理员密码已生成，请登录后立即修改", "path", pwPath)
	}

	// Mark any sync runs left in 'running' state from an abrupt shutdown as failed.
	if res, rerr := db.Exec(ctx,
		`UPDATE sync_runs SET status='failed', finished_at=?, message='服务重启，扫描任务中断' WHERE status='running'`,
		database.UTCNow(),
	); rerr == nil {
		if n, _ := res.RowsAffected(); n > 0 {
			logger.Warn("已清理重启遗留的运行中扫描记录", "count", n)
		}
	}

	// Apply persisted app_settings overrides (if set via Web UI) BEFORE constructing HTTP clients.
	savedSTRMTemplate := ""
	savedEmbyMappings := ""
	savedVideoExts := ""
	savedSubtitleExts := ""
	var savedMinVideoMB int64
	if rows, rerr := db.Query(ctx, `SELECT key, value FROM app_settings`); rerr == nil {
		for rows.Next() {
			var k, v string
			if rows.Scan(&k, &v) == nil {
				switch k {
				case "strm_base_url":
					if strings.TrimSpace(v) != "" {
						cfg.STRMBaseURL = strings.TrimRight(strings.TrimSpace(v), "/")
					}
				case "strm_dir":
					if strings.TrimSpace(v) != "" {
						cfg.STRMDir = strings.TrimSpace(v)
					}
				case "strm_content_encoded":
					cfg.STRMContentEncoded = v == "true" || v == "1"
				case "strm_url_template":
					savedSTRMTemplate = strings.TrimSpace(v)
				case "video_extensions":
					savedVideoExts = strings.TrimSpace(v)
				case "subtitle_extensions":
					savedSubtitleExts = strings.TrimSpace(v)
				case "min_video_size_mb":
					if n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil && n >= 0 {
						savedMinVideoMB = n
					}
				case "emby_url":
					cfg.EmbyUpstream = strings.TrimRight(strings.TrimSpace(v), "/")
				case "emby_api_key":
					if strings.TrimSpace(v) != "" {
						cfg.EmbyAPIKey = strings.TrimSpace(v)
					}
				case "emby_delete_mappings":
					savedEmbyMappings = strings.TrimSpace(v)
				case "temp_folder_path":
					if strings.TrimSpace(v) != "" {
						cfg.TempFolderPath = config.NormalizeCloudPath(v)
					}
				case "direct_link_cache_ttl_seconds":
					if n, err := strconv.Atoi(v); err == nil && n > 0 {
						cfg.DirectLinkCacheTTL = time.Duration(n) * time.Second
					}
				case "playback_copy_retention_minutes":
					if n, err := strconv.Atoi(v); err == nil && n > 0 {
						cfg.PlaybackCopyRetentionMinutes = n
					}
				case "sync_enabled":
					cfg.SyncEnabled = v == "true" || v == "1"
				case "sync_interval_seconds":
					if n, err := strconv.Atoi(v); err == nil && n > 0 {
						cfg.SyncInterval = time.Duration(n) * time.Second
					}
				case "upload_stable_seconds":
					if n, err := strconv.Atoi(v); err == nil && n > 0 {
						cfg.UploadStableDuration = time.Duration(n) * time.Second
					}
				case "upload_poll_seconds":
					if n, err := strconv.Atoi(v); err == nil && n > 0 {
						cfg.UploadPollInterval = time.Duration(n) * time.Second
					}
				case "upload_chunk_size_mb":
					if n, err := strconv.Atoi(v); err == nil && n >= 1 {
						cfg.UploadChunkSize = int64(n) * 1024 * 1024
					}
				case "cd2_api_url":
					cfg.CD2APIURL = strings.TrimRight(strings.TrimSpace(v), "/")
				case "cd2_api_token":
					if strings.TrimSpace(v) != "" {
						cfg.CD2APIToken = strings.TrimSpace(v)
					}
				case "cd2_upload_immediately":
					cfg.CD2UploadImmediately = v == "true" || v == "1"
				case "telegram_enabled":
					cfg.TelegramEnabled = v == "true" || v == "1"
				case "telegram_bot_token":
					if strings.TrimSpace(v) != "" {
						cfg.TelegramBotToken = strings.TrimSpace(v)
					}
				case "telegram_chat_id":
					cfg.TelegramChatID = strings.TrimSpace(v)
				case "telegram_thread_id":
					if n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil && n >= 0 {
						cfg.TelegramThreadID = n
					}
				case "telegram_api_base_url":
					if norm, err := notify.NormalizeAPIBase(v); err == nil {
						cfg.TelegramAPIBaseURL = norm
					}
				case "telegram_batch_seconds":
					if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
						cfg.TelegramBatchSeconds = notify.ClampBatchSeconds(n)
					}
				case "telegram_silent":
					cfg.TelegramSilent = v == "true" || v == "1"
				case "pan115_auth_strategy":
					if norm, err := pan115.NormalizeAuthStrategy(v); err == nil {
						cfg.Pan115AuthStrategy = norm
					}
				case "pan115_upload_auth":
					if norm, err := pan115.NormalizeAuthStrategy(v); err == nil {
						cfg.Pan115UploadAuth = norm
					}
				case "pan115_download_auth":
					if norm, err := pan115.NormalizeAuthStrategy(v); err == nil {
						cfg.Pan115DownloadAuth = norm
					}
				case "pan115_file_auth":
					if norm, err := pan115.NormalizeAuthStrategy(v); err == nil {
						cfg.Pan115FileAuth = norm
					}
				case "system_proxy_enabled":
					cfg.SystemProxyEnabled = v == "true" || v == "1"
				case "system_proxy":
					cfg.SystemProxy = strings.TrimSpace(v)
				case "trusted_proxy_ips":
					cfg.TrustedProxyIPs = strings.TrimSpace(v)
				case "request_timeout_seconds":
					if n, err := strconv.Atoi(v); err == nil && n > 0 {
						cfg.RequestTimeout = time.Duration(n) * time.Second
					}
				}
			}
		}
		_ = rows.Close()
	}

	httpClient, err := outbound.NewClient(cfg, false)
	if err != nil {
		logger.Error("HTTP 客户端初始化失败", "error", err)
		os.Exit(1)
	}
	uploadHTTPClient, err := outbound.NewStreamingClient(cfg, false)
	if err != nil {
		logger.Error("上传流式 HTTP 客户端初始化失败", "error", err)
		os.Exit(1)
	}
	buildAccountClient := func(id int64, op string) *pan115.Client {
		qCtx, qCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer qCancel()
		var cookiePath, authMode, appID, accessTok, refreshTok string
		var expiresAt int64
		if qerr := db.QueryRow(qCtx,
			`SELECT cookie_path, auth_mode, app_id, access_token, refresh_token, token_expires_at FROM accounts WHERE id=?`, id,
		).Scan(&cookiePath, &authMode, &appID, &accessTok, &refreshTok, &expiresAt); qerr != nil {
			logger.Warn("加载 115 账号凭据失败", "account_id", id, "op", op, "error", qerr)
			return pan115.NewClient("", pan115.WithHTTPClient(httpClient), pan115.WithUploadHTTPClient(uploadHTTPClient))
		}
		var cookieClient, openClient *pan115.Client
		if strings.TrimSpace(cookiePath) != "" {
			cookieClient = pan115.NewClient(cookiePath, pan115.WithHTTPClient(httpClient), pan115.WithUploadHTTPClient(uploadHTTPClient))
		}
		if strings.TrimSpace(accessTok) != "" || strings.TrimSpace(refreshTok) != "" {
			openClient = pan115.NewOpenClient(
				appID, accessTok, refreshTok, expiresAt,
				pan115.WithHTTPClient(httpClient),
				pan115.WithUploadHTTPClient(uploadHTTPClient),
				pan115.WithOpenToken(appID, accessTok, refreshTok, expiresAt, func(newAccess, newRefresh string, newExp int64) {
					wCtx, wCancel := context.WithTimeout(context.Background(), 5*time.Second)
					defer wCancel()
					if _, werr := db.Exec(wCtx,
						`UPDATE accounts SET access_token=?, refresh_token=?, token_expires_at=?, updated_at=? WHERE id=?`,
						newAccess, newRefresh, newExp, database.UTCNow(), id,
					); werr != nil {
						logger.Error("持久化刷新后的 115 OpenAPI Token 失败", "account_id", id, "error", werr)
					}
				}),
			)
		}
		opOverride := cfg.EffectivePan115Strategy(op)
		opKey := "pan115_" + strings.ToLower(strings.TrimSpace(op)) + "_auth"
		liveSettings := make(map[string]string, 2)
		if rows, rerr := db.Query(qCtx, `SELECT key, value FROM app_settings WHERE key IN (?, ?)`, "pan115_auth_strategy", opKey); rerr == nil {
			for rows.Next() {
				var k, v string
				if rows.Scan(&k, &v) == nil {
					liveSettings[k] = v
				}
			}
			_ = rows.Close()
		}
		// Resolve strictly from live app_settings when present so resetting to "auto" hot-reloads immediately.
		if _, hasAny := liveSettings["pan115_auth_strategy"]; hasAny {
			opOverride = pan115.StrategyAuto
			if norm, err := pan115.NormalizeAuthStrategy(liveSettings["pan115_auth_strategy"]); err == nil {
				opOverride = norm
			}
		}
		if rawOp, hasOp := liveSettings[opKey]; hasOp {
			if norm, err := pan115.NormalizeAuthStrategy(rawOp); err == nil && norm != pan115.StrategyAuto {
				opOverride = norm
			} else if err == nil && norm == pan115.StrategyAuto {
				// Follow live global setting (or account default when global is also auto).
				opOverride = pan115.StrategyAuto
				if rawGlobal, ok := liveSettings["pan115_auth_strategy"]; ok {
					if gNorm, gErr := pan115.NormalizeAuthStrategy(rawGlobal); gErr == nil {
						opOverride = gNorm
					}
				}
			}
		}
		strategy := pan115.ResolveEffectiveStrategy(opOverride, authMode)
		cli := pan115.NewStrategyClient(strategy, cookieClient, openClient)
		if cli == nil {
			logger.Warn("账号缺少当前策略所需的 115 凭据", "account_id", id, "op", op, "strategy", strategy)
			return pan115.NewClient("", pan115.WithHTTPClient(httpClient), pan115.WithUploadHTTPClient(uploadHTTPClient))
		}
		return cli
	}
	clientFactory := func(cookieOrRef string) *pan115.Client {
		if id, op, ok := pan115.ParseAccountRef(cookieOrRef); ok {
			return buildAccountClient(id, op)
		}
		return pan115.NewClient(cookieOrRef, pan115.WithHTTPClient(httpClient), pan115.WithUploadHTTPClient(uploadHTTPClient))
	}

	lc := lifecycle.NewService(cfg, db)
	if savedSTRMTemplate != "" {
		lc.SetSTRMTemplate(savedSTRMTemplate)
	}
	embyCli := emby.NewClient(cfg.EmbyUpstream, cfg.EmbyAPIKey, savedEmbyMappings, logger)
	pb := playback.NewService(cfg, db, clientFactory, logger)
	pb.SetEmbyClient(embyCli)
	sy := syncsvc.NewService(cfg, db, lc, clientFactory, logger)
	sy.SetEmbyClient(embyCli)
	if savedVideoExts != "" || savedMinVideoMB > 0 {
		sy.SetVideoFilter(savedVideoExts, savedMinVideoMB)
	}
	if savedSubtitleExts != "" {
		sy.SetSubtitleExtensions(savedSubtitleExts)
	}
	notifyHTTP, err := outbound.NewClient(cfg, true)
	if err != nil {
		logger.Warn("Telegram 代理客户端初始化失败，降级为直连", "error", err)
		notifyHTTP = httpClient
	}
	notifier := notify.New(notify.Config{
		Enabled:      cfg.TelegramEnabled,
		BotToken:     cfg.TelegramBotToken,
		ChatID:       cfg.TelegramChatID,
		ThreadID:     cfg.TelegramThreadID,
		APIBaseURL:   cfg.TelegramAPIBaseURL,
		BatchSeconds: cfg.TelegramBatchSeconds,
		Silent:       cfg.TelegramSilent,
	}, notifyHTTP, logger)
	sy.SetNotifier(notifier)
	up := upload.NewService(cfg, db, lc, clientFactory, logger)
	up.SetEmbyClient(embyCli)
	up.SetNotifier(notifier)
	qr := pan115.NewQRLoginManager(httpClient, "")
	openAuth := pan115.NewOpenAuthManager(httpClient, "")

	apiSrv, err := api.NewServer(cfg, db, logBuf, logger, pb, sy, up, qr)
	if err != nil {
		logger.Error("API 服务初始化失败", "error", err)
		os.Exit(1)
	}
	apiSrv.SetAuth(authMgr)
	apiSrv.SetOpenAuth(openAuth)
	apiSrv.SetPan115HTTPClient(httpClient)
	apiSrv.SetLifecycle(lc)
	apiSrv.SetEmbyClient(embyCli)
	apiSrv.SetNotifier(notifier)
	apiSrv.SetClientFactory(clientFactory)
	if cfg.StaticDir != "" {
		apiSrv.SetStaticDir(cfg.StaticDir)
	} else if _, err := os.Stat("static/react-app/index.html"); err == nil {
		apiSrv.SetStaticDir("static")
	}

	// Start background workers tracked by WaitGroup so graceful shutdown drains them before closing DB.
	var bgWG sync.WaitGroup
	bgWG.Add(5)
	go func() {
		defer bgWG.Done()
		sy.RunLoop(ctx)
	}()
	go func() {
		defer bgWG.Done()
		pb.RunCopyCleanup(ctx)
	}()
	go func() {
		defer bgWG.Done()
		notifier.Run(ctx)
	}()
	go func() {
		defer bgWG.Done()
		if err := up.Run(ctx); err != nil {
			logger.Error("本地上传监控服务退出", "error", err)
		}
	}()
	go func() {
		defer bgWG.Done()
		runMaintenance := func() {
			if n, err := lc.RetryPendingLocalDeletes(ctx); err != nil {
				logger.Warn("重试待删除本地文件失败", "error", err)
			} else if n > 0 {
				logger.Info("已重试清理待删除本地文件", "removed", n)
			}
			if n, err := sy.ProcessPendingSubtitleRetries(ctx); err != nil && !errors.Is(err, context.Canceled) {
				logger.Warn("重试失败字幕下载异常", "error", err)
			} else if n > 0 {
				logger.Info("已补下此前失败的字幕", "count", n)
			}
		}
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		select {
		case <-ctx.Done():
			return
		case <-time.After(15 * time.Second):
			runMaintenance()
		}
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				runMaintenance()
			}
		}
	}()

	mainHTTP := &http.Server{
		Addr:    fmt.Sprintf("%s:%d", cfg.Host, cfg.Port),
		Handler: httpmw.AccessLog(logger, httpmw.Gzip(apiSrv)),
	}
	go func() {
		logger.Info("MiniSTRM Go 主服务已启动", "addr", mainHTTP.Addr)
		if err := mainHTTP.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("主服务异常退出", "error", err)
			stop()
		}
	}()

	var proxyHTTP *http.Server
	if cfg.ProxyPort > 0 {
		gw, err := proxy.NewEmbyGateway(cfg.EmbyUpstream, cfg.TrustedProxyIPs, apiSrv, logger)
		if err != nil {
			logger.Error("Emby 反向代理初始化失败", "error", err)
			os.Exit(1)
		}
		apiSrv.SetEmbyUpstreamHook(gw.SetUpstream)
		proxyHTTP = &http.Server{
			Addr:    fmt.Sprintf("%s:%d", cfg.Host, cfg.ProxyPort),
			Handler: gw,
		}
		go func() {
			logger.Info("MiniSTRM 内嵌 Emby 代理已启动", "addr", proxyHTTP.Addr, "upstream", cfg.EmbyUpstream)
			if err := proxyHTTP.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				logger.Error("Emby 代理异常退出", "error", err)
				stop()
			}
		}()
	}

	<-ctx.Done()
	logger.Info("正在优雅停止 MiniSTRM Go 服务")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = mainHTTP.Shutdown(shutdownCtx)
	if proxyHTTP != nil {
		_ = proxyHTTP.Shutdown(shutdownCtx)
	}
	bgDone := make(chan struct{})
	go func() {
		bgWG.Wait()
		close(bgDone)
	}()
	select {
	case <-bgDone:
		logger.Info("后台任务已全部优雅退出")
	case <-time.After(10 * time.Second):
		logger.Warn("等待后台任务退出超时，继续关闭服务")
	}
}
