package api

import (
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"ministrm/internal/emby"
	"ministrm/internal/playback"
	"ministrm/internal/proxy"
)

// Only successful media responses on the Emby listener establish a route.
// Emby itself can follow a STRM URL on the main listener and receive a 302.
type transferTracker struct {
	mu     sync.Mutex
	recent []transfer
}

type transfer struct {
	key  transferKey
	mode string
	seen time.Time
}

type transferKey struct {
	play, item, user, device string
	ip                       netip.Addr
}

func transferIP(raw string) netip.Addr {
	if host, _, err := net.SplitHostPort(raw); err == nil {
		raw = host
	}
	ip, _ := netip.ParseAddr(raw)
	return ip.Unmap()
}

func requestKey(p playback.PlaybackRequestContext, item string) transferKey {
	return transferKey{p.PlaySessionID, item, p.EmbyUserID, p.Identity.EmbyDeviceID, transferIP(p.Identity.ClientIP)}
}

// Some players omit PlaySessionId. Require the same item, client IP and
// user or device, and never disregard contradictory identifiers.
func (k transferKey) matches(other transferKey) bool {
	if k.item != "" && other.item != "" && k.item != other.item ||
		k.user != "" && other.user != "" && k.user != other.user ||
		k.device != "" && other.device != "" && k.device != other.device {
		return false
	}
	if k.play != "" && other.play != "" {
		return k.play == other.play
	}
	return k.item != "" && k.item == other.item && k.ip.IsValid() && k.ip == other.ip &&
		(k.user != "" && k.user == other.user || k.device != "" && k.device == other.device)
}

func (t *transferTracker) reset() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.recent = nil
}

func (t *transferTracker) prune(now time.Time) {
	t.recent = slices.DeleteFunc(t.recent, func(r transfer) bool { return now.Sub(r.seen) > 2*time.Minute })
}

func (t *transferTracker) record(r *http.Request, p playback.PlaybackRequestContext, mode string) {
	if r.Method != http.MethodGet || !proxy.ViaEmbyGateway(r.Context()) {
		return
	}
	key := requestKey(p, r.URL.Query().Get("ItemId"))
	if key.play == "" && (key.item == "" || key.user == "" && key.device == "") {
		return
	}
	now := time.Now()
	t.mu.Lock()
	defer t.mu.Unlock()
	t.prune(now)
	t.recent = slices.DeleteFunc(t.recent, func(old transfer) bool {
		return old.key.matches(key) || key.play != "" && old.key.play == key.play
	})
	if len(t.recent) >= 512 {
		t.recent = slices.Delete(t.recent, 0, 1)
	}
	t.recent = append(t.recent, transfer{key, mode, now})
}

// Prefer a playback ID. A fallback must identify exactly one response.
func (t *transferTracker) find(key transferKey) int {
	match, count := -1, 0
	for i, entry := range t.recent {
		if !entry.key.matches(key) {
			continue
		}
		if key.play != "" && key.play == entry.key.play {
			return i
		}
		match, count = i, count+1
	}
	if count != 1 {
		return -1
	}
	return match
}

// Progress can keep an observed response alive, but cannot create one.
func (t *transferTracker) sessionEvent(r *http.Request, p playback.PlaybackRequestContext, item string, stopped bool) {
	if !proxy.ViaEmbyGateway(r.Context()) {
		return
	}
	key := requestKey(p, item)
	now := time.Now()
	t.mu.Lock()
	defer t.mu.Unlock()
	t.prune(now)
	i := t.find(key)
	if i < 0 {
		return
	}
	if stopped {
		t.recent = slices.Delete(t.recent, i, i+1)
		return
	}
	entry := &t.recent[i]
	entry.seen = now
	if entry.key.play == "" {
		entry.key.play = key.play
	}
	if entry.key.device == "" {
		entry.key.device = key.device
	}
}

func (t *transferTracker) annotate(live []emby.ActiveSession, now time.Time) {
	keys := make([]transferKey, len(live))
	for i, s := range live {
		keys[i] = transferKey{s.PlaySessionID, s.ItemID, s.UserID, s.DeviceID, transferIP(s.RemoteIP)}
		if strings.EqualFold(s.PlayMethod, "Transcode") {
			live[i].TransferMode = "emby_transcode"
		} else if s.IsSTRM {
			live[i].TransferMode = "unknown"
		} else {
			live[i].TransferMode = "emby"
		}
	}

	t.mu.Lock()
	defer t.mu.Unlock()
	t.prune(now)
	for i, key := range keys {
		match := t.find(key)
		if match < 0 || live[i].TransferMode == "emby_transcode" {
			continue
		}
		entry := t.recent[match]
		// Also require the reverse match to be unique when clients behind
		// the same NAT play the same item on a shared account.
		if key.play == "" || entry.key.play == "" {
			ambiguous := false
			for j, other := range keys {
				if i != j && entry.key.matches(other) {
					ambiguous = true
					break
				}
			}
			if ambiguous {
				continue
			}
		}
		live[i].TransferMode = entry.mode
	}
}
