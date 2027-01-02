package httpmw

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestGzipMiddleware(t *testing.T) {
	largeJS := "export const x = '" + strings.Repeat("abcdefghij", 400) + "';"
	smallJSON := `{"ok":true}`
	sseBody := "data: " + strings.Repeat("hello ", 300) + "\n\n"

	h := Gzip(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app.js":
			w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
			_, _ = io.WriteString(w, largeJS)
		case "/small.json":
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_, _ = io.WriteString(w, smallJSON)
		case "/events":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, sseBody)
		case "/not-modified":
			w.WriteHeader(http.StatusNotModified)
		}
	}))

	t.Run("compresses large JS", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/app.js", nil)
		req.Header.Set("Accept-Encoding", "gzip, br")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Header().Get("Content-Encoding") != "gzip" {
			t.Fatalf("expected gzip, got %q", rec.Header().Get("Content-Encoding"))
		}
		if rec.Header().Get("Content-Length") != "" {
			t.Fatalf("expected Content-Length removed, got %q", rec.Header().Get("Content-Length"))
		}
		zr, err := gzip.NewReader(rec.Body)
		if err != nil {
			t.Fatalf("gzip reader: %v", err)
		}
		got, err := io.ReadAll(zr)
		_ = zr.Close()
		if err != nil || string(got) != largeJS {
			t.Fatalf("decoded mismatch: err=%v len=%d", err, len(got))
		}
	})

	t.Run("skips small JSON", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/small.json", nil)
		req.Header.Set("Accept-Encoding", "gzip")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Header().Get("Content-Encoding") != "" {
			t.Fatalf("expected uncompressed, got %q", rec.Header().Get("Content-Encoding"))
		}
		if rec.Body.String() != smallJSON {
			t.Fatalf("unexpected body %q", rec.Body.String())
		}
	})

	t.Run("skips SSE", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/events", nil)
		req.Header.Set("Accept-Encoding", "gzip")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Header().Get("Content-Encoding") != "" {
			t.Fatalf("expected SSE uncompressed, got %q", rec.Header().Get("Content-Encoding"))
		}
		if rec.Body.String() != sseBody {
			t.Fatalf("unexpected SSE body len %d", rec.Body.Len())
		}
	})

	t.Run("skips 304", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/not-modified", nil)
		req.Header.Set("Accept-Encoding", "gzip")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotModified {
			t.Fatalf("expected 304, got %d", rec.Code)
		}
		if rec.Header().Get("Content-Encoding") != "" {
			t.Fatalf("expected no encoding on 304, got %q", rec.Header().Get("Content-Encoding"))
		}
	})

	t.Run("skips Range requests", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/app.js", nil)
		req.Header.Set("Accept-Encoding", "gzip")
		req.Header.Set("Range", "bytes=0-10")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Header().Get("Content-Encoding") != "" {
			t.Fatalf("expected range request uncompressed, got %q", rec.Header().Get("Content-Encoding"))
		}
	})

	t.Run("SSE empty initial Flush passes through immediately", func(t *testing.T) {
		rec := httptest.NewRecorder()
		sh := Gzip(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.(http.Flusher).Flush()
		}))
		req := httptest.NewRequest(http.MethodGet, "/events", nil)
		req.Header.Set("Accept-Encoding", "gzip")
		sh.ServeHTTP(rec, req)
		if !rec.Flushed {
			t.Fatal("expected initial SSE Flush to pass through to underlying ResponseWriter")
		}
		if rec.Header().Get("Content-Encoding") != "" {
			t.Fatalf("expected SSE uncompressed, got %q", rec.Header().Get("Content-Encoding"))
		}
	})
}
