package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"ministrm/internal/auth"
	"ministrm/internal/config"
	"ministrm/internal/database"
	"ministrm/internal/emby"
	"ministrm/internal/lifecycle"
	"ministrm/internal/notify"
	"ministrm/internal/observability"
	"ministrm/internal/outbound"
	"ministrm/internal/pan115"
	"ministrm/internal/playback"
	"ministrm/internal/proxy"
	"ministrm/internal/strm"
	syncsvc "ministrm/internal/sync"
	"ministrm/internal/upload"
)

var hopByHopHeaders = map[string]struct{}{
	"connection": {}, "keep-alive": {}, "proxy-authenticate": {},
	"proxy-authorization": {}, "te": {}, "trailers": {},
	"transfer-encoding": {}, "upgrade": {}, "host": {},
}

var downloadForwardHeaders = []string{
	"Range", "If-Range", "If-Match", "If-None-Match", "If-Modified-Since", "If-Unmodified-Since",
}

// Server exposes MiniSTRM's Go playback, Emby interception, SSE logs, and control API routes.
type Server struct {
	cfgMu          sync.RWMutex
	cfg            config.Config
	db         *database.DB
	logs       *observability.LiveLogBuffer
	logger     *slog.Logger
	auth       *auth.Manager
	staticDir  string
	playback   *playback.Service
	sync          *syncsvc.Service
	upload        *upload.Service
	lifecycle      *lifecycle.Service
	embyClient     *emby.Client
	transfers      transferTracker
	notifier       *notify.Notifier
	clientFactory  func(cookieOrRef string) *pan115.Client
	qr              *pan115.QRLoginManager
	openAuth        *pan115.OpenAuthManager
	pan115HTTP      *http.Client
	pan115Endpoints pan115.Endpoints
	healthMu        sync.Mutex
	healthCache     map[int64]accountHealthCacheEntry
	embyStatusMu     sync.Mutex
	embyStatusCache  embyStatusCacheEntry
	embyStatusFlight map[string]*embyStatusCall
	streamHTTP      *http.Client
	embyProxy      *httputil.ReverseProxy
	onEmbyUpstream func(string) error
	mux            *http.ServeMux
}

// NewServer wires all HTTP routes.
func NewServer(
	cfg config.Config,
	db *database.DB,
	logs *observability.LiveLogBuffer,
	logger *slog.Logger,
	pb *playback.Service,
	sy *syncsvc.Service,
	up *upload.Service,
	qr *pan115.QRLoginManager,
) (*Server, error) {
	if logger == nil {
		logger = slog.Default()
	}
	streamClient, err := outbound.NewStreamingClient(cfg, false)
	if err != nil {
		return nil, err
	}
	var embyProxy *httputil.ReverseProxy
	if strings.TrimSpace(cfg.EmbyUpstream) != "" {
		target, err := url.Parse(strings.TrimRight(cfg.EmbyUpstream, "/"))
		if err != nil {
			return nil, err
		}
		embyProxy = httputil.NewSingleHostReverseProxy(target)
		orig := embyProxy.Director
		embyProxy.Director = func(req *http.Request) {
			orig(req)
			req.Host = target.Host
		}
	}
	s := &Server{
		cfg:        cfg,
		db:         db,
		logs:       logs,
		logger:     logger.With("logger", "ministrm.api"),
		playback:   pb,
		sync:       sy,
		upload:     up,
		qr:         qr,
		streamHTTP: streamClient,
		embyProxy:  embyProxy,
		mux:        http.NewServeMux(),
	}
	s.transfers.init(db, time.Now())
	s.registerRoutes()
	s.registerCompatRoutes()
	s.registerOpenAuthRoutes()
	s.registerAccountHealthRoutes()
	s.registerRuleRoutes()
	s.registerEmbyFeatureRoutes()
	s.registerActivityRoutes()
	s.registerFrontendRoutes()
	return s, nil
}

// SetEmbyUpstreamHook registers a callback invoked when Emby upstream URL changes via API.
func (s *Server) SetEmbyUpstreamHook(fn func(string) error) {
	s.onEmbyUpstream = fn
}

func (s *Server) configSnapshot() config.Config {
	s.cfgMu.RLock()
	defer s.cfgMu.RUnlock()
	return s.cfg
}

func (s *Server) getEmbyProxy() *httputil.ReverseProxy {
	s.cfgMu.RLock()
	defer s.cfgMu.RUnlock()
	return s.embyProxy
}

func (s *Server) applyEmbyUpstream(raw string) error {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	var rp *httputil.ReverseProxy
	if trimmed != "" {
		target, err := url.Parse(trimmed)
		if err != nil {
			return err
		}
		rp = httputil.NewSingleHostReverseProxy(target)
		orig := rp.Director
		rp.Director = func(req *http.Request) {
			orig(req)
			req.Host = target.Host
		}
	}
	if s.onEmbyUpstream != nil {
		if err := s.onEmbyUpstream(trimmed); err != nil {
			return err
		}
	}
	s.cfgMu.Lock()
	s.embyProxy = rp
	if s.cfg.EmbyUpstream != trimmed {
		s.transfers.reset()
	}
	s.cfg.EmbyUpstream = trimmed
	s.cfgMu.Unlock()
	return nil
}

// SetAuth enables admin session protection for control-plane /api/* routes.
func (s *Server) SetAuth(mgr *auth.Manager) {
	s.auth = mgr
}

// SetNotifier attaches the Telegram notifier for hot-reloading settings and test sends.
func (s *Server) SetNotifier(n *notify.Notifier) {
	s.notifier = n
}

