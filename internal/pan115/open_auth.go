package pan115

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// OpenTokenSet holds OAuth2 credentials returned by 115 Open API.
type OpenTokenSet struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int64  `json:"expires_in"`
	ExpiresAt    int64  `json:"expires_at"`
}

// OpenQRSession tracks an in-flight 115 Open API Device-Code + PKCE login session.
type OpenQRSession struct {
	Token          string    `json:"token"`
	AppID          string    `json:"app_id"`
	UID            string    `json:"uid"`
	QRURL          string    `json:"qr_url"`
	Status         string    `json:"status"`
	AccountName    string    `json:"account_name"`
	Role           string    `json:"role"`
	TempFolderPath string    `json:"temp_folder_path"`
	Tokens         OpenTokenSet `json:"-"`
	ExpiresAt      time.Time `json:"expires_at"`
	sign           string
	qrTime         string
	codeVerifier   string
	claimedAt      time.Time
}

// OpenAuthManager handles 115 official Open API Device-Code + PKCE authorization
// using a user-supplied AppID (client_id).
type OpenAuthManager struct {
	mu         sync.Mutex
	sessions   map[string]*OpenQRSession
	httpClient *http.Client
	qrBaseURL  string
}

// NewOpenAuthManager constructs an OpenAuthManager.
func NewOpenAuthManager(hc *http.Client, qrBaseURL string) *OpenAuthManager {
	if hc == nil {
		hc = &http.Client{Timeout: 15 * time.Second}
	}
	if strings.TrimSpace(qrBaseURL) == "" {
		qrBaseURL = defaultQRAPI
	}
	return &OpenAuthManager{
		sessions:   make(map[string]*OpenQRSession),
		httpClient: hc,
		qrBaseURL:  strings.TrimRight(qrBaseURL, "/"),
	}
}

// Start initiates POST /open/authDeviceCode with PKCE for the user's custom AppID.
func (m *OpenAuthManager) Start(ctx context.Context, appID, accountName, role, tempFolderPath string) (*OpenQRSession, error) {
	appID = strings.TrimSpace(appID)
	if appID == "" {
		return nil, fmt.Errorf("AppID (client_id) is required")
	}
	if role != "main" && role != "sub" {
		return nil, fmt.Errorf("unsupported account role: %s", role)
	}
	verifier := randomHex(32) // 64 hex chars (within 43..128)
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.StdEncoding.EncodeToString(sum[:])

	form := url.Values{}
	form.Set("client_id", appID)
	form.Set("code_challenge", challenge)
	form.Set("code_challenge_method", "sha256")

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.qrBaseURL+"/open/authDeviceCode", strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, &HTTPError{Code: resp.StatusCode, Message: "open authDeviceCode failed"}
	}
	var raw map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		return nil, err
	}
	if err := CheckResponse(raw); err != nil {
		return nil, err
	}
	data := asMap(raw["data"])
	uid := asString(data["uid"])
	if uid == "" {
		return nil, fmt.Errorf("115 open authDeviceCode missing uid")
	}
	qrURL := asString(data["qrcode"])
	if qrURL == "" {
		qrURL = "https://115.com/scan/dg-" + uid
	}
	tokBytes := make([]byte, 16)
	_, _ = rand.Read(tokBytes)
	sess := &OpenQRSession{
		Token:          hex.EncodeToString(tokBytes),
		AppID:          appID,
		UID:            uid,
		QRURL:          qrURL,
		Status:         "pending",
		AccountName:    accountName,
		Role:           role,
		TempFolderPath: tempFolderPath,
		ExpiresAt:      time.Now().UTC().Add(180 * time.Second),
		sign:           asString(data["sign"]),
		qrTime:         asString(data["time"]),
		codeVerifier:   verifier,
	}
	m.mu.Lock()
	m.sessions[sess.Token] = sess
	m.mu.Unlock()
	clone := *sess
	return &clone, nil
}

// Image fetches the QR PNG image for an Open API auth session.
func (m *OpenAuthManager) Image(ctx context.Context, token string) ([]byte, error) {
	sess, err := m.get(token)
	if err != nil {
		return nil, err
	}
	u := fmt.Sprintf("%s/api/1.0/web/1.0/qrcode?uid=%s", m.qrBaseURL, url.QueryEscape(sess.UID))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, &HTTPError{Code: resp.StatusCode, Message: "QR image failed"}
	}
	return io.ReadAll(io.LimitReader(resp.Body, 4<<20))
}

