package upload

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"ministrm/internal/config"
	"ministrm/internal/database"
	"ministrm/internal/lifecycle"
	"ministrm/internal/pan115"
)

func TestResumableMultipartSkipsCompletedParts(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	watchDir := filepath.Join(tmp, "watch")
	if err := os.MkdirAll(watchDir, 0o755); err != nil {
		t.Fatal(err)
	}
	payload := make([]byte, 40)
	for i := range payload {
		payload[i] = byte('A' + (i % 26))
	}
	localFile := filepath.Join(watchDir, "Big.mkv")
	if err := os.WriteFile(localFile, payload, 0o644); err != nil {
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
	_, _ = db.Exec(ctx,
		`INSERT INTO accounts(name, client_type, cookie_path, role, enabled, created_at, updated_at) VALUES('Main','web','UID=1_A_1','main',1,?,?)`,
		now, now,
	)

	var mu sync.Mutex
	putCounts := map[string]int{}
	initCount := 0
	failPart2 := true

	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/files":
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "count": 0, "data": []any{}})
		case r.URL.Path == "/4.0/initupload.php":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": 1, "bucket": "bkt", "object": "obj/Big.mkv",
			})
		case r.URL.Path == "/3.0/getuploadinfo.php":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"endpoint": srvURL + "/oss", "gettokenurl": srvURL + "/3.0/gettoken.php",
			})
		case r.URL.Path == "/3.0/gettoken.php":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"AccessKeyId": "ak", "AccessKeySecret": "sk", "SecurityToken": "st",
			})
		case r.Method == http.MethodPost && r.URL.Query().Has("uploads"):
			mu.Lock()
			initCount++
			mu.Unlock()
			w.Header().Set("Content-Type", "application/xml")
			_, _ = io.WriteString(w, `<InitiateMultipartUploadResult><UploadId>resume-id-1</UploadId></InitiateMultipartUploadResult>`)
		case r.Method == http.MethodPut:
			pn := r.URL.Query().Get("partNumber")
			_, _ = io.Copy(io.Discard, r.Body)
			mu.Lock()
			putCounts[pn]++
			shouldFail := failPart2 && pn == "2"
			mu.Unlock()
			if shouldFail {
				w.WriteHeader(http.StatusBadRequest) // non-retryable 4xx forces fast failure for resume test
				return
			}
			w.Header().Set("ETag", `"etag-`+pn+`"`)
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && r.URL.Query().Get("uploadId") == "resume-id-1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true, "data": map[string]any{"file_id": "f_resumed", "pick_code": "pc_resumed"},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	cfg := config.Config{
		STRMDir:              filepath.Join(tmp, "media"),
		UploadChunkSize:      16,
		UploadStableDuration: 20 * time.Millisecond,
	}
	lc := lifecycle.NewService(cfg, db)
	svc := NewService(cfg, db, lc, func(c string) *pan115.Client {
		return pan115.NewClient(c, pan115.WithEndpoints(pan115.Endpoints{WebAPI: srv.URL, UplbAPI: srv.URL}))
	}, nil)
	rule := config.WatchRule{LocalDir: watchDir, RemotePath: "/", IncludeExts: config.DefaultVideoExts}

	// Attempt 1: part 1 succeeds & persists; part 2 fails.
	if _, err := svc.ProcessFile(ctx, rule, localFile); err == nil {
		t.Fatal("expected attempt 1 to fail on part 2")
	}
	var savedParts int
	if err := db.QueryRow(ctx, `SELECT COUNT(*) FROM upload_parts`).Scan(&savedParts); err != nil || savedParts != 1 {
		t.Fatalf("expected 1 persisted part after partial failure, got %d err=%v", savedParts, err)
	}

	// Attempt 2: resumes with existing uploadId and skips part 1!
	mu.Lock()
	failPart2 = false
	mu.Unlock()
	res, err := svc.ProcessFile(ctx, rule, localFile)
	if err != nil {
		t.Fatalf("attempt 2 resume failed: %v", err)
	}
	if res.FileID != "f_resumed" {
		t.Fatalf("unexpected resumed result: %+v", res)
	}
	mu.Lock()
	defer mu.Unlock()
	if initCount != 1 {
		t.Fatalf("expected OSS multipart initiated only once, got %d", initCount)
	}
	if putCounts["1"] != 1 {
		t.Fatalf("expected part 1 uploaded only once (resumed), got %d", putCounts["1"])
	}
	if putCounts["2"] != 2 || putCounts["3"] != 1 {
		t.Fatalf("unexpected part upload counts: %+v", putCounts)
	}
	if err := db.QueryRow(ctx, `SELECT COUNT(*) FROM upload_parts`).Scan(&savedParts); err != nil || savedParts != 0 {
		t.Fatalf("expected upload_parts cleared after completion, got %d err=%v", savedParts, err)
	}
}
