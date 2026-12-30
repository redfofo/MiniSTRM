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

func TestParseMediaInfoRealWorldPatterns(t *testing.T) {
	tests := []struct {
		name       string
		remotePath string
		fileName   string
		wantKind   MediaKind
		wantTitle  string
		wantYear   string
		wantSeason int
		wantEp     int
		wantEpEnd  int
		wantRes    string
	}{
		{
			name:       "flat chinese TV episode",
			remotePath: "/广州风云.S01E17.2160p.WEB-DL.H265.EDR.DDP.5.1-HHWEB.mkv",
			fileName:   "广州风云.S01E17.2160p.WEB-DL.H265.EDR.DDP.5.1-HHWEB.mkv",
			wantKind:   MediaKindShow,
			wantTitle:  "广州风云",
			wantSeason: 1,
			wantEp:     17,
			wantRes:    "2160p",
		},
		{
			name:       "season directory variety show",
			remotePath: "/综艺/音你而来 (2024)/Season 3/音你而来 - S03E04 - 第 4 集.mkv",
			fileName:   "音你而来 - S03E04 - 第 4 集.mkv",
			wantKind:   MediaKindShow,
			wantTitle:  "音你而来",
			wantYear:   "2024",
			wantSeason: 3,
			wantEp:     4,
		},
		{
			name:       "multi episode range",
			remotePath: "/Shows/Severance.S02E01-E03.1080p.WEB-DL.mkv",
			fileName:   "Severance.S02E01-E03.1080p.WEB-DL.mkv",
			wantKind:   MediaKindShow,
			wantTitle:  "Severance",
			wantSeason: 2,
			wantEp:     1,
			wantEpEnd:  3,
			wantRes:    "1080p",
		},
		{
			name:       "chinese episode only inside season dir",
			remotePath: "/anime/日韩动漫/天是红河岸 (2026) {tmdb-314054}/Season 1/第05集.mkv",
			fileName:   "第05集.mkv",
			wantKind:   MediaKindShow,
			wantTitle:  "天是红河岸",
			wantYear:   "2026",
			wantSeason: 1,
			wantEp:     5,
		},
		{
			name:       "movie with tmdbid and version",
			remotePath: "/外语电影/蜘蛛侠 (2002) {tmdbid=557}/蜘蛛侠 (2002) {tmdbid=557} - 2160P.MA.BLURAY.HEVC.DTS-HD MA-XH.mkv",
			fileName:   "蜘蛛侠 (2002) {tmdbid=557} - 2160P.MA.BLURAY.HEVC.DTS-HD MA-XH.mkv",
			wantKind:   MediaKindMovie,
			wantTitle:  "蜘蛛侠",
			wantYear:   "2002",
			wantRes:    "2160p",
		},
		{
			name:       "movie with simple resolution suffix",
			remotePath: "/外语电影/哈利·波特与火焰杯 (2005)/哈利·波特与火焰杯 (2005) - 2160P.mkv",
			fileName:   "哈利·波特与火焰杯 (2005) - 2160P.mkv",
			wantKind:   MediaKindMovie,
			wantTitle:  "哈利·波特与火焰杯",
			wantYear:   "2005",
			wantRes:    "2160p",
		},
		{
			name:       "numeric movie title preserved",
			remotePath: "/Movies/2012 (2009)/2012 (2009) - 1080p.mkv",
			fileName:   "2012 (2009) - 1080p.mkv",
			wantKind:   MediaKindMovie,
			wantTitle:  "2012",
			wantYear:   "2009",
			wantRes:    "1080p",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := ParseMediaInfo(tc.remotePath, tc.fileName)
			if got.Kind != tc.wantKind {
				t.Fatalf("Kind = %q, want %q (%+v)", got.Kind, tc.wantKind, got)
			}
			if got.Title != tc.wantTitle {
				t.Fatalf("Title = %q, want %q (%+v)", got.Title, tc.wantTitle, got)
			}
			if got.Year != tc.wantYear {
				t.Fatalf("Year = %q, want %q (%+v)", got.Year, tc.wantYear, got)
			}
			if got.Season != tc.wantSeason || got.Episode != tc.wantEp || got.EpisodeEnd != tc.wantEpEnd {
				t.Fatalf("S%dE%d-E%d, want S%dE%d-E%d", got.Season, got.Episode, got.EpisodeEnd, tc.wantSeason, tc.wantEp, tc.wantEpEnd)
			}
			if got.Resolution != tc.wantRes {
				t.Fatalf("Resolution = %q, want %q", got.Resolution, tc.wantRes)
			}
		})
	}
}

