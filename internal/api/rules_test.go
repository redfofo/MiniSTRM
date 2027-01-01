package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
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
	"ministrm/internal/notify"
	"ministrm/internal/observability"
	"ministrm/internal/pan115"
	"ministrm/internal/playback"
	syncsvc "ministrm/internal/sync"
	"ministrm/internal/upload"
)

func TestUploadSTRMRulesAndFolderPickers(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	db, err := database.Open(filepath.Join(tmp, "ministrm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	now := database.UTCNow()
	if _, err := db.Exec(ctx,
		`INSERT INTO accounts(name, client_type, cookie_path, role, temp_folder_path, enabled, auth_mode, created_at, updated_at) VALUES('Main','web','UID=1_A','main','/tmp',1,'cookie',?,?)`,
		now, now,
	); err != nil {
		t.Fatal(err)
	}

	mock115 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/files":
			cid := r.URL.Query().Get("cid")
			if cid == "0" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"state": true, "count": 1,
					"data": []any{map[string]any{"cid": "100", "pid": "0", "n": "Movies"}},
				})
				return
			}
			if cid == "100" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"state": true, "count": 1,
					"data": []any{map[string]any{"fid": "f1", "pid": "100", "n": "Dune.mkv", "pc": "pc_dune", "s": 2048, "sha": "ABC"}},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "count": 0, "data": []any{}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mock115.Close()

	watchDir := filepath.Join(tmp, "watch")
	strmDir := filepath.Join(tmp, "strm_out")
	_ = os.MkdirAll(filepath.Join(watchDir, "sub"), 0o755)
	_ = os.MkdirAll(strmDir, 0o755)

	cfg := config.Config{
		Port:           3005,
		PublicURL:      "http://127.0.0.1:3005",
		STRMBaseURL:    "http://127.0.0.1:3005",
		STRMDir:        strmDir,
		RequestTimeout: 5 * time.Second,
	}
	factory := func(ref string) *pan115.Client {
		return pan115.NewClient("UID=1_A", pan115.WithEndpoints(pan115.Endpoints{WebAPI: mock115.URL, ProAPI: mock115.URL}))
	}
	lc := lifecycle.NewService(cfg, db)
	pb := playback.NewService(cfg, db, factory, nil)
	sy := syncsvc.NewService(cfg, db, lc, factory, nil)
	up := upload.NewService(cfg, db, lc, factory, nil)
	srv, err := NewServer(cfg, db, observability.NewLiveLogBuffer(50), nil, pb, sy, up, pan115.NewQRLoginManager(nil, ""))
	if err != nil {
		t.Fatal(err)
	}
	srv.SetLifecycle(lc)
	srv.SetClientFactory(factory)

	// 1. Cloud folder picker returns Movies folder.
	recCloud := httptest.NewRecorder()
	srv.ServeHTTP(recCloud, httptest.NewRequest(http.MethodGet, "/api/cloud/folders?cid=0", nil))
	if recCloud.Code != http.StatusOK || !strings.Contains(recCloud.Body.String(), `"Movies"`) {
		t.Fatalf("cloud folders failed: %d %s", recCloud.Code, recCloud.Body.String())
	}

	// 2. Local folder picker lists child directories.
	recLocal := httptest.NewRecorder()
	srv.ServeHTTP(recLocal, httptest.NewRequest(http.MethodGet, "/api/local/folders?path="+watchDir, nil))
	if recLocal.Code != http.StatusOK || !strings.Contains(recLocal.Body.String(), `"sub"`) {
		t.Fatalf("local folders failed: %d %s", recLocal.Code, recLocal.Body.String())
	}

	// 3. Create upload rule.
	recUp := httptest.NewRecorder()
	srv.ServeHTTP(recUp, httptest.NewRequest(http.MethodPost, "/api/upload/rules", bytes.NewBufferString(
		fmt.Sprintf(`{"name":"MoviesUp","local_dir":%q,"remote_path":"/Movies","generate_strm":true}`, watchDir),
	)))
	if recUp.Code != http.StatusCreated {
		t.Fatalf("create upload rule failed: %d %s", recUp.Code, recUp.Body.String())
	}

	// 4. Update STRM settings to point to :3005 custom URL.
	recSet := httptest.NewRecorder()
	srv.ServeHTTP(recSet, httptest.NewRequest(http.MethodPut, "/api/settings", bytes.NewBufferString(
		fmt.Sprintf(`{"values":{"strm_base_url":"http://192.168.1.10:3005","strm_dir":%q,"strm_content_encoded":false}}`, strmDir),
	)))
	if recSet.Code != http.StatusOK {
		t.Fatalf("save settings failed: %d %s", recSet.Code, recSet.Body.String())
	}

	// 5. Create & run STRM rule (cloud /Movies cid=100 -> local strmDir).
	customOut := filepath.Join(tmp, "movies_strm")
	recSTRM := httptest.NewRecorder()
	srv.ServeHTTP(recSTRM, httptest.NewRequest(http.MethodPost, "/api/strm/rules", bytes.NewBufferString(
		fmt.Sprintf(`{"name":"MoviesSTRM","remote_path":"/Movies","remote_folder_id":"100","local_dir":%q,"overwrite_policy":"overwrite"}`, customOut),
	)))
	if recSTRM.Code != http.StatusCreated {
		t.Fatalf("create strm rule failed: %d %s", recSTRM.Code, recSTRM.Body.String())
	}
	var strmResp map[string]any
	_ = json.Unmarshal(recSTRM.Body.Bytes(), &strmResp)
	ruleID := int64(strmResp["id"].(float64))

	recRun := httptest.NewRecorder()
	srv.ServeHTTP(recRun, httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/strm/rules/%d/run", ruleID), nil))
	if recRun.Code != http.StatusAccepted {
		t.Fatalf("run strm rule failed: %d %s", recRun.Code, recRun.Body.String())
	}
	var runResp struct {
		RunID string `json:"run_id"`
	}
	if err := json.Unmarshal(recRun.Body.Bytes(), &runResp); err != nil || runResp.RunID == "" {
		t.Fatalf("expected run_id in 202 response: %s", recRun.Body.String())
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var status string
		if err := db.QueryRow(ctx, `SELECT status FROM sync_runs WHERE id=?`, runResp.RunID).Scan(&status); err == nil && status != "running" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	outFile := filepath.Join(customOut, "Dune.strm")
	data, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatalf("expected STRM at %s: %v", outFile, err)
	}
	want := "http://192.168.1.10:3005/redirect/p/pc_dune/Dune.mkv"
	if string(data) != want {
		t.Fatalf("STRM mismatch:\n got: %s\nwant: %s", string(data), want)
	}
}

