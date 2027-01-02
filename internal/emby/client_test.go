package emby

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestClientCachesAndDeviceUserResolution(t *testing.T) {
	ctx := context.Background()
	var itemHits, sessHits, targetedHits, fullHits atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Emby-Token") != "KEY" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/Items":
			itemHits.Add(1)
			id := r.URL.Query().Get("Ids")
			if id == "9" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"Items": []any{
						map[string]any{
							"Path":         "/strm/Movie.strm",
							"MediaSources": []any{map[string]any{"Id": "ms9", "Path": "http://10.0.0.10:3005/redirect/p/pc9/Movie.mkv"}},
						},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"Items": []any{}})
		case "/emby/Sessions":
			sessHits.Add(1)
			dev := r.URL.Query().Get("DeviceId")
			if dev == "dev-single" {
				_ = json.NewEncoder(w).Encode([]any{map[string]any{"DeviceId": "dev-single", "UserId": "u1", "UserName": "Beans"}})
				return
			}
			_ = json.NewEncoder(w).Encode([]any{
				map[string]any{"DeviceId": "dev-multi", "UserId": "u1"},
				map[string]any{"DeviceId": "dev-multi", "UserId": "u2"},
			})
		case "/emby/Library/Media/Updated":
			targetedHits.Add(1)
			w.WriteHeader(http.StatusNoContent)
		case "/emby/Library/Refresh":
			fullHits.Add(1)
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cli := NewClient(srv.URL, "KEY", "/media=/cloud/media", nil)

	// Positive cache hit avoids duplicate upstream call.
	u1, ok1 := cli.ResolveItemSTRMURL(ctx, "9", "ms9")
	u2, ok2 := cli.ResolveItemSTRMURL(ctx, "9", "ms9")
	if !ok1 || !ok2 || u1 != u2 {
		t.Fatalf("unexpected item resolve: %q %v / %q %v", u1, ok1, u2, ok2)
	}
	if itemHits.Load() != 1 {
		t.Fatalf("expected 1 cached Emby item lookup, got %d", itemHits.Load())
	}

	// Negative cache hit.
	_, okMiss1 := cli.ResolveItemSTRMURL(ctx, "404", "")
	_, okMiss2 := cli.ResolveItemSTRMURL(ctx, "404", "")
	if okMiss1 || okMiss2 || itemHits.Load() != 2 {
		t.Fatalf("expected negative cache hit, hits=%d", itemHits.Load())
	}

	// DeviceId -> single Emby UserId works and is cached; multi-user returns "".
	if got := cli.ResolveDeviceUser(ctx, "dev-single"); got != "u1" {
		t.Fatalf("expected u1, got %q", got)
	}
	if got := cli.ResolveDeviceUser(ctx, "dev-single"); got != "u1" || sessHits.Load() != 1 {
		t.Fatalf("expected cached u1 with 1 hit, got %q hits=%d", got, sessHits.Load())
	}
	if got := cli.ResolveUserName(ctx, "u1"); got != "Beans" {
		t.Fatalf("expected cached user name Beans from session lookup, got %q", got)
	}
	if got := cli.ResolveDeviceUser(ctx, "dev-multi"); got != "" {
		t.Fatalf("expected empty user on ambiguous multi-user device, got %q", got)
	}

	// Emby -> 115 cloud deletion mapping & targeted refresh.
	mapped, ok := cli.MapEmbyToCloud("/media/Movies/A.strm")
	if !ok || mapped != "/cloud/media/Movies/A.strm" {
		t.Fatalf("MapEmbyToCloud got %q ok=%v", mapped, ok)
	}
	if mode := cli.RefreshDirectories(ctx, []string{"/media/Movies"}); mode != "targeted" || targetedHits.Load() != 1 || fullHits.Load() != 0 {
		t.Fatalf("expected targeted refresh, mode=%q targeted=%d full=%d", mode, targetedHits.Load(), fullHits.Load())
	}

	stats := cli.CacheStats()
	if stats.PickCodeEntries != 2 || stats.DeviceUserEntries != 2 {
		t.Fatalf("unexpected cache stats: %+v", stats)
	}
	if cleared := cli.ClearCaches(); cleared != 5 {
		t.Fatalf("expected 5 cleared entries, got %d", cleared)
	}
}

func TestActiveSessionsAndFetchUserAvatar(t *testing.T) {
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Emby-Token") != "KEY" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/emby/Sessions":
			_ = json.NewEncoder(w).Encode([]any{
				map[string]any{
					"Id":                  "sess-1",
					"Client":              "Plex for Apple TV",
					"DeviceName":          "Apple TV",
					"UserId":              "u-42",
					"UserName":            "火火",
					"UserPrimaryImageTag": "tag-abc",
					"RemoteEndPoint":      "10.0.0.52",
					"NowPlayingItem": map[string]any{
						"Id":   "item-1",
						"Name": "测试剧",
						"Type": "Episode",
					},
				},
			})
		case "/emby/Users/u-42/Images/Primary":
			if r.URL.Query().Get("tag") != "tag-abc" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("fake-png"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cli := NewClient(srv.URL, "KEY", "", nil)
	sessions, err := cli.ActiveSessions(ctx)
	if err != nil {
		t.Fatalf("ActiveSessions: %v", err)
	}
	if len(sessions) != 1 || sessions[0].UserID != "u-42" || sessions[0].UserAvatarTag != "tag-abc" {
		t.Fatalf("unexpected sessions: %+v", sessions)
	}

	data, ct, err := cli.FetchUserAvatar(ctx, "u-42", "tag-abc")
	if err != nil {
		t.Fatalf("FetchUserAvatar: %v", err)
	}
	if ct != "image/png" || string(data) != "fake-png" {
		t.Fatalf("unexpected avatar: ct=%q data=%q", ct, string(data))
	}
}