// ServeHTTP satisfies http.Handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	lp := strings.ToLower(r.URL.Path)
	if (r.Method == http.MethodGet || r.Method == http.MethodPost) &&
		(strings.HasPrefix(lp, "/items/") || strings.HasPrefix(lp, "/emby/items/")) &&
		strings.HasSuffix(lp, "/playbackinfo") {
		s.handleEmbyPlaybackInfo(w, r)
		return
	}
	s.mux.ServeHTTP(w, r)
}

func (s *Server) registerRoutes() {
	// Unified direct-link playback resolver: /redirect/p/<pickcode>/<encoded_filename>
	// (/emby/redirect/p/... is routed identically for Emby clients that prepend /emby to relative DirectStreamUrl).
	s.mux.HandleFunc("/redirect/p/", s.handleRedirect)
	s.mux.HandleFunc("/emby/redirect/p/", s.handleRedirect)

	// Emby session event hooks (matches Caddyfile interception)
	for _, p := range []string{
		"/Sessions/Playing", "/Sessions/Playing/Progress", "/Sessions/Playing/Stopped",
		"/emby/Sessions/Playing", "/emby/Sessions/Playing/Progress", "/emby/Sessions/Playing/Stopped",
	} {
		stopped := strings.HasSuffix(p, "/Stopped")
		stripPrefix := ""
		if strings.HasPrefix(p, "/emby/") {
			stripPrefix = "/emby"
		}
		s.mux.HandleFunc(p, s.handleEmbySessionEvent(stopped, stripPrefix))
	}

	// Emby video stream proxy passthrough
	for _, prefix := range []string{"/Videos/", "/videos/", "/emby/Videos/", "/emby/videos/"} {
		stripPrefix := ""
		if strings.HasPrefix(strings.ToLower(prefix), "/emby/") {
			stripPrefix = "/emby"
		}
		s.mux.HandleFunc(prefix, s.handleEmbyVideoProxy(stripPrefix))
	}

	// Minimal Go control plane API
	s.mux.HandleFunc("GET /api/health", s.handleHealth)
	s.mux.HandleFunc("GET /api/auth/status", s.handleAuthStatus)
	s.mux.HandleFunc("POST /api/auth/login", s.handleAuthLogin)
	s.mux.HandleFunc("POST /api/auth/logout", s.handleAuthLogout)
	s.mux.HandleFunc("POST /api/auth/password", s.requireAdmin(s.handleAuthPassword))
	s.mux.HandleFunc("GET /api/accounts", s.requireAdmin(s.handleListAccounts))
	s.mux.HandleFunc("POST /api/accounts", s.requireAdmin(s.handleCreateAccount))
	s.mux.HandleFunc("PUT /api/accounts/{id}/strategy", s.requireAdmin(s.handleUpdateAccountStrategy))
	s.mux.HandleFunc("PATCH /api/accounts/{id}/strategy", s.requireAdmin(s.handleUpdateAccountStrategy))
	s.mux.HandleFunc("POST /api/accounts/qr/start", s.requireAdmin(s.handleQRStart))
	s.mux.HandleFunc("GET /api/accounts/qr/{token}/image", s.requireAdmin(s.handleQRImage))
	s.mux.HandleFunc("GET /api/accounts/qr/{token}/poll", s.requireAdmin(s.handleQRPoll))
	s.mux.HandleFunc("GET /api/sync/status", s.requireAdmin(s.handleSyncStatus))
	s.mux.HandleFunc("POST /api/sync/run", s.requireAdmin(s.handleSyncRun))
	s.mux.HandleFunc("GET /api/upload/jobs", s.requireAdmin(s.handleUploadJobs))
	s.mux.HandleFunc("GET /api/playback/records", s.requireAdmin(s.handlePlaybackRecords))
	s.mux.HandleFunc("GET /api/logs/stream", s.requireAdmin(s.handleLogStream))
}

func (s *Server) requireAdmin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.auth == nil {
			next(w, r)
			return
		}
		tok := sessionCookieValue(r)
		if !s.auth.Authenticate(r.Context(), tok) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"detail": "请先登录"})
			return
		}
		next(w, r)
	}
}

func sessionCookieValue(r *http.Request) string {
	c, err := r.Cookie(auth.SessionCookieName)
	if err != nil {
		return ""
	}
	return c.Value
}

func (s *Server) handleAuthStatus(w http.ResponseWriter, r *http.Request) {
	if s.auth == nil {
		writeJSON(w, http.StatusOK, auth.Status{Authenticated: true, Username: auth.AdminUsername})
		return
	}
	st := s.auth.Status(r.Context(), sessionCookieValue(r))
	if st.Authenticated {
		// Refresh browser persistent cookie lifetime on active visits until logout or password change.
		http.SetCookie(w, &http.Cookie{
			Name:     auth.SessionCookieName,
			Value:    sessionCookieValue(r),
			Path:     auth.SessionCookiePath,
			HttpOnly: true,
			SameSite: http.SameSiteLaxMode,
			MaxAge:   int(auth.SessionCookieMaxAge.Seconds()),
		})
	} else if s.auth.NeedsPasswordChange(r.Context()) && auth.HasInitialPasswordFile(s.configSnapshot().ConfigDir) {
		st.InitialPasswordHint = true
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleAuthLogin(w http.ResponseWriter, r *http.Request) {
	if s.auth == nil {
		writeJSON(w, http.StatusOK, auth.Status{Authenticated: true, Username: auth.AdminUsername})
		return
	}
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "invalid json"})
		return
	}
	pctx := playback.BuildContext(r, s.configSnapshot().TrustedProxyIPs, "")
	tok, st, err := s.auth.Login(r.Context(), body.Username, body.Password, pctx.Identity.ClientIP)
	if err != nil {
		if errors.Is(err, auth.ErrRateLimited) {
			writeJSON(w, http.StatusTooManyRequests, map[string]any{"detail": "登录失败次数过多，请稍后重试"})
			return
		}
		if errors.Is(err, auth.ErrInvalidCredentials) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"detail": "用户名或密码错误"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]any{"detail": err.Error()})
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     auth.SessionCookieName,
		Value:    tok,
		Path:     auth.SessionCookiePath,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(auth.SessionCookieMaxAge.Seconds()),
	})
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleAuthLogout(w http.ResponseWriter, r *http.Request) {
	if s.auth != nil {
		_ = s.auth.Logout(r.Context(), sessionCookieValue(r))
	}
	http.SetCookie(w, &http.Cookie{
		Name:     auth.SessionCookieName,
		Value:    "",
		Path:     auth.SessionCookiePath,
		HttpOnly: true,
		MaxAge:   -1,
	})
	writeJSON(w, http.StatusOK, map[string]any{"success": true})
}