func TestFormatUploadSTRMMergesSameShowAcrossSeasons(t *testing.T) {
	now := time.Date(2026, 12, 28, 11, 0, 0, 0, time.Local)
	events := []UploadSTRMEvent{
		{
			FileName:    "黑白来看守所.S01E11.1080p.BluRay.mkv",
			RemotePath:  "/黑白来看守所.S01E11.1080p.BluRay.mkv",
			STRMPath:    "/strm/黑白来看守所.S01E11.1080p.BluRay.strm",
			RuleName:    "动漫上传",
			Size:        1024 * 1024 * 1024,
			InstantHit:  true,
			CompletedAt: now,
		},
		{
			FileName:    "黑白来看守所.S01E12.1080p.BluRay.mkv",
			RemotePath:  "/黑白来看守所.S01E12.1080p.BluRay.mkv",
			STRMPath:    "/strm/黑白来看守所.S01E12.1080p.BluRay.strm",
			RuleName:    "动漫上传",
			Size:        1024 * 1024 * 1024,
			InstantHit:  true,
			CompletedAt: now,
		},
		{
			FileName:    "黑白来看守所.S02E09.1080p.BluRay.mkv",
			RemotePath:  "/黑白来看守所.S02E09.1080p.BluRay.mkv",
			STRMPath:    "/strm/黑白来看守所.S02E09.1080p.BluRay.strm",
			RuleName:    "动漫上传",
			Size:        2 * 1024 * 1024 * 1024,
			InstantHit:  false,
			CompletedAt: now,
		},
	}

	msgs := FormatUploadSTRMMessages(events)
	if len(msgs) != 1 {
		t.Fatalf("expected 1 merged message, got %d", len(msgs))
	}
	msg := msgs[0]
	for _, want := range []string{
		"<b>黑白来看守所</b>",
		"共 <b>3</b> 集",
		"S01E11–E12 · S02E09",
		"4.0 GB",
		"1080p",
		"⚡ 秒传 2 / ⬆️ 上传 1",
		"<blockquote expandable>",
		"动漫上传",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("message missing %q:\n%s", want, msg)
		}
	}
}

func TestFormatUploadSTRMMergesMixedShowAndMoviesWithHTMLEscaping(t *testing.T) {
	now := time.Date(2026, 12, 28, 11, 5, 0, 0, time.Local)
	events := []UploadSTRMEvent{
		{
			FileName:    "广州风云.S01E27.2160p.mkv",
			RemotePath:  "/剧集/广州风云.S01E27.2160p.mkv",
			STRMPath:    "/strm/剧集/广州风云.S01E27.2160p.strm",
			RuleName:    "rule<1>&2",
			Size:        3 * 1024 * 1024 * 1024,
			InstantHit:  true,
			CompletedAt: now,
		},
		{
			FileName:    "广州风云.S01E28.2160p.mkv",
			RemotePath:  "/剧集/广州风云.S01E28.2160p.mkv",
			STRMPath:    "/strm/剧集/广州风云.S01E28.2160p.strm",
			RuleName:    "rule<1>&2",
			Size:        3 * 1024 * 1024 * 1024,
			InstantHit:  true,
			CompletedAt: now,
		},
		{
			FileName:    "蜘蛛侠 (2002) {tmdbid=557} - 1080P.mkv",
			RemotePath:  "/外语电影/蜘蛛侠 (2002) {tmdbid=557}/蜘蛛侠 (2002) {tmdbid=557} - 1080P.mkv",
			STRMPath:    "/strm/外语电影/蜘蛛侠 (2002) {tmdbid=557}/蜘蛛侠 (2002) {tmdbid=557} - 1080P.strm",
			RuleName:    "电影",
			Size:        5 * 1024 * 1024 * 1024,
			InstantHit:  false,
			CompletedAt: now,
		},
		{
			FileName:    "蜘蛛侠 (2002) {tmdbid=557} - 2160P.mkv",
			RemotePath:  "/外语电影/蜘蛛侠 (2002) {tmdbid=557}/蜘蛛侠 (2002) {tmdbid=557} - 2160P.mkv",
			STRMPath:    "/strm/外语电影/蜘蛛侠 (2002) {tmdbid=557}/蜘蛛侠 (2002) {tmdbid=557} - 2160P.strm",
			RuleName:    "电影",
			Size:        9 * 1024 * 1024 * 1024,
			InstantHit:  true,
			CompletedAt: now,
		},
	}

	msgs := FormatUploadSTRMMessages(events)
	if len(msgs) != 1 {
		t.Fatalf("expected 1 merged message, got %d", len(msgs))
	}
	msg := msgs[0]
	for _, want := range []string{
		"共 <b>4</b> 个文件 · 1 部剧集 · 1 部电影 · <b>20.0 GB</b>",
		"📺 <b>广州风云</b>",
		"S01E27–E28",
		"🎬 <b>蜘蛛侠 (2002)</b>",
		"<b>2</b> 个版本",
		"rule&lt;1&gt;&amp;2",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("message missing %q:\n%s", want, msg)
		}
	}
}

