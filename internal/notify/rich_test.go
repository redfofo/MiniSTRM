package notify

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestParseMediaInfoRichMetadata(t *testing.T) {
	p := ParseMediaInfo(
		"/media/anime/日韩动漫/青之箱 (2024) {tmdb-207347}/Season 1/青之箱.S01E26.1080p.NF.WEB-DL.x264.DDP.5.1.NF-ADWeb.mkv",
		"青之箱.S01E26.1080p.NF.WEB-DL.x264.DDP.5.1.NF-ADWeb.mkv",
	)
	if p.Category != "日韩动漫" {
		t.Fatalf("Category = %q, want 日韩动漫", p.Category)
	}
	if p.Quality != "1080p NF WEB-DL x264 DDP 5.1" {
		t.Fatalf("Quality = %q, want %q", p.Quality, "1080p NF WEB-DL x264 DDP 5.1")
	}
	if p.ReleaseGroup != "ADWeb" {
		t.Fatalf("ReleaseGroup = %q, want ADWeb", p.ReleaseGroup)
	}

	m := ParseMediaInfo(
		"/外语电影/紫色大丽花 (2026)/Purple.Dahlia.2026.2160p.YOUKU.HQ.WEB-DL.H265.DV.AAC-HHWEB.mkv",
		"Purple.Dahlia.2026.2160p.YOUKU.HQ.WEB-DL.H265.DV.AAC-HHWEB.mkv",
	)
	if m.Category != "外语电影" {
		t.Fatalf("movie Category = %q, want 外语电影", m.Category)
	}
	if m.ReleaseGroup != "HHWEB" {
		t.Fatalf("movie ReleaseGroup = %q, want HHWEB", m.ReleaseGroup)
	}
	for _, tok := range []string{"2160p", "YOUKU", "HQ", "WEB-DL", "H265", "DV", "AAC"} {
		if !strings.Contains(m.Quality, tok) {
			t.Fatalf("movie Quality %q missing %q", m.Quality, tok)
		}
	}
}

func TestFormatRichMessagesCompactTables(t *testing.T) {
	now := time.Date(2026, 12, 29, 16, 39, 41, 0, time.Local)

	// Upload multi-episode show
	uploadMsgs := FormatUploadSTRMRichMessages([]UploadSTRMEvent{
		{
			FileName:    "青之箱.S01E26.1080p.NF.WEB-DL.x264.DDP.5.1.NF-ADWeb.mkv",
			RemotePath:  "/media/anime/日韩动漫/青之箱 (2024) {tmdb-207347}/Season 1/青之箱.S01E26.1080p.NF.WEB-DL.x264.DDP.5.1.NF-ADWeb.mkv",
			STRMPath:    "/strm/anime/青之箱 (2024)/Season 1/青之箱.S01E26.strm",
			RuleName:    "mplink",
			Size:        981 * 1024 * 1024,
			InstantHit:  true,
			CompletedAt: now,
		},
		{
			FileName:    "青之箱.S01E27.1080p.NF.WEB-DL.x264.DDP.5.1.NF-ADWeb.mkv",
			RemotePath:  "/media/anime/日韩动漫/青之箱 (2024) {tmdb-207347}/Season 1/青之箱.S01E27.1080p.NF.WEB-DL.x264.DDP.5.1.NF-ADWeb.mkv",
			STRMPath:    "/strm/anime/青之箱 (2024)/Season 1/青之箱.S01E27.strm",
			RuleName:    "mplink",
			Size:        982 * 1024 * 1024,
			InstantHit:  true,
			CompletedAt: now,
		},
	})
	if len(uploadMsgs) != 1 {
		t.Fatalf("expected 1 upload rich message, got %d", len(uploadMsgs))
	}
	for _, want := range []string{
		"<table bordered striped compact>",
		"青之箱 (2024)",
		"日韩动漫",
		"S01E26–E27",
		"ADWeb",
		"mplink",
		"2 秒传",
		"1080p NF WEB-DL x264 DDP 5.1",
		"<details><summary>展开明细（2 集）</summary>",
	} {
		if !strings.Contains(uploadMsgs[0], want) {
			t.Fatalf("upload rich message missing %q:\n%s", want, uploadMsgs[0])
		}
	}

	// Life sync single grouped show (out-of-order input -> ascending inside <details>)
	lifeMsg := FormatLifeSyncRichMessage([]LifeSyncEvent{
		{
			Updated:         2,
			EmbyDirs:        []string{"/strm/anime"},
			EmbyRefreshMode: "targeted",
			Items: []LifeSyncItem{
				{Action: "更新", Path: "media/anime/日韩动漫/青之箱 (2024) {tmdb-207347}/Season 1/青之箱.S01E37.1080p.NF.WEB-DL.x264.DDP.5.1.NF-ADWeb.mkv"},
				{Action: "更新", Path: "media/anime/日韩动漫/青之箱 (2024) {tmdb-207347}/Season 1/青之箱.S01E26.1080p.NF.WEB-DL.x264.DDP.5.1.NF-ADWeb.mkv"},
			},
			OccurredAt: now,
		},
	})
	for _, want := range []string{
		"<table bordered striped compact>",
		"115 生活事件联动",
		"日韩动漫",
		"定向刷新（1 目录）",
		"<code>/media/anime/日韩动漫/青之箱 (2024) {tmdb-207347}/Season 1</code>",
		"<details><summary>展开明细（2 项）</summary>",
	} {
		if !strings.Contains(lifeMsg, want) {
			t.Fatalf("life sync rich message missing %q:\n%s", want, lifeMsg)
		}
	}
	if strings.Index(lifeMsg, "S01E26</code>") >= strings.Index(lifeMsg, "S01E37</code>") {
		t.Fatalf("expected ascending episode order in life sync rich details:\n%s", lifeMsg)
	}

	// Upload failures
	uf := FormatUploadFailureRichMessages([]UploadFailureEvent{
		{FileName: "a.mkv", RuleName: "剧集", Error: "AccessDenied", OccurredAt: now},
	})
	if len(uf) != 1 || !strings.Contains(uf[0], "<table bordered striped compact>") || !strings.Contains(uf[0], "AccessDenied") {
		t.Fatalf("unexpected upload failure rich message: %v", uf)
	}

	// Linkage failures
	lf := FormatUploadLinkageFailureRichMessages([]UploadLinkageFailureEvent{
		{FileName: "b.mkv", Stage: "strm", Error: "disk full", OccurredAt: now},
	})
	if len(lf) != 1 || !strings.Contains(lf[0], "生成 STRM") || !strings.Contains(lf[0], "disk full") {
		t.Fatalf("unexpected linkage failure rich message: %v", lf)
	}

	// Emby delete linkage (collapsed details prevent spam)
	ed := FormatEmbyDeleteRichMessages([]EmbyDeleteEvent{
		{Deleted: []EmbyDeleteItem{{Path: "/media/tv/Show (2026)", ItemType: "Series"}}, IndexDeleted: 12, OccurredAt: now},
	})
	if len(ed) != 1 || !strings.Contains(ed[0], "<details><summary>展开明细（1 项）</summary>") || !strings.Contains(ed[0], "12 条") {
		t.Fatalf("unexpected emby delete rich message: %v", ed)
	}

	// Account auth alert
	authMsg := FormatAccountAuthAlertRichMessage(AccountAuthAlertEvent{
		AccountName: "主账号", Credential: "Cookie", Reason: "expired", OccurredAt: now,
	})
	if !strings.Contains(authMsg, "<table bordered striped compact>") || !strings.Contains(authMsg, "主账号") || !strings.Contains(authMsg, "expired") {
		t.Fatalf("unexpected auth alert rich message: %s", authMsg)
	}
}

