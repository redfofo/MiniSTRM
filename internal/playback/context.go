package playback

import (
	"crypto/sha256"
	"encoding/hex"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"strings"

	"ministrm/internal/config"
)

var authParamRE = regexp.MustCompile(`(?i)([A-Za-z_]+)\s*=\s*"([^"]*)"`)

// RequestIdentity captures safe client identification fields for logs and proxy headers.
type RequestIdentity struct {
	ClientIP       string
	PeerIP         string
	IPSource       string
	UserAgent      string
	EmbyClient     string
	EmbyDeviceName string
	EmbyDeviceID   string
}

// PlaybackRequestContext is the transport-neutral context passed into PlaybackService.
type PlaybackRequestContext struct {
	Method        string
	Identity      RequestIdentity
	UserAgent     string
	UserIdentity  string
	EmbyUserID    string
	EmbyToken     string
	MediaSourceID string
	PlaySessionID string
	ClientName    string
	ViaProxy      bool
}

// BuildContext parses playback identity headers and query parameters, honoring forwarded IPs
// strictly from loopback or configured trusted proxy networks.
func BuildContext(r *http.Request, trustedProxies string, defaultUA string) PlaybackRequestContext {
	peerIP := r.RemoteAddr
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		peerIP = host
	}
	clientIP := peerIP
	ipSource := "peer"

	if isTrustedPeer(peerIP, trustedProxies) {
		if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
			// Walk right-to-left skipping trusted proxies and loopback hops; use the first valid untrusted IP.
			parts := strings.Split(xff, ",")
			resolved := ""
			for i := len(parts) - 1; i >= 0; i-- {
				cand := strings.TrimSpace(parts[i])
				addr, err := netip.ParseAddr(cand)
				if err != nil {
					continue
				}
				norm := addr.Unmap().String()
				if !isTrustedPeer(norm, trustedProxies) {
					resolved = norm
					break
				}
			}
			if resolved != "" {
				clientIP = resolved
				ipSource = "x-forwarded-for"
			}
		} else if xri := strings.TrimSpace(r.Header.Get("X-Real-IP")); xri != "" {
			if addr, err := netip.ParseAddr(xri); err == nil {
				clientIP = addr.Unmap().String()
				ipSource = "x-real-ip"
			}
		}
	}

	authHeader := r.Header.Get("X-Emby-Authorization")
	if authHeader == "" {
		authHeader = r.Header.Get("Authorization")
	}
	authParams := parseAuthParams(authHeader)

	qGet := func(names ...string) string {
		q := r.URL.Query()
		for k, vals := range q {
			lk := strings.ToLower(k)
			for _, name := range names {
				if lk == strings.ToLower(name) && len(vals) > 0 && strings.TrimSpace(vals[0]) != "" {
					return strings.TrimSpace(vals[0])
				}
			}
		}
		return ""
	}
	firstNonEmpty := func(vals ...string) string {
		for _, v := range vals {
			if strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v)
			}
		}
		return ""
	}

	ua := r.Header.Get("User-Agent")
	if ua == "" {
		ua = defaultUA
	}
	embyClient := firstNonEmpty(r.Header.Get("X-Emby-Client"), qGet("x-emby-client"), authParams["client"])
	deviceName := firstNonEmpty(r.Header.Get("X-Emby-Device-Name"), qGet("x-emby-device-name"), authParams["device"])
	deviceID := firstNonEmpty(r.Header.Get("X-Emby-Device-Id"), qGet("deviceid", "device_id", "x-emby-device-id"), authParams["deviceid"])
	embyUserID := firstNonEmpty(qGet("userid", "user_id", "x-emby-userid"), r.Header.Get("X-Emby-UserId"), r.Header.Get("X-Emby-User-Id"), authParams["userid"])
	embyToken := firstNonEmpty(qGet("api_key", "x-emby-token"), r.Header.Get("X-Emby-Token"), authParams["token"])
	playSessionID := firstNonEmpty(qGet("playsessionid", "play_session_id"), r.Header.Get("X-Emby-PlaySessionId"))
	mediaSourceID := firstNonEmpty(qGet("mediasourceid", "media_source_id"))

	userIdentity := ""
	switch {
	case embyUserID != "":
		sum := sha256.Sum256([]byte(embyUserID))
		userIdentity = "user:" + hex.EncodeToString(sum[:])
	case embyToken != "":
		sum := sha256.Sum256([]byte(embyToken))
		userIdentity = "token:" + hex.EncodeToString(sum[:])
	default:
		key := deviceID
		if key == "" {
			key = "anonymous"
		}
		sum := sha256.Sum256([]byte(key))
		userIdentity = "device:" + hex.EncodeToString(sum[:])
	}

	clientName := firstNonEmpty(embyClient, deviceName, ua, "unknown")
	return PlaybackRequestContext{
		Method: r.Method,
		Identity: RequestIdentity{
			ClientIP:       clientIP,
			PeerIP:         peerIP,
			IPSource:       ipSource,
			UserAgent:      ua,
			EmbyClient:     embyClient,
			EmbyDeviceName: deviceName,
			EmbyDeviceID:   deviceID,
		},
		UserAgent:     ua,
		UserIdentity:  userIdentity,
		EmbyUserID:    embyUserID,
		EmbyToken:     embyToken,
		MediaSourceID: mediaSourceID,
		PlaySessionID: playSessionID,
		ClientName:    clientName,
	}
}

func parseAuthParams(header string) map[string]string {
	out := make(map[string]string)
	for _, m := range authParamRE.FindAllStringSubmatch(header, -1) {
		if len(m) == 3 {
			out[strings.ToLower(m[1])] = m[2]
		}
	}
	return out
}

func isTrustedPeer(peerIP, trustedConfig string) bool {
	addr, err := netip.ParseAddr(peerIP)
	if err != nil {
		return false
	}
	addr = addr.Unmap()
	if addr.IsLoopback() {
		return true
	}
	prefixes, err := config.ParseTrustedProxyPrefixes(trustedConfig)
	if err != nil {
		return false
	}
	for _, p := range prefixes {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}
