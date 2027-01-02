package emby

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	nonSTRMSentinel   = "__NON_STRM__"
	itemCacheTTL      = 5 * time.Minute
	negativeCacheTTL  = time.Minute
	deviceUserTTL     = 60 * time.Second
	userNameTTL       = 10 * time.Minute
	maxCacheEntries   = 1024
)

type cacheEntry struct {
	value     string
	expiresAt time.Time
}

// PathMapping maps an Emby-visible path prefix to a 115 cloud path prefix for deletion webhooks.
type PathMapping struct {
	EmbyPrefix  string
	CloudPrefix string
}

// CacheStats reports current in-memory Emby resolution cache counts.
type CacheStats struct {
	PickCodeEntries   int `json:"pickcode_entries"`
	DeviceUserEntries int `json:"device_user_entries"`
}

// Client is a pooled, thread-safe Emby API client with hot-reloadable configuration and TTL caches.
type Client struct {
	httpClient *http.Client
	logger     *slog.Logger

	mu           sync.RWMutex
	baseURL      string
	apiKey       string
	pathMappings []PathMapping

	cacheMu     sync.Mutex
	itemCache   map[string]cacheEntry
	deviceUsers map[string]cacheEntry
	userNames   map[string]cacheEntry
}

// NewClient constructs a pooled Emby API client (ignores HTTP_PROXY env vars for LAN reliability).
func NewClient(baseURL, apiKey, rawMappings string, logger *slog.Logger) *Client {
	if logger == nil {
		logger = slog.Default()
	}
	tr := &http.Transport{
		Proxy:               nil,
		MaxIdleConns:        32,
		MaxIdleConnsPerHost: 16,
		IdleConnTimeout:     90 * time.Second,
	}
	c := &Client{
		httpClient:  &http.Client{Transport: tr, Timeout: 10 * time.Second},
		logger:      logger.With("logger", "ministrm.emby"),
		itemCache:   make(map[string]cacheEntry),
		deviceUsers: make(map[string]cacheEntry),
		userNames:   make(map[string]cacheEntry),
	}
	c.SetConfig(baseURL, apiKey, rawMappings)
	return c
}

// HTTPClient exposes the pooled transport client for internal Emby proxying (e.g. PlaybackInfo).
func (c *Client) HTTPClient() *http.Client {
	return c.httpClient
}

// SetConfig atomically updates Emby URL, API key, and local->Emby path mappings.
func (c *Client) SetConfig(baseURL, apiKey, rawMappings string) {
	trimmedURL := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	trimmedKey := strings.TrimSpace(apiKey)
	mappings := ParsePathMappings(rawMappings)

	c.mu.Lock()
	urlChanged := c.baseURL != trimmedURL || c.apiKey != trimmedKey
	c.baseURL = trimmedURL
	c.apiKey = trimmedKey
	c.pathMappings = mappings
	c.mu.Unlock()

	if urlChanged {
		c.ClearCaches()
	}
}

// Config returns the active (baseURL, apiKey).
func (c *Client) Config() (string, string) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.baseURL, c.apiKey
}

// Configured reports whether both Emby URL and API key are set.
func (c *Client) Configured() bool {
	u, k := c.Config()
	return u != "" && k != ""
}

// ClearCaches drops cached item->STRM and device->user lookups.
func (c *Client) ClearCaches() int {
	c.cacheMu.Lock()
	defer c.cacheMu.Unlock()
	n := len(c.itemCache) + len(c.deviceUsers) + len(c.userNames)
	c.itemCache = make(map[string]cacheEntry)
	c.deviceUsers = make(map[string]cacheEntry)
	c.userNames = make(map[string]cacheEntry)
	return n
}

