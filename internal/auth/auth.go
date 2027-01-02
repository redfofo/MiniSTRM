package auth

import (
	"context"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"ministrm/internal/database"
)

const (
	AdminUsername       = "admin"
	SessionCookieName   = "ministrm_session"
	SessionCookiePath   = "/api"
	SessionCookieMaxAge = 400 * 24 * time.Hour // Browser max persistent cookie lifetime.
	SessionTTL          = 12 * time.Hour       // Kept for compatibility; sessions persist until logout or password change.
	PasswordIterations  = 310_000
	LoginWindow         = 15 * time.Minute
	MaxLoginFailures    = 8
)

// PersistentSessionExpiresAt is a far-future UTC unix timestamp so admin sessions stay valid
// until explicit logout or password change while remaining compatible with expires_at queries/indexes.
var PersistentSessionExpiresAt = float64(time.Date(2099, 12, 31, 23, 59, 59, 0, time.UTC).Unix())

var (
	// ErrInvalidCredentials indicates wrong username or password.
	ErrInvalidCredentials = errors.New("invalid credentials")
	// ErrRateLimited indicates too many recent login failures from the client IP.
	ErrRateLimited = errors.New("login rate limited")
)

// Status summarizes authentication state for the admin UI.
type Status struct {
	Authenticated       bool   `json:"authenticated"`
	Username            string `json:"username,omitempty"`
	MustChange          bool   `json:"must_change"`
	InitialPasswordHint bool   `json:"initial_password_hint,omitempty"`
}

// Manager owns MiniSTRM's Python-compatible PBKDF2 admin credentials and session cookies.
type Manager struct {
	db *database.DB

	mu       sync.Mutex
	failures map[string][]time.Time
	inflight map[string]int
	sem      chan struct{}
}

// NewManager constructs an auth manager backed by SQLite admin_auth/auth_sessions tables.
func NewManager(db *database.DB) *Manager {
	return &Manager{
		db:       db,
		failures: make(map[string][]time.Time),
		inflight: make(map[string]int),
		sem:      make(chan struct{}, 8),
	}
}

// Initialize ensures an admin row exists, returning a one-time bootstrap password if newly created
// or if a previous bootstrap did not finish persisting the initial password file.
func (m *Manager) Initialize(ctx context.Context) (string, error) {
	var bootstrapPending int
	err := m.db.QueryRow(ctx, `SELECT bootstrap_pending FROM admin_auth WHERE id=1`).Scan(&bootstrapPending)
	if err == nil {
		if bootstrapPending == 0 {
			return "", nil
		}
		raw := make([]byte, 12)
		if _, rerr := rand.Read(raw); rerr != nil {
			return "", rerr
		}
		password := base64.RawURLEncoding.EncodeToString(raw)
		hash, herr := HashPassword(password)
		if herr != nil {
			return "", herr
		}
		if _, uerr := m.db.Exec(ctx,
			`UPDATE admin_auth SET password_hash=?, must_change=1, bootstrap_pending=1, updated_at=? WHERE id=1`,
			hash, database.UTCNow(),
		); uerr != nil {
			return "", uerr
		}
		return password, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	raw := make([]byte, 12)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	password := base64.RawURLEncoding.EncodeToString(raw)
	hash, err := HashPassword(password)
	if err != nil {
		return "", err
	}
	_, err = m.db.Exec(ctx,
		`INSERT INTO admin_auth(id, username, password_hash, must_change, bootstrap_pending, updated_at) VALUES(1,?,?,1,1,?)`,
		AdminUsername, hash, database.UTCNow(),
	)
	if err != nil {
		return "", err
	}
	return password, nil
}

// MarkBootstrapDone marks initial bootstrap password persistence as completed so future restarts never reset credentials.
func (m *Manager) MarkBootstrapDone(ctx context.Context) error {
	_, err := m.db.Exec(ctx, `UPDATE admin_auth SET bootstrap_pending=0, updated_at=? WHERE id=1`, database.UTCNow())
	return err
}

// InitialPasswordPath returns the path to the one-time bootstrap password file.
func InitialPasswordPath(configDir string) string {
	return filepath.Join(configDir, "initial_admin_password")
}

// HasInitialPasswordFile reports whether the bootstrap password file currently exists.
func HasInitialPasswordFile(configDir string) bool {
	if strings.TrimSpace(configDir) == "" {
		return false
	}
	info, err := os.Stat(InitialPasswordPath(configDir))
	return err == nil && !info.IsDir()
}

// RemoveInitialPassword deletes the bootstrap password file if present.
func RemoveInitialPassword(configDir string) {
	if strings.TrimSpace(configDir) == "" {
		return
	}
	_ = os.Remove(InitialPasswordPath(configDir))
}

// WriteInitialPassword persists a bootstrap password outside logs with 0600 permissions.
func WriteInitialPassword(configDir, password string) (string, error) {
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		return "", err
	}
	target := InitialPasswordPath(configDir)
	tmp, err := os.CreateTemp(configDir, ".initial_admin_password.*.tmp")
	if err != nil {
		return "", err
	}
	tmpName := tmp.Name()
	if _, err := tmp.WriteString(password + "\n"); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return "", err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return "", err
	}
	_ = os.Chmod(tmpName, 0o600)
	if err := os.Rename(tmpName, target); err != nil {
		_ = os.Remove(tmpName)
		return "", err
	}
	return target, nil
}