func (s *Server) handleAuthPassword(w http.ResponseWriter, r *http.Request) {
	if s.auth == nil {
		writeJSON(w, http.StatusOK, map[string]any{"success": true})
		return
	}
	var body struct {
		CurrentPassword string `json:"current_password"`
		NewPassword     string `json:"new_password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "invalid json"})
		return
	}
	if err := s.auth.ChangePassword(r.Context(), body.CurrentPassword, body.NewPassword); err != nil {
		if errors.Is(err, auth.ErrInvalidCredentials) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"detail": "当前密码错误"})
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": err.Error()})
		return
	}
	auth.RemoveInitialPassword(s.cfg.ConfigDir)
	http.SetCookie(w, &http.Cookie{
		Name:     auth.SessionCookieName,
		Value:    "",
		Path:     auth.SessionCookiePath,
		HttpOnly: true,
		MaxAge:   -1,
	})
	writeJSON(w, http.StatusOK, map[string]any{"success": true})
}

func (s *Server) handleRedirect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	// Unified path format: /redirect/p/<pick_code>/<encoded_filename> (with optional /emby prefix)
	pickCode, filePath, ok := parseRedirectPath(r.URL.Path)
	if !ok {
		http.Error(w, "invalid redirect path", http.StatusBadRequest)
		return
	}
	refreshParam := strings.ToLower(r.URL.Query().Get("refresh"))
	forceRefresh := refreshParam == "1" || refreshParam == "true" || requestWantsRefresh(r)
	pctx := playback.BuildContext(r, s.cfg.TrustedProxyIPs, "")
	pctx.ViaProxy = proxy.ViaEmbyGateway(r.Context())

	delivery, err := s.playback.DecideDelivery(r.Context(), pickCode, filePath, pctx, forceRefresh, true)
	if err != nil {
		s.writePlaybackError(w, err)
		return
	}
	fileName := path.Base(strings.ReplaceAll(filePath, "\\", "/"))
	if fileName == "." || fileName == "/" || fileName == "" {
		fileName = delivery.FileName
	}
	if delivery.CanRedirect() {
		s.logger.Info("直链 302 跳转", "file", fileName, "pickcode", pickCode, "client", pctx.ClientName, "mode", delivery.Mode())
		s.redirectToCDN(w, r, delivery)
		return
	}
	s.streamDelivery(w, r, delivery, fileName)
}

func (s *Server) redirectToCDN(w http.ResponseWriter, r *http.Request, delivery playback.Delivery) {
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, delivery.Link.URL, http.StatusFound)
	s.transfers.record(r, delivery.Context, "cdn_redirect")
}

func (s *Server) streamDelivery(w http.ResponseWriter, r *http.Request, delivery playback.Delivery, filename string) {
	for attempt := range 2 {
		req, err := http.NewRequestWithContext(r.Context(), r.Method, delivery.Link.URL, nil)
		if err != nil {
			http.Error(w, "invalid upstream URL", http.StatusBadGateway)
			return
		}
		for k, v := range delivery.Link.Headers {
			if v != "" {
				req.Header.Set(k, v)
			}
		}
		if req.Header.Get("User-Agent") == "" && delivery.Context.UserAgent != "" {
			req.Header.Set("User-Agent", delivery.Context.UserAgent)
		}
		for _, hk := range downloadForwardHeaders {
			if val := r.Header.Get(hk); val != "" {
				req.Header.Set(hk, val)
			}
		}
		resp, err := s.streamHTTP.Do(req)
		if err != nil {
			if attempt == 0 {
				next, rerr := s.playback.DecideDelivery(r.Context(), delivery.PickCode, delivery.FilePath, delivery.Context, true, false)
				if rerr == nil {
					delivery = next
					if delivery.CanRedirect() {
						s.redirectToCDN(w, r, delivery)
						return
					}
					continue
				}
			}
			http.Error(w, "115 direct stream failed", http.StatusBadGateway)
			return
		}
		if resp.StatusCode >= 400 && attempt == 0 {
			_ = resp.Body.Close()
			var next playback.Delivery
			var rerr error
			if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone {
				next, rerr = s.playback.RecoverDelivery(r.Context(), delivery)
			} else {
				next, rerr = s.playback.DecideDelivery(r.Context(), delivery.PickCode, delivery.FilePath, delivery.Context, true, false)
			}
			if rerr == nil {
				delivery = next
				if delivery.CanRedirect() {
					s.redirectToCDN(w, r, delivery)
					return
				}
				continue
			}
			http.Error(w, "115 direct stream failed", http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		for k, vals := range resp.Header {
			if _, skip := hopByHopHeaders[strings.ToLower(k)]; skip {
				continue
			}
			for _, v := range vals {
				w.Header().Add(k, v)
			}
		}
		w.Header().Set("Cache-Control", "no-store")
		if filename != "" && filename != "." && filename != "/" {
			w.Header().Set("X-MiniSTRM-Filename", url.QueryEscape(filename))
		}
		w.WriteHeader(resp.StatusCode)
		if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusPartialContent {
			s.transfers.record(r, delivery.Context, "ministrm_proxy")
		}
		if r.Method != http.MethodHead {
			_, _ = io.Copy(w, resp.Body)
		}
		return
	}
}

func (s *Server) handleEmbySessionEvent(stopped bool, stripPrefix string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		pctx := playback.BuildContext(r, s.configSnapshot().TrustedProxyIPs, "")
		var event struct {
			PlaySessionID string `json:"PlaySessionId"`
			ItemID        string `json:"ItemId"`
		}
		if r.Body != nil {
			body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
			if err == nil && len(body) > 0 {
				if json.Unmarshal(body, &event) == nil && strings.TrimSpace(event.PlaySessionID) != "" {
					pctx.PlaySessionID = strings.TrimSpace(event.PlaySessionID)
				}
				r.Body = io.NopCloser(strings.NewReader(string(body)))
				r.ContentLength = int64(len(body))
			}
		}
		s.playback.NoteEmbySessionEvent(pctx.PlaySessionID, stopped)
		itemID := strings.TrimSpace(event.ItemID)
		if itemID == "" {
			itemID = strings.TrimSpace(r.URL.Query().Get("ItemId"))
		}
		s.transfers.sessionEvent(r, pctx, itemID, stopped)
		rp := s.getEmbyProxy()
		if rp == nil {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if stripPrefix != "" {
			r.URL.Path = strings.TrimPrefix(r.URL.Path, stripPrefix)
		}
		rp.ServeHTTP(w, r)
	}
}

func (s *Server) handleEmbyVideoProxy(stripPrefix string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rp := s.getEmbyProxy()
		if rp == nil {
			http.Error(w, "Emby proxy not configured", http.StatusServiceUnavailable)
			return
		}
		if stripPrefix != "" {
			r.URL.Path = strings.TrimPrefix(r.URL.Path, stripPrefix)
		}
		// For direct stream requests (/Videos/{itemId}/stream|original...), try resolving the
		// underlying 115 pickcode via Emby API and issuing a 302 directly to the 115 CDN.
		snap := s.configSnapshot()
		if (r.Method == http.MethodGet || r.Method == http.MethodHead) && snap.EmbyAPIKey != "" && snap.EmbyUpstream != "" {
			if itemID, isStream := parseEmbyVideoStreamPath(r.URL.Path); isStream {
				if pickCode, filePath, ok := s.resolveEmbyItem115Target(r, itemID); ok {
					fileName := path.Base(strings.ReplaceAll(filePath, "\\", "/"))
					if fileName == "." || fileName == "/" || fileName == "" {
						fileName = "video.mkv"
					}
					r2 := r.Clone(r.Context())
					u := *r.URL
					u.Path = "/redirect/p/" + url.PathEscape(pickCode) + "/" + strm.EncodeRFC3986Segment(fileName)
					q := u.Query()
					q.Set("ItemId", itemID)
					u.RawQuery = q.Encode()
					r2.URL = &u
					s.handleRedirect(w, r2)
					return
				}
			}
		}
		rp.ServeHTTP(w, r)
	}
}

func parseEmbyVideoStreamPath(p string) (itemID string, isStream bool) {
	trimmed := strings.TrimPrefix(strings.ToLower(p), "/videos/")
	if trimmed == strings.ToLower(p) {
		return "", false
	}
	parts := strings.Split(strings.Trim(trimmed, "/"), "/")
	if len(parts) < 2 || parts[0] == "" {
		return "", false
	}
	action := parts[1]
	// Intercept stream / original.* requests; leave subtitles/attachments/hls to Emby.
	if action == "stream" || strings.HasPrefix(action, "stream.") || strings.HasPrefix(action, "original") {
		origParts := strings.Split(strings.Trim(p[len("/videos/"):], "/"), "/")
		if len(origParts) > 0 && origParts[0] != "" {
			return origParts[0], true
		}
		return parts[0], true
	}
	return "", false
}

func (s *Server) resolveEmbyItem115Target(r *http.Request, itemID string) (pickCode, filePath string, ok bool) {
	mediaSourceID := strings.TrimSpace(r.URL.Query().Get("MediaSourceId"))
	if s.embyClient == nil {
		return "", "", false
	}
	rawPath, found := s.embyClient.ResolveItemSTRMURL(r.Context(), itemID, mediaSourceID)
	if !found {
		return "", "", false
	}
	return extractPickCodeFromSTRMURL(rawPath)
}

func parseRedirectPath(rawPath string) (pickCode, filePath string, ok bool) {
	cleanPath := rawPath
	if strings.HasPrefix(strings.ToLower(cleanPath), "/emby/") {
		cleanPath = cleanPath[len("/emby"):]
	}
	if !strings.HasPrefix(cleanPath, "/redirect/p/") {
		return "", "", false
	}
	rest := strings.TrimPrefix(cleanPath, "/redirect/p/")
	pc, namePart, _ := strings.Cut(rest, "/")
	pc = strings.TrimSpace(pc)
	if pc == "" {
		return "", "", false
	}
	if namePart != "" {
		if dec, err := url.PathUnescape(namePart); err == nil {
			filePath = "/" + strings.TrimLeft(dec, "/")
		} else {
			filePath = "/" + strings.TrimLeft(namePart, "/")
		}
	}
	return pc, filePath, true
}

func extractPickCodeFromSTRMURL(raw string) (pickCode, filePath string, ok bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", "", false
	}
	return parseRedirectPath(u.Path)
}

func (s *Server) handleEmbyPlaybackInfo(w http.ResponseWriter, r *http.Request) {
	snap := s.configSnapshot()
	if snap.EmbyUpstream == "" {
		if rp := s.getEmbyProxy(); rp != nil {
			rp.ServeHTTP(w, r)
			return
		}
		http.Error(w, "Emby proxy not configured", http.StatusServiceUnavailable)
		return
	}
	targetPath := r.URL.Path
	if strings.HasPrefix(strings.ToLower(targetPath), "/emby/") {
		targetPath = targetPath[len("/emby"):]
	}
	upstreamURL := snap.EmbyUpstream + targetPath
	if r.URL.RawQuery != "" {
		upstreamURL += "?" + r.URL.RawQuery
	}
	var reqBody io.Reader
	if r.Body != nil {
		b, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
		if err == nil && len(b) > 0 {
			reqBody = strings.NewReader(string(b))
		}
	}
	upReq, err := http.NewRequestWithContext(r.Context(), r.Method, upstreamURL, reqBody)
	if err != nil {
		http.Error(w, "invalid upstream request", http.StatusBadGateway)
		return
	}
	for k, vals := range r.Header {
		lk := strings.ToLower(k)
		if _, skip := hopByHopHeaders[lk]; skip {
			continue
		}
		if lk == "accept-encoding" {
			// Request plain JSON so we can inspect and rewrite MediaSources.
			continue
		}
		for _, v := range vals {
			upReq.Header.Add(k, v)
		}
	}
	upReq.Header.Set("Accept-Encoding", "identity")
	var cli *http.Client
	if s.embyClient != nil {
		cli = s.embyClient.HTTPClient()
	} else {
		cli = &http.Client{Timeout: 15 * time.Second}
	}
	resp, err := cli.Do(upReq)
	if err != nil {
		http.Error(w, "emby upstream error", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		http.Error(w, "failed reading emby response", http.StatusBadGateway)
		return
	}
	if resp.StatusCode == http.StatusOK && strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "json") {
		var payload map[string]any
		if json.Unmarshal(body, &payload) == nil {
			reqCtx := playback.BuildContext(r, s.cfg.TrustedProxyIPs, "")
			playSessionID, _ := payload["PlaySessionId"].(string)
			playSessionID = strings.TrimSpace(playSessionID)
			if playSessionID == "" {
				playSessionID = reqCtx.PlaySessionID
			}
			embyUserID := reqCtx.EmbyUserID
			if sources, ok := payload["MediaSources"].([]any); ok {
				rewritten := false
				for _, entry := range sources {
					ms, ok := entry.(map[string]any)
					if !ok {
						continue
					}
					rawPath, _ := ms["Path"].(string)
					pc, fp, matched := extractPickCodeFromSTRMURL(rawPath)
					if !matched {
						continue
					}
					ms["SupportsDirectPlay"] = true
					ms["SupportsDirectStream"] = true
					ms["SupportsTranscoding"] = false
					ms["IsRemote"] = true
					delete(ms, "TranscodingUrl")
					fileName := path.Base(strings.ReplaceAll(fp, "\\", "/"))
					if fileName == "." || fileName == "/" || fileName == "" {
						fileName = "video.mkv"
					}
					directURL := "/redirect/p/" + url.PathEscape(pc) + "/" + strm.EncodeRFC3986Segment(fileName)
					q := url.Values{}
					q.Set("ItemId", path.Base(path.Dir(targetPath)))
					if playSessionID != "" {
						q.Set("PlaySessionId", playSessionID)
					}
					if embyUserID != "" {
						q.Set("UserId", embyUserID)
					}
					if enc := q.Encode(); enc != "" {
						directURL += "?" + enc
					}
					ms["DirectStreamUrl"] = directURL
					rewritten = true
				}
				if rewritten {
					s.transfers.recordProxySeen(r, reqCtx, path.Base(path.Dir(targetPath)), playSessionID)
					if out, merr := json.Marshal(payload); merr == nil {
						body = out
					}
				}
			}
		}
	}
	for k, vals := range resp.Header {
		lk := strings.ToLower(k)
		if _, skip := hopByHopHeaders[lk]; skip || lk == "content-length" || lk == "content-encoding" {
			continue
		}
		for _, v := range vals {
			w.Header().Add(k, v)
		}
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(body)
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "runtime": "go"})
}

func (s *Server) handleListAccounts(w http.ResponseWriter, r *http.Request) {
	rows, err := s.db.Query(r.Context(),
		`SELECT id, name, client_type, role, temp_folder_path, enabled, auth_mode, (cookie_path<>''), (access_token<>'' OR refresh_token<>''), created_at, updated_at FROM accounts ORDER BY role DESC, id`,
	)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	defer rows.Close()
	items := make([]map[string]any, 0)
	for rows.Next() {
		var id int64
		var name, clientType, role, tempPath, authMode, createdAt, updatedAt string
		var enabled, hasCookie, hasOpen int
		if err := rows.Scan(&id, &name, &clientType, &role, &tempPath, &enabled, &authMode, &hasCookie, &hasOpen, &createdAt, &updatedAt); err != nil {
			continue
		}
		items = append(items, map[string]any{
			"id": id, "name": name, "client_type": clientType, "role": role,
			"temp_folder_path": tempPath, "enabled": enabled != 0,
			"auth_mode": authMode, "has_cookie": hasCookie != 0, "has_open": hasOpen != 0,
			"created_at": createdAt, "updated_at": updatedAt,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleCreateAccount(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name           string `json:"name"`
		ClientType     string `json:"client_type"`
		Cookie         string `json:"cookie"`
		Role           string `json:"role"`
		AuthMode       string `json:"auth_mode"`
		TempFolderPath string `json:"temp_folder_path"`
		SwitchAccount  bool   `json:"switch_account"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
		return
	}
	if body.Role == "" {
		body.Role = "main"
	}
	if body.ClientType == "" {
		body.ClientType = "web"
	}
	if body.TempFolderPath == "" {
		body.TempFolderPath = s.configSnapshot().TempFolderPath
	}
	authMode := pan115.StrategyCookie
	if strings.TrimSpace(body.AuthMode) != "" {
		norm, err := pan115.NormalizeAuthStrategy(body.AuthMode)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		if norm != pan115.StrategyAuto {
			authMode = norm
		}
	}
	cookie := pan115.SanitizeCookie(body.Cookie)
	newUID := pan115.ExtractUIDFromCookie(cookie)
	tempPath := config.NormalizeCloudPath(body.TempFolderPath)
	now := database.UTCNow()
	res, err := s.db.Exec(r.Context(), `
INSERT INTO accounts(name, client_type, cookie_path, role, temp_folder_path, enabled, auth_mode, pan115_uid, created_at, updated_at)
VALUES(?,?,?,?,?,1,?,?,?,?)`,
		body.Name, body.ClientType, cookie, body.Role, tempPath, authMode, newUID, now, now,
	)
	if err != nil {
		// If main account already exists, verify UID before merging with any existing Open API credentials.
		if body.Role == "main" {
			var existingID int64
			var existingUID, existingAuthMode string
			var hasOpen int
			if qerr := s.db.QueryRow(r.Context(), `SELECT id, pan115_uid, auth_mode, (access_token<>'' OR refresh_token<>'') FROM accounts WHERE role='main' LIMIT 1`).Scan(&existingID, &existingUID, &existingAuthMode, &hasOpen); qerr == nil {
				if existingUID == "" {
					var existingCookie string
					_ = s.db.QueryRow(r.Context(), `SELECT cookie_path FROM accounts WHERE id=?`, existingID).Scan(&existingCookie)
					existingUID = pan115.ExtractUIDFromCookie(existingCookie)
				}
				uidMismatch := hasOpen != 0 && (existingUID == "" || newUID == "" || existingUID != newUID)
				if existingUID != "" && newUID != "" && existingUID != newUID {
					uidMismatch = true
				}
				if uidMismatch && !body.SwitchAccount {
					writeJSON(w, http.StatusConflict, map[string]any{
						"error": "新 Cookie 与现有主账号 115 UID 不一致或无法核验，已拒绝混合保存；如需切换主账号请确认切换并清理旧账号缓存",
						"code":  "account_uid_mismatch",
					})
					return
				}
				if body.SwitchAccount && uidMismatch {
					if terr := s.switchMainAccountToCookie(r.Context(), existingID, body.ClientType, cookie, tempPath, newUID, now); terr != nil {
						writeJSON(w, http.StatusInternalServerError, map[string]any{"error": terr.Error()})
						return
					}
					s.invalidateAccountHealth(existingID)
					if s.playback != nil {
						s.playback.ClearDirectLinkCache()
					}
					if s.upload != nil {
						s.upload.ClearFolderCache()
					}
					writeJSON(w, http.StatusOK, map[string]any{"id": existingID, "name": body.Name, "role": body.Role, "updated": true, "switched": true})
					return
				}
				uidToSave := newUID
				if uidToSave == "" {
					uidToSave = existingUID
				}
				_, uerr := s.db.Exec(r.Context(), `
UPDATE accounts
SET client_type=?, cookie_path=?, temp_folder_path=?, pan115_uid=?,
    auth_mode=CASE WHEN ?<>'cookie' THEN ? WHEN auth_mode IN ('cookie_first','open_first') AND ?<>'' AND ?=pan115_uid THEN auth_mode ELSE 'cookie' END,
    updated_at=?
WHERE id=?`,
					body.ClientType, cookie, tempPath, uidToSave, authMode, authMode, uidToSave, uidToSave, now, existingID,
				)
				if uerr != nil {
					writeJSON(w, http.StatusInternalServerError, map[string]any{"error": uerr.Error()})
					return
				}
				s.invalidateAccountHealth(existingID)
				writeJSON(w, http.StatusOK, map[string]any{"id": existingID, "name": body.Name, "role": body.Role, "updated": true})
				return
			}
		}
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error()})
		return
	}
	id, _ := res.LastInsertId()
	s.invalidateAccountHealth(id)
	writeJSON(w, http.StatusCreated, map[string]any{"id": id, "name": body.Name, "role": body.Role, "auth_mode": authMode})
}

