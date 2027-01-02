package proxy

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"time"

	"ministrm/internal/auth"
	"ministrm/internal/httpmw"
	"ministrm/internal/observability"
	"ministrm/internal/playback"
)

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
type gatewayKey struct{}

// ViaEmbyGateway distinguishes client requests on the proxy listener from
// requests (including Emby's own STRM fetches) on the main HTTP listener.
func ViaEmbyGateway(ctx context.Context) bool {
	return ctx.Value(gatewayKey{}) == true
}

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
	var gzw *httpmw.GzipResponseWriter
	if httpmw.ShouldCompressRequest(r) {
		gzw = httpmw.NewGzipResponseWriter(sw)
		targetWriter = gzw
	}

	if shouldRouteToMiniSTRM(r.Method, r.URL.Path) {
		g.ministrmHandler.ServeHTTP(targetWriter, r.WithContext(context.WithValue(r.Context(), gatewayKey{}, true)))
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