func TestTelegramSettingsAndTestEndpoint(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	db, err := database.Open(filepath.Join(tmp, "ministrm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Initialize(ctx); err != nil {
		t.Fatal(err)
	}

	var gotPath, gotParseMode, gotChatID, gotText string
	tgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		gotParseMode, _ = payload["parse_mode"].(string)
		gotChatID, _ = payload["chat_id"].(string)
		if rm, ok := payload["rich_message"].(map[string]any); ok {
			gotText, _ = rm["html"].(string)
		} else {
			gotText, _ = payload["text"].(string)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	}))
	defer tgSrv.Close()

	cfg := config.Config{Port: 3005, PublicURL: "http://127.0.0.1:3005", RequestTimeout: 5 * time.Second}
	lc := lifecycle.NewService(cfg, db)
	pb := playback.NewService(cfg, db, nil, nil)
	sy := syncsvc.NewService(cfg, db, lc, nil, nil)
	up := upload.NewService(cfg, db, lc, nil, nil)
	notifier := notify.New(notify.Config{}, tgSrv.Client(), nil)
	srv, err := NewServer(cfg, db, observability.NewLiveLogBuffer(50), nil, pb, sy, up, pan115.NewQRLoginManager(nil, ""))
	if err != nil {
		t.Fatal(err)
	}
	srv.SetLifecycle(lc)
	srv.SetNotifier(notifier)

	// Save settings with Telegram config.
	payload := fmt.Sprintf(`{"values":{"telegram_enabled":true,"telegram_bot_token":"123:ABC","telegram_chat_id":"-100555","telegram_thread_id":7,"telegram_api_base_url":%q,"telegram_batch_seconds":20,"telegram_silent":true}}`, tgSrv.URL)
	recSave := httptest.NewRecorder()
	srv.ServeHTTP(recSave, httptest.NewRequest(http.MethodPut, "/api/settings", bytes.NewBufferString(payload)))
	if recSave.Code != http.StatusOK {
		t.Fatalf("save telegram settings failed: %d %s", recSave.Code, recSave.Body.String())
	}
	if !notifier.Enabled() {
		t.Fatal("expected notifier to be hot-reloaded as enabled")
	}

	// Bootstrap must report configured_secrets without leaking raw token.
	recBoot := httptest.NewRecorder()
	srv.ServeHTTP(recBoot, httptest.NewRequest(http.MethodGet, "/api/bootstrap", nil))
	if recBoot.Code != http.StatusOK {
		t.Fatalf("bootstrap failed: %d %s", recBoot.Code, recBoot.Body.String())
	}
	if strings.Contains(recBoot.Body.String(), "123:ABC") {
		t.Fatalf("bootstrap leaked telegram_bot_token: %s", recBoot.Body.String())
	}
	var boot map[string]any
	_ = json.Unmarshal(recBoot.Body.Bytes(), &boot)
	secrets, _ := boot["configured_secrets"].(map[string]any)
	if secrets["telegram_bot_token"] != true {
		t.Fatalf("expected configured_secrets.telegram_bot_token=true, got %v", secrets)
	}

	// Test endpoint falls back to saved bot token when omitted.
	recTest := httptest.NewRecorder()
	srv.ServeHTTP(recTest, httptest.NewRequest(http.MethodPost, "/api/notify/telegram/test", bytes.NewBufferString(`{"chat_id":"-100555"}`)))
	if recTest.Code != http.StatusOK {
		t.Fatalf("test endpoint failed: %d %s", recTest.Code, recTest.Body.String())
	}
	if gotPath != "/bot123:ABC/sendRichMessage" || gotChatID != "-100555" {
		t.Fatalf("unexpected telegram call: path=%q mode=%q chat=%q", gotPath, gotParseMode, gotChatID)
	}
	if !strings.Contains(gotText, "<table bordered striped compact>") || !strings.Contains(gotText, "Demo Show") {
		t.Fatalf("expected rich table HTML test text, got:\n%s", gotText)
	}
}

