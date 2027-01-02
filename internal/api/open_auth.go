package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"ministrm/internal/config"
	"ministrm/internal/database"
	"ministrm/internal/pan115"
)

// SetOpenAuth attaches the 115 official Open API PKCE login manager.
func (s *Server) SetOpenAuth(mgr *pan115.OpenAuthManager) {
	s.openAuth = mgr
}

func (s *Server) registerOpenAuthRoutes() {
	s.mux.HandleFunc("POST /api/accounts/open/start", s.requireAdmin(s.handleOpenAuthStart))
	s.mux.HandleFunc("GET /api/accounts/open/{token}/image", s.requireAdmin(s.handleOpenAuthImage))
	s.mux.HandleFunc("GET /api/accounts/open/{token}/poll", s.requireAdmin(s.handleOpenAuthPoll))
}

func (s *Server) handleOpenAuthStart(w http.ResponseWriter, r *http.Request) {
	if s.openAuth == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"detail": "Open API auth not configured"})
		return
	}
	var body struct {
		AppID          string `json:"app_id"`
		AccountName    string `json:"account_name"`
		Role           string `json:"role"`
		TempFolderPath string `json:"temp_folder_path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "invalid json"})
		return
	}
	if body.Role == "" {
		body.Role = "main"
	}
	if body.TempFolderPath == "" {
		body.TempFolderPath = s.configSnapshot().TempFolderPath
	}
	sess, err := s.openAuth.Start(r.Context(), body.AppID, body.AccountName, body.Role, config.NormalizeCloudPath(body.TempFolderPath))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, sess)
}

func (s *Server) handleOpenAuthImage(w http.ResponseWriter, r *http.Request) {
	if s.openAuth == nil {
		http.Error(w, "Open API auth not configured", http.StatusServiceUnavailable)
		return
	}
	img, err := s.openAuth.Image(r.Context(), r.PathValue("token"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	_, _ = w.Write(img)
}

func (s *Server) handleOpenAuthPoll(w http.ResponseWriter, r *http.Request) {
	if s.openAuth == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"detail": "Open API auth not configured"})
		return
	}
	token := r.PathValue("token")
	sess, err := s.openAuth.Poll(r.Context(), token)
	if err != nil {
		if errors.Is(err, pan115.ErrQRUnavailable) {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"detail": err.Error()})
			return
		}
		writeJSON(w, http.StatusNotFound, map[string]any{"detail": err.Error()})
		return
	}
	resp := map[string]any{
		"token":      sess.Token,
		"app_id":     sess.AppID,
		"status":     sess.Status,
		"role":       sess.Role,
		"authorized": sess.Status == "claimed",
	}
	if sess.Status == "authorized" && sess.Tokens.AccessToken != "" {
		claimedSess, claimedNow, cerr := s.openAuth.Claim(token)
		if cerr != nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"detail": cerr.Error()})
			return
		}
		if claimedNow {
			now := database.UTCNow()
			name := claimedSess.AccountName
			if name == "" {
				if claimedSess.Role == "main" {
					name = "115 主账号 (Open)"
				} else {
					name = "115 子账号 (Open)"
				}
			}
			newUID := strings.TrimSpace(claimedSess.UID)
			res, err := s.db.Exec(r.Context(), `
INSERT INTO accounts(name, client_type, cookie_path, role, temp_folder_path, enabled, auth_mode, app_id, access_token, refresh_token, token_expires_at, pan115_uid, created_at, updated_at)
VALUES(?,?,?,?,?,1,'open',?,?,?,?,?,?,?)`,
				name, "open", "", claimedSess.Role, claimedSess.TempFolderPath,
				claimedSess.AppID, claimedSess.Tokens.AccessToken, claimedSess.Tokens.RefreshToken, claimedSess.Tokens.ExpiresAt, newUID,
				now, now,
			)
			if err != nil {
				// If main account already exists, verify UID before merging Open API credentials with existing Cookie.
				if claimedSess.Role != "main" {
					s.openAuth.ReleaseClaim(token)
					writeJSON(w, http.StatusInternalServerError, map[string]any{"detail": err.Error()})
					return
				}
				var existingID int64
				var existingUID, existingCookie, authMode string
				var hasCookie int
				if qerr := s.db.QueryRow(r.Context(),
					`SELECT id, pan115_uid, cookie_path, auth_mode, (cookie_path<>'') FROM accounts WHERE role='main' LIMIT 1`,
				).Scan(&existingID, &existingUID, &existingCookie, &authMode, &hasCookie); qerr != nil {
					s.openAuth.ReleaseClaim(token)
					writeJSON(w, http.StatusInternalServerError, map[string]any{"detail": err.Error()})
					return
				}
				if existingUID == "" {
					existingUID = pan115.ExtractUIDFromCookie(existingCookie)
				}
				// Require matching UID whenever merging/updating an existing main account.
				if (hasCookie != 0 && (existingUID == "" || newUID == "" || existingUID != newUID)) ||
					(existingUID != "" && newUID != "" && existingUID != newUID) {
					s.openAuth.ReleaseClaim(token)
					writeJSON(w, http.StatusConflict, map[string]any{"detail": errAccountUIDMismatch.Error()})
					return
				}
				nextMode := pan115.StrategyOpen
				if hasCookie != 0 && existingUID != "" && existingUID == newUID && (authMode == pan115.StrategyCookieFirst || authMode == pan115.StrategyOpenFirst) {
					nextMode = authMode
				}
				uidToSave := newUID
				if uidToSave == "" {
					uidToSave = existingUID
				}
				if _, uerr := s.db.Exec(r.Context(), `
UPDATE accounts SET auth_mode=?, app_id=?, access_token=?, refresh_token=?, token_expires_at=?, pan115_uid=?, updated_at=?
WHERE id=?`,
					nextMode, claimedSess.AppID, claimedSess.Tokens.AccessToken, claimedSess.Tokens.RefreshToken, claimedSess.Tokens.ExpiresAt, uidToSave, now, existingID,
				); uerr != nil {
					s.openAuth.ReleaseClaim(token)
					writeJSON(w, http.StatusInternalServerError, map[string]any{"detail": uerr.Error()})
					return
				}
				s.openAuth.CompleteClaim(token)
				s.invalidateAccountHealth(existingID)
				resp["status"] = "claimed"
				resp["authorized"] = true
				resp["account_id"] = existingID
				resp["auth_mode"] = nextMode
				resp["has_cookie"] = hasCookie != 0
				resp["has_open"] = true
			} else if id, lerr := res.LastInsertId(); lerr == nil {
				s.openAuth.CompleteClaim(token)
				s.invalidateAccountHealth(id)
				resp["status"] = "claimed"
				resp["authorized"] = true
				resp["account_id"] = id
				resp["auth_mode"] = pan115.StrategyOpen
				resp["has_cookie"] = false
				resp["has_open"] = true
			}
		} else {
			resp["status"] = claimedSess.Status
			resp["authorized"] = claimedSess.Status == "claimed"
		}
	}
	writeJSON(w, http.StatusOK, resp)
}
