package pan115

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultWebAPI  = "https://webapi.115.com"
	defaultProAPI  = "https://proapi.115.com"
	defaultUplbAPI = "https://uplb.115.com"
	defaultQRAPI   = "https://qrcodeapi.115.com"
	defaultMyAPI   = "https://my.115.com"
)

var uidCookieRE = regexp.MustCompile(`(?i)\bUID=(\d+)_`)

// Endpoints overrides upstream 115 origins (primarily for httptest mocking).
type Endpoints struct {
	WebAPI  string
	ProAPI  string
	UplbAPI string
	QRAPI   string
	MyAPI   string
}

// Client is MiniSTRM's Go client for 115 cloud storage APIs (supports both Cookie and official Open API).
type Client struct {
	httpClient  *http.Client
	authMode    string // "cookie" or "open"
	cookie      string
	appID       string
	accessTok   string
	refreshTok  string
	expiresAt   int64
	onRefresh   func(accessToken, refreshToken string, expiresAt int64)
	tokMu       sync.Mutex
	userID      string
	userAgent   string
	endpoints   Endpoints
	// PayloadHook optionally encodes/decodes encrypted proapi/upload payloads (Cookie mode).
	PayloadHook PayloadCodec
	// fallback optionally provides the alternate auth mode (Open API <-> Cookie).
	fallback *Client
}

// Option customizes a Client.
type Option func(*Client)

// WithHTTPClient injects a custom HTTP client.
func WithHTTPClient(hc *http.Client) Option {
	return func(c *Client) {
		if hc != nil {
			c.httpClient = hc
		}
	}
}

// WithEndpoints overrides 115 API origins.
func WithEndpoints(ep Endpoints) Option {
	return func(c *Client) {
		if ep.WebAPI != "" {
			c.endpoints.WebAPI = strings.TrimRight(ep.WebAPI, "/")
		}
		if ep.ProAPI != "" {
			c.endpoints.ProAPI = strings.TrimRight(ep.ProAPI, "/")
		}
		if ep.UplbAPI != "" {
			c.endpoints.UplbAPI = strings.TrimRight(ep.UplbAPI, "/")
		}
		if ep.QRAPI != "" {
			c.endpoints.QRAPI = strings.TrimRight(ep.QRAPI, "/")
		}
		if ep.MyAPI != "" {
			c.endpoints.MyAPI = strings.TrimRight(ep.MyAPI, "/")
		}
	}
}

// WithUserAgent sets the default User-Agent header.
func WithUserAgent(ua string) Option {
	return func(c *Client) {
		if strings.TrimSpace(ua) != "" {
			c.userAgent = ua
		}
	}
}

// WithPayloadCodec configures custom wire codec handling for 115 upload/downurl requests.
func WithPayloadCodec(codec PayloadCodec) Option {
	return func(c *Client) {
		c.PayloadHook = codec
	}
}

// WithOpenToken switches Client into official 115 Open API mode (Bearer access_token + auto refresh).
func WithOpenToken(appID, accessToken, refreshToken string, expiresAt int64, onRefresh func(access, refresh string, expiresAt int64)) Option {
	return func(c *Client) {
		c.authMode = "open"
		c.appID = strings.TrimSpace(appID)
		c.accessTok = strings.TrimSpace(accessToken)
		c.refreshTok = strings.TrimSpace(refreshToken)
		c.expiresAt = expiresAt
		c.onRefresh = onRefresh
	}
}

// NewOpenClient constructs a client authenticated via 115 official Open API Bearer tokens.
func NewOpenClient(appID, accessToken, refreshToken string, expiresAt int64, opts ...Option) *Client {
	opts = append([]Option{WithOpenToken(appID, accessToken, refreshToken, expiresAt, nil)}, opts...)
	return NewClient("", opts...)
}

// IsOpenMode reports whether the client uses the official 115 Open API.
func (c *Client) IsOpenMode() bool {
	return c.authMode == "open"
}

// ensureAccessToken refreshes the Open API token when close to expiry.
func (c *Client) ensureAccessToken(ctx context.Context) (string, error) {
	c.tokMu.Lock()
	defer c.tokMu.Unlock()
	if c.accessTok != "" && (c.expiresAt == 0 || time.Now().Unix() < c.expiresAt-60) {
		return c.accessTok, nil
	}
	if c.refreshTok == "" {
		return c.accessTok, nil
	}
	refreshed, fromCache, err := refreshOpenTokenShared(ctx, c.httpClient, c.endpoints.QRAPI, c.refreshTok)
	if err != nil {
		return "", err
	}
	c.accessTok = refreshed.AccessToken
	if refreshed.RefreshToken != "" {
		c.refreshTok = refreshed.RefreshToken
	}
	c.expiresAt = refreshed.ExpiresAt
	if !fromCache && c.onRefresh != nil {
		c.onRefresh(c.accessTok, c.refreshTok, c.expiresAt)
	}
	return c.accessTok, nil
}

// NewClient constructs a 115 client from a raw cookie string or a path to a cookie file.
func NewClient(cookieOrPath string, opts ...Option) *Client {
	raw := strings.TrimSpace(cookieOrPath)
	if raw != "" && !strings.Contains(raw, "=") {
		if data, err := os.ReadFile(raw); err == nil {
			raw = strings.TrimSpace(string(data))
		}
	}
	c := &Client{
		httpClient: &http.Client{Timeout: 30 * time.Second},
		cookie:     SanitizeCookie(raw),
		userID:     ExtractUIDFromCookie(raw),
		userAgent:  "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0.0.0 Safari/537.36",
		endpoints: Endpoints{
			WebAPI:  defaultWebAPI,
			ProAPI:  defaultProAPI,
			UplbAPI: defaultUplbAPI,
			QRAPI:   defaultQRAPI,
			MyAPI:   defaultMyAPI,
		},
		PayloadHook: PlainJSONCodec{},
	}
	for _, opt := range opts {
		opt(c)
	}
	return c
}