func TestSaveSettingsHotReloadsSyncSchedule(t *testing.T) {
	ctx := context.Background()
	db, err := database.Open(filepath.Join(t.TempDir(), "ministrm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{Port: 3005, PublicURL: "http://127.0.0.1:3005", SyncEnabled: false, SyncInterval: 60 * time.Second, RequestTimeout: 5 * time.Second}
	lc := lifecycle.NewService(cfg, db)
	pb := playback.NewService(cfg, db, nil, nil)
	sy := syncsvc.NewService(cfg, db, lc, nil, nil)
	up := upload.NewService(cfg, db, lc, nil, nil)
	srv, err := NewServer(cfg, db, observability.NewLiveLogBuffer(50), nil, pb, sy, up, pan115.NewQRLoginManager(nil, ""))
	if err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/settings", bytes.NewBufferString(`{"values":{"sync_enabled":true,"sync_interval_seconds":15}}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("save settings failed: %d %s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp["sync_enabled"] != true || resp["sync_interval_seconds"] != float64(15) {
		t.Fatalf("unexpected sync settings response: %v", resp)
	}
	if !srv.cfg.SyncEnabled || srv.cfg.SyncInterval != 15*time.Second {
		t.Fatalf("expected runtime cfg updated, got enabled=%v interval=%v", srv.cfg.SyncEnabled, srv.cfg.SyncInterval)
	}
}
