package upload

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"ministrm/internal/config"
	"ministrm/internal/pan115"
)

func TestAuditFixesUploadSafety(t *testing.T) {
	ctx, db, lc, watchDir, strmDir, cfg := setupDelayTestEnv(t)

	// 1. FindRuleForJob must NOT fall back to a rule whose LocalDir doesn't contain localPath.
	svc := NewService(cfg, db, lc, nil, nil)
	svc.rules = []config.WatchRule{
		{ID: 1, Name: "NewDir", LocalDir: filepath.Join(watchDir, "SubA"), TargetType: "115", RemotePath: "/CloudMedia", Enabled: true},
	}
	if _, ok := svc.FindRuleForJob(filepath.Join(watchDir, "SubB", "x.mkv"), "/CloudMedia", "115"); ok {
		t.Fatal("expected FindRuleForJob to reject job outside rule LocalDir")
	}

	// 2. recoverStuckUploading auto-recovers delayed and normal 115 uploading jobs to pending,
	// while crash-looping 115 jobs and CD2 jobs fall back to failed.
	now := time.Now().UTC().Format(time.RFC3339)
	if _, err := db.Exec(ctx, `
INSERT INTO upload_jobs(account_id, target_type, local_path, remote_root, remote_path, size, mtime, state, attempt, rapid_checks, delay_max_checks, oss_upload_id, oss_bucket, oss_object, created_at, updated_at)
VALUES(1,'115','/w/delayed.mkv','/CloudMedia','/CloudMedia/delayed.mkv',100,1,'uploading',1,1,3,'','','',?,?),
      (1,'115','/w/normal.mkv','/CloudMedia','/CloudMedia/normal.mkv',100,1,'uploading',1,0,0,'up1','bkt','obj',?,?),
      (1,'115','/w/exhausted.mkv','/CloudMedia','/CloudMedia/exhausted.mkv',100,1,'uploading',4,4,4,'up2','bkt','obj2',?,?),
      (1,'115','/w/crashloop.mkv','/CloudMedia','/CloudMedia/crashloop.mkv',100,1,'uploading',5,0,0,'','','',?,?),
      (0,'cd2','/w/cd2.mkv','/CD2','/CD2/cd2.mkv',100,1,'uploading',1,0,0,'','','',?,?)`,
		now, now, now, now, now, now, now, now, now, now,
	); err != nil {
		t.Fatal(err)
	}
	svc.recoverStuckUploading(ctx)
	var sDelayed, sNormal, sExhausted, sCrashLoop, sCD2 string
	var nextDelayed, nextNormal, nextExhausted, uploadIDNormal string
	_ = db.QueryRow(ctx, `SELECT state, next_check_at FROM upload_jobs WHERE local_path='/w/delayed.mkv'`).Scan(&sDelayed, &nextDelayed)
	_ = db.QueryRow(ctx, `SELECT state, next_check_at, oss_upload_id FROM upload_jobs WHERE local_path='/w/normal.mkv'`).Scan(&sNormal, &nextNormal, &uploadIDNormal)
	_ = db.QueryRow(ctx, `SELECT state, next_check_at FROM upload_jobs WHERE local_path='/w/exhausted.mkv'`).Scan(&sExhausted, &nextExhausted)
	_ = db.QueryRow(ctx, `SELECT state FROM upload_jobs WHERE local_path='/w/crashloop.mkv'`).Scan(&sCrashLoop)
	_ = db.QueryRow(ctx, `SELECT state FROM upload_jobs WHERE local_path='/w/cd2.mkv'`).Scan(&sCD2)
	if sDelayed != "pending" || nextDelayed == "" {
		t.Fatalf("expected delayed uploading job recovered to pending with next_check_at, got state=%q next=%q", sDelayed, nextDelayed)
	}
	if sNormal != "pending" || nextNormal == "" || uploadIDNormal != "up1" {
		t.Fatalf("expected normal 115 uploading job recovered to pending preserving oss_upload_id, got state=%q next=%q upload_id=%q", sNormal, nextNormal, uploadIDNormal)
	}
	if sExhausted != "pending" || nextExhausted == "" {
		t.Fatalf("expected exhausted delayed 115 uploading job recovered to pending, got state=%q next=%q", sExhausted, nextExhausted)
	}
	if sCrashLoop != "failed" {
		t.Fatalf("expected crash-looping 115 job recovered to failed, got %q", sCrashLoop)
	}
	if sCD2 != "failed" {
		t.Fatalf("expected interrupted CD2 job recovered to failed, got %q", sCD2)
	}

	// 3. shouldSkipAutoEnqueue skips unchanged 'failed' rows to avoid infinite retry/alert spam.
	rule := config.WatchRule{LocalDir: watchDir, TargetType: "115", RemotePath: "/CloudMedia", Enabled: true}
	failFile := filepath.Join(watchDir, "Movies", "PermanentFail.mkv")
	if err := os.WriteFile(failFile, []byte("fail-data"), 0o644); err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(failFile)
	if _, err := db.Exec(ctx, `
INSERT INTO upload_jobs(account_id, target_type, local_path, remote_root, remote_path, size, mtime, state, created_at, updated_at)
VALUES(1,'115',?,'/CloudMedia','/CloudMedia/Movies/PermanentFail.mkv',?,?,'failed',?,?)`,
		failFile, info.Size(), info.ModTime().Unix(), now, now,
	); err != nil {
		t.Fatal(err)
	}
	if !svc.shouldSkipAutoEnqueue(ctx, pendingCandidate{rule: rule, localPath: failFile, size: info.Size(), mtime: info.ModTime().Unix()}) {
		t.Fatal("expected shouldSkipAutoEnqueue to skip unchanged failed job")
	}

	// 4. Local file is NOT deleted when 115 returns empty pick_code and GenerateSTRM=true.
	noPickFile := filepath.Join(watchDir, "Movies", "NoPick.mkv")
	if err := os.WriteFile(noPickFile, []byte("nopick-data"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/files":
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "count": 0, "data": []any{}})
		case "/files/add":
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "cid": "cid_1"})
		case "/4.0/initupload.php":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": 2, "fileid": "f_nopick", "pickcode": ""})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	svc.clientFactory = func(cookie string) *pan115.Client {
		return pan115.NewClient(cookie, pan115.WithEndpoints(pan115.Endpoints{WebAPI: srv.URL, UplbAPI: srv.URL}))
	}
	ruleDel := config.WatchRule{
		LocalDir: watchDir, TargetType: "115", RemotePath: "/CloudMedia", STRMDir: strmDir,
		GenerateSTRM: true, DeleteLocal: true, IncludeExts: config.DefaultVideoExts,
	}
	if _, err := svc.ProcessFile(ctx, ruleDel, noPickFile); err != nil {
		t.Fatalf("ProcessFile empty pick_code: %v", err)
	}
	if _, err := os.Stat(noPickFile); err != nil {
		t.Fatalf("expected local file preserved when pick_code is empty, got err=%v", err)
	}
}