// switchMainAccountToCookie atomically replaces the main account's Cookie, drops old OpenAPI
// credentials, clears dir caches and event cursors, and parks old playback copies for cleanup.
func (s *Server) switchMainAccountToCookie(ctx context.Context, mainID int64, clientType, cookie, tempPath, newUID, now string) error {
	return s.db.WithWrite(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
UPDATE accounts
SET client_type=?, cookie_path=?, temp_folder_path=?, pan115_uid=?, auth_mode='cookie',
    app_id='', access_token='', refresh_token='', token_expires_at=0, updated_at=?
WHERE id=?`, clientType, cookie, tempPath, newUID, now, mainID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM pan115_dir_cache WHERE account_id=?`, mainID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM event_cursors WHERE account_id=?`, mainID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM sync_retry_items WHERE account_id=?`, mainID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
UPDATE main_playback_copies SET cleanup_pending=1, updated_at=?
WHERE source_account_id=? AND cleanup_pending=0`, now, mainID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
UPDATE upload_jobs SET state='failed', next_check_at='', last_error='主账号已切换，请确认后手动重试', updated_at=?
WHERE account_id=? AND target_type='115' AND state IN ('pending','uploading')`, now, mainID); err != nil {
			return err
		}
		return nil
	})
}

func (s *Server) handleUpdateAccountStrategy(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "invalid account id"})
		return
	}
	var body struct {
		AuthMode string `json:"auth_mode"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "invalid json"})
		return
	}
	mode, err := pan115.NormalizeAuthStrategy(body.AuthMode)
	if err != nil || mode == pan115.StrategyAuto {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "auth_mode must be one of cookie, open, cookie_first, open_first"})
		return
	}
	var hasCookie, hasOpen int
	if err := s.db.QueryRow(r.Context(),
		`SELECT (cookie_path<>''), (access_token<>'' OR refresh_token<>'') FROM accounts WHERE id=?`, id,
	).Scan(&hasCookie, &hasOpen); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"detail": "account not found"})
		return
	}
	if mode == pan115.StrategyCookie && hasCookie == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "account has no cookie credentials"})
		return
	}
	if mode == pan115.StrategyOpen && hasOpen == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "account has no Open API credentials"})
		return
	}
	if (mode == pan115.StrategyCookieFirst || mode == pan115.StrategyOpenFirst) && hasCookie == 0 && hasOpen == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "account has no credentials configured"})
		return
	}
	if _, err := s.db.Exec(r.Context(),
		`UPDATE accounts SET auth_mode=?, updated_at=? WHERE id=?`,
		mode, database.UTCNow(), id,
	); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"detail": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id":         id,
		"auth_mode":  mode,
		"has_cookie": hasCookie != 0,
		"has_open":   hasOpen != 0,
	})
}

func (s *Server) handleQRStart(w http.ResponseWriter, r *http.Request) {
	var body struct {
		App            string `json:"app"`
		AccountName    string `json:"account_name"`
		Role           string `json:"role"`
		TempFolderPath string `json:"temp_folder_path"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	if body.App == "" {
		body.App = "web"
	}
	if body.Role == "" {
		body.Role = "main"
	}
	sess, err := s.qr.Start(r.Context(), body.App, body.AccountName, body.Role, body.TempFolderPath)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, sess)
}

