package proxy

import (
	"bufio"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"ministrm/internal/auth"
	"ministrm/internal/observability"
	"ministrm/internal/playback"
)

const minGzipBytes = 1024

var gzipWriterPool = sync.Pool{
	New: func() any {
		zw, _ := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed)
		return zw
	},
}

// EmbyGateway wraps the embedded reverse proxy with thread-safe hot upstream reloading.
type EmbyGateway struct {
	mu              sync.RWMutex
	upstream        string
	embyProxy       *httputil.ReverseProxy
	trustedProxies  string
	ministrmHandler http.Handler
	logger          *slog.Logger
}

// NewEmbyGateway builds an embedded reverse proxy (:8090) that can reload its upstream at runtime.
func NewEmbyGateway(embyUpstream string, trustedProxies string, ministrmHandler http.Handler, logger *slog.Logger) (*EmbyGateway, error) {
	if logger == nil {
		logger = slog.Default()
	}
	gw := &EmbyGateway{
		trustedProxies:  trustedProxies,
		ministrmHandler: ministrmHandler,
		logger:          logger.With("logger", "ministrm.emby_access"),
	}
	if err := gw.SetUpstream(embyUpstream); err != nil {
		return nil, err
	}
	return gw, nil
}

type origHostKey struct{}

// SetUpstream validates and atomically swaps the target Emby server URL.
func (g *EmbyGateway) SetUpstream(raw string) error {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	var rp *httputil.ReverseProxy
	if trimmed != "" {
		target, err := url.Parse(trimmed)
		if err != nil {
			return err
		}
		rp = httputil.NewSingleHostReverseProxy(target)
		rp.Transport = &http.Transport{
			Proxy:               nil,
			MaxIdleConns:        64,
			MaxIdleConnsPerHost: 32,
			IdleConnTimeout:     90 * time.Second,
		}
		origDirector := rp.Director
		rp.Director = func(req *http.Request) {
			origHost := req.Host
			origDirector(req)
			req.Host = target.Host
			stripCookie(req, auth.SessionCookieName)
			*req = *req.WithContext(context.WithValue(req.Context(), origHostKey{}, origHost))
		}
		rp.ModifyResponse = func(resp *http.Response) error {
			loc := resp.Header.Get("Location")
			if loc == "" {
				return nil
			}
			parsed, perr := url.Parse(loc)
			if perr != nil {
				return nil
			}
			if !strings.EqualFold(parsed.Scheme, target.Scheme) || !strings.EqualFold(parsed.Host, target.Host) {
				return nil
			}
			// Keep Emby redirects on the proxy's public host instead of leaking internal :8096.
			if resp.Request != nil {
				if origHost, ok := resp.Request.Context().Value(origHostKey{}).(string); ok && origHost != "" {
					parsed.Host = origHost
					resp.Header.Set("Location", parsed.String())
				}
			}
			return nil
		}
		rp.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
			pctx := playback.BuildContext(r, g.trustedProxies, "")
			canceled := errors.Is(err, context.Canceled) || errors.Is(r.Context().Err(), context.Canceled)
			lvl := slog.LevelError
			msg := "Emby 上游代理失败"
			if canceled {
				lvl = slog.LevelWarn
				msg = "Emby 请求已取消"
			}
			g.logger.Log(r.Context(), lvl, msg,
				"method", r.Method,
				"uri", observability.RedactURI(r.URL.RequestURI()),
				"client_ip", pctx.Identity.ClientIP,
				"canceled", canceled,
				"error", err,
			)
			w.WriteHeader(http.StatusBadGateway)
		}
	}
	g.mu.Lock()
	g.upstream = trimmed
	g.embyProxy = rp
	g.mu.Unlock()
	return nil
}

