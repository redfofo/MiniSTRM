package api

import (
	"context"
	"database/sql"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"ministrm/internal/database"
	"ministrm/internal/emby"
	"ministrm/internal/playback"
	"ministrm/internal/proxy"
)

const (
	transferTTL             = 30 * time.Minute
	transferStartupGrace    = 30 * time.Second
	transferPersistInterval = 30 * time.Second
	maxTrackedTransfers     = 512
)

// Only requests arriving on the Emby reverse-proxy listener establish proxy routes.
// Emby itself can follow a STRM URL on the main listener and receive a 302.
type transferTracker struct {
	mu           sync.Mutex
	persistMu    sync.Mutex
	db           *database.DB
	startedAt    time.Time
	lastPersist  time.Time
	gen          uint64
	persistedGen uint64
	recent       []transfer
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
	return transferKey{
		play:   strings.TrimSpace(p.PlaySessionID),
		item:   strings.TrimSpace(item),
		user:   strings.TrimSpace(p.EmbyUserID),
		device: strings.TrimSpace(p.Identity.EmbyDeviceID),
		ip:     transferIP(p.Identity.ClientIP),
	}
}

func (k transferKey) sufficient() bool {
	return k.play != "" || (k.item != "" && (k.user != "" || k.device != ""))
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

func (t *transferTracker) init(db *database.DB, now time.Time) {
	t.mu.Lock()
	t.db = db
	t.startedAt = now
	t.recent = nil
	t.lastPersist = time.Time{}
	t.mu.Unlock()
	if db == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	rows, err := db.Query(ctx, `SELECT play_session_id, item_id, user_id, device_id, client_ip, mode, seen_at FROM active_playback_routes ORDER BY seen_at ASC, id ASC`)
	if err != nil {
		return
	}
	defer rows.Close()
	loaded := make([]transfer, 0)
	pruned := false
	for rows.Next() {
		var playID, itemID, userID, deviceID, clientIP, mode string
		var seenUnix int64
		if err := rows.Scan(&playID, &itemID, &userID, &deviceID, &clientIP, &mode, &seenUnix); err != nil {
			continue
		}
		if mode != "cdn_redirect" && mode != "ministrm_proxy" && mode != "proxy_only" {
			pruned = true
			continue
		}
		seen := time.Unix(seenUnix, 0)
		if now.Sub(seen) > transferTTL {
			pruned = true
			continue
		}
		key := transferKey{
			play:   strings.TrimSpace(playID),
			item:   strings.TrimSpace(itemID),
			user:   strings.TrimSpace(userID),
			device: strings.TrimSpace(deviceID),
			ip:     transferIP(clientIP),
		}
		if !key.sufficient() {
			pruned = true
			continue
		}
		loaded = append(loaded, transfer{key: key, mode: mode, seen: seen})
	}
	if len(loaded) > maxTrackedTransfers {
		loaded = loaded[len(loaded)-maxTrackedTransfers:]
		pruned = true
	}
	var snap []transfer
	var gen uint64
	t.mu.Lock()
	t.recent = loaded
	if pruned {
		t.lastPersist = now
		t.gen++
		gen = t.gen
		snap = slices.Clone(t.recent)
	}
	t.mu.Unlock()
	if pruned {
		t.persist(snap, gen)
	}
}

func (t *transferTracker) persist(rows []transfer, gen uint64) {
	if t.db == nil {
		return
	}
	t.persistMu.Lock()
	defer t.persistMu.Unlock()
	if gen <= t.persistedGen {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := t.db.WithWrite(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM active_playback_routes`); err != nil {
			return err
		}
		if len(rows) == 0 {
			return nil
		}
		stmt, err := tx.PrepareContext(ctx, `INSERT INTO active_playback_routes(play_session_id, item_id, user_id, device_id, client_ip, mode, seen_at) VALUES (?, ?, ?, ?, ?, ?, ?)`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, r := range rows {
			ip := ""
			if r.key.ip.IsValid() {
				ip = r.key.ip.String()
			}
			if _, err := stmt.ExecContext(ctx, r.key.play, r.key.item, r.key.user, r.key.device, ip, r.mode, r.seen.Unix()); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil {
		t.persistedGen = gen
	}
}

func (t *transferTracker) reset() {
	t.mu.Lock()
	t.recent = nil
	t.lastPersist = time.Now()
	t.gen++
	gen := t.gen
	t.mu.Unlock()
	t.persist(nil, gen)
}

func (t *transferTracker) prune(now time.Time) bool {
	before := len(t.recent)
	t.recent = slices.DeleteFunc(t.recent, func(r transfer) bool { return now.Sub(r.seen) > transferTTL })
	return len(t.recent) != before
}

func (t *transferTracker) record(r *http.Request, p playback.PlaybackRequestContext, mode string) {
	if r.Method != http.MethodGet || !proxy.ViaEmbyGateway(r.Context()) {
		return
	}
	key := requestKey(p, r.URL.Query().Get("ItemId"))
	if !key.sufficient() {
		return
	}
	now := time.Now()
	t.mu.Lock()
	t.prune(now)
	t.recent = slices.DeleteFunc(t.recent, func(old transfer) bool {
		return old.key.matches(key) || (key.play != "" && old.key.play == key.play)
	})
	if len(t.recent) >= maxTrackedTransfers {
		t.recent = slices.Delete(t.recent, 0, 1)
	}
	t.recent = append(t.recent, transfer{key: key, mode: mode, seen: now})
	t.lastPersist = now
	t.gen++
	gen := t.gen
	snap := slices.Clone(t.recent)
	t.mu.Unlock()
	t.persist(snap, gen)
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

func enrichKey(dst *transferKey, src transferKey) bool {
	changed := false
	if dst.play == "" && src.play != "" {
		dst.play = src.play
		changed = true
	}
	if dst.item == "" && src.item != "" {
		dst.item = src.item
		changed = true
	}
	if dst.user == "" && src.user != "" {
		dst.user = src.user
		changed = true
	}
	if dst.device == "" && src.device != "" {
		dst.device = src.device
		changed = true
	}
	if !dst.ip.IsValid() && src.ip.IsValid() {
		dst.ip = src.ip
		changed = true
	}
	return changed
}

// recordProxySeen records that a playback request arrived through the reverse proxy
// without downgrading an already-observed cdn_redirect or ministrm_proxy entry.
func (t *transferTracker) recordProxySeen(r *http.Request, p playback.PlaybackRequestContext, item, playSessionID string) {
	if !proxy.ViaEmbyGateway(r.Context()) {
		return
	}
	if strings.TrimSpace(playSessionID) != "" {
		p.PlaySessionID = playSessionID
	}
	t.upsertProxyEvent(requestKey(p, item), false, time.Now())
}

// sessionEvent tracks playback start/progress/stop arriving through the Emby reverse proxy.
// It can record proxy_only when a stream started before the tracker existed (e.g. upgrade),
// and preserves any known cdn_redirect/ministrm_proxy mode until Stopped.
func (t *transferTracker) sessionEvent(r *http.Request, p playback.PlaybackRequestContext, item string, stopped bool) {
	if !proxy.ViaEmbyGateway(r.Context()) {
		return
	}
	t.upsertProxyEvent(requestKey(p, item), stopped, time.Now())
}

func (t *transferTracker) upsertProxyEvent(key transferKey, stopped bool, now time.Time) {
	t.mu.Lock()
	pruned := t.prune(now)
	i := t.find(key)
	shouldPersist := pruned
	if stopped {
		if i >= 0 {
			t.recent = slices.Delete(t.recent, i, i+1)
			shouldPersist = true
		}
	} else if i >= 0 {
		entry := &t.recent[i]
		entry.seen = now
		if enrichKey(&entry.key, key) || now.Sub(t.lastPersist) >= transferPersistInterval {
			shouldPersist = true
		}
	} else if key.sufficient() {
		if len(t.recent) >= maxTrackedTransfers {
			t.recent = slices.Delete(t.recent, 0, 1)
		}
		t.recent = append(t.recent, transfer{key: key, mode: "proxy_only", seen: now})
		shouldPersist = true
	}
	var snap []transfer
	var gen uint64
	if shouldPersist {
		t.lastPersist = now
		t.gen++
		gen = t.gen
		snap = slices.Clone(t.recent)
	}
	t.mu.Unlock()
	if shouldPersist {
		t.persist(snap, gen)
	}
}

func (t *transferTracker) annotate(live []emby.ActiveSession, now time.Time) {
	inStartupGrace := !t.startedAt.IsZero() && now.Sub(t.startedAt) < transferStartupGrace
	keys := make([]transferKey, len(live))
	for i, s := range live {
		keys[i] = transferKey{
			play:   strings.TrimSpace(s.PlaySessionID),
			item:   strings.TrimSpace(s.ItemID),
			user:   strings.TrimSpace(s.UserID),
			device: strings.TrimSpace(s.DeviceID),
			ip:     transferIP(s.RemoteIP),
		}
		if strings.EqualFold(s.PlayMethod, "Transcode") {
			live[i].TransferMode = "emby_transcode"
		} else if !s.IsSTRM {
			live[i].TransferMode = "emby"
		} else if inStartupGrace {
			live[i].TransferMode = "pending"
		} else {
			live[i].TransferMode = "direct_origin"
		}
	}

	t.mu.Lock()
	pruned := t.prune(now)
	renewed := false
	for i, key := range keys {
		match := t.find(key)
		if match < 0 {
			continue
		}
		entry := &t.recent[match]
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
		entry.seen = now
		renewed = true
		if live[i].TransferMode != "emby_transcode" {
			live[i].TransferMode = entry.mode
		}
	}
	shouldPersist := pruned || (renewed && now.Sub(t.lastPersist) >= transferPersistInterval)
	var snap []transfer
	var gen uint64
	if shouldPersist {
		t.lastPersist = now
		t.gen++
		gen = t.gen
		snap = slices.Clone(t.recent)
	}
	t.mu.Unlock()
	if shouldPersist {
		t.persist(snap, gen)
	}
}
