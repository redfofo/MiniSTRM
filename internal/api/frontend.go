package api

import (
	"fmt"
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
	s.mux.HandleFunc("GET /apple-touch-icon.png", s.handleRootIcon("apple-touch-icon.png"))
	s.mux.HandleFunc("GET /apple-touch-icon-precomposed.png", s.handleRootIcon("apple-touch-icon.png"))
	s.mux.HandleFunc("GET /favicon.ico", s.handleRootIcon("apple-touch-icon.png"))
	s.mux.HandleFunc("GET /pwa-192x192.png", s.handleRootIcon("pwa-192x192.png"))
	s.mux.HandleFunc("GET /pwa-512x512.png", s.handleRootIcon("pwa-512x512.png"))
	s.mux.HandleFunc("GET /pwa-maskable-512x512.png", s.handleRootIcon("pwa-maskable-512x512.png"))
	s.mux.HandleFunc("GET /manifest.webmanifest", s.handleRootFile("manifest.webmanifest", "application/manifest+json; charset=utf-8", "no-cache", nil))
	s.mux.HandleFunc("GET /sw.js", s.handleRootFile("sw.js", "application/javascript; charset=utf-8", "no-cache", map[string]string{
		"Service-Worker-Allowed": "/",
	}))
	for _, route := range spaRoutes {
		if route == "/" {
			s.mux.HandleFunc("GET /{$}", s.handleSPAShell)
		} else {
			s.mux.HandleFunc("GET "+route, s.handleSPAShell)
			s.mux.HandleFunc("GET "+route+"/", s.handleSPAShell)
		}
	}
}

func (s *Server) handleRootIcon(name string) http.HandlerFunc {
	return s.handleRootFile(name, "", "public, max-age=86400", nil)
}

func (s *Server) handleRootFile(name, contentType, cacheControl string, extraHeaders map[string]string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.staticDir == "" {
			http.NotFound(w, r)
			return
		}
		target := filepath.Join(s.staticDir, "react-app", name)
		info, err := os.Stat(target)
		if err != nil || info.IsDir() {
			http.NotFound(w, r)
			return
		}
		if contentType != "" {
			w.Header().Set("Content-Type", contentType)
		}
		if cacheControl != "" {
			w.Header().Set("Cache-Control", cacheControl)
			if cacheControl == "no-cache" {
				w.Header().Set("ETag", fmt.Sprintf(`W/"%x-%x"`, info.Size(), info.ModTime().UnixNano()))
			}
		}
		for k, v := range extraHeaders {
			w.Header().Set(k, v)
		}
		http.ServeFile(w, r, target)
	}
}

func (s *Server) handleAppAsset(w http.ResponseWriter, r *http.Request) {
	if s.staticDir == "" {
		http.NotFound(w, r)
		return
	}
	root := filepath.Join(s.staticDir, "react-app")
	assetsRoot, err := filepath.Abs(filepath.Join(root, "assets"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	rawPath := strings.TrimPrefix(r.PathValue("assetPath"), "/")
	if rawPath == "apple-touch-icon.png" {
		target := filepath.Join(root, "apple-touch-icon.png")
		if info, err := os.Stat(target); err == nil && !info.IsDir() {
			w.Header().Set("Cache-Control", "public, max-age=86400")
			http.ServeFile(w, r, target)
			return
		}
	}
	rel := strings.TrimPrefix(rawPath, "assets/")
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
	info, err := os.Stat(indexPath)
	if err != nil || info.IsDir() {
		http.Error(w, "Frontend build is not installed", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("ETag", fmt.Sprintf(`W/"%x-%x"`, info.Size(), info.ModTime().UnixNano()))
	http.ServeFile(w, r, indexPath)
}