// ServeHTTP satisfies http.Handler.
func (g *EmbyGateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
	pctx := playback.BuildContext(r, g.trustedProxies, "")
	if pctx.Identity.ClientIP != "" {
		r.Header.Set("X-Real-IP", pctx.Identity.ClientIP)
		r.Header.Set("X-Forwarded-For", pctx.Identity.ClientIP)
	}

	g.mu.RLock()
	embyProxy := g.embyProxy
	g.mu.RUnlock()

	var targetWriter http.ResponseWriter = sw
	var gzw *gzipResponseWriter
	if shouldCompressRequest(r) {
		gzw = &gzipResponseWriter{ResponseWriter: sw, status: http.StatusOK}
		targetWriter = gzw
	}

	if shouldRouteToMiniSTRM(r.Method, r.URL.Path) {
		g.ministrmHandler.ServeHTTP(targetWriter, r)
	} else if embyProxy != nil {
		embyProxy.ServeHTTP(targetWriter, r)
	} else {
		http.Error(targetWriter, "EMBY_UPSTREAM is not configured", http.StatusServiceUnavailable)
	}
	if gzw != nil {
		gzw.Close()
	}

	durMs := float64(time.Since(start).Microseconds()) / 1000.0
	lvl := slog.LevelInfo
	if sw.status >= 500 {
		lvl = slog.LevelError
	} else if sw.status >= 400 {
		lvl = slog.LevelWarn
	}
	g.logger.Log(r.Context(), lvl, "Emby 访问",
		"method", r.Method,
		"uri", observability.RedactURI(r.URL.RequestURI()),
		"status", sw.status,
		"size", sw.bytes,
		"duration_ms", durMs,
		"client_ip", pctx.Identity.ClientIP,
	)
}

func shouldRouteToMiniSTRM(method, path string) bool {
	lp := strings.ToLower(path)
	if strings.HasPrefix(lp, "/redirect/p/") || strings.HasPrefix(lp, "/emby/redirect/p/") {
		return true
	}
	if method == http.MethodPost {
		if lp == "/sessions/playing" || strings.HasPrefix(lp, "/sessions/playing/") ||
			lp == "/emby/sessions/playing" || strings.HasPrefix(lp, "/emby/sessions/playing/") {
			return true
		}
	}
	if method == http.MethodGet || method == http.MethodHead {
		if strings.HasPrefix(lp, "/videos/") || strings.HasPrefix(lp, "/emby/videos/") {
			return true
		}
	}
	if method == http.MethodGet || method == http.MethodPost {
		if (strings.HasPrefix(lp, "/items/") || strings.HasPrefix(lp, "/emby/items/")) &&
			strings.HasSuffix(lp, "/playbackinfo") {
			return true
		}
	}
	return false
}

type statusWriter struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (w *statusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	w.bytes += int64(n)
	return n, err
}

func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *statusWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if h, ok := w.ResponseWriter.(http.Hijacker); ok {
		return h.Hijack()
	}
	return nil, nil, fmt.Errorf("underlying ResponseWriter does not implement http.Hijacker")
}

func stripCookie(req *http.Request, name string) {
	cookies := req.Cookies()
	if len(cookies) == 0 {
		return
	}
	kept := make([]string, 0, len(cookies))
	removed := false
	for _, c := range cookies {
		if c.Name == name {
			removed = true
			continue
		}
		kept = append(kept, c.Name+"="+c.Value)
	}
	if !removed {
		return
	}
	if len(kept) == 0 {
		req.Header.Del("Cookie")
	} else {
		req.Header.Set("Cookie", strings.Join(kept, "; "))
	}
}

