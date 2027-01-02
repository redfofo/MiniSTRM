package httpmw

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestAccessLogOnlySlowOrErrors(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	h := AccessLog(logger, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/fast":
			w.WriteHeader(http.StatusOK)
		case "/bad":
			w.WriteHeader(http.StatusNotFound)
		case "/slow":
			time.Sleep(160 * time.Millisecond)
			w.WriteHeader(http.StatusOK)
		}
	}))

	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/fast", nil))
	if buf.Len() != 0 {
		t.Fatalf("expected fast 200 not logged, got %q", buf.String())
	}

	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/bad", nil))
	if !strings.Contains(buf.String(), "/bad") || !strings.Contains(buf.String(), "status=404") {
		t.Fatalf("expected 404 logged, got %q", buf.String())
	}

	buf.Reset()
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/slow", nil))
	if !strings.Contains(buf.String(), "/slow") {
		t.Fatalf("expected slow request logged, got %q", buf.String())
	}

	buf.Reset()
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/bad?secret=WEBHOOK_TOP_SECRET", nil))
	if strings.Contains(buf.String(), "WEBHOOK_TOP_SECRET") || strings.Contains(buf.String(), "secret=") {
		t.Fatalf("expected webhook secret omitted from access log, got %q", buf.String())
	}
}
