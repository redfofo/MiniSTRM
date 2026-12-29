package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"ministrm/internal/database"
	"ministrm/internal/pan115"
)

const (
	accountHealthCacheTTL        = 5 * time.Minute
	accountHealthUnknownCacheTTL = 15 * time.Second
	accountHealthProbeWait       = 8 * time.Second
)

const (
	CredentialValid        = "valid"
	CredentialInvalid      = "invalid"
	CredentialUnconfigured = "unconfigured"
	CredentialUnknown      = "unknown"
)

// AccountHealthItem reports independent validity states for an account's Cookie and OpenAPI credentials.
type AccountHealthItem struct {
	ID            int64  `json:"id"`
	HasCookie     bool   `json:"has_cookie"`
	HasOpen       bool   `json:"has_open"`
	CookieStatus  string `json:"cookie_status"`
	CookieMessage string `json:"cookie_message,omitempty"`
	OpenStatus    string `json:"open_status"`
	OpenMessage   string `json:"open_message,omitempty"`
	OpenExpiresAt int64  `json:"open_expires_at,omitempty"`
	CheckedAt     string `json:"checked_at"`
}

type accountHealthCacheEntry struct {
	item      AccountHealthItem
	checkedAt time.Time
}

// SetPan115HTTPClient configures the HTTP client used for live 115 credential health checks.
func (s *Server) SetPan115HTTPClient(hc *http.Client) {
	s.pan115HTTP = hc
}

// SetPan115Endpoints overrides 115 API endpoints for credential health checks (primarily for testing).
func (s *Server) SetPan115Endpoints(ep pan115.Endpoints) {
	s.pan115Endpoints = ep
}

func (s *Server) registerAccountHealthRoutes() {
	s.mux.HandleFunc("GET /api/accounts/health", s.requireAdmin(s.handleAccountsHealth))
}

func (s *Server) invalidateAccountHealth(accountID int64) {
	s.healthMu.Lock()
	defer s.healthMu.Unlock()
	if s.healthCache == nil {
		return
	}
	if accountID <= 0 {
		clear(s.healthCache)
		return
	}
	delete(s.healthCache, accountID)
}

type accountCredRow struct {
	id         int64
	name       string
	cookiePath string
	appID      string
	accessTok  string
	refreshTok string
	expiresAt  int64
}

func (s *Server) handleAccountsHealth(w http.ResponseWriter, r *http.Request) {
	force := r.URL.Query().Get("refresh") == "1" || strings.EqualFold(r.URL.Query().Get("refresh"), "true")
	rows, err := s.db.Query(r.Context(),
		`SELECT id, name, cookie_path, app_id, access_token, refresh_token, token_expires_at FROM accounts ORDER BY role DESC, id`,
	)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	creds := make([]accountCredRow, 0)
	for rows.Next() {
		var row accountCredRow
		if scanErr := rows.Scan(&row.id, &row.name, &row.cookiePath, &row.appID, &row.accessTok, &row.refreshTok, &row.expiresAt); scanErr == nil {
			creds = append(creds, row)
		}
	}
	_ = rows.Close()

	now := time.Now()
	items := make([]AccountHealthItem, len(creds))
	var wg sync.WaitGroup
	for i, row := range creds {
		if !force {
			if cached, ok := s.getCachedAccountHealth(row.id, now); ok {
				items[i] = cached
				continue
			}
		}
		wg.Add(1)
		go func(idx int, acct accountCredRow) {
			defer wg.Done()
			item := s.probeAccountHealth(r.Context(), acct)
			s.setCachedAccountHealth(acct.id, item, time.Now())
			items[idx] = item
		}(i, row)
	}
	wg.Wait()

	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) getCachedAccountHealth(id int64, now time.Time) (AccountHealthItem, bool) {
	s.healthMu.Lock()
	defer s.healthMu.Unlock()
	if s.healthCache == nil {
		return AccountHealthItem{}, false
	}
	entry, ok := s.healthCache[id]
	if !ok {
		return AccountHealthItem{}, false
	}
	ttl := accountHealthCacheTTL
	if entry.item.CookieStatus == CredentialUnknown || entry.item.OpenStatus == CredentialUnknown {
		ttl = accountHealthUnknownCacheTTL
	}
	if now.Sub(entry.checkedAt) > ttl {
		return AccountHealthItem{}, false
	}
	return entry.item, true
}