// Poll checks QR scan status and exchanges device code + PKCE verifier for access/refresh tokens.
func (m *OpenAuthManager) Poll(ctx context.Context, token string) (*OpenQRSession, error) {
	sess, err := m.get(token)
	if err != nil {
		return nil, err
	}
	if sess.Status == "authorized" || sess.Status == "claimed" || sess.Status == "expired" {
		clone := *sess
		return &clone, nil
	}
	q := url.Values{}
	q.Set("uid", sess.UID)
	q.Set("time", sess.qrTime)
	q.Set("sign", sess.sign)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.qrBaseURL+"/get/status/?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return nil, ErrQRUnavailable
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, ErrQRUnavailable
	}
	var raw map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		return nil, ErrQRUnavailable
	}
	if err := CheckResponse(raw); err != nil {
		return nil, ErrQRUnavailable
	}
	status := int(asInt64(asMap(raw["data"])["status"]))
	m.mu.Lock()
	defer m.mu.Unlock()
	cur, ok := m.sessions[token]
	if !ok {
		return nil, ErrNotFound
	}
	switch status {
	case 0:
		cur.Status = "pending"
	case 1:
		cur.Status = "scanned"
	case 2:
		tokens, err := m.exchangeToken(ctx, cur.UID, cur.codeVerifier)
		if err != nil {
			return nil, err
		}
		cur.Tokens = tokens
		cur.Status = "authorized"
	case -1, -2:
		cur.Status = "expired"
	}
	clone := *cur
	return &clone, nil
}

// Claim atomically transitions an authorized Open API session to "claiming" so callers persist it only once.
// Call CompleteClaim after DB commit succeeds, or ReleaseClaim if DB persistence fails.
func (m *OpenAuthManager) Claim(token string) (*OpenQRSession, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cur, ok := m.sessions[token]
	if !ok {
		return nil, false, ErrNotFound
	}
	if cur.Status != "authorized" {
		clone := *cur
		return &clone, false, nil
	}
	cur.Status = "claiming"
	cur.claimedAt = time.Now().UTC()
	clone := *cur
	return &clone, true, nil
}

// CompleteClaim finalizes a claiming Open API session as "claimed" after DB persistence succeeded.
func (m *OpenAuthManager) CompleteClaim(token string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if cur, ok := m.sessions[token]; ok && cur.Status == "claiming" {
		cur.Status = "claimed"
		cur.claimedAt = time.Now().UTC()
	}
}

// ReleaseClaim rolls a claiming Open API session back to "authorized" so a failed DB write can be retried.
func (m *OpenAuthManager) ReleaseClaim(token string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if cur, ok := m.sessions[token]; ok && cur.Status == "claiming" {
		cur.Status = "authorized"
		cur.claimedAt = time.Time{}
	}
}

func (m *OpenAuthManager) exchangeToken(ctx context.Context, uid, verifier string) (OpenTokenSet, error) {
	form := url.Values{}
	form.Set("uid", uid)
	form.Set("code_verifier", verifier)
	return postOpenToken(ctx, m.httpClient, m.qrBaseURL+"/open/deviceCodeToToken", form)
}

// RefreshOpenToken rotates a 115 Open API refresh_token into a fresh token pair.
func RefreshOpenToken(ctx context.Context, hc *http.Client, qrBaseURL, refreshToken string) (OpenTokenSet, error) {
	if hc == nil {
		hc = &http.Client{Timeout: 15 * time.Second}
	}
	if strings.TrimSpace(qrBaseURL) == "" {
		qrBaseURL = defaultQRAPI
	}
	form := url.Values{}
	form.Set("refresh_token", strings.TrimSpace(refreshToken))
	return postOpenToken(ctx, hc, strings.TrimRight(qrBaseURL, "/")+"/open/refreshToken", form)
}

type openRefreshKey struct {
	qrBaseURL    string
	refreshToken string
}

type openRefreshFlight struct {
	done   chan struct{}
	tokens OpenTokenSet
	err    error
}

