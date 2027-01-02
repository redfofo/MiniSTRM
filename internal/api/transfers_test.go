package api

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"ministrm/internal/database"
	"ministrm/internal/emby"
)

func TestTransferSessionMatching(t *testing.T) {
	now := time.Now()
	key := transferKey{play: "p1", item: "42", user: "u1", ip: transferIP("192.0.2.1")}
	tracker := transferTracker{
		startedAt: now.Add(-time.Minute),
		recent:    []transfer{{key, "cdn_redirect", now}},
	}
	base := emby.ActiveSession{IsSTRM: true, ItemID: "42", UserID: "u1", RemoteIP: "[::ffff:192.0.2.1]:9000", PlayMethod: "DirectStream"}
	check := func(s emby.ActiveSession, want string) {
		t.Helper()
		live := []emby.ActiveSession{s}
		tracker.annotate(live, now)
		if got := live[0].TransferMode; got != want {
			t.Fatalf("got %s, want %s for %+v", got, want, s)
		}
	}
	check(base, "cdn_redirect")
	other := base
	other.PlaySessionID = "p2"
	check(other, "direct_origin")
	other = base
	other.UserID = "u2"
	check(other, "direct_origin")
	other = base
	other.ItemID = "43"
	check(other, "direct_origin")
	other = base
	other.RemoteIP = "192.0.2.2"
	check(other, "direct_origin")
	other = base
	other.PlayMethod = "Transcode"
	check(other, "emby_transcode")

	// Startup grace period shows pending for unmatched STRM sessions.
	graceTracker := transferTracker{startedAt: now}
	graceLive := []emby.ActiveSession{other}
	graceLive[0].PlayMethod = "DirectPlay"
	graceTracker.annotate(graceLive, now.Add(10*time.Second))
	if graceLive[0].TransferMode != "pending" {
		t.Fatalf("expected pending during startup grace, got %s", graceLive[0].TransferMode)
	}
	graceTracker.annotate(graceLive, now.Add(transferStartupGrace))
	if graceLive[0].TransferMode != "direct_origin" {
		t.Fatalf("expected direct_origin after startup grace, got %s", graceLive[0].TransferMode)
	}

	live := []emby.ActiveSession{base, base}
	live[0].DeviceID, live[1].DeviceID = "tv", "phone"
	tracker.annotate(live, now)
	if live[0].TransferMode != "direct_origin" || live[1].TransferMode != "direct_origin" {
		t.Fatal("ambiguous fallback assigned a redirect to a shared account")
	}
	live[1].PlaySessionID = "p1"
	tracker.annotate(live, now)
	if live[0].TransferMode != "direct_origin" || live[1].TransferMode != "cdn_redirect" {
		t.Fatal("exact session should win over ambiguous fallback")
	}

	key.play = "p2"
	tracker.recent = append(tracker.recent, transfer{key, "ministrm_proxy", now})
	check(base, "direct_origin")
	base.PlaySessionID = "p2"
	check(base, "ministrm_proxy")

	// Active sessions renew seen timestamp across long pauses when annotated periodically.
	later := now.Add(20 * time.Minute)
	liveRenew := []emby.ActiveSession{base}
	tracker.annotate(liveRenew, later)
	if liveRenew[0].TransferMode != "ministrm_proxy" {
		t.Fatalf("expected renewed ministrm_proxy at +20m, got %s", liveRenew[0].TransferMode)
	}
	later = later.Add(20 * time.Minute)
	liveRenew = []emby.ActiveSession{base}
	tracker.annotate(liveRenew, later)
	if liveRenew[0].TransferMode != "ministrm_proxy" {
		t.Fatalf("expected renewed ministrm_proxy at +40m, got %s", liveRenew[0].TransferMode)
	}

	// Without renewal beyond transferTTL, STRM falls back to direct_origin and non-STRM to emby.
	now = later.Add(transferTTL + time.Minute)
	check(base, "direct_origin")
	base.IsSTRM = false
	check(base, "emby")
}

func TestTransferProxySeenAndPersistence(t *testing.T) {
	ctx := context.Background()
	db, err := database.Open(filepath.Join(t.TempDir(), "transfers.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Initialize(ctx); err != nil {
		t.Fatal(err)
	}

	baseTime := time.Now().Add(-time.Minute)
	var tracker transferTracker
	tracker.init(db, baseTime)

	// Stopped without existing entry must not create proxy_only.
	k1 := transferKey{play: "p-stop", item: "10", user: "u1", ip: transferIP("203.0.113.1")}
	tracker.upsertProxyEvent(k1, true, baseTime)
	if len(tracker.recent) != 0 {
		t.Fatalf("stopped event should not create route, got %+v", tracker.recent)
	}

	// Heartbeat without prior stream GET records proxy_only and persists.
	k2 := transferKey{play: "p-live", item: "42", user: "u1", device: "appletv", ip: transferIP("116.11.65.34")}
	tracker.upsertProxyEvent(k2, false, baseTime)

	// Simulate container restart by initializing a fresh tracker from the same DB.
	var reloaded transferTracker
	reloaded.init(db, baseTime.Add(time.Minute))
	live := []emby.ActiveSession{{
		IsSTRM: true, PlaySessionID: "p-live", ItemID: "42", UserID: "u1", DeviceID: "appletv",
		RemoteIP: "116.11.65.34:1234", PlayMethod: "DirectStream",
	}}
	reloaded.annotate(live, baseTime.Add(time.Minute))
	if live[0].TransferMode != "proxy_only" {
		t.Fatalf("expected persisted proxy_only after reload, got %s", live[0].TransferMode)
	}

	// Replacing with cdn_redirect persists, and subsequent progress never downgrades it.
	reloaded.mu.Lock()
	reloaded.recent = []transfer{{key: k2, mode: "cdn_redirect", seen: baseTime.Add(time.Minute)}}
	reloaded.gen++
	gen := reloaded.gen
	snap := append([]transfer(nil), reloaded.recent...)
	reloaded.mu.Unlock()
	reloaded.persist(snap, gen)
	reloaded.upsertProxyEvent(k2, false, baseTime.Add(2*time.Minute))

	var reloaded2 transferTracker
	reloaded2.init(db, baseTime.Add(3*time.Minute))
	live[0].TransferMode = ""
	reloaded2.annotate(live, baseTime.Add(3*time.Minute))
	if live[0].TransferMode != "cdn_redirect" {
		t.Fatalf("expected persisted cdn_redirect without downgrade, got %s", live[0].TransferMode)
	}

	// Stopped removes persisted record.
	reloaded2.upsertProxyEvent(k2, true, baseTime.Add(4*time.Minute))
	var reloaded3 transferTracker
	reloaded3.init(db, baseTime.Add(5*time.Minute))
	if len(reloaded3.recent) != 0 {
		t.Fatalf("expected empty persisted routes after stop, got %+v", reloaded3.recent)
	}
}
