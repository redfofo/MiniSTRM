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

func TestFormatNewAlertMessagesAndNoiseFiltering(t *testing.T) {
	now := time.Now()

	// U2: upload failures
	uf := FormatUploadFailureMessages([]UploadFailureEvent{
		{FileName: "A<1>.mkv", RemotePath: "/tv/A<1>.mkv", RuleName: "剧集", Error: "OSS complete multipart failed [AccessDenied]", OccurredAt: now},
	})
	if len(uf) != 1 || !strings.Contains(uf[0], "115 上传失败") || !strings.Contains(uf[0], "A&lt;1&gt;.mkv") || !strings.Contains(uf[0], "AccessDenied") {
		t.Fatalf("unexpected upload failure message: %v", uf)
	}

	// U3: linkage failures
	lf := FormatUploadLinkageFailureMessages([]UploadLinkageFailureEvent{
		{FileName: "Ep1.mkv", Stage: "strm", Error: "disk full", OccurredAt: now},
		{FileName: "Ep2.mkv", Stage: "delete_local", Error: "permission denied", OccurredAt: now},
	})
	if len(lf) != 1 || !strings.Contains(lf[0], "生成 STRM") || !strings.Contains(lf[0], "删除本地文件") {
		t.Fatalf("unexpected linkage failure message: %v", lf)
	}

	// D1/D2: Emby delete linkage
	if empty := FormatEmbyDeleteMessages([]EmbyDeleteEvent{{EventName: "library.deleted"}}); empty != nil {
		t.Fatalf("expected nil for empty emby delete event, got: %v", empty)
	}
	ed := FormatEmbyDeleteMessages([]EmbyDeleteEvent{
		{
			Deleted:      []EmbyDeleteItem{{Path: "/media/tv/Show (2026)", ItemType: "Series"}},
			Failed:       []EmbyDeleteItem{{Path: "/media/movie/Foo.mkv", ItemType: "Movie", Error: "forbidden"}},
			IndexDeleted: 12,
			OccurredAt:   now,
		},
	})
	if len(ed) != 1 || !strings.Contains(ed[0], "已删云盘 1 项") || !strings.Contains(ed[0], "失败 1 项") || !strings.Contains(ed[0], "清理索引 12 条") || !strings.Contains(ed[0], "forbidden") {
		t.Fatalf("unexpected emby delete message: %v", ed)
	}

	// S1: life sync noise filtering
	if msg := FormatLifeSyncMessage([]LifeSyncEvent{{OccurredAt: now}}); msg != "" {
		t.Fatalf("expected empty message for non-actionable life sync event, got: %q", msg)
	}
	ls := FormatLifeSyncMessage([]LifeSyncEvent{
		{
			Created:         1,
			Updated:         1,
			Deleted:         1,
			EmbyDirs:        []string{"/strm/tv"},
			EmbyRefreshMode: "targeted",
			Items: []LifeSyncItem{
				{Action: "新增", Path: "/tv/New.S01E01.mkv"},
				{Action: "重命名", Path: "/tv/Renamed.S01E02.mkv"},
				{Action: "删除", Path: "/tv/Old.S01E03.mkv"},
			},
			OccurredAt: now,
		},
	})
	if !strings.Contains(ls, "115 生活事件联动") || !strings.Contains(ls, "新增 1 / 更新 1 / 删除 1") || !strings.Contains(ls, "定向刷新") {
		t.Fatalf("unexpected life sync message: %s", ls)
	}
	for _, want := range []string{
		"➕ [新增] <b>New</b>",
		"<code>S01E01</code>",
		"✏️ [重命名] <b>Renamed</b>",
		"<code>S01E02</code>",
		"🗑 [删除] <b>Old</b>",
		"<code>S01E03</code>",
	} {
		if !strings.Contains(ls, want) {
			t.Fatalf("expected structured single-episode show %q, got:\n%s", want, ls)
		}
	}

	// Truly standalone items (error/detail/unparsed) still wrap raw path in <code>.
	standaloneMsg := FormatLifeSyncMessage([]LifeSyncEvent{
		{
			Failed: 1,
			Items:  []LifeSyncItem{{Action: "失败", Path: "/tv/Bad.S01E01.mkv", Error: "disk full"}},
			OccurredAt: now,
		},
	})
	if !strings.Contains(standaloneMsg, "<code>/tv/Bad.S01E01.mkv</code>") || !strings.Contains(standaloneMsg, "disk full") {
		t.Fatalf("expected standalone life sync path wrapped in <code>, got: %s", standaloneMsg)
	}

	// S2: grouped show episodes are sorted ascending, collapsed, leading slash normalized, and /Season protected by <code>.
	groupedMsg := FormatLifeSyncMessage([]LifeSyncEvent{
		{
			Updated:         5,
			EmbyDirs:        []string{"/strm/anime"},
			EmbyRefreshMode: "targeted",
			Items: []LifeSyncItem{
				{Action: "更新", Path: "media/anime/日韩动漫/青之箱 (2024) {tmdb-207347}/Season 1/青之箱.S01E37.1080p.NF.WEB-DL.mkv"},
				{Action: "更新", Path: "media/anime/日韩动漫/青之箱 (2024) {tmdb-207347}/Season 1/青之箱.S01E36.1080p.NF.WEB-DL.mkv"},
				{Action: "更新", Path: "media/anime/日韩动漫/青之箱 (2024) {tmdb-207347}/Season 1/青之箱.S01E34.1080p.NF.WEB-DL.mkv"},
				{Action: "更新", Path: "media/anime/日韩动漫/青之箱 (2024) {tmdb-207347}/Season 1/青之箱.S01E35.1080p.NF.WEB-DL.mkv"},
				{Action: "更新", Path: "media/anime/日韩动漫/青之箱 (2024) {tmdb-207347}/Season 1/青之箱.S01E26.1080p.NF.WEB-DL.mkv"},
			},
			OccurredAt: now,
		},
	})
	for _, want := range []string{
		"✏️ [更新] <b>青之箱 (2024)</b>",
		"<b>5</b> 集",
		"<code>S01E26, E34–E37</code>",
		"<code>1080p</code>",
		"<blockquote expandable>",
		"目录：<code>/media/anime/日韩动漫/青之箱 (2024) {tmdb-207347}/Season 1</code>",
	} {
		if !strings.Contains(groupedMsg, want) {
			t.Fatalf("expected grouped life sync message to contain %q, got:\n%s", want, groupedMsg)
		}
	}
	idx26 := strings.Index(groupedMsg, "• <code>S01E26</code>")
	idx34 := strings.Index(groupedMsg, "• <code>S01E34</code>")
	idx35 := strings.Index(groupedMsg, "• <code>S01E35</code>")
	idx36 := strings.Index(groupedMsg, "• <code>S01E36</code>")
	idx37 := strings.Index(groupedMsg, "• <code>S01E37</code>")
	if !(idx26 > 0 && idx26 < idx34 && idx34 < idx35 && idx35 < idx36 && idx36 < idx37) {
		t.Fatalf("expected episodes sorted ascending (E26 < E34 < E35 < E36 < E37), got:\n%s", groupedMsg)
	}
}

