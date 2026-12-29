package proxy

import (
	"bytes"
	"compress/gzip"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ministrm/internal/observability"
)

func TestEmbyGatewayRoutingAndRedaction(t *testing.T) {
	embySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect-test" {
			http.Redirect(w, r, "http://"+r.Host+"/web/index.html", http.StatusFound)
			return
		}
		if strings.Contains(r.Header.Get("Cookie"), "ministrm_session=") {
			t.Errorf("admin session cookie leaked to Emby: %q", r.Header.Get("Cookie"))
		}
		_, _ = io.WriteString(w, "emby:"+r.URL.Path)
	}))
	defer embySrv.Close()

	ministrmHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "ministrm:"+r.URL.Path+"|ip="+r.Header.Get("X-Real-IP"))
	})

	buf := observability.NewLiveLogBuffer(50)
	logger := observability.NewLogger(io.Discard, buf, 0)
	gw, err := NewEmbyGateway(embySrv.URL, "127.0.0.1/32", ministrmHandler, logger)
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		method string
		target string
		want   string
	}{
		{http.MethodGet, "/redirect/p/abc/Film.mkv?api_key=SECRET123", "ministrm:/redirect/p/abc/Film.mkv|ip=203.0.113.9"},
		{http.MethodPost, "/Sessions/Playing/Stopped", "ministrm:/Sessions/Playing/Stopped|ip=203.0.113.9"},
		{http.MethodGet, "/emby/videos/123/stream.mkv?token=MYTOK", "ministrm:/emby/videos/123/stream.mkv|ip=203.0.113.9"},
		{http.MethodGet, "/System/Info?api_key=TOPSECRET", "emby:/System/Info"},
	}

	for _, tc := range cases {
		req := httptest.NewRequest(tc.method, tc.target, nil)
		req.RemoteAddr = "127.0.0.1:4321"
		req.Header.Set("X-Forwarded-For", "203.0.113.9")
		rec := httptest.NewRecorder()
		gw.ServeHTTP(rec, req)
		if rec.Body.String() != tc.want {
			t.Errorf("%s %s: got %q, want %q", tc.method, tc.target, rec.Body.String(), tc.want)
		}
	}

	// Session cookie is stripped and Emby redirects remain on the proxy host.
	cReq := httptest.NewRequest(http.MethodGet, "/System/Info", nil)
	cReq.Host = "10.0.0.10:8090"
	cReq.Header.Set("Cookie", "ministrm_session=secret; other=1")
	cRec := httptest.NewRecorder()
	gw.ServeHTTP(cRec, cReq)
	if cRec.Code != http.StatusOK {
		t.Fatalf("cookie strip test failed: %d", cRec.Code)
	}

	rReq := httptest.NewRequest(http.MethodGet, "/redirect-test", nil)
	rReq.Host = "10.0.0.10:8090"
	rRec := httptest.NewRecorder()
	gw.ServeHTTP(rRec, rReq)
	if loc := rRec.Header().Get("Location"); loc != "http://10.0.0.10:8090/web/index.html" {
		t.Fatalf("expected rewritten Location on proxy host, got %q", loc)
	}

	for _, entry := range buf.After(0) {
		if strings.Contains(entry.Message, "SECRET123") ||
			strings.Contains(entry.Message, "MYTOK") ||
			strings.Contains(entry.Message, "TOPSECRET") {
			t.Fatalf("sensitive token leaked in access log: %s", entry.Message)
		}
	}
}

