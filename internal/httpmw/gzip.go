package httpmw

import (
	"bufio"
	"compress/gzip"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

const minGzipBytes = 1024

var gzipWriterPool = sync.Pool{
	New: func() any {
		zw, _ := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed)
		return zw
	},
}

// Gzip wraps next with on-the-fly gzip compression for compressible responses >= 1 KiB.
// Responses that are already encoded, small, partial/ranged, upgraded, or Server-Sent Events
// pass through untouched.
func Gzip(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !ShouldCompressRequest(r) {
			next.ServeHTTP(w, r)
			return
		}
		gzw := NewGzipResponseWriter(w)
		defer gzw.Close()
		next.ServeHTTP(gzw, r)
	})
}

// ShouldCompressRequest reports whether r is eligible for gzip response compression.
func ShouldCompressRequest(r *http.Request) bool {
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

// NewGzipResponseWriter creates a gzip-capable ResponseWriter wrapper. Callers must call Close.
func NewGzipResponseWriter(w http.ResponseWriter) *GzipResponseWriter {
	return &GzipResponseWriter{ResponseWriter: w, status: http.StatusOK}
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

// GzipResponseWriter buffers up to minGzipBytes before deciding whether to compress.
type GzipResponseWriter struct {
	http.ResponseWriter
	status      int
	headerSent  bool
	decided     bool
	compressing bool
	buf         []byte
	zw          *gzip.Writer
}

func (g *GzipResponseWriter) WriteHeader(code int) {
	if g.headerSent {
		return
	}
	g.status = code
	if g.mustPassThrough(code) {
		g.decided = true
		g.compressing = false
		g.headerSent = true
		g.ResponseWriter.WriteHeader(code)
		return
	}
	g.decided = false
}

func (g *GzipResponseWriter) mustPassThrough(code int) bool {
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

func (g *GzipResponseWriter) startPassThrough() {
	g.decided = true
	g.compressing = false
	if !g.headerSent {
		g.headerSent = true
		g.ResponseWriter.WriteHeader(g.status)
	}
}

func (g *GzipResponseWriter) startGzip() {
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

func (g *GzipResponseWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if !g.decided {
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

func (g *GzipResponseWriter) Flush() {
	if !g.decided {
		if g.mustPassThrough(g.status) {
			g.startPassThrough()
			if len(g.buf) > 0 {
				_, _ = g.ResponseWriter.Write(g.buf)
				g.buf = nil
			}
		} else if cl, err := strconv.ParseInt(g.Header().Get("Content-Length"), 10, 64); err == nil && cl >= minGzipBytes {
			g.startGzip()
			if len(g.buf) > 0 {
				_, _ = g.zw.Write(g.buf)
				g.buf = nil
			}
		} else if len(g.buf) > 0 {
			g.startPassThrough()
			_, _ = g.ResponseWriter.Write(g.buf)
			g.buf = nil
		} else {
			// No bytes written yet for a compressible response with unknown Content-Length
			// (e.g. ReverseProxy's immediate delayedFlush timer on chunked JSON); keep buffering.
			return
		}
	}
	if g.compressing && g.zw != nil {
		_ = g.zw.Flush()
	}
	if f, ok := g.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (g *GzipResponseWriter) Close() {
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

func (g *GzipResponseWriter) Unwrap() http.ResponseWriter {
	return g.ResponseWriter
}

func (g *GzipResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if h, ok := g.ResponseWriter.(http.Hijacker); ok {
		return h.Hijack()
	}
	return nil, nil, fmt.Errorf("underlying ResponseWriter does not implement http.Hijacker")
}