func TestFormatUploadSTRMSplitsLargeBatchesUnderTelegramLimit(t *testing.T) {
	now := time.Now()
	events := make([]UploadSTRMEvent, 0, 120)
	for i := 1; i <= 120; i++ {
		events = append(events, UploadSTRMEvent{
			FileName:    "VeryLongMovieTitle_" + strings.Repeat("X", 40) + "_" + string(rune('A'+i%26)) + "_" + time.Unix(int64(i), 0).Format("150405") + ".mkv",
			RemotePath:  "/Movies/" + time.Unix(int64(i), 0).Format("150405") + "/" + strings.Repeat("M", 50) + ".mkv",
			STRMPath:    "/strm/Movies/" + time.Unix(int64(i), 0).Format("150405") + "/" + strings.Repeat("M", 50) + ".strm",
			Size:        1024 * 1024 * 1024,
			CompletedAt: now,
		})
	}
	msgs := FormatUploadSTRMMessages(events)
	if len(msgs) < 2 {
		t.Fatalf("expected split into multiple messages, got %d", len(msgs))
	}
	for idx, m := range msgs {
		if n := utf16Len(m); n > 4096 {
			t.Fatalf("message %d exceeds Telegram 4096 UTF-16 limit: %d", idx, n)
		}
	}
}

func TestNotifierBatchesAndSendsHTMLPayload(t *testing.T) {
	var mu sync.Mutex
	var received []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/botTESTTOKEN/sendMessage" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		mu.Lock()
		received = append(received, payload)
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	}))
	defer srv.Close()

	n := New(Config{
		Enabled:      true,
		BotToken:     "TESTTOKEN",
		ChatID:       "-100999",
		ThreadID:     42,
		APIBaseURL:   srv.URL,
		BatchSeconds: 1,
		Silent:       true,
	}, srv.Client(), nil)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		n.Run(ctx)
		close(done)
	}()

	n.EnqueueUploadSTRM(UploadSTRMEvent{
		FileName:   "音你而来 - S03E04.mkv",
		RemotePath: "/综艺/音你而来 (2024)/Season 3/音你而来 - S03E04.mkv",
		STRMPath:   "/strm/综艺/音你而来 (2024)/Season 3/音你而来 - S03E04.strm",
		Size:       1024 * 1024 * 500,
		InstantHit: true,
	})
	n.EnqueueUploadSTRM(UploadSTRMEvent{
		FileName:   "音你而来 - S03E05.mkv",
		RemotePath: "/综艺/音你而来 (2024)/Season 3/音你而来 - S03E05.mkv",
		STRMPath:   "/strm/综艺/音你而来 (2024)/Season 3/音你而来 - S03E05.strm",
		Size:       1024 * 1024 * 600,
		InstantHit: false,
	})

	// Wait for debounce flush (1s + small buffer).
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		cnt := len(received)
		mu.Unlock()
		if cnt > 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	cancel()
	<-done

	mu.Lock()
	defer mu.Unlock()
	if len(received) != 1 {
		t.Fatalf("expected 1 batched Telegram message, got %d", len(received))
	}
	p := received[0]
	if p["parse_mode"] != "HTML" {
		t.Fatalf("parse_mode = %v, want HTML", p["parse_mode"])
	}
	if p["chat_id"] != "-100999" {
		t.Fatalf("chat_id = %v, want -100999", p["chat_id"])
	}
	if p["message_thread_id"] != float64(42) {
		t.Fatalf("message_thread_id = %v, want 42", p["message_thread_id"])
	}
	if p["disable_notification"] != true {
		t.Fatalf("disable_notification = %v, want true", p["disable_notification"])
	}
	text, _ := p["text"].(string)
	if !strings.Contains(text, "音你而来 (2024)") || !strings.Contains(text, "S03E04–E05") {
		t.Fatalf("unexpected batched message text:\n%s", text)
	}
}

func TestNotifierRedactsBotTokenOnError(t *testing.T) {
	n := New(Config{
		Enabled:    true,
		BotToken:   "123456:SUPERSECRET",
		ChatID:     "1",
		APIBaseURL: "http://127.0.0.1:1",
	}, &http.Client{Timeout: 200 * time.Millisecond}, nil)
	err := n.SendTest(context.Background(), nil)
	if err == nil {
		t.Fatal("expected error connecting to closed port")
	}
	if strings.Contains(err.Error(), "SUPERSECRET") {
		t.Fatalf("error leaked bot token: %v", err)
	}
}