// CacheStats returns the number of currently stored unexpired cache entries.
func (c *Client) CacheStats() CacheStats {
	now := time.Now()
	c.cacheMu.Lock()
	defer c.cacheMu.Unlock()
	pc := 0
	for k, e := range c.itemCache {
		if now.After(e.expiresAt) {
			delete(c.itemCache, k)
			continue
		}
		pc++
	}
	du := 0
	for k, e := range c.deviceUsers {
		if now.After(e.expiresAt) {
			delete(c.deviceUsers, k)
			continue
		}
		du++
	}
	return CacheStats{PickCodeEntries: pc, DeviceUserEntries: du}
}

// ResolveItemSTRMURL resolves the raw STRM Path for (itemID, mediaSourceID) with TTL caching.
func (c *Client) ResolveItemSTRMURL(ctx context.Context, itemID, mediaSourceID string) (string, bool) {
	baseURL, apiKey := c.Config()
	if baseURL == "" || apiKey == "" || itemID == "" {
		return "", false
	}
	cacheKey := itemID + "|" + strings.ToLower(mediaSourceID)
	now := time.Now()

	c.cacheMu.Lock()
	if ent, ok := c.itemCache[cacheKey]; ok {
		if now.Before(ent.expiresAt) {
			c.cacheMu.Unlock()
			if ent.value == nonSTRMSentinel {
				return "", false
			}
			return ent.value, true
		}
		delete(c.itemCache, cacheKey)
	}
	c.cacheMu.Unlock()

	endpoint := fmt.Sprintf("%s/Items?Ids=%s&Fields=Path,MediaSources", baseURL, url.QueryEscape(itemID))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", false
	}
	req.Header.Set("X-Emby-Token", apiKey)
	resp, err := c.httpClient.Do(req)
	if err != nil || resp.StatusCode >= 400 {
		if resp != nil {
			_ = resp.Body.Close()
		}
		return "", false
	}
	defer resp.Body.Close()

	var payload struct {
		Items []struct {
			Path         string `json:"Path"`
			MediaSources []struct {
				ID   string `json:"Id"`
				Path string `json:"Path"`
			} `json:"MediaSources"`
		} `json:"Items"`
	}
	if json.NewDecoder(resp.Body).Decode(&payload) != nil || len(payload.Items) == 0 {
		c.setItemCache(cacheKey, nonSTRMSentinel, negativeCacheTTL)
		return "", false
	}
	it := payload.Items[0]
	var selected string
	if mediaSourceID != "" {
		for _, ms := range it.MediaSources {
			if strings.EqualFold(ms.ID, mediaSourceID) && ms.Path != "" {
				selected = ms.Path
				break
			}
		}
	}
	if selected == "" {
		for _, ms := range it.MediaSources {
			if ms.Path != "" {
				selected = ms.Path
				break
			}
		}
	}
	if selected == "" {
		selected = it.Path
	}
	if selected == "" {
		c.setItemCache(cacheKey, nonSTRMSentinel, negativeCacheTTL)
		return "", false
	}
	c.setItemCache(cacheKey, selected, itemCacheTTL)
	return selected, true
}

func (c *Client) setItemCache(key, value string, ttl time.Duration) {
	c.cacheMu.Lock()
	defer c.cacheMu.Unlock()
	if len(c.itemCache) >= maxCacheEntries {
		for k := range c.itemCache {
			delete(c.itemCache, k)
			break
		}
	}
	c.itemCache[key] = cacheEntry{value: value, expiresAt: time.Now().Add(ttl)}
}

