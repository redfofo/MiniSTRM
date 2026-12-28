package pan115

import (
	"context"
	"fmt"
	"strconv"
	"strings"
)

// Auth strategy constants controlling whether Cookie, Open API, or fallback is used.
const (
	StrategyAuto        = "auto"
	StrategyCookie      = "cookie"
	StrategyOpen        = "open"
	StrategyCookieFirst = "cookie_first"
	StrategyOpenFirst   = "open_first"

	OpDefault  = "default"
	OpUpload   = "upload"
	OpDownload = "download"
	OpFile     = "file"
)

// NormalizeAuthStrategy validates and normalizes a strategy string.
// Empty string normalizes to "auto".
func NormalizeAuthStrategy(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", StrategyAuto:
		return StrategyAuto, nil
	case StrategyCookie:
		return StrategyCookie, nil
	case StrategyOpen:
		return StrategyOpen, nil
	case StrategyCookieFirst, "cookie-first", "cookie_then_open":
		return StrategyCookieFirst, nil
	case StrategyOpenFirst, "open-first", "open_then_cookie":
		return StrategyOpenFirst, nil
	default:
		return "", fmt.Errorf("unsupported 115 auth strategy: %q (want cookie, open, cookie_first, open_first, or auto)", raw)
	}
}

// ResolveEffectiveStrategy chooses the operation strategy given an optional global/per-op override
// and the account's persisted auth_mode.
func ResolveEffectiveStrategy(override, accountMode string) string {
	ov, err := NormalizeAuthStrategy(override)
	if err == nil && ov != StrategyAuto {
		return ov
	}
	am, err := NormalizeAuthStrategy(accountMode)
	if err == nil && am != StrategyAuto {
		return am
	}
	return StrategyCookie
}

// WithFallback attaches a secondary client used when the primary mode fails.
func WithFallback(fb *Client) Option {
	return func(c *Client) {
		if fb != nil && fb != c {
			c.fallback = fb
		}
	}
}

// NewStrategyClient builds a single *Client reflecting strategy ("cookie", "open", "cookie_first", "open_first").
// When a preferred client is missing, *_first strategies gracefully use whichever client is available.
func NewStrategyClient(strategy string, cookieClient, openClient *Client) *Client {
	st := ResolveEffectiveStrategy(strategy, StrategyCookie)
	switch st {
	case StrategyOpen:
		return openClient
	case StrategyCookie:
		return cookieClient
	case StrategyOpenFirst:
		if openClient != nil && cookieClient != nil {
			openClient.fallback = cookieClient
			return openClient
		}
		if openClient != nil {
			return openClient
		}
		return cookieClient
	case StrategyCookieFirst:
		if cookieClient != nil && openClient != nil {
			cookieClient.fallback = openClient
			return cookieClient
		}
		if cookieClient != nil {
			return cookieClient
		}
		return openClient
	default:
		if cookieClient != nil {
			return cookieClient
		}
		return openClient
	}
}

// Strategy returns the active strategy label of this client ("cookie", "open", "cookie_first", "open_first").
func (c *Client) Strategy() string {
	if c == nil {
		return ""
	}
	if c.authMode == "open" {
		if c.fallback != nil {
			return StrategyOpenFirst
		}
		return StrategyOpen
	}
	if c.fallback != nil {
		return StrategyCookieFirst
	}
	return StrategyCookie
}

// SupportsLifeEvents reports whether this client or its fallback supports Cookie-only life events API.
func (c *Client) SupportsLifeEvents() bool {
	if c == nil {
		return false
	}
	if c.authMode != "open" {
		return true
	}
	return c.fallback != nil && c.fallback.authMode != "open"
}

func (c *Client) shouldFallback(ctx context.Context) bool {
	return c != nil && c.fallback != nil && ctx.Err() == nil
}

// FormatAccountRef encodes an account ID and operation type ("upload", "download", "file")
// for client factories that support dual-mode strategy resolution.
func FormatAccountRef(accountID int64, op string) string {
	op = strings.ToLower(strings.TrimSpace(op))
	if op == "" {
		op = OpDefault
	}
	return fmt.Sprintf("acct:%d:%s", accountID, op)
}

// ParseAccountRef parses "acct:<id>[:<op>]" references.
func ParseAccountRef(ref string) (accountID int64, op string, ok bool) {
	if !strings.HasPrefix(ref, "acct:") {
		return 0, "", false
	}
	rest := strings.TrimPrefix(ref, "acct:")
	idStr, opPart, _ := strings.Cut(rest, ":")
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil || id <= 0 {
		return 0, "", false
	}
	if opPart == "" {
		opPart = OpDefault
	}
	return id, opPart, true
}
