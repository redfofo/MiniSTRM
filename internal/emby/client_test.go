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
				_ = json.NewEncoder(w).Encode([]any{map[string]any{"DeviceId": "dev-single", "UserId": "u1"}})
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
	if cleared := cli.ClearCaches(); cleared != 4 {
		t.Fatalf("expected 4 cleared entries, got %d", cleared)
	}
}