func (s *Server) setCachedAccountHealth(id int64, item AccountHealthItem, now time.Time) {
	s.healthMu.Lock()
	defer s.healthMu.Unlock()
	if s.healthCache == nil {
		s.healthCache = make(map[int64]accountHealthCacheEntry)
	}
	s.healthCache[id] = accountHealthCacheEntry{item: item, checkedAt: now}
}

func (s *Server) probeAccountHealth(parent context.Context, row accountCredRow) AccountHealthItem {
	hasCookie := strings.TrimSpace(row.cookiePath) != ""
	hasOpen := strings.TrimSpace(row.accessTok) != "" || strings.TrimSpace(row.refreshTok) != ""
	item := AccountHealthItem{
		ID:            row.id,
		HasCookie:     hasCookie,
		HasOpen:       hasOpen,
		CookieStatus:  CredentialUnconfigured,
		OpenStatus:    CredentialUnconfigured,
		OpenExpiresAt: row.expiresAt,
		CheckedAt:     database.UTCNow(),
	}
	hc := s.pan115HTTP
	if hc == nil {
		hc = &http.Client{Timeout: accountHealthProbeWait}
	}

	// Probe sequentially per account to avoid triggering 115 concurrent rate limits from the same IP.
	if hasCookie {
		ctx, cancel := context.WithTimeout(parent, accountHealthProbeWait)
		opts := []pan115.Option{pan115.WithHTTPClient(hc)}
		if s.pan115Endpoints != (pan115.Endpoints{}) {
			opts = append(opts, pan115.WithEndpoints(s.pan115Endpoints))
		}
		cli := pan115.NewClient(row.cookiePath, opts...)
		status, msg := classifyAuthProbeError(cli.CheckAuth(ctx), false)
		cancel()
		item.CookieStatus = status
		item.CookieMessage = msg
		if status != CredentialValid && s.logger != nil {
			s.logger.Warn("115 Cookie 有效性检测异常", "account_id", row.id, "status", status, "reason", msg)
		}
		if s.notifier != nil {
			if status == CredentialInvalid {
				s.notifier.ReportCredentialState(row.id, row.name, "Cookie", true, msg)
			} else if status == CredentialValid {
				s.notifier.ReportCredentialState(row.id, row.name, "Cookie", false, "")
			}
		}
	}
	if hasOpen {
		ctx, cancel := context.WithTimeout(parent, accountHealthProbeWait)
		var refreshedExp int64
		opts := []pan115.Option{
			pan115.WithHTTPClient(hc),
			pan115.WithOpenToken(row.appID, row.accessTok, row.refreshTok, row.expiresAt, func(newAccess, newRefresh string, newExp int64) {
				refreshedExp = newExp
				_, _ = s.db.Exec(context.Background(),
					`UPDATE accounts SET access_token=?, refresh_token=?, token_expires_at=?, updated_at=? WHERE id=?`,
					newAccess, newRefresh, newExp, database.UTCNow(), row.id,
				)
			}),
		}
		if s.pan115Endpoints != (pan115.Endpoints{}) {
			opts = append(opts, pan115.WithEndpoints(s.pan115Endpoints))
		}
		cli := pan115.NewOpenClient(row.appID, row.accessTok, row.refreshTok, row.expiresAt, opts...)
		status, msg := classifyAuthProbeError(cli.CheckAuth(ctx), true)
		cancel()
		item.OpenStatus = status
		item.OpenMessage = msg
		if refreshedExp > 0 {
			item.OpenExpiresAt = refreshedExp
		}
		if status != CredentialValid && s.logger != nil {
			s.logger.Warn("115 OpenAPI 有效性检测异常", "account_id", row.id, "status", status, "reason", msg)
		}
		if s.notifier != nil {
			if status == CredentialInvalid {
				s.notifier.ReportCredentialState(row.id, row.name, "Open API", true, msg)
			} else if status == CredentialValid {
				s.notifier.ReportCredentialState(row.id, row.name, "Open API", false, "")
			}
		}
	}
	return item
}

func classifyAuthProbeError(err error, isOpen bool) (string, string) {
	if err == nil {
		return CredentialValid, ""
	}
	if pan115.IsAuthError(err) {
		return CredentialInvalid, err.Error()
	}
	if isOpen {
		var httpErr *pan115.HTTPError
		if errors.As(err, &httpErr) && httpErr.Code == http.StatusBadRequest {
			return CredentialInvalid, err.Error()
		}
	}
	return CredentialUnknown, err.Error()
}
