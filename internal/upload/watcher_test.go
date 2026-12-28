package upload

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ministrm/internal/config"
	"ministrm/internal/database"
	"ministrm/internal/lifecycle"
	"ministrm/internal/pan115"
)

func TestUploadProcessGeneratesSTRMAndDeduplicates(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	watchDir := filepath.Join(tmp, "watch")
	strmDir := filepath.Join(tmp, "media")
	subDir := filepath.Join(watchDir, "Movies")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	videoFile := filepath.Join(subDir, "Demo.mkv")
	if err := os.WriteFile(videoFile, []byte("fake-video-payload"), 0o644); err != nil {
		t.Fatal(err)
	}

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
		`INSERT INTO accounts(name, client_type, cookie_path, role, enabled, created_at, updated_at) VALUES('Main','web','UID=1_A_1','main',1,?,?)`,
		now, now,
	); err != nil {
		t.Fatal(err)
	}

	var initCount atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/files":
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "count": 0, "data": []any{}})
		case "/files/add":
			_ = r.ParseForm()
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "cid": "cid_" + r.FormValue("cname")})
		case "/4.0/initupload.php":
			initCount.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"status": 2, "fileid": "f_up_1", "pickcode": "pc_up_1"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfg := config.Config{
		STRMDir:              strmDir,
		STRMBaseURL:          "http://127.0.0.1:8090",
		UploadChunkSize:      1024 * 1024,
		UploadStableDuration: 50 * time.Millisecond,
	}
	lc := lifecycle.NewService(cfg, db)
	svc := NewService(cfg, db, lc, func(cookie string) *pan115.Client {
		return pan115.NewClient(cookie, pan115.WithEndpoints(pan115.Endpoints{WebAPI: srv.URL, UplbAPI: srv.URL}))
	}, nil)

	rule := config.WatchRule{
		LocalDir:     watchDir,
		RemotePath:   "/CloudMedia",
		GenerateSTRM: true,
		IncludeExts:  config.DefaultVideoExts,
	}
	res, err := svc.ProcessFile(ctx, rule, videoFile)
	if err != nil {
		t.Fatalf("ProcessFile: %v", err)
	}
	if !res.InstantHit || res.PickCode != "pc_up_1" {
		t.Fatalf("unexpected upload result: %+v", res)
	}
	expectedSTRM := filepath.Join(strmDir, "CloudMedia", "Movies", "Demo.strm")
	data, err := os.ReadFile(expectedSTRM)
	if err != nil {
		t.Fatalf("expected STRM at %s: %v", expectedSTRM, err)
	}
	wantURL := "http://127.0.0.1:8090/redirect/p/pc_up_1/Demo.mkv"
	if string(data) != wantURL {
		t.Fatalf("got %q want %q", string(data), wantURL)
	}

	// Second call with unchanged file must skip re-uploading.
	if _, err := svc.ProcessFile(ctx, rule, videoFile); err != nil {
		t.Fatalf("second ProcessFile: %v", err)
	}
	if initCount.Load() != 1 {
		t.Fatalf("expected upload init called once due to dedup, got %d", initCount.Load())
	}
}

func TestEnsureRemoteDirSerializesConcurrentWorkers(t *testing.T) {
	var mkdirCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/files":
			time.Sleep(20 * time.Millisecond)
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "count": 0, "data": []any{}})
		case "/files/add":
			_ = r.ParseForm()
			n := mkdirCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"cid":   "cid_" + r.FormValue("cname") + "_" + string(rune('0'+n)),
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	svc := NewService(config.Config{}, nil, nil, nil, nil)
	cli := pan115.NewClient("UID=1_A_1", pan115.WithEndpoints(pan115.Endpoints{WebAPI: srv.URL}))
	parts := []string{"qplay", "anime", "Season 1"}

	var wg sync.WaitGroup
	cids := make([]string, 4)
	errs := make([]error, 4)
	for i := range 4 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			cids[idx], errs[idx] = svc.ensureRemoteDir(context.Background(), cli, parts)
		}(i)
	}
	wg.Wait()

	for i := range 4 {
		if errs[i] != nil {
			t.Fatalf("worker %d failed: %v", i, errs[i])
		}
		if cids[i] != cids[0] {
			t.Fatalf("worker %d got different cid %q vs %q", i, cids[i], cids[0])
		}
	}
	if mkdirCalls.Load() != int32(len(parts)) {
		t.Fatalf("expected exactly %d mkdir calls, got %d", len(parts), mkdirCalls.Load())
	}
}
