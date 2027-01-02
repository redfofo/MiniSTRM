package httpmw

import (
	"bufio"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"ministrm/internal/observability"
)

type accessLogWriter struct {
	http.ResponseWriter
	status      int
	bytes       int64
	wroteHeader bool
}

func (w *accessLogWriter) WriteHeader(code int) {
	if w.wroteHeader {
		return
	}
	w.status = code
	w.wroteHeader = true
	w.ResponseWriter.WriteHeader(code)
}

func (w *accessLogWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.wroteHeader = true
	}
	n, err := w.ResponseWriter.Write(p)
	w.bytes += int64(n)
	return n, err
}

func (w *accessLogWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *accessLogWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if h, ok := w.ResponseWriter.(http.Hijacker); ok {
		return h.Hijack()
	}
	return nil, nil, fmt.Errorf("underlying ResponseWriter does not implement http.Hijacker")
}

func (w *accessLogWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func clientIPFromRequest(r *http.Request) string {
	if ip := strings.TrimSpace(r.Header.Get("X-Real-IP")); ip != "" {
		return ip
	}
	if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
		first, _, _ := strings.Cut(xff, ",")
		if ip := strings.TrimSpace(first); ip != "" {
			return ip
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil {
		return host
	}
	return r.RemoteAddr
}

const slowRequestThresholdMs = 150.0

// AccessLog emits compact structured HTTP access logs for error (status >= 400) or slow (>= 150ms)
// requests on the main control-plane server so normal polling does not flood the live log buffer.
func AccessLog(logger *slog.Logger, next http.Handler) http.Handler {
	if logger == nil {
		return next
	}
	l := logger.With("logger", "ministrm.http")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.EqualFold(r.URL.Path, "/api/logs/stream") {
			next.ServeHTTP(w, r)
			return
		}
		start := time.Now()
		aw := &accessLogWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(aw, r)
		durMs := float64(time.Since(start).Microseconds()) / 1000.0
		if aw.status < 400 && durMs < slowRequestThresholdMs {
			return
		}
		enc := aw.Header().Get("Content-Encoding")
		if enc == "" {
			enc = "none"
		}
		lvl := slog.LevelWarn
		if aw.status >= 500 {
			lvl = slog.LevelError
		}
		target := r.Pattern
		if target == "" {
			target = r.URL.Path
		}
		l.Log(r.Context(), lvl, "HTTP 慢请求或异常",
			"method", r.Method,
			"route", observability.Redact(target),
			"status", aw.status,
			"bytes", aw.bytes,
			"enc", enc,
			"duration_ms", durMs,
			"client_ip", clientIPFromRequest(r),
		)
	})
}
