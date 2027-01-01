package pan115

import (
	"context"
	"crypto/rand"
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

const qrClaimTTL = 60 * time.Second

// QRLoginManager manages short-lived 115 QR login sessions.
type QRLoginManager struct {
	mu           sync.Mutex
	sessions     map[string]*QRSession
	httpClient   *http.Client
	qrBaseURL    string
	loginBaseURL string
}

// NewQRLoginManager constructs a QR login manager.
func NewQRLoginManager(hc *http.Client, qrBaseURL string) *QRLoginManager {
	if hc == nil {
		hc = &http.Client{Timeout: 15 * time.Second}
	}
	if qrBaseURL == "" {
		qrBaseURL = defaultQRAPI
	}
	return &QRLoginManager{
		sessions:     make(map[string]*QRSession),
		httpClient:   hc,
		qrBaseURL:    strings.TrimRight(qrBaseURL, "/"),
		loginBaseURL: "https://passportapi.115.com",
	}
}

// SetLoginBaseURL overrides the passport login exchange origin (primarily for tests).
func (m *QRLoginManager) SetLoginBaseURL(u string) {
	if strings.TrimSpace(u) != "" {
		m.loginBaseURL = strings.TrimRight(u, "/")
	}
}

// Start requests a new QR token from 115 and creates a local session.
func (m *QRLoginManager) Start(ctx context.Context, app, accountName, role, tempFolderPath string) (*QRSession, error) {
	if _, ok := QRClients[app]; !ok {
		return nil, fmt.Errorf("unsupported 115 client: %s", app)
	}
	if role != "main" && role != "sub" {
		return nil, fmt.Errorf("unsupported 115 account role: %s", role)
	}
	m.pruneExpired()

	tokenURL := fmt.Sprintf("%s/api/1.0/%s/1.0/token/", m.qrBaseURL, url.PathEscape(app))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, tokenURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, &HTTPError{Code: resp.StatusCode, Message: "QR token failed"}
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
		return nil, fmt.Errorf("115 QR response missing uid")
	}
	qrURL := asString(data["qrcode"])
	if qrURL == "" {
		qrURL = "https://115.com/scan/dg-" + uid
	}
	token := randomHex(16)
	sess := &QRSession{
		Token:          token,
		UID:            uid,
		App:            app,
		QRURL:          qrURL,
		Status:         "pending",
		AccountName:    accountName,
		Role:           role,
		TempFolderPath: tempFolderPath,
		ExpiresAt:      time.Now().UTC().Add(180 * time.Second),
		sign:           asString(data["sign"]),
		qrTime:         asString(data["time"]),
	}
	m.mu.Lock()
	m.sessions[token] = sess
	m.mu.Unlock()
	clone := *sess
	return &clone, nil
}

// Image fetches the QR PNG image bytes for an active session.
func (m *QRLoginManager) Image(ctx context.Context, token string) ([]byte, error) {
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

// Poll checks the status of a QR session and exchanges the authorization cookie when confirmed.
func (m *QRLoginManager) Poll(ctx context.Context, token string) (*QRSession, error) {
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
	data := asMap(raw["data"])
	status := int(asInt64(data["status"]))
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
		cookie, err := m.exchangeCookieLocked(ctx, cur)
		if err != nil {
			return nil, ErrQRUnavailable
		}
		cur.Cookie = cookie
		cur.Status = "authorized"
	case -1, -2:
		cur.Status = "expired"
	}
	clone := *cur
	return &clone, nil
}

// Claim atomically transitions an authorized QR session to "claiming" so callers persist it only once.
// Call CompleteClaim after DB commit succeeds, or ReleaseClaim if DB persistence fails.
func (m *QRLoginManager) Claim(token string) (*QRSession, bool, error) {
	m.pruneExpired()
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

// CompleteClaim finalizes a claiming QR session as "claimed" after DB persistence succeeded.
func (m *QRLoginManager) CompleteClaim(token string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if cur, ok := m.sessions[token]; ok && cur.Status == "claiming" {
		cur.Status = "claimed"
		cur.claimedAt = time.Now().UTC()
	}
}

// ReleaseClaim rolls a claiming QR session back to "authorized" so a failed DB write can be retried.
func (m *QRLoginManager) ReleaseClaim(token string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if cur, ok := m.sessions[token]; ok && cur.Status == "claiming" {
		cur.Status = "authorized"
		cur.claimedAt = time.Time{}
	}
}

func (m *QRLoginManager) exchangeCookieLocked(ctx context.Context, sess *QRSession) (string, error) {
	form := url.Values{}
	form.Set("account", sess.UID)
	form.Set("app", sess.App)
	loginBase := m.loginBaseURL
	if loginBase == "" {
		loginBase = "https://passportapi.115.com"
	}
	loginURL := fmt.Sprintf("%s/app/1.0/%s/1.0/login/qrcode/", loginBase, url.PathEscape(sess.App))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, loginURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return "", fmt.Errorf("qr login exchange failed: %d", resp.StatusCode)
	}
	var raw map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		return "", err
	}
	if err := CheckResponse(raw); err != nil {
		return "", err
	}
	data := asMap(raw["data"])
	cookies := asMap(data["cookie"])
	if len(cookies) == 0 {
		return "", fmt.Errorf("qr login returned empty cookies")
	}
	parts := make([]string, 0, len(cookies))
	for k, v := range cookies {
		parts = append(parts, fmt.Sprintf("%s=%s", k, asString(v)))
	}
	return SanitizeCookie(strings.Join(parts, "; ")), nil
}

func (m *QRLoginManager) get(token string) (*QRSession, error) {
	m.pruneExpired()
	m.mu.Lock()
	defer m.mu.Unlock()
	sess, ok := m.sessions[token]
	if !ok {
		return nil, ErrNotFound
	}
	clone := *sess
	return &clone, nil
}

func (m *QRLoginManager) pruneExpired() {
	now := time.Now().UTC()
	m.mu.Lock()
	defer m.mu.Unlock()
	for k, s := range m.sessions {
		if now.After(s.ExpiresAt) || (!s.claimedAt.IsZero() && now.After(s.claimedAt.Add(qrClaimTTL))) {
			delete(m.sessions, k)
		}
	}
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