func (s *Server) handleQRImage(w http.ResponseWriter, r *http.Request) {
	img, err := s.qr.Image(r.Context(), r.PathValue("token"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	_, _ = w.Write(img)
}

func (s *Server) handleQRPoll(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	sess, err := s.qr.Poll(r.Context(), token)
	if err != nil {
		if errors.Is(err, pan115.ErrQRUnavailable) {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
		return
	}
	resp := map[string]any{
		"token": sess.Token, "status": sess.Status, "app": sess.App,
		"role": sess.Role, "authorized": sess.Status == "claimed",
	}
	if sess.Status == "authorized" && sess.Cookie != "" {
		claimedSess, claimedNow, cerr := s.qr.Claim(token)
		if cerr != nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": cerr.Error()})
			return
		}
		if claimedNow {
			accountID, authMode, hasOpen, perr := s.persistCookieQRAccount(r, claimedSess)
			if perr != nil {
				s.qr.ReleaseClaim(token)
				status := http.StatusInternalServerError
				if errors.Is(perr, errAccountUIDMismatch) {
					status = http.StatusConflict
				}
				writeJSON(w, status, map[string]any{"error": perr.Error()})
				return
			}
			s.qr.CompleteClaim(token)
			s.invalidateAccountHealth(accountID)
			resp["status"] = "claimed"
			resp["authorized"] = true
			resp["account_id"] = accountID
			resp["auth_mode"] = authMode
			resp["has_cookie"] = true
			resp["has_open"] = hasOpen
		} else {
			resp["status"] = claimedSess.Status
			resp["authorized"] = claimedSess.Status == "claimed"
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

var errAccountUIDMismatch = errors.New("新凭据与现有主账号 115 UID 不一致或无法核验，已拒绝混合保存")

func (s *Server) persistCookieQRAccount(r *http.Request, sess *pan115.QRSession) (int64, string, bool, error) {
	ctx := r.Context()
	now := database.UTCNow()
	name := strings.TrimSpace(sess.AccountName)
	if name == "" {
		if sess.Role == "main" {
			name = "115 主账号"
		} else {
			name = "115 子账号"
		}
	}
	tempPath := sess.TempFolderPath
	if strings.TrimSpace(tempPath) == "" {
		tempPath = s.configSnapshot().TempFolderPath
	}
	tempPath = config.NormalizeCloudPath(tempPath)
	cookie := pan115.SanitizeCookie(sess.Cookie)
	newUID := pan115.ExtractUIDFromCookie(cookie)

	res, err := s.db.Exec(ctx, `
INSERT INTO accounts(name, client_type, cookie_path, role, temp_folder_path, enabled, auth_mode, pan115_uid, created_at, updated_at)
VALUES(?,?,?,?,?,1,'cookie',?,?,?)`,
		name, sess.App, cookie, sess.Role, tempPath, newUID, now, now,
	)
	if err == nil {
		id, _ := res.LastInsertId()
		return id, pan115.StrategyCookie, false, nil
	}
	if sess.Role != "main" {
		return 0, "", false, err
	}
	// Existing main account: verify UID matches before preserving Open API tokens.
	var existingID int64
	var existingUID, existingCookie, authMode string
	var hasOpen int
	if qerr := s.db.QueryRow(ctx,
		`SELECT id, pan115_uid, cookie_path, auth_mode, (access_token<>'' OR refresh_token<>'') FROM accounts WHERE role='main' LIMIT 1`,
	).Scan(&existingID, &existingUID, &existingCookie, &authMode, &hasOpen); qerr != nil {
		return 0, "", false, err
	}
	if existingUID == "" {
		existingUID = pan115.ExtractUIDFromCookie(existingCookie)
	}
	if (hasOpen != 0 && (existingUID == "" || newUID == "" || existingUID != newUID)) ||
		(existingUID != "" && newUID != "" && existingUID != newUID) {
		return 0, "", false, errAccountUIDMismatch
	}
	nextMode := pan115.StrategyCookie
	if hasOpen != 0 && existingUID != "" && existingUID == newUID && (authMode == pan115.StrategyCookieFirst || authMode == pan115.StrategyOpenFirst) {
		nextMode = authMode
	}
	uidToSave := newUID
	if uidToSave == "" {
		uidToSave = existingUID
	}
	if _, uerr := s.db.Exec(ctx, `
UPDATE accounts
SET client_type=?, cookie_path=?, pan115_uid=?, auth_mode=?, updated_at=?
WHERE id=?`,
		sess.App, cookie, uidToSave, nextMode, now, existingID,
	); uerr != nil {
		return 0, "", false, uerr
	}
	return existingID, nextMode, hasOpen != 0, nil
}

func (s *Server) handleListBindings(w http.ResponseWriter, r *http.Request) {
	items, err := s.playback.ListBindings(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleCreateBinding(w http.ResponseWriter, r *http.Request) {
	var body struct {
		EmbyUserID string `json:"emby_user_id"`
		AccountID  int64  `json:"account_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
		return
	}
	b, err := s.playback.BindEmbyUser(r.Context(), body.EmbyUserID, body.AccountID)
	if err != nil {
		s.writePlaybackError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, b)
}

func (s *Server) handleDeleteBinding(w http.ResponseWriter, r *http.Request) {
	if err := s.playback.UnbindEmbyUser(r.Context(), r.PathValue("embyUserID")); err != nil {
		s.writePlaybackError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true})
}

func (s *Server) handleSyncStatus(w http.ResponseWriter, _ *http.Request) {
	running, last := s.sync.Status()
	writeJSON(w, http.StatusOK, map[string]any{"running": running, "last": last})
}

func (s *Server) handleSyncRun(w http.ResponseWriter, r *http.Request) {
	mode := r.URL.Query().Get("mode")
	if mode == "" {
		mode = "incremental"
	}
	if mode != "incremental" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "仅支持 incremental 增量同步，按目录扫描请使用 STRM 规则"})
		return
	}
	res, err := s.sync.Run(r.Context(), mode)
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "result": res})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleUploadJobs(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	state := r.URL.Query().Get("state")
	q := r.URL.Query().Get("q")
	jobs, total, err := s.upload.ListJobsFiltered(r.Context(), state, q, limit, offset)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	stats, _ := s.upload.Stats(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{"items": jobs, "total": total, "stats": stats})
}

func (s *Server) handlePlaybackRecords(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	items, err := s.playback.ListRecords(r.Context(), limit)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleLogStream(w http.ResponseWriter, r *http.Request) {
	if s.logs == nil {
		http.Error(w, "logs unavailable", http.StatusServiceUnavailable)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("X-Accel-Buffering", "no")

	after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
	tail, _ := strconv.Atoi(r.URL.Query().Get("tail"))
	seq := after
	if lastID, err := strconv.ParseInt(r.Header.Get("Last-Event-ID"), 10, 64); err == nil && lastID > seq {
		seq = lastID
	}
	if tail > 0 {
		if tc := s.logs.TailCursor(min(tail, 800)); tc > seq {
			seq = tc
		}
	}
	sub, unsub := s.logs.Subscribe()
	defer unsub()

	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()

	flushEntries := func() {
		for _, e := range s.logs.After(seq) {
			seq = e.ID
			_, _ = fmt.Fprint(w, e.EncodeSSE())
		}
		flusher.Flush()
	}
	flushEntries()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-sub:
			flushEntries()
		case <-heartbeat.C:
			_, _ = fmt.Fprint(w, ": keep-alive\n\n")
			flusher.Flush()
		}
	}
}

func (s *Server) writePlaybackError(w http.ResponseWriter, err error) {
	var pe *playback.PlaybackError
	if errors.As(err, &pe) {
		writeJSON(w, pe.StatusCode, map[string]any{"detail": pe.Message})
		return
	}
	writeJSON(w, http.StatusInternalServerError, map[string]any{"detail": err.Error()})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func requestWantsRefresh(r *http.Request) bool {
	if strings.EqualFold(r.Header.Get("X-MiniSTRM-Refresh"), "1") ||
		strings.EqualFold(r.Header.Get("X-MiniSTRM-Refresh"), "true") {
		return true
	}
	cc := strings.ToLower(r.Header.Get("Cache-Control"))
	for _, part := range strings.Split(cc, ",") {
		if strings.TrimSpace(part) == "no-cache" {
			return true
		}
	}
	return false
}