func TestNotifierBatchFlushAndCredentialDedup(t *testing.T) {
	var mu sync.Mutex
	var texts []string
	sent := make(chan struct{}, 10)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Text string `json:"text"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		texts = append(texts, body.Text)
		mu.Unlock()
		sent <- struct{}{}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	}))
	defer srv.Close()

	n := New(Config{
		Enabled:      true,
		BotToken:     "tok",
		ChatID:       "123",
		APIBaseURL:   srv.URL,
		BatchSeconds: 10,
	}, srv.Client(), nil)

	// Non-actionable events are ignored before enqueueing.
	n.EnqueueEmbyDelete(EmbyDeleteEvent{EventName: "library.deleted"})
	n.EnqueueLifeSync(LifeSyncEvent{})
	if err := n.FlushNow(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(texts) != 0 {
		t.Fatalf("expected 0 messages for empty events, got %d", len(texts))
	}

	// Enqueue actionable events and flush.
	n.EnqueueUploadFailure(UploadFailureEvent{FileName: "bad.mkv", Error: "boom"})
	n.EnqueueUploadLinkageFailure(UploadLinkageFailureEvent{FileName: "ok.mkv", Stage: "delete_local", Error: "eperm"})
	n.EnqueueEmbyDelete(EmbyDeleteEvent{Deleted: []EmbyDeleteItem{{Path: "/tv/Show"}}, IndexDeleted: 3})
	n.EnqueueLifeSync(LifeSyncEvent{Deleted: 1, Items: []LifeSyncItem{{Action: "删除", Path: "/tv/Ep.mkv"}}})
	if err := n.FlushNow(context.Background()); err != nil {
		t.Fatal(err)
	}
	for range 4 {
		<-sent
	}

	// Credential alert deduplicates repeated invalid reports and re-arms after recovery.
	n.ReportCredentialState(1, "主账号", "Cookie", true, "expired")
	<-sent
	n.ReportCredentialState(1, "主账号", "Cookie", true, "expired again")
	select {
	case <-sent:
		t.Fatal("expected duplicate invalid credential report to be suppressed")
	case <-time.After(80 * time.Millisecond):
	}
	n.ReportCredentialState(1, "主账号", "Cookie", false, "")
	n.ReportCredentialState(1, "主账号", "Cookie", true, "expired second time")
	<-sent
}