func TestNotifierSendsRichMessageAndFallsBackToHTML(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	var payloads []map[string]any
	supportRich := true

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		mu.Lock()
		paths = append(paths, r.URL.Path)
		payloads = append(payloads, payload)
		okRich := supportRich
		mu.Unlock()

		if strings.HasSuffix(r.URL.Path, "/sendRichMessage") && !okRich {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error_code": 404, "description": "Not Found: method not found"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	}))
	defer srv.Close()

	n := New(Config{
		Enabled:      true,
		BotToken:     "TOK",
		ChatID:       "-100",
		ThreadID:     7,
		APIBaseURL:   srv.URL,
		BatchSeconds: 10,
		Silent:       true,
	}, srv.Client(), nil)

	// 1. Supported server uses sendRichMessage.
	n.EnqueueUploadSTRM(UploadSTRMEvent{
		FileName:   "Demo.S01E01.1080p.WEB-DL-GRP.mkv",
		RemotePath: "/剧集/Demo (2026)/Season 1/Demo.S01E01.1080p.WEB-DL-GRP.mkv",
		Size:       1024 * 1024 * 100,
		InstantHit: true,
	})
	if err := n.FlushNow(context.Background()); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if len(paths) != 1 || paths[0] != "/botTOK/sendRichMessage" {
		mu.Unlock()
		t.Fatalf("expected single /sendRichMessage call, got %v", paths)
	}
	rm, _ := payloads[0]["rich_message"].(map[string]any)
	richHTML, _ := rm["html"].(string)
	if !strings.Contains(richHTML, "<table bordered striped compact>") {
		mu.Unlock()
		t.Fatalf("expected rich table HTML payload, got: %v", payloads[0])
	}
	if payloads[0]["message_thread_id"] != float64(7) || payloads[0]["disable_notification"] != true {
		mu.Unlock()
		t.Fatalf("expected thread_id=7 and silent=true, got: %v", payloads[0])
	}
	paths = nil
	payloads = nil
	supportRich = false
	mu.Unlock()

	// 2. Unsupported server falls back cleanly to sendMessage HTML.
	n.EnqueueUploadSTRM(UploadSTRMEvent{
		FileName:   "Demo.S01E02.1080p.WEB-DL-GRP.mkv",
		RemotePath: "/剧集/Demo (2026)/Season 1/Demo.S01E02.1080p.WEB-DL-GRP.mkv",
		Size:       1024 * 1024 * 100,
		InstantHit: false,
	})
	if err := n.FlushNow(context.Background()); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(paths) != 2 || paths[0] != "/botTOK/sendRichMessage" || paths[1] != "/botTOK/sendMessage" {
		t.Fatalf("expected fallback from sendRichMessage to sendMessage, got %v", paths)
	}
	if payloads[1]["parse_mode"] != "HTML" {
		t.Fatalf("expected HTML parse_mode on fallback, got %v", payloads[1])
	}
}