func TestEmbyGatewayGzipCompression(t *testing.T) {
	bigJSON := `{"Items":[` + strings.Repeat(`{"Id":"1","Name":"EpisodeName","Overview":"Long repeated overview text"},`, 100) + `{}]}`
	imgBytes := strings.Repeat("J", 4096)

	embySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/emby/Shows/104/Episodes":
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.Header().Set("Vary", "Accept")
			_, _ = io.WriteString(w, bigJSON)
		case "/emby/System/Info/Public":
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_, _ = io.WriteString(w, `{"Id":"small"}`)
		case "/emby/Items/1/Images/Primary":
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = io.WriteString(w, imgBytes)
		case "/emby/precompressed":
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Encoding", "br")
			_, _ = io.WriteString(w, bigJSON)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer embySrv.Close()

	gw, err := NewEmbyGateway(embySrv.URL, "", http.NotFoundHandler(), nil)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Large JSON with Accept-Encoding: gzip -> compressed, Content-Length removed, Vary preserved.
	req := httptest.NewRequest(http.MethodGet, "/emby/Shows/104/Episodes", nil)
	req.Header.Set("Accept-Encoding", "gzip, deflate, br")
	rec := httptest.NewRecorder()
	gw.ServeHTTP(rec, req)
	if rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("expected gzip Content-Encoding, got %q", rec.Header().Get("Content-Encoding"))
	}
	if rec.Header().Get("Content-Length") != "" {
		t.Fatalf("expected Content-Length removed after gzip, got %q", rec.Header().Get("Content-Length"))
	}
	if !strings.Contains(strings.Join(rec.Header().Values("Vary"), ","), "Accept-Encoding") {
		t.Fatalf("expected Vary to include Accept-Encoding, got %v", rec.Header().Values("Vary"))
	}
	if rec.Body.Len() >= len(bigJSON)/2 {
		t.Fatalf("expected strong compression, got %d vs raw %d", rec.Body.Len(), len(bigJSON))
	}
	zr, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatalf("invalid gzip stream: %v", err)
	}
	decoded, err := io.ReadAll(zr)
	_ = zr.Close()
	if err != nil || string(decoded) != bigJSON {
		t.Fatalf("decoded mismatch: err=%v len=%d want=%d", err, len(decoded), len(bigJSON))
	}

	// 2. Small JSON below threshold -> uncompressed.
	sReq := httptest.NewRequest(http.MethodGet, "/emby/System/Info/Public", nil)
	sReq.Header.Set("Accept-Encoding", "gzip")
	sRec := httptest.NewRecorder()
	gw.ServeHTTP(sRec, sReq)
	if sRec.Header().Get("Content-Encoding") != "" {
		t.Fatalf("expected small JSON uncompressed, got %q", sRec.Header().Get("Content-Encoding"))
	}
	if sRec.Body.String() != `{"Id":"small"}` {
		t.Fatalf("unexpected small body: %q", sRec.Body.String())
	}

	// 3. JPEG image -> uncompressed.
	iReq := httptest.NewRequest(http.MethodGet, "/emby/Items/1/Images/Primary", nil)
	iReq.Header.Set("Accept-Encoding", "gzip")
	iRec := httptest.NewRecorder()
	gw.ServeHTTP(iRec, iReq)
	if iRec.Header().Get("Content-Encoding") != "" || iRec.Body.Len() != len(imgBytes) {
		t.Fatalf("expected image passed through uncompressed, enc=%q len=%d", iRec.Header().Get("Content-Encoding"), iRec.Body.Len())
	}

	// 4. Pre-compressed upstream response -> not double-compressed.
	pReq := httptest.NewRequest(http.MethodGet, "/emby/precompressed", nil)
	pReq.Header.Set("Accept-Encoding", "gzip")
	pRec := httptest.NewRecorder()
	gw.ServeHTTP(pRec, pReq)
	if pRec.Header().Get("Content-Encoding") != "br" || pRec.Body.String() != bigJSON {
		t.Fatalf("expected pre-compressed response untouched, enc=%q", pRec.Header().Get("Content-Encoding"))
	}

	// 5. Client without Accept-Encoding: gzip (or q=0) -> uncompressed.
	nReq := httptest.NewRequest(http.MethodGet, "/emby/Shows/104/Episodes", nil)
	nReq.Header.Set("Accept-Encoding", "gzip;q=0")
	nRec := httptest.NewRecorder()
	gw.ServeHTTP(nRec, nReq)
	if nRec.Header().Get("Content-Encoding") != "" || nRec.Body.String() != bigJSON {
		t.Fatalf("expected gzip;q=0 uncompressed, enc=%q", nRec.Header().Get("Content-Encoding"))
	}
}

func TestEmbyGatewayLogsUpstreamProxyError(t *testing.T) {
	// Point at a closed local server so ReverseProxy immediately fails with connection refused.
	dead := httptest.NewServer(http.NewServeMux())
	deadURL := dead.URL
	dead.Close()

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	gw, err := NewEmbyGateway(deadURL, "", http.NotFoundHandler(), logger)
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/emby/Items/1/Images/Primary?X-Emby-Token=secret-token", nil)
	rec := httptest.NewRecorder()
	gw.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadGateway {
		t.Fatalf("expected 502, got %d", rec.Code)
	}
	logged := logBuf.String()
	if !strings.Contains(logged, "Emby 上游代理失败") {
		t.Fatalf("expected upstream error log, got: %s", logged)
	}
	if strings.Contains(logged, "secret-token") {
		t.Fatalf("expected token redacted from log, got: %s", logged)
	}
}
