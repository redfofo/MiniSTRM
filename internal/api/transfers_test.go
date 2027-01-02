package api

import (
	"testing"
	"time"

	"ministrm/internal/emby"
)

func TestTransferSessionMatching(t *testing.T) {
	now := time.Now()
	key := transferKey{play: "p1", item: "42", user: "u1", ip: transferIP("192.0.2.1")}
	tracker := transferTracker{recent: []transfer{{key, "cdn_redirect", now}}}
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
	check(other, "unknown")
	other = base
	other.UserID = "u2"
	check(other, "unknown")
	other = base
	other.ItemID = "43"
	check(other, "unknown")
	other = base
	other.RemoteIP = "192.0.2.2"
	check(other, "unknown")
	other = base
	other.PlayMethod = "Transcode"
	check(other, "emby_transcode")

	live := []emby.ActiveSession{base, base}
	live[0].DeviceID, live[1].DeviceID = "tv", "phone"
	tracker.annotate(live, now)
	if live[0].TransferMode != "unknown" || live[1].TransferMode != "unknown" {
		t.Fatal("ambiguous fallback assigned a redirect to a shared account")
	}
	live[1].PlaySessionID = "p1"
	tracker.annotate(live, now)
	if live[0].TransferMode != "unknown" || live[1].TransferMode != "cdn_redirect" {
		t.Fatal("exact session should win over ambiguous fallback")
	}

	key.play = "p2"
	tracker.recent = append(tracker.recent, transfer{key, "ministrm_proxy", now})
	check(base, "unknown")
	base.PlaySessionID = "p2"
	check(base, "ministrm_proxy")
	now = now.Add(3 * time.Minute)
	check(base, "unknown")
	base.IsSTRM = false
	check(base, "emby")
}