// Login validates credentials (with per-IP rate limiting) and returns a new session token.
func (m *Manager) Login(ctx context.Context, username, password, clientIP string) (string, Status, error) {
	if !m.tryReserveAttempt(clientIP) {
		return "", Status{}, ErrRateLimited
	}
	defer m.releaseAttempt(clientIP)

	select {
	case m.sem <- struct{}{}:
		defer func() { <-m.sem }()
	case <-ctx.Done():
		return "", Status{}, ctx.Err()
	}

	var dbUser, dbHash string
	var mustChange int
	err := m.db.QueryRow(ctx,
		`SELECT username, password_hash, must_change FROM admin_auth WHERE id=1`,
	).Scan(&dbUser, &dbHash, &mustChange)
	if err != nil {
		return "", Status{}, err
	}
	userMatch := subtle.ConstantTimeCompare([]byte(strings.TrimSpace(username)), []byte(dbUser)) == 1
	passMatch := VerifyPassword(password, dbHash)
	if !userMatch || !passMatch {
		m.recordFailure(clientIP)
		return "", Status{}, ErrInvalidCredentials
	}
	m.clearFailures(clientIP)
	_, _ = m.db.Exec(ctx, `DELETE FROM auth_sessions WHERE expires_at <= ?`, float64(time.Now().UnixNano())/1e9)

	tokenBytes := make([]byte, 32)
	if _, err := rand.Read(tokenBytes); err != nil {
		return "", Status{}, err
	}
	token := base64.RawURLEncoding.EncodeToString(tokenBytes)
	expires := PersistentSessionExpiresAt
	tokenHash := sessionTokenHash(token)
	_, err = m.db.Exec(ctx,
		`INSERT INTO auth_sessions(token_hash, username, expires_at) VALUES(?,?,?)`,
		tokenHash, dbUser, expires,
	)
	if err != nil {
		return "", Status{}, err
	}
	return token, Status{Authenticated: true, Username: dbUser, MustChange: mustChange != 0}, nil
}

// Authenticate validates a session token cookie directly against SQLite so logout and
// password changes take effect immediately without stale cache resurrection.
func (m *Manager) Authenticate(ctx context.Context, token string) bool {
	if strings.TrimSpace(token) == "" {
		return false
	}
	tokenHash := sessionTokenHash(token)
	now := float64(time.Now().UnixNano()) / 1e9
	var expires float64
	err := m.db.QueryRow(ctx,
		`SELECT expires_at FROM auth_sessions WHERE token_hash=?`,
		tokenHash,
	).Scan(&expires)
	if err != nil {
		return false
	}
	if expires <= now {
		_, _ = m.db.Exec(ctx, `DELETE FROM auth_sessions WHERE token_hash=?`, tokenHash)
		return false
	}
	return true
}

// Status returns the current authentication state for token.
func (m *Manager) Status(ctx context.Context, token string) Status {
	if !m.Authenticate(ctx, token) {
		return Status{Authenticated: false}
	}
	var username string
	var mustChange int
	if err := m.db.QueryRow(ctx, `SELECT username, must_change FROM admin_auth WHERE id=1`).Scan(&username, &mustChange); err != nil {
		return Status{Authenticated: true, Username: AdminUsername}
	}
	return Status{Authenticated: true, Username: username, MustChange: mustChange != 0}
}

