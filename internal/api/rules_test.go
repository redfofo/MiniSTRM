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
	if recRun.Code != http.StatusOK {
		t.Fatalf("run strm rule failed: %d %s", recRun.Code, recRun.Body.String())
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
