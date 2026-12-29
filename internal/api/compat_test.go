package api

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ministrm/internal/config"
	"ministrm/internal/database"
	"ministrm/internal/lifecycle"
	"ministrm/internal/observability"
	"ministrm/internal/pan115"
	"ministrm/internal/playback"
	syncsvc "ministrm/internal/sync"
	"ministrm/internal/upload"
)

func TestFrontendStaticBootstrapAndDiagnosticZip(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	staticDir := filepath.Join(tmp, "static")
	assetsDir := filepath.Join(staticDir, "react-app", "assets")
	if err := os.MkdirAll(assetsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(staticDir, "react-app", "index.html"), []byte("<html>MiniSTRM-SPA</html>"), 0o644)
	_ = os.WriteFile(filepath.Join(assetsDir, "main.js"), []byte("console.log('ok')"), 0o644)
	_ = os.WriteFile(filepath.Join(staticDir, "service-worker.js"), []byte("// sw"), 0o644)

	db, err := database.Open(filepath.Join(tmp, "ministrm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Initialize(ctx); err != nil {
		t.Fatal(err)
	}

	logBuf := observability.NewLiveLogBuffer(50)
	logBuf.Append("INFO", "ministrm.test", "UID=999_secret; hello")

	cfg := config.Config{RequestTimeout: 5 * time.Second, StaticDir: staticDir}
	lc := lifecycle.NewService(cfg, db)
	pb := playback.NewService(cfg, db, nil, nil)
	sy := syncsvc.NewService(cfg, db, lc, nil, nil)
	up := upload.NewService(cfg, db, lc, nil, nil)
	srv, err := NewServer(cfg, db, logBuf, nil, pb, sy, up, pan115.NewQRLoginManager(nil, ""))
	if err != nil {
		t.Fatal(err)
	}
	srv.SetStaticDir(staticDir)

	// SPA route fallback
	recSPA := httptest.NewRecorder()
	srv.ServeHTTP(recSPA, httptest.NewRequest(http.MethodGet, "/settings/accounts", nil))
	if recSPA.Code != http.StatusOK || !strings.Contains(recSPA.Body.String(), "MiniSTRM-SPA") {
		t.Fatalf("unexpected SPA response: %d %s", recSPA.Code, recSPA.Body.String())
	}

	// Immutable hashed asset + traversal blocked
	recAsset := httptest.NewRecorder()
	srv.ServeHTTP(recAsset, httptest.NewRequest(http.MethodGet, "/app-assets/main.js", nil))
	if recAsset.Code != http.StatusOK || !strings.Contains(recAsset.Header().Get("Cache-Control"), "immutable") {
		t.Fatalf("unexpected asset response: %d cc=%q", recAsset.Code, recAsset.Header().Get("Cache-Control"))
	}
	recTrav := httptest.NewRecorder()
	srv.ServeHTTP(recTrav, httptest.NewRequest(http.MethodGet, "/app-assets/../../service-worker.js", nil))
	if recTrav.Code != http.StatusNotFound && recTrav.Code != http.StatusMovedPermanently {
		t.Fatalf("expected 404 or 301 redirect on traversal, got %d", recTrav.Code)
	}
	recEncTrav := httptest.NewRecorder()
	srv.ServeHTTP(recEncTrav, httptest.NewRequest(http.MethodGet, "/app-assets/%2e%2e/%2e%2e/service-worker.js", nil))
	if recEncTrav.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on encoded traversal, got %d", recEncTrav.Code)
	}

	// /health (Python contract)
	recH := httptest.NewRecorder()
	srv.ServeHTTP(recH, httptest.NewRequest(http.MethodGet, "/health", nil))
	if recH.Code != http.StatusOK || !strings.Contains(recH.Body.String(), `"status":"ok"`) {
		t.Fatalf("unexpected /health response: %d %s", recH.Code, recH.Body.String())
	}

	// /api/bootstrap (returns saved emby_webhook_secret to admin for full webhook URL)
	if _, err := db.Exec(ctx, `INSERT INTO app_settings(key, value, updated_at) VALUES('emby_webhook_secret','wh+secret=1',?)`, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	recB := httptest.NewRecorder()
	srv.ServeHTTP(recB, httptest.NewRequest(http.MethodGet, "/api/bootstrap", nil))
	var boot map[string]any
	if err := json.Unmarshal(recB.Body.Bytes(), &boot); err != nil || boot["version"] != "0.1.3" {
		t.Fatalf("unexpected bootstrap payload: %d %s", recB.Code, recB.Body.String())
	}
	settingsMap, _ := boot["settings"].(map[string]any)
	secretsMap, _ := boot["configured_secrets"].(map[string]any)
	if settingsMap["emby_webhook_secret"] != "wh+secret=1" || secretsMap["emby_webhook_secret"] != true {
		t.Fatalf("expected emby_webhook_secret in bootstrap payload, got settings=%v secrets=%v", settingsMap["emby_webhook_secret"], secretsMap["emby_webhook_secret"])
	}

	// /api/logs/download returns valid ZIP with redacted logs
	recZ := httptest.NewRecorder()
	srv.ServeHTTP(recZ, httptest.NewRequest(http.MethodGet, "/api/logs/download", nil))
	if recZ.Code != http.StatusOK || recZ.Header().Get("Content-Type") != "application/zip" {
		t.Fatalf("unexpected zip response: %d ct=%q", recZ.Code, recZ.Header().Get("Content-Type"))
	}
	zr, err := zip.NewReader(bytes.NewReader(recZ.Body.Bytes()), int64(recZ.Body.Len()))
	if err != nil {
		t.Fatalf("invalid diagnostic zip: %v", err)
	}
	var foundLog bool
	for _, f := range zr.File {
		if f.Name == "live-logs.jsonl" {
			rc, _ := f.Open()
			data, _ := io.ReadAll(rc)
			_ = rc.Close()
			if strings.Contains(string(data), "999_secret") {
				t.Fatalf("unredacted secret in zip logs: %s", string(data))
			}
			foundLog = true
		}
	}
	if !foundLog {
		t.Fatal("missing live-logs.jsonl inside diagnostic zip")
	}
}