func (w *statusWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func shouldCompressRequest(r *http.Request) bool {
	if r.Method == http.MethodHead {
		return false
	}
	if r.Header.Get("Range") != "" {
		return false
	}
	if r.Header.Get("Upgrade") != "" || strings.Contains(strings.ToLower(r.Header.Get("Connection")), "upgrade") {
		return false
	}
	return acceptsGzip(r.Header.Get("Accept-Encoding"))
}

func acceptsGzip(header string) bool {
	for _, part := range strings.Split(header, ",") {
		part = strings.TrimSpace(strings.ToLower(part))
		if part == "" {
			continue
		}
		enc, params, _ := strings.Cut(part, ";")
		if strings.TrimSpace(enc) != "gzip" {
			continue
		}
		if params != "" {
			for _, p := range strings.Split(params, ";") {
				k, v, ok := strings.Cut(strings.TrimSpace(p), "=")
				if ok && strings.TrimSpace(k) == "q" {
					if q, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil && q <= 0 {
						return false
					}
				}
			}
		}
		return true
	}
	return false
}

func isCompressibleContentType(raw string) bool {
	if raw == "" {
		return false
	}
	mediaType, _, err := mime.ParseMediaType(raw)
	if err != nil {
		mediaType = strings.TrimSpace(strings.ToLower(strings.SplitN(raw, ";", 2)[0]))
	}
	if mediaType == "text/event-stream" {
		return false
	}
	if strings.HasPrefix(mediaType, "text/") {
		return true
	}
	switch mediaType {
	case "application/json", "application/javascript", "application/xml",
		"application/xhtml+xml", "image/svg+xml":
		return true
	}
	return strings.HasSuffix(mediaType, "+json") || strings.HasSuffix(mediaType, "+xml")
}

func appendVary(h http.Header, value string) {
	for _, existing := range h.Values("Vary") {
		for _, tok := range strings.Split(existing, ",") {
			if strings.EqualFold(strings.TrimSpace(tok), value) {
				return
			}
		}
	}
	h.Add("Vary", value)
}

type gzipResponseWriter struct {
	http.ResponseWriter
	status      int
	headerSent  bool
	decided     bool
	compressing bool
	buf         []byte
	zw          *gzip.Writer
}

func (g *gzipResponseWriter) WriteHeader(code int) {
	if g.headerSent {
		return
	}
	g.status = code
	// Fast-path non-compressible statuses or pre-encoded/small bodies immediately.
	if g.mustPassThrough(code) {
		g.decided = true
		g.compressing = false
		g.headerSent = true
		g.ResponseWriter.WriteHeader(code)
		return
	}
	// Defer sending headers until we see >= minGzipBytes (or Close/Flush).
	g.decided = false
}

func (g *gzipResponseWriter) mustPassThrough(code int) bool {
	if code < 200 || code >= 300 || code == http.StatusNoContent || code == http.StatusResetContent || code == http.StatusPartialContent {
		return true
	}
	h := g.Header()
	if h.Get("Content-Encoding") != "" || h.Get("Content-Range") != "" {
		return true
	}
	if !isCompressibleContentType(h.Get("Content-Type")) {
		return true
	}
	if cl := h.Get("Content-Length"); cl != "" {
		if n, err := strconv.ParseInt(cl, 10, 64); err == nil && n >= 0 && n < minGzipBytes {
			return true
		}
	}
	return false
}

func (g *gzipResponseWriter) startPassThrough() {
	g.decided = true
	g.compressing = false
	if !g.headerSent {
		g.headerSent = true
		g.ResponseWriter.WriteHeader(g.status)
	}
}

func (g *gzipResponseWriter) startGzip() {
	g.decided = true
	g.compressing = true
	h := g.Header()
	h.Del("Content-Length")
	h.Set("Content-Encoding", "gzip")
	appendVary(h, "Accept-Encoding")
	if !g.headerSent {
		g.headerSent = true
		g.ResponseWriter.WriteHeader(g.status)
	}
	zw := gzipWriterPool.Get().(*gzip.Writer)
	zw.Reset(g.ResponseWriter)
	g.zw = zw
}

func (g *gzipResponseWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if !g.decided {
		// If Content-Type was omitted before Write, sniff it now via standard rules.
		if g.Header().Get("Content-Type") == "" {
			g.Header().Set("Content-Type", http.DetectContentType(p))
		}
		if g.mustPassThrough(g.status) {
			g.startPassThrough()
			return g.ResponseWriter.Write(p)
		}
		if len(g.buf)+len(p) < minGzipBytes {
			g.buf = append(g.buf, p...)
			return len(p), nil
		}
		g.startGzip()
		if len(g.buf) > 0 {
			if _, err := g.zw.Write(g.buf); err != nil {
				return 0, err
			}
			g.buf = nil
		}
		return g.zw.Write(p)
	}
	if g.compressing {
		return g.zw.Write(p)
	}
	return g.ResponseWriter.Write(p)
}

func (g *gzipResponseWriter) Flush() {
	// ReverseProxy calls Flush() after every read on chunked responses (ContentLength == -1).
	// Do not abandon gzip while waiting for minGzipBytes on compressible non-SSE responses;
	// SSE (text/event-stream) and non-compressible types already bypass deferral in mustPassThrough.
	if !g.decided {
		return
	}
	if g.compressing && g.zw != nil {
		_ = g.zw.Flush()
	}
	if f, ok := g.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (g *gzipResponseWriter) Close() {
	if g.compressing && g.zw != nil {
		_ = g.zw.Close()
		g.zw.Reset(io.Discard)
		gzipWriterPool.Put(g.zw)
		g.zw = nil
		return
	}
	if !g.decided && len(g.buf) > 0 {
		g.startPassThrough()
		_, _ = g.ResponseWriter.Write(g.buf)
		g.buf = nil
	} else if !g.headerSent && g.status != http.StatusOK {
		g.headerSent = true
		g.ResponseWriter.WriteHeader(g.status)
	}
}

func (g *gzipResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if h, ok := g.ResponseWriter.(http.Hijacker); ok {
		return h.Hijack()
	}
	return nil, nil, fmt.Errorf("underlying ResponseWriter does not implement http.Hijacker")
}
