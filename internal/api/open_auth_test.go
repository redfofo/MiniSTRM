package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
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

func TestOpenAPIQRAuthEndpointsPersistAccount(t *testing.T) {
	ctx := context.Background()
	db, err := database.Open(filepath.Join(t.TempDir(), "ministrm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Initialize(ctx); err != nil {
		t.Fatal(err)
	}

	mockQR := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open/authDeviceCode":
			_ = r.ParseForm()
			if r.FormValue("client_id") != "999888777" {
				t.Errorf("wrong custom app_id: %q", r.FormValue("client_id"))
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true, "data": map[string]any{"uid": "u_open", "time": "1", "sign": "s"},
			})
		case "/get/status/":
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "data": map[string]any{"status": 2}})
		case "/open/deviceCodeToToken":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true, "data": map[string]any{"access_token": "at_1", "refresh_token": "rt_1", "expires_in": 7200},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockQR.Close()

	cfg := config.Config{RequestTimeout: 5 * time.Second, TempFolderPath: "/ministrm/临时"}
	lc := lifecycle.NewService(cfg, db)
	pb := playback.NewService(cfg, db, nil, nil)
	sy := syncsvc.NewService(cfg, db, lc, nil, nil)
	up := upload.NewService(cfg, db, lc, nil, nil)
	srv, err := NewServer(cfg, db, observability.NewLiveLogBuffer(50), nil, pb, sy, up, pan115.NewQRLoginManager(nil, ""))
	if err != nil {
		t.Fatal(err)
	}
	srv.SetOpenAuth(pan115.NewOpenAuthManager(mockQR.Client(), mockQR.URL))

	recStart := httptest.NewRecorder()
	srv.ServeHTTP(recStart, httptest.NewRequest(http.MethodPost, "/api/accounts/open/start", bytes.NewBufferString(`{"app_id":"999888777","role":"main"}`)))
	if recStart.Code != http.StatusOK {
		t.Fatalf("open/start failed: %d %s", recStart.Code, recStart.Body.String())
	}
	var startResp map[string]any
	_ = json.Unmarshal(recStart.Body.Bytes(), &startResp)
	token, _ := startResp["token"].(string)
	if token == "" {
		t.Fatalf("missing session token: %+v", startResp)
	}

	recPoll := httptest.NewRecorder()
	srv.ServeHTTP(recPoll, httptest.NewRequest(http.MethodGet, "/api/accounts/open/"+token+"/poll", nil))
	if recPoll.Code != http.StatusOK {
		t.Fatalf("open/poll failed: %d %s", recPoll.Code, recPoll.Body.String())
	}

	var authMode, appID, accessTok, refreshTok string
	if err := db.QueryRow(ctx, `SELECT auth_mode, app_id, access_token, refresh_token FROM accounts WHERE role='main'`).Scan(&authMode, &appID, &accessTok, &refreshTok); err != nil {
		t.Fatalf("account not persisted: %v", err)
	}
	if authMode != "open" || appID != "999888777" || accessTok != "at_1" || refreshTok != "rt_1" {
		t.Fatalf("unexpected persisted open account: mode=%q appID=%q access=%q refresh=%q", authMode, appID, accessTok, refreshTok)
	}
}