type openRefreshCoordinator struct {
	mu       sync.Mutex
	inFlight map[openRefreshKey]*openRefreshFlight
	cached   map[openRefreshKey]OpenTokenSet
}

var sharedOpenRefresher = &openRefreshCoordinator{
	inFlight: make(map[openRefreshKey]*openRefreshFlight),
	cached:   make(map[openRefreshKey]OpenTokenSet),
}

// refreshOpenTokenShared serializes concurrent refreshes of the same (qrBaseURL, refreshToken)
// across all *Client instances and reuses the fresh token set so 115 does not return 40140117.
// It returns (tokens, fromCache, err).
func refreshOpenTokenShared(ctx context.Context, hc *http.Client, qrBaseURL, refreshToken string) (OpenTokenSet, bool, error) {
	base := strings.TrimRight(strings.TrimSpace(qrBaseURL), "/")
	if base == "" {
		base = defaultQRAPI
	}
	rt := strings.TrimSpace(refreshToken)
	key := openRefreshKey{qrBaseURL: base, refreshToken: rt}

	now := time.Now().Unix()
	sharedOpenRefresher.mu.Lock()
	for k, v := range sharedOpenRefresher.cached {
		if v.ExpiresAt > 0 && now >= v.ExpiresAt-60 {
			delete(sharedOpenRefresher.cached, k)
		}
	}
	if tok, ok := sharedOpenRefresher.cached[key]; ok && (tok.ExpiresAt == 0 || now < tok.ExpiresAt-60) {
		sharedOpenRefresher.mu.Unlock()
		return tok, true, nil
	}
	if flight, ok := sharedOpenRefresher.inFlight[key]; ok {
		sharedOpenRefresher.mu.Unlock()
		select {
		case <-flight.done:
			return flight.tokens, flight.err == nil, flight.err
		case <-ctx.Done():
			return OpenTokenSet{}, false, ctx.Err()
		}
	}
	flight := &openRefreshFlight{done: make(chan struct{})}
	sharedOpenRefresher.inFlight[key] = flight
	sharedOpenRefresher.mu.Unlock()

	refreshCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	tok, err := RefreshOpenToken(refreshCtx, hc, base, rt)

	sharedOpenRefresher.mu.Lock()
	delete(sharedOpenRefresher.inFlight, key)
	if err == nil {
		sharedOpenRefresher.cached[key] = tok
	}
	flight.tokens = tok
	flight.err = err
	close(flight.done)
	sharedOpenRefresher.mu.Unlock()
	return tok, false, err
}

func postOpenToken(ctx context.Context, hc *http.Client, endpoint string, form url.Values) (OpenTokenSet, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return OpenTokenSet{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := hc.Do(req)
	if err != nil {
		return OpenTokenSet{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return OpenTokenSet{}, &HTTPError{Code: resp.StatusCode, Message: "open token request failed"}
	}
	var raw map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		return OpenTokenSet{}, err
	}
	if err := CheckResponse(raw); err != nil {
		return OpenTokenSet{}, err
	}
	data := asMap(raw["data"])
	access := asString(data["access_token"])
	refresh := asString(data["refresh_token"])
	expiresIn := asInt64(data["expires_in"])
	if access == "" {
		return OpenTokenSet{}, fmt.Errorf("115 open token response missing access_token")
	}
	expiresAt := time.Now().Unix() + expiresIn
	if expiresIn <= 0 {
		expiresAt = time.Now().Add(2 * time.Hour).Unix()
	}
	return OpenTokenSet{
		AccessToken:  access,
		RefreshToken: refresh,
		ExpiresIn:    expiresIn,
		ExpiresAt:    expiresAt,
	}, nil
}

func (m *OpenAuthManager) get(token string) (*OpenQRSession, error) {
	now := time.Now().UTC()
	m.mu.Lock()
	defer m.mu.Unlock()
	for k, s := range m.sessions {
		if now.After(s.ExpiresAt) || (!s.claimedAt.IsZero() && now.After(s.claimedAt.Add(qrClaimTTL))) {
			delete(m.sessions, k)
		}
	}
	sess, ok := m.sessions[token]
	if !ok {
		return nil, ErrNotFound
	}
	clone := *sess
	return &clone, nil
}
