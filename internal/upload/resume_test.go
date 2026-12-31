package upload

import (
	"context"
	"encoding/json"
	"errors"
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

func TestConcurrentProcessFileDeduplicatesInFlight(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	watchDir := filepath.Join(tmp, "watch")
	if err := os.MkdirAll(watchDir, 0o755); err != nil {
		t.Fatal(err)
	}
	localFile := filepath.Join(watchDir, "Movie.mkv")
	if err := os.WriteFile(localFile, []byte("movie-bytes"), 0o644); err != nil {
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

	entered := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/files":
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "count": 0, "data": []any{}})
		case "/4.0/initupload.php":
			close(entered)
			<-release
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": 2, "fileid": "f_dup_1", "pickcode": "pc_dup_1",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfg := config.Config{STRMDir: filepath.Join(tmp, "media"), UploadStableDuration: 20 * time.Millisecond}
	lc := lifecycle.NewService(cfg, db)
	svc := NewService(cfg, db, lc, func(c string) *pan115.Client {
		return pan115.NewClient(c, pan115.WithEndpoints(pan115.Endpoints{WebAPI: srv.URL, UplbAPI: srv.URL}))
	}, nil)
	rule := config.WatchRule{LocalDir: watchDir, RemotePath: "/", DeleteLocal: true, IncludeExts: config.DefaultVideoExts}

	firstDone := make(chan error, 1)
	go func() {
		_, err := svc.ProcessFile(ctx, rule, localFile)
		firstDone <- err
	}()
	<-entered

	_, err = svc.ProcessFile(ctx, rule, localFile)
	if !errors.Is(err, ErrAlreadyUploading) {
		close(release)
		t.Fatalf("expected ErrAlreadyUploading for concurrent call, got: %v", err)
	}
	close(release)
	if err := <-firstDone; err != nil {
		t.Fatalf("first upload failed: %v", err)
	}
	var state string
	if err := db.QueryRow(ctx, `SELECT state FROM upload_jobs WHERE local_path=?`, localFile).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != "completed" {
		t.Fatalf("expected completed state preserved, got %q", state)
	}
}

func TestCompleteMultipartFailureClearsStaleResumeState(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	watchDir := filepath.Join(tmp, "watch")
	if err := os.MkdirAll(watchDir, 0o755); err != nil {
		t.Fatal(err)
	}
	localFile := filepath.Join(watchDir, "Ep.mkv")
	if err := os.WriteFile(localFile, []byte("episode-data"), 0o644); err != nil {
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

	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/files":
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "count": 0, "data": []any{}})
		case r.URL.Path == "/4.0/initupload.php":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": 1, "bucket": "bkt", "object": "obj/Ep.mkv",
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
			w.Header().Set("Content-Type", "application/xml")
			_, _ = io.WriteString(w, `<InitiateMultipartUploadResult><UploadId>bad-complete-id</UploadId></InitiateMultipartUploadResult>`)
		case r.Method == http.MethodPut:
			_, _ = io.Copy(io.Discard, r.Body)
			w.Header().Set("ETag", `"etag-1"`)
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && r.URL.Query().Get("uploadId") == "bad-complete-id":
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `<Error><Code>AccessDenied</Code><Message>expired callback</Message></Error>`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	cfg := config.Config{STRMDir: filepath.Join(tmp, "media"), UploadChunkSize: 1024, UploadStableDuration: 20 * time.Millisecond}
	lc := lifecycle.NewService(cfg, db)
	svc := NewService(cfg, db, lc, func(c string) *pan115.Client {
		return pan115.NewClient(c, pan115.WithEndpoints(pan115.Endpoints{WebAPI: srv.URL, UplbAPI: srv.URL}))
	}, nil)
	rule := config.WatchRule{LocalDir: watchDir, RemotePath: "/", IncludeExts: config.DefaultVideoExts}

	if _, err := svc.ProcessFile(ctx, rule, localFile); err == nil {
		t.Fatal("expected complete multipart failure")
	}
	var savedUploadID string
	var savedParts int
	if err := db.QueryRow(ctx, `SELECT oss_upload_id FROM upload_jobs WHERE local_path=?`, localFile).Scan(&savedUploadID); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(ctx, `SELECT COUNT(*) FROM upload_parts`).Scan(&savedParts); err != nil {
		t.Fatal(err)
	}
	if savedUploadID != "" || savedParts != 0 {
		t.Fatalf("expected stale resume state cleared, got upload_id=%q parts=%d", savedUploadID, savedParts)
	}
}

func TestCompleteCallback10002ClearsStaleResumeState(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	watchDir := filepath.Join(tmp, "watch")
	if err := os.MkdirAll(watchDir, 0o755); err != nil {
		t.Fatal(err)
	}
	localFile := filepath.Join(watchDir, "Ep10002.mkv")
	if err := os.WriteFile(localFile, []byte("episode-10002-data"), 0o644); err != nil {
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

	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/files":
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "count": 0, "data": []any{}})
		case r.URL.Path == "/4.0/initupload.php":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": 1, "bucket": "bkt", "object": "obj/Ep10002.mkv",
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
			w.Header().Set("Content-Type", "application/xml")
			_, _ = io.WriteString(w, `<InitiateMultipartUploadResult><UploadId>cb-10002-id</UploadId></InitiateMultipartUploadResult>`)
		case r.Method == http.MethodPut:
			_, _ = io.Copy(io.Discard, r.Body)
			w.Header().Set("ETag", `"etag-1"`)
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && r.URL.Query().Get("uploadId") == "cb-10002-id":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state":   false,
				"code":    10002,
				"message": "校验文件失败，请重新上传。",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	cfg := config.Config{STRMDir: filepath.Join(tmp, "media"), UploadChunkSize: 1024, UploadStableDuration: 20 * time.Millisecond}
	lc := lifecycle.NewService(cfg, db)
	svc := NewService(cfg, db, lc, func(c string) *pan115.Client {
		return pan115.NewClient(c, pan115.WithEndpoints(pan115.Endpoints{WebAPI: srv.URL, UplbAPI: srv.URL}))
	}, nil)
	rule := config.WatchRule{LocalDir: watchDir, RemotePath: "/", IncludeExts: config.DefaultVideoExts}

	if _, err := svc.ProcessFile(ctx, rule, localFile); err == nil {
		t.Fatal("expected callback 10002 failure")
	}
	var savedUploadID string
	var savedParts int
	if err := db.QueryRow(ctx, `SELECT oss_upload_id FROM upload_jobs WHERE local_path=?`, localFile).Scan(&savedUploadID); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(ctx, `SELECT COUNT(*) FROM upload_parts`).Scan(&savedParts); err != nil {
		t.Fatal(err)
	}
	if savedUploadID != "" || savedParts != 0 {
		t.Fatalf("expected stale resume state cleared on 10002 callback error, got upload_id=%q parts=%d", savedUploadID, savedParts)
	}
}
