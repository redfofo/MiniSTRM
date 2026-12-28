package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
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

func TestCookieQRPersistClaimAndStrategyUpdate(t *testing.T) {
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
		case "/api/1.0/web/1.0/token/":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true, "data": map[string]any{"uid": "u_cookie", "time": "1", "sign": "s"},
			})
		case "/get/status/":
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "data": map[string]any{"status": 2}})
		case "/app/1.0/web/1.0/login/qrcode/":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true, "data": map[string]any{"cookie": map[string]any{"UID": "12345_A1_1", "CID": "cid_x"}},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockQR.Close()

	qrMgr := pan115.NewQRLoginManager(mockQR.Client(), mockQR.URL)
	qrMgr.SetLoginBaseURL(mockQR.URL)

	cfg := config.Config{RequestTimeout: 5 * time.Second, TempFolderPath: "/ministrm/临时"}
	lc := lifecycle.NewService(cfg, db)
	pb := playback.NewService(cfg, db, nil, nil)
	sy := syncsvc.NewService(cfg, db, lc, nil, nil)
	up := upload.NewService(cfg, db, lc, nil, nil)
	srv, err := NewServer(cfg, db, observability.NewLiveLogBuffer(50), nil, pb, sy, up, qrMgr)
	if err != nil {
		t.Fatal(err)
	}

	// Start Cookie QR login for main account.
	recStart := httptest.NewRecorder()
	srv.ServeHTTP(recStart, httptest.NewRequest(http.MethodPost, "/api/accounts/qr/start", bytes.NewBufferString(`{"app":"web","role":"main","account_name":"主号"}`)))
	if recStart.Code != http.StatusOK {
		t.Fatalf("qr/start failed: %d %s", recStart.Code, recStart.Body.String())
	}
	var startResp map[string]any
	_ = json.Unmarshal(recStart.Body.Bytes(), &startResp)
	token, _ := startResp["token"].(string)

	// Poll persists cookie account and claims the session.
	recPoll := httptest.NewRecorder()
	srv.ServeHTTP(recPoll, httptest.NewRequest(http.MethodGet, "/api/accounts/qr/"+token+"/poll", nil))
	if recPoll.Code != http.StatusOK {
		t.Fatalf("qr/poll failed: %d %s", recPoll.Code, recPoll.Body.String())
	}
	var pollResp map[string]any
	_ = json.Unmarshal(recPoll.Body.Bytes(), &pollResp)
	if pollResp["status"] != "claimed" || pollResp["authorized"] != true {
		t.Fatalf("unexpected poll resp: %+v", pollResp)
	}
	accountID := int64(pollResp["account_id"].(float64))

	// Subsequent poll is idempotent (no duplicate insert).
	recPoll2 := httptest.NewRecorder()
	srv.ServeHTTP(recPoll2, httptest.NewRequest(http.MethodGet, "/api/accounts/qr/"+token+"/poll", nil))
	var count int
	if err := db.QueryRow(ctx, `SELECT COUNT(*) FROM accounts`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("expected 1 account row after repeat poll, got %d err=%v", count, err)
	}

	// Updating strategy to open fails when no Open API tokens exist.
	recBad := httptest.NewRecorder()
	srv.ServeHTTP(recBad, httptest.NewRequest(http.MethodPut, fmt.Sprintf("/api/accounts/%d/strategy", accountID), bytes.NewBufferString(`{"auth_mode":"open"}`)))
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when switching to open without tokens, got %d %s", recBad.Code, recBad.Body.String())
	}

	// Adding Open API tokens enables open_first / cookie_first strategies.
	if _, err := db.Exec(ctx, `UPDATE accounts SET app_id='999', access_token='at_1', refresh_token='rt_1' WHERE id=?`, accountID); err != nil {
		t.Fatal(err)
	}
	recOK := httptest.NewRecorder()
	srv.ServeHTTP(recOK, httptest.NewRequest(http.MethodPut, fmt.Sprintf("/api/accounts/%d/strategy", accountID), bytes.NewBufferString(`{"auth_mode":"open_first"}`)))
	if recOK.Code != http.StatusOK {
		t.Fatalf("expected 200 setting open_first, got %d %s", recOK.Code, recOK.Body.String())
	}
	var savedMode string
	if err := db.QueryRow(ctx, `SELECT auth_mode FROM accounts WHERE id=?`, accountID).Scan(&savedMode); err != nil || savedMode != "open_first" {
		t.Fatalf("expected saved auth_mode=open_first, got %q err=%v", savedMode, err)
	}

	// Re-scanning Cookie QR on main preserves both Open API tokens and explicit open_first strategy.
	recStart2 := httptest.NewRecorder()
	srv.ServeHTTP(recStart2, httptest.NewRequest(http.MethodPost, "/api/accounts/qr/start", bytes.NewBufferString(`{"app":"web","role":"main"}`)))
	var startResp2 map[string]any
	_ = json.Unmarshal(recStart2.Body.Bytes(), &startResp2)
	token2, _ := startResp2["token"].(string)
	recPoll3 := httptest.NewRecorder()
	srv.ServeHTTP(recPoll3, httptest.NewRequest(http.MethodGet, "/api/accounts/qr/"+token2+"/poll", nil))
	if recPoll3.Code != http.StatusOK {
		t.Fatalf("second qr/poll failed: %d %s", recPoll3.Code, recPoll3.Body.String())
	}
	var tokAfter, modeAfter string
	if err := db.QueryRow(ctx, `SELECT access_token, auth_mode FROM accounts WHERE id=?`, accountID).Scan(&tokAfter, &modeAfter); err != nil {
		t.Fatal(err)
	}
	if tokAfter != "at_1" || modeAfter != "open_first" {
		t.Fatalf("expected open token & strategy preserved, got tok=%q mode=%q", tokAfter, modeAfter)
	}
}