// ResolveDeviceUser looks up the Emby UserId currently signed in on deviceID via /emby/Sessions.
// Returns "" if multiple distinct users share the same device (conservative: never guess an account).
func (c *Client) ResolveDeviceUser(ctx context.Context, deviceID string) string {
	deviceID = strings.TrimSpace(deviceID)
	baseURL, apiKey := c.Config()
	if deviceID == "" || baseURL == "" || apiKey == "" {
		return ""
	}
	key := strings.ToLower(deviceID)
	now := time.Now()

	c.cacheMu.Lock()
	if ent, ok := c.deviceUsers[key]; ok {
		if now.Before(ent.expiresAt) {
			c.cacheMu.Unlock()
			return ent.value
		}
		delete(c.deviceUsers, key)
	}
	c.cacheMu.Unlock()

	endpoint := fmt.Sprintf("%s/emby/Sessions?DeviceId=%s", baseURL, url.QueryEscape(deviceID))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return ""
	}
	req.Header.Set("X-Emby-Token", apiKey)
	resp, err := c.httpClient.Do(req)
	if err != nil || resp.StatusCode >= 400 {
		if resp != nil {
			_ = resp.Body.Close()
		}
		return ""
	}
	defer resp.Body.Close()

	var sessions []struct {
		DeviceID string `json:"DeviceId"`
		UserID   string `json:"UserId"`
		UserName string `json:"UserName"`
	}
	if json.NewDecoder(resp.Body).Decode(&sessions) != nil {
		return ""
	}
	seen := make(map[string]string)
	for _, s := range sessions {
		uid := strings.TrimSpace(s.UserID)
		if strings.EqualFold(strings.TrimSpace(s.DeviceID), deviceID) && uid != "" {
			if _, ok := seen[uid]; !ok || seen[uid] == "" {
				seen[uid] = strings.TrimSpace(s.UserName)
			}
		}
	}
	userID := ""
	if len(seen) == 1 {
		for u, name := range seen {
			userID = u
			if name != "" {
				c.setUserName(u, name, userNameTTL)
			}
		}
	}
	c.cacheMu.Lock()
	if len(c.deviceUsers) >= maxCacheEntries {
		for k := range c.deviceUsers {
			delete(c.deviceUsers, k)
			break
		}
	}
	c.deviceUsers[key] = cacheEntry{value: userID, expiresAt: time.Now().Add(deviceUserTTL)}
	c.cacheMu.Unlock()
	return userID
}

func (c *Client) setUserName(userID, userName string, ttl time.Duration) {
	key := strings.ToLower(strings.TrimSpace(userID))
	if key == "" {
		return
	}
	c.cacheMu.Lock()
	defer c.cacheMu.Unlock()
	if len(c.userNames) >= maxCacheEntries {
		for k := range c.userNames {
			delete(c.userNames, k)
			break
		}
	}
	c.userNames[key] = cacheEntry{value: strings.TrimSpace(userName), expiresAt: time.Now().Add(ttl)}
}

// ResolveUserName looks up an Emby user's display name with TTL caching.
func (c *Client) ResolveUserName(ctx context.Context, userID string) string {
	userID = strings.TrimSpace(userID)
	baseURL, apiKey := c.Config()
	if userID == "" || baseURL == "" || apiKey == "" {
		return ""
	}
	key := strings.ToLower(userID)
	now := time.Now()

	c.cacheMu.Lock()
	if ent, ok := c.userNames[key]; ok {
		if now.Before(ent.expiresAt) {
			c.cacheMu.Unlock()
			return ent.value
		}
		delete(c.userNames, key)
	}
	c.cacheMu.Unlock()

	endpoint := fmt.Sprintf("%s/emby/Users/%s", baseURL, url.PathEscape(userID))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return ""
	}
	req.Header.Set("X-Emby-Token", apiKey)
	resp, err := c.httpClient.Do(req)
	if err != nil || resp.StatusCode >= 400 {
		if resp != nil {
			_ = resp.Body.Close()
		}
		c.setUserName(userID, "", negativeCacheTTL)
		return ""
	}
	defer resp.Body.Close()

	var user struct {
		Name string `json:"Name"`
	}
	if json.NewDecoder(resp.Body).Decode(&user) != nil {
		c.setUserName(userID, "", negativeCacheTTL)
		return ""
	}
	name := strings.TrimSpace(user.Name)
	ttl := userNameTTL
	if name == "" {
		ttl = negativeCacheTTL
	}
	c.setUserName(userID, name, ttl)
	return name
}