// UserID returns the numeric 115 UID parsed from the UID cookie field.
func (c *Client) UserID() string {
	return c.userID
}

// Cookie returns the sanitized cookie header.
func (c *Client) Cookie() string {
	return c.cookie
}

// SanitizeCookie strips newlines and trims whitespace from a cookie string.
func SanitizeCookie(raw string) string {
	s := strings.ReplaceAll(raw, "\r", "")
	s = strings.ReplaceAll(s, "\n", "")
	return strings.TrimSpace(s)
}

// ExtractUIDFromCookie extracts the account UID prefix from a 115 UID cookie.
func ExtractUIDFromCookie(cookie string) string {
	m := uidCookieRE.FindStringSubmatch(cookie)
	if len(m) == 2 {
		return m[1]
	}
	return ""
}

func (c *Client) doJSON(ctx context.Context, method, fullURL string, form url.Values, headers map[string]string) (map[string]any, error) {
	var body io.Reader
	if form != nil && (method == http.MethodPost || method == http.MethodPut) {
		body = strings.NewReader(form.Encode())
	} else if form != nil && len(form) > 0 {
		sep := "?"
		if strings.Contains(fullURL, "?") {
			sep = "&"
		}
		fullURL += sep + form.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, fullURL, body)
	if err != nil {
		return nil, err
	}
	if c.authMode == "open" {
		tok, err := c.ensureAccessToken(ctx)
		if err != nil {
			return nil, err
		}
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
	} else if c.cookie != "" {
		req.Header.Set("Cookie", c.cookie)
	}
	if c.userAgent != "" {
		req.Header.Set("User-Agent", c.userAgent)
	}
	if form != nil && (method == http.MethodPost || method == http.MethodPut) {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for k, v := range headers {
		// Allow explicitly overriding User-Agent (including to empty string) so 115 signs CDN URLs
		// for the exact caller User-Agent instead of falling back to the default Chrome UA.
		if strings.EqualFold(k, "User-Agent") {
			req.Header.Set("User-Agent", v)
			continue
		}
		if v != "" {
			req.Header.Set(k, v)
		}
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		return nil, &HTTPError{Code: resp.StatusCode, Message: http.StatusText(resp.StatusCode)}
	}
	if c.authMode != "open" && c.PayloadHook != nil {
		if decoded, err := c.PayloadHook.DecodeResponse(data); err == nil {
			data = decoded
		}
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, fmt.Errorf("decode 115 json: %w", err)
	}
	return out, nil
}

// CheckResponse verifies 115's standard state/errno envelope and returns an APIError on failure.
func CheckResponse(payload map[string]any) error {
	if payload == nil {
		return &APIError{Code: -1, Message: "empty response"}
	}
	if state, ok := asBool(payload["state"]); ok && !state {
		code := int(asInt64(firstNonNil(payload["errNo"], payload["errno"], payload["code"])))
		msg := asString(firstNonNil(payload["error"], payload["error_msg"], payload["message"], payload["msg"]))
		if msg == "" {
			msg = "request rejected by 115"
		}
		return &APIError{Code: code, Message: msg}
	}
	if code := asInt64(firstNonNil(payload["errNo"], payload["errno"])); code != 0 {
		msg := asString(firstNonNil(payload["error"], payload["error_msg"], payload["message"], payload["msg"]))
		return &APIError{Code: int(code), Message: msg}
	}
	return nil
}

// PayloadCodec isolates optional 115 wire-level encoding/decoding.
type PayloadCodec interface {
	DecodeResponse(raw []byte) ([]byte, error)
}

// PlainJSONCodec treats responses as plaintext JSON (used by webapi and mock tests).
type PlainJSONCodec struct{}

func (PlainJSONCodec) DecodeResponse(raw []byte) ([]byte, error) {
	return raw, nil
}

func firstNonNil(vals ...any) any {
	for _, v := range vals {
		if v != nil && v != "" {
			return v
		}
	}
	return nil
}

func asString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case json.Number:
		return x.String()
	case float64:
		return strconv.FormatInt(int64(x), 10)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case bool:
		return strconv.FormatBool(x)
	default:
		return fmt.Sprintf("%v", x)
	}
}

func asInt64(v any) int64 {
	switch x := v.(type) {
	case nil:
		return 0
	case int:
		return int64(x)
	case int64:
		return x
	case float64:
		return int64(x)
	case json.Number:
		n, _ := x.Int64()
		return n
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return 0
		}
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			f, _ := strconv.ParseFloat(s, 64)
			return int64(f)
		}
		return n
	default:
		return 0
	}
}

func asBool(v any) (bool, bool) {
	switch x := v.(type) {
	case bool:
		return x, true
	case int:
		return x != 0, true
	case float64:
		return x != 0, true
	case string:
		switch strings.ToLower(strings.TrimSpace(x)) {
		case "1", "true":
			return true, true
		case "0", "false":
			return false, true
		}
	}
	return false, false
}

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func asSlice(v any) []any {
	s, _ := v.([]any)
	return s
}


