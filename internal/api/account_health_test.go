package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"ministrm/internal/config"
	"ministrm/internal/database"
	"ministrm/internal/pan115"
)

func TestAccountsHealthIndependentProbesAndCache(t *testing.T) {
	ctx := context.Background()
	db, err := database.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	now := database.UTCNow()
	if _, err := db.Exec(ctx, `
INSERT INTO accounts(name, client_type, cookie_path, role, temp_folder_path, enabled, auth_mode, app_id, access_token, refresh_token, token_expires_at, created_at, updated_at)
VALUES('Main','web','UID=1_A','main','/tmp',1,'cookie_first','100195','tok_bad','',?, ?, ?)`,
		time.Now().Add(time.Hour).Unix(), now, now,
	); err != nil {
		t.Fatal(err)
	}

	var cookieCalls, openCalls atomic.Int32
	cookieMode := "valid"
	mock115 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/files":
			cookieCalls.Add(1)
			switch cookieMode {
			case "valid":
				_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "count": 0, "data": []any{}})
			case "ratelimit":
				_ = json.NewEncoder(w).Encode(map[string]any{"state": false, "errno": 770004, "error": "rate limited"})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{"state": false, "errno": 99, "error": "请重新登录"})
			}
		case "/open/ufile/files":
			openCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"state": false, "errno": 40140119, "message": "token invalid"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mock115.Close()

	cfg := config.Config{RequestTimeout: 5 * time.Second, TempFolderPath: "/ministrm/临时"}
	srv, err := NewServer(cfg, db, nil, nil, nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv.SetPan115HTTPClient(mock115.Client())
	srv.SetPan115Endpoints(pan115.Endpoints{WebAPI: mock115.URL, ProAPI: mock115.URL, QRAPI: mock115.URL})

	fetch := func(path string) AccountHealthItem {
		t.Helper()
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status %d: %s", path, rec.Code, rec.Body.String())
		}
		var body struct {
			Items []AccountHealthItem `json:"items"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if len(body.Items) != 1 {
			t.Fatalf("expected 1 item, got %d", len(body.Items))
		}
		return body.Items[0]
	}

	first := fetch("/api/accounts/health")
	if first.CookieStatus != CredentialValid || first.OpenStatus != CredentialInvalid {
		t.Fatalf("unexpected first probe: %+v", first)
	}

	// Cached call should not hit mock upstream again.
	_ = fetch("/api/accounts/health")
	if cookieCalls.Load() != 1 || openCalls.Load() != 1 {
		t.Fatalf("expected cached result, got cookieCalls=%d openCalls=%d", cookieCalls.Load(), openCalls.Load())
	}

	// Rate limit should be reported as unknown, not invalid.
	cookieMode = "ratelimit"
	rl := fetch("/api/accounts/health?refresh=1")
	if rl.CookieStatus != CredentialUnknown {
		t.Fatalf("expected rate-limited cookie to be unknown, got %+v", rl)
	}

	// Explicit auth error marks cookie invalid.
	cookieMode = "expired"
	exp := fetch("/api/accounts/health?refresh=1")
	if exp.CookieStatus != CredentialInvalid {
		t.Fatalf("expected expired cookie to be invalid, got %+v", exp)
	}
}