// NeedsPasswordChange reports whether the admin account still uses its bootstrap password.
func (m *Manager) NeedsPasswordChange(ctx context.Context) bool {
	var mustChange int
	if err := m.db.QueryRow(ctx, `SELECT must_change FROM admin_auth WHERE id=1`).Scan(&mustChange); err != nil {
		return false
	}
	return mustChange != 0
}

// Logout invalidates a session token.
func (m *Manager) Logout(ctx context.Context, token string) error {
	if strings.TrimSpace(token) == "" {
		return nil
	}
	tokenHash := sessionTokenHash(token)
	_, err := m.db.Exec(ctx, `DELETE FROM auth_sessions WHERE token_hash=?`, tokenHash)
	return err
}

// ChangePassword updates the admin password and clears all existing sessions.
func (m *Manager) ChangePassword(ctx context.Context, currentPassword, newPassword string) error {
	if len(newPassword) < 10 {
		return fmt.Errorf("新密码至少需要 10 个字符")
	}
	if len(newPassword) > 256 {
		return fmt.Errorf("新密码不能超过 256 个字符")
	}
	var dbHash string
	if err := m.db.QueryRow(ctx, `SELECT password_hash FROM admin_auth WHERE id=1`).Scan(&dbHash); err != nil {
		return err
	}
	if !VerifyPassword(currentPassword, dbHash) {
		return ErrInvalidCredentials
	}
	encoded, err := HashPassword(newPassword)
	if err != nil {
		return err
	}
	return m.db.WithWrite(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			`UPDATE admin_auth SET password_hash=?, must_change=0, updated_at=? WHERE id=1`,
			encoded, database.UTCNow(),
		); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM auth_sessions`); err != nil {
			return err
		}
		return nil
	})
}

// HashPassword produces a Python MiniSTRM-compatible pbkdf2_sha256$310000$<salt>$<digest> string.
func HashPassword(password string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	dk, err := pbkdf2.Key(sha256.New, password, salt, PasswordIterations, 32)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("pbkdf2_sha256$%d$%s$%s",
		PasswordIterations,
		base64.URLEncoding.EncodeToString(salt),
		base64.URLEncoding.EncodeToString(dk),
	), nil
}

// VerifyPassword verifies a plaintext password against a Python MiniSTRM pbkdf2_sha256 hash.
func VerifyPassword(password, encoded string) bool {
	parts := strings.SplitN(encoded, "$", 4)
	if len(parts) != 4 || parts[0] != "pbkdf2_sha256" {
		return false
	}
	iter, err := strconv.Atoi(parts[1])
	if err != nil || iter <= 0 {
		return false
	}
	salt, err := base64.URLEncoding.DecodeString(parts[2])
	if err != nil {
		return false
	}
	expected, err := base64.URLEncoding.DecodeString(parts[3])
	if err != nil {
		return false
	}
	actual, err := pbkdf2.Key(sha256.New, password, salt, iter, len(expected))
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(actual, expected) == 1
}

func sessionTokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func (m *Manager) sweepExpiredLocked(cutoff time.Time) {
	for ip, entries := range m.failures {
		kept := entries[:0]
		for _, ts := range entries {
			if ts.After(cutoff) {
				kept = append(kept, ts)
			}
		}
		if len(kept) == 0 {
			delete(m.failures, ip)
		} else {
			m.failures[ip] = kept
		}
	}
	if len(m.failures) > 4096 {
		for ip := range m.failures {
			delete(m.failures, ip)
			if len(m.failures) <= 2048 {
				break
			}
		}
	}
}

func (m *Manager) tryReserveAttempt(clientIP string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sweepExpiredLocked(time.Now().Add(-LoginWindow))
	if len(m.failures[clientIP])+m.inflight[clientIP] >= MaxLoginFailures {
		return false
	}
	m.inflight[clientIP]++
	return true
}

func (m *Manager) releaseAttempt(clientIP string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if n := m.inflight[clientIP]; n <= 1 {
		delete(m.inflight, clientIP)
	} else {
		m.inflight[clientIP] = n - 1
	}
}

func (m *Manager) recordFailure(clientIP string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sweepExpiredLocked(time.Now().Add(-LoginWindow))
	m.failures[clientIP] = append(m.failures[clientIP], time.Now())
}

func (m *Manager) clearFailures(clientIP string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.failures, clientIP)
}
