package api

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

var spaRoutes = []string{
	"/",
	"/accounts",
	"/rules",
	"/logs",
	"/records",
	"/records/sync-runs",
	"/records/playback",
	"/records/strm",
	"/settings",
	"/settings/emby",
	"/settings/strm",
	"/settings/pan115",
	"/settings/notify",
	"/settings/network",
	"/settings/system",
}

// SetStaticDir configures serving the built React frontend (react-app/).
func (s *Server) SetStaticDir(staticDir string) {
	s.staticDir = strings.TrimSpace(staticDir)
}

func (s *Server) registerFrontendRoutes() {
	s.mux.HandleFunc("GET /app-assets/{assetPath...}", s.handleAppAsset)
	for _, route := range spaRoutes {
		if route == "/" {
			s.mux.HandleFunc("GET /{$}", s.handleSPAShell)
		} else {
			s.mux.HandleFunc("GET "+route, s.handleSPAShell)
			s.mux.HandleFunc("GET "+route+"/", s.handleSPAShell)
		}
	}
}

func (s *Server) handleAppAsset(w http.ResponseWriter, r *http.Request) {
	if s.staticDir == "" {
		http.NotFound(w, r)
		return
	}
	assetsRoot, err := filepath.Abs(filepath.Join(s.staticDir, "react-app", "assets"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	rel := strings.TrimPrefix(r.PathValue("assetPath"), "assets/")
	target, err := filepath.Abs(filepath.Join(assetsRoot, filepath.FromSlash(rel)))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	check, err := filepath.Rel(assetsRoot, target)
	if err != nil || check == ".." || strings.HasPrefix(check, ".."+string(filepath.Separator)) {
		http.NotFound(w, r)
		return
	}
	if info, err := os.Stat(target); err != nil || info.IsDir() {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	http.ServeFile(w, r, target)
}

func (s *Server) handleSPAShell(w http.ResponseWriter, r *http.Request) {
	if s.staticDir == "" {
		http.Error(w, "Frontend build is not installed", http.StatusServiceUnavailable)
		return
	}
	indexPath := filepath.Join(s.staticDir, "react-app", "index.html")
	if info, err := os.Stat(indexPath); err != nil || info.IsDir() {
		http.Error(w, "Frontend build is not installed", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Cache-Control", "no-cache")
	http.ServeFile(w, r, indexPath)
}