// RefreshDirectories notifies Emby of updated local STRM directories,
// falling back to a full library refresh if targeted notification fails.
func (c *Client) RefreshDirectories(ctx context.Context, localDirs []string) string {
	baseURL, apiKey := c.Config()
	if baseURL == "" || apiKey == "" || len(localDirs) == 0 {
		return "skipped"
	}
	type updateItem struct {
		Path       string `json:"Path"`
		UpdateType string `json:"UpdateType"`
	}
	seen := make(map[string]struct{})
	updates := make([]updateItem, 0, len(localDirs))
	for _, raw := range localDirs {
		normalized := normalizeSlashPath(raw)
		if normalized == "" {
			continue
		}
		if _, dup := seen[normalized]; dup {
			continue
		}
		seen[normalized] = struct{}{}
		updates = append(updates, updateItem{Path: normalized, UpdateType: "Modified"})
	}
	if len(updates) > 0 {
		body, _ := json.Marshal(map[string]any{"Updates": updates})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/emby/Library/Media/Updated", bytes.NewReader(body))
		if err == nil {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Emby-Token", apiKey)
			if resp, rerr := c.httpClient.Do(req); rerr == nil {
				_ = resp.Body.Close()
				if resp.StatusCode < 400 {
					c.logger.Info("已触发 Emby 定向目录刷新", "dirs", len(updates))
					return "targeted"
				}
			}
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/emby/Library/Refresh", nil)
	if err != nil {
		return "failed"
	}
	req.Header.Set("X-Emby-Token", apiKey)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		c.logger.Warn("Emby 媒体库刷新失败", "error", err)
		return "failed"
	}
	_ = resp.Body.Close()
	if resp.StatusCode >= 400 {
		c.logger.Warn("Emby 媒体库刷新返回异常状态", "status", resp.StatusCode)
		return "failed"
	}
	c.logger.Info("已降级触发 Emby 全量媒体库刷新")
	return "full"
}

// ActiveSession describes a live Emby playback session for dashboard cards.
type ActiveSession struct {
	ID              string  `json:"id"`
	PlaySessionID   string  `json:"-"`
	DeviceID        string  `json:"-"`
	TransferMode    string  `json:"transfer_mode,omitempty"`
	ItemID          string  `json:"item_id"`
	Title           string  `json:"title"`
	Subtitle        string  `json:"subtitle"`
	ItemType        string  `json:"item_type"`
	MediaPath       string  `json:"media_path"`
	IsSTRM          bool    `json:"is_strm"`
	Client          string  `json:"client"`
	DeviceName      string  `json:"device_name"`
	UserID          string  `json:"user_id,omitempty"`
	UserName        string  `json:"user_name"`
	UserAvatarTag   string  `json:"user_avatar_tag,omitempty"`
	RemoteIP        string  `json:"remote_ip"`
	IsLocal         bool    `json:"is_local"`
	IsPaused        bool    `json:"is_paused"`
	PositionSeconds float64 `json:"position_seconds"`
	DurationSeconds float64 `json:"duration_seconds"`
	Percent         float64 `json:"percent"`
	Bitrate         int64   `json:"bitrate"`
	VideoCodec      string  `json:"video_codec"`
	VideoResolution string  `json:"video_resolution"`
	AudioCodec      string  `json:"audio_codec"`
	AudioLanguage   string  `json:"audio_language"`
	AudioChannels   string  `json:"audio_channels"`
	PlayMethod      string  `json:"play_method"`
	Container       string  `json:"container"`
	HasPoster       bool    `json:"has_poster"`
	PosterItemID    string  `json:"poster_item_id"`
	PosterTag       string  `json:"poster_tag"`
	BackdropItemID  string  `json:"backdrop_item_id,omitempty"`
	BackdropTag     string  `json:"backdrop_tag,omitempty"`
	BackdropType    string  `json:"backdrop_type,omitempty"`
}

// ActiveSessions returns currently playing Emby sessions.
func (c *Client) ActiveSessions(ctx context.Context) ([]ActiveSession, error) {
	baseURL, apiKey := c.Config()
	if baseURL == "" || apiKey == "" {
		return []ActiveSession{}, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/emby/Sessions", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Emby-Token", apiKey)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("emby sessions HTTP %d", resp.StatusCode)
	}

	var raw []struct {
		ID                  string `json:"Id"`
		DeviceID            string `json:"DeviceId"`
		PlaySessionID       string `json:"PlaySessionId"`
		Client              string `json:"Client"`
		DeviceName          string `json:"DeviceName"`
		UserID              string `json:"UserId"`
		UserName            string `json:"UserName"`
		UserPrimaryImageTag string `json:"UserPrimaryImageTag"`
		RemoteEndPoint      string `json:"RemoteEndPoint"`
		PlayState          struct {
			PlaySessionID string `json:"PlaySessionId"`
			IsPaused      bool   `json:"IsPaused"`
			PositionTicks int64  `json:"PositionTicks"`
			PlayMethod    string `json:"PlayMethod"`
		} `json:"PlayState"`
		NowPlayingItem *struct {
			ID                    string            `json:"Id"`
			Name                  string            `json:"Name"`
			Type                  string            `json:"Type"`
			SeriesName            string            `json:"SeriesName"`
			SeriesID              string            `json:"SeriesId"`
			SeriesPrimaryImageTag string            `json:"SeriesPrimaryImageTag"`
			ParentIndexNumber     int               `json:"ParentIndexNumber"`
			IndexNumber           int               `json:"IndexNumber"`
			ProductionYear        int               `json:"ProductionYear"`
			Path                  string            `json:"Path"`
			Container             string            `json:"Container"`
			RunTimeTicks          int64             `json:"RunTimeTicks"`
			ImageTags               map[string]string `json:"ImageTags"`
			BackdropImageTags       []string          `json:"BackdropImageTags"`
			ParentBackdropItemID    string            `json:"ParentBackdropItemId"`
			ParentBackdropImageTags []string          `json:"ParentBackdropImageTags"`
			MediaSources            []struct {
				Path         string `json:"Path"`
				Bitrate      int64  `json:"Bitrate"`
				Container    string `json:"Container"`
				MediaStreams []struct {
					Type     string `json:"Type"`
					Codec    string `json:"Codec"`
					Width    int    `json:"Width"`
					Height   int    `json:"Height"`
					Language string `json:"Language"`
					Channels int    `json:"Channels"`
					BitRate  int64  `json:"BitRate"`
					IsDefault bool  `json:"IsDefault"`
				} `json:"MediaStreams"`
			} `json:"MediaSources"`
			MediaStreams []struct {
				Type      string `json:"Type"`
				Codec     string `json:"Codec"`
				Width     int    `json:"Width"`
				Height    int    `json:"Height"`
				Language  string `json:"Language"`
				Channels  int    `json:"Channels"`
				BitRate   int64  `json:"BitRate"`
				IsDefault bool   `json:"IsDefault"`
			} `json:"MediaStreams"`
		} `json:"NowPlayingItem"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		return nil, err
	}
	out := make([]ActiveSession, 0)
	for _, s := range raw {
		it := s.NowPlayingItem
		if it == nil || it.ID == "" {
			continue
		}
		title := it.Name
		subtitle := ""
		if it.SeriesName != "" {
			title = it.SeriesName
			if it.ParentIndexNumber > 0 || it.IndexNumber > 0 {
				subtitle = fmt.Sprintf("S%02dE%02d", it.ParentIndexNumber, it.IndexNumber)
				if it.Name != "" {
					subtitle += " · " + it.Name
				}
			} else {
				subtitle = it.Name
			}
		} else if it.ProductionYear > 0 {
			subtitle = fmt.Sprintf("%d", it.ProductionYear)
		}
		mediaPath := it.Path
		container := it.Container
		var bitrate int64
		streams := it.MediaStreams
		if len(it.MediaSources) > 0 {
			ms := it.MediaSources[0]
			if ms.Path != "" {
				mediaPath = ms.Path
			}
			if ms.Container != "" {
				container = ms.Container
			}
			bitrate = ms.Bitrate
			if len(ms.MediaStreams) > 0 {
				streams = ms.MediaStreams
			}
		}
		var videoCodec, videoRes, audioCodec, audioLang, audioCh string
		for _, st := range streams {
			switch strings.ToLower(st.Type) {
			case "video":
				if videoCodec == "" {
					videoCodec = strings.ToUpper(st.Codec)
					videoRes = formatResolution(st.Width, st.Height)
					if bitrate == 0 && st.BitRate > 0 {
						bitrate = st.BitRate
					}
				}
			case "audio":
				if audioCodec == "" || st.IsDefault {
					audioCodec = strings.ToUpper(st.Codec)
					audioLang = st.Language
					audioCh = formatAudioChannels(st.Channels)
				}
			}
		}
		posSec := float64(s.PlayState.PositionTicks) / 10_000_000.0
		durSec := float64(it.RunTimeTicks) / 10_000_000.0
		pct := 0.0
		if durSec > 0 {
			pct = posSec / durSec * 100
			if pct > 100 {
				pct = 100
			}
		}
		posterItemID := it.ID
		posterTag := it.ImageTags["Primary"]
		// Prefer Series vertical poster (2:3) for episodes so the portrait card box doesn't crop 16:9 stills.
		if strings.EqualFold(it.Type, "Episode") && it.SeriesID != "" && it.SeriesPrimaryImageTag != "" {
			posterItemID = it.SeriesID
			posterTag = it.SeriesPrimaryImageTag
		} else if posterTag == "" && it.SeriesID != "" && it.SeriesPrimaryImageTag != "" {
			posterItemID = it.SeriesID
			posterTag = it.SeriesPrimaryImageTag
		}

		var backdropItemID, backdropTag, backdropType string
		if strings.EqualFold(it.Type, "Episode") && it.ImageTags["Primary"] != "" {
			backdropItemID = it.ID
			backdropTag = it.ImageTags["Primary"]
			backdropType = "Primary"
		} else if len(it.BackdropImageTags) > 0 && it.BackdropImageTags[0] != "" {
			backdropItemID = it.ID
			backdropTag = it.BackdropImageTags[0]
			backdropType = "Backdrop"
		} else if it.ParentBackdropItemID != "" && len(it.ParentBackdropImageTags) > 0 && it.ParentBackdropImageTags[0] != "" {
			backdropItemID = it.ParentBackdropItemID
			backdropTag = it.ParentBackdropImageTags[0]
			backdropType = "Backdrop"
		} else if it.ImageTags["Primary"] != "" {
			backdropItemID = it.ID
			backdropTag = it.ImageTags["Primary"]
			backdropType = "Primary"
		}

		playSessionID := s.PlayState.PlaySessionID
		if playSessionID == "" {
			playSessionID = s.PlaySessionID
		}
		if s.UserID != "" && s.UserName != "" {
			c.setUserName(s.UserID, s.UserName, userNameTTL)
		}
		out = append(out, ActiveSession{
			ID:              s.ID,
			PlaySessionID:   playSessionID,
			DeviceID:        s.DeviceID,
			ItemID:          it.ID,
			Title:           title,
			Subtitle:        subtitle,
			ItemType:        it.Type,
			MediaPath:       mediaPath,
			IsSTRM:          strings.HasSuffix(strings.ToLower(it.Path), ".strm") || strings.HasSuffix(strings.ToLower(mediaPath), ".strm"),
			Client:          s.Client,
			DeviceName:      s.DeviceName,
			UserID:          s.UserID,
			UserName:        s.UserName,
			UserAvatarTag:   s.UserPrimaryImageTag,
			RemoteIP:        s.RemoteEndPoint,
			IsLocal:         isPrivateIP(s.RemoteEndPoint),
			IsPaused:        s.PlayState.IsPaused,
			PositionSeconds: posSec,
			DurationSeconds: durSec,
			Percent:         pct,
			Bitrate:         bitrate,
			VideoCodec:      videoCodec,
			VideoResolution: videoRes,
			AudioCodec:      audioCodec,
			AudioLanguage:   audioLang,
			AudioChannels:   audioCh,
			PlayMethod:      s.PlayState.PlayMethod,
			Container:       container,
			HasPoster:       posterTag != "",
			PosterItemID:    posterItemID,
			PosterTag:       posterTag,
			BackdropItemID:  backdropItemID,
			BackdropTag:     backdropTag,
			BackdropType:    backdropType,
		})
	}
	return out, nil
}

// FetchItemImage fetches an Emby item's Primary or Backdrop thumbnail without exposing the API key.
func (c *Client) FetchItemImage(ctx context.Context, itemID, imageType, tag string) ([]byte, string, error) {
	baseURL, apiKey := c.Config()
	if baseURL == "" || apiKey == "" || itemID == "" {
		return nil, "", fmt.Errorf("emby unavailable")
	}
	kind := "Primary"
	maxWidth := 320
	if strings.EqualFold(imageType, "Backdrop") {
		kind = "Backdrop"
		maxWidth = 640
	}
	endpoint := fmt.Sprintf("%s/emby/Items/%s/Images/%s?maxWidth=%d&quality=85", baseURL, url.PathEscape(itemID), kind, maxWidth)
	if tag != "" {
		endpoint += "&tag=" + url.QueryEscape(tag)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("X-Emby-Token", apiKey)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, "", fmt.Errorf("emby poster HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return nil, "", err
	}
	ct := resp.Header.Get("Content-Type")
	if ct == "" {
		ct = "image/jpeg"
	}
	return data, ct, nil
}

// FetchUserAvatar fetches an Emby user's Primary avatar thumbnail without exposing the API key.
func (c *Client) FetchUserAvatar(ctx context.Context, userID, tag string) ([]byte, string, error) {
	baseURL, apiKey := c.Config()
	if baseURL == "" || apiKey == "" || userID == "" {
		return nil, "", fmt.Errorf("emby unavailable")
	}
	endpoint := fmt.Sprintf("%s/emby/Users/%s/Images/Primary?maxWidth=96&quality=85", baseURL, url.PathEscape(userID))
	if tag != "" {
		endpoint += "&tag=" + url.QueryEscape(tag)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("X-Emby-Token", apiKey)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, "", fmt.Errorf("emby user avatar HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	if err != nil {
		return nil, "", err
	}
	ct := resp.Header.Get("Content-Type")
	if ct == "" {
		ct = "image/jpeg"
	}
	return data, ct, nil
}

func formatResolution(w, h int) string {
	switch {
	case w >= 3800 || h >= 2100:
		return "4K"
	case w >= 2500 || h >= 1400:
		return "1440p"
	case w >= 1900 || h >= 1000:
		return "1080p"
	case w >= 1200 || h >= 700:
		return "720p"
	case h > 0:
		return fmt.Sprintf("%dp", h)
	default:
		return ""
	}
}

func formatAudioChannels(ch int) string {
	switch ch {
	case 1:
		return "Mono"
	case 2:
		return "Stereo"
	case 6:
		return "5.1"
	case 8:
		return "7.1"
	default:
		if ch > 0 {
			return fmt.Sprintf("%dch", ch)
		}
		return ""
	}
}

func isPrivateIP(raw string) bool {
	s := strings.TrimSpace(raw)
	if s == "" {
		return true
	}
	if host, _, err := net.SplitHostPort(s); err == nil {
		s = host
	}
	ip := net.ParseIP(s)
	if ip == nil {
		return false
	}
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast()
}

// ParsePathMappings parses "embyPrefix=cloudPrefix" entries separated by newline, semicolon, or comma.
func ParsePathMappings(raw string) []PathMapping {
	fields := strings.FieldsFunc(raw, func(r rune) bool {
		return r == '\n' || r == ';' || r == ','
	})
	out := make([]PathMapping, 0, len(fields))
	for _, f := range fields {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		lhs, rhs, ok := strings.Cut(f, "=")
		if !ok {
			continue
		}
		ep := normalizeSlashPath(lhs)
		cp := normalizeSlashPath(rhs)
		if ep != "" && cp != "" {
			out = append(out, PathMapping{EmbyPrefix: ep, CloudPrefix: cp})
		}
	}
	return out
}

// MapEmbyToCloud replaces an Emby notification path prefix with the configured 115 cloud path prefix.
// PathMappings returns a snapshot of configured Emby->115 path mappings.
func (c *Client) PathMappings() []PathMapping {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]PathMapping, len(c.pathMappings))
	copy(out, c.pathMappings)
	return out
}

func (c *Client) MapEmbyToCloud(embyPath string) (string, bool) {
	p := normalizeSlashPath(embyPath)
	c.mu.RLock()
	mappings := c.pathMappings
	c.mu.RUnlock()
	for _, m := range mappings {
		if p == m.EmbyPrefix || strings.HasPrefix(p, m.EmbyPrefix+"/") {
			rel := strings.TrimPrefix(p, m.EmbyPrefix)
			if m.CloudPrefix == "/" {
				if rel == "" {
					return "/", true
				}
				return rel, true
			}
			return m.CloudPrefix + rel, true
		}
	}
	return "", false
}

func normalizeSlashPath(raw string) string {
	s := strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/")
	if s == "" {
		return ""
	}
	if s != "/" {
		s = strings.TrimRight(filepath.ToSlash(s), "/")
	}
	return s
}

// IsDeletionEvent reports whether an Emby webhook event name denotes item removal.
func IsDeletionEvent(event string) bool {
	e := strings.ToLower(strings.TrimSpace(event))
	if e == "" {
		return false
	}
	return strings.Contains(e, "delete") || strings.Contains(e, "removed") || e == "library.deleted"
}

// DeletionTarget represents one item path extracted from an Emby deletion webhook.
type DeletionTarget struct {
	Path     string
	ItemType string
	IsFolder bool
}

// ExtractDeletionTargets pulls item paths and folder hints out of Emby native or Scripter-X webhook JSON payloads.
func ExtractDeletionTargets(payload map[string]any) []DeletionTarget {
	seen := make(map[string]struct{})
	var out []DeletionTarget
	add := func(raw, itemType string, isFolder bool) {
		p := strings.TrimSpace(raw)
		if p == "" {
			return
		}
		lp := strings.ToLower(p)
		if strings.HasPrefix(lp, "http://") || strings.HasPrefix(lp, "https://") {
			return
		}
		if _, dup := seen[p]; dup {
			return
		}
		seen[p] = struct{}{}
		out = append(out, DeletionTarget{
			Path:     p,
			ItemType: strings.TrimSpace(itemType),
			IsFolder: isFolder,
		})
	}
	boolField := func(m map[string]any, keys ...string) bool {
		for _, k := range keys {
			if b, ok := m[k].(bool); ok {
				return b
			}
		}
		return false
	}
	strField := func(m map[string]any, keys ...string) string {
		for _, k := range keys {
			if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
		return ""
	}
	rootType := strField(payload, "ItemType", "Type", "type")
	rootFolder := boolField(payload, "IsFolder", "isFolder")
	add(strField(payload, "Path", "path"), rootType, rootFolder)

	if item, ok := payload["Item"].(map[string]any); ok {
		itemType := strField(item, "Type", "ItemType", "type")
		isFolder := boolField(item, "IsFolder", "isFolder")
		add(strField(item, "Path", "path"), itemType, isFolder)
		if sources, ok := item["MediaSources"].([]any); ok {
			for _, src := range sources {
				if m, ok := src.(map[string]any); ok {
					add(strField(m, "Path", "path"), itemType, false)
				}
			}
		}
	}
	if list, ok := payload["Items"].([]any); ok {
		for _, entry := range list {
			if m, ok := entry.(map[string]any); ok {
				add(strField(m, "Path", "path"), strField(m, "Type", "ItemType", "type"), boolField(m, "IsFolder", "isFolder"))
			}
		}
	}
	return out
}
