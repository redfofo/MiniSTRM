package api

import (
	"bufio"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"ministrm/internal/emby"
	"ministrm/internal/upload"
)

var (
	processStartedAt = time.Now()
	cpuSampleMu      sync.Mutex
	lastCPUIdle      uint64
	lastCPUTotal     uint64
	hasCPUSample     bool
)

func readProcStatCPU() (idle, total uint64, ok bool) {
	f, err := os.Open("/proc/stat")
	if err != nil {
		return 0, 0, false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	if !sc.Scan() {
		return 0, 0, false
	}
	fields := strings.Fields(sc.Text())
	if len(fields) < 5 || fields[0] != "cpu" {
		return 0, 0, false
	}
	var vals []uint64
	for _, fld := range fields[1:] {
		v, err := strconv.ParseUint(fld, 10, 64)
		if err != nil {
			return 0, 0, false
		}
		vals = append(vals, v)
		total += v
	}
	idle = vals[3]
	if len(vals) > 4 {
		idle += vals[4] // iowait
	}
	return idle, total, true
}

func readHostCPUPercent() float64 {
	cpuSampleMu.Lock()
	defer cpuSampleMu.Unlock()
	idle, total, ok := readProcStatCPU()
	if !ok {
		return 0
	}
	if !hasCPUSample {
		lastCPUIdle = idle
		lastCPUTotal = total
		hasCPUSample = true
		time.Sleep(80 * time.Millisecond)
		idle2, total2, ok2 := readProcStatCPU()
		if !ok2 || total2 <= total {
			return 0
		}
		dIdle := idle2 - idle
		dTotal := total2 - total
		lastCPUIdle = idle2
		lastCPUTotal = total2
		return float64(dTotal-dIdle) / float64(dTotal) * 100
	}
	if total <= lastCPUTotal {
		return 0
	}
	dIdle := idle - lastCPUIdle
	dTotal := total - lastCPUTotal
	lastCPUIdle = idle
	lastCPUTotal = total
	pct := float64(dTotal-dIdle) / float64(dTotal) * 100
	if pct < 0 {
		return 0
	}
	if pct > 100 {
		return 100
	}
	return pct
}

func (s *Server) registerActivityRoutes() {
	s.mux.HandleFunc("GET /api/activity", s.requireAdmin(s.handleActivity))
	s.mux.HandleFunc("GET /api/system/stats", s.requireAdmin(s.handleSystemStats))
	s.mux.HandleFunc("GET /api/emby/items/{id}/poster", s.requireAdmin(s.handleEmbyItemPoster))
	s.mux.HandleFunc("GET /api/emby/users/{id}/avatar", s.requireAdmin(s.handleEmbyUserAvatar))
}

func (s *Server) handleActivity(w http.ResponseWriter, r *http.Request) {
	running := false
	var syncStatus any
	if s.sync != nil {
		running, syncStatus = s.sync.Status()
	}
	uploads := []upload.ActiveUpload{}
	if s.upload != nil {
		uploads = s.upload.ActiveUploads()
	}
	sessions := []emby.ActiveSession{}
	if s.embyClient != nil && s.embyClient.Configured() {
		if live, err := s.embyClient.ActiveSessions(r.Context()); err == nil {
			s.transfers.annotate(live, time.Now())
			sessions = live
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"sync": map[string]any{
			"running": running,
			"status":  syncStatus,
		},
		"uploads":  uploads,
		"sessions": sessions,
	})
}

func (s *Server) handleEmbyItemPoster(w http.ResponseWriter, r *http.Request) {
	if s.embyClient == nil || !s.embyClient.Configured() {
		http.NotFound(w, r)
		return
	}
	itemID := r.PathValue("id")
	tag := r.URL.Query().Get("tag")
	imgType := r.URL.Query().Get("type")
	data, ct, err := s.embyClient.FetchItemImage(r.Context(), itemID, imgType, tag)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "private, max-age=3600")
	_, _ = w.Write(data)
}

func (s *Server) handleEmbyUserAvatar(w http.ResponseWriter, r *http.Request) {
	if s.embyClient == nil || !s.embyClient.Configured() {
		http.NotFound(w, r)
		return
	}
	userID := r.PathValue("id")
	tag := r.URL.Query().Get("tag")
	data, ct, err := s.embyClient.FetchUserAvatar(r.Context(), userID, tag)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "private, max-age=3600")
	_, _ = w.Write(data)
}

type diskUsage struct {
	Path      string  `json:"path"`
	Total     uint64  `json:"total"`
	Used      uint64  `json:"used"`
	Available uint64  `json:"available"`
	Percent   float64 `json:"percent"`
}

func readDiskUsage(path string) *diskUsage {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return nil
	}
	total := st.Blocks * uint64(st.Bsize)
	avail := st.Bavail * uint64(st.Bsize)
	used := uint64(0)
	if total >= st.Bfree*uint64(st.Bsize) {
		used = total - st.Bfree*uint64(st.Bsize)
	}
	pct := 0.0
	if total > 0 {
		pct = float64(used) / float64(total) * 100
	}
	return &diskUsage{
		Path:      path,
		Total:     total,
		Used:      used,
		Available: avail,
		Percent:   pct,
	}
}

func readProcessRSS() uint64 {
	f, err := os.Open("/proc/self/status")
	if err != nil {
		return 0
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "VmRSS:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return 0
		}
		kb, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			return 0
		}
		return kb * 1024
	}
	return 0
}

func readHostMemory() (totalBytes, availBytes uint64) {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return 0, 0
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		kb, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			continue
		}
		switch fields[0] {
		case "MemTotal:":
			totalBytes = kb * 1024
		case "MemAvailable:":
			availBytes = kb * 1024
		}
	}
	return totalBytes, availBytes
}

func (s *Server) countTable(r *http.Request, query string) int {
	var n int
	_ = s.db.QueryRow(r.Context(), query).Scan(&n)
	return n
}

func (s *Server) handleSystemStats(w http.ResponseWriter, r *http.Request) {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	procRSS := readProcessRSS()
	if procRSS == 0 {
		procRSS = ms.Sys
	}
	cpuPct := readHostCPUPercent()
	hostTotal, hostAvail := readHostMemory()
	hostUsed := uint64(0)
	hostPct := 0.0
	if hostTotal > 0 && hostTotal >= hostAvail {
		hostUsed = hostTotal - hostAvail
		hostPct = float64(hostUsed) / float64(hostTotal) * 100
	}

	strmDir := s.configSnapshot().STRMDir
	if s.lifecycle != nil {
		_, strmDir, _ = s.lifecycle.RuntimeConfig()
	}
	disks := make([]diskUsage, 0, 2)
	seen := make(map[string]struct{})
	for _, p := range []string{strmDir, "/config", "/"} {
		if p == "" {
			continue
		}
		if _, dup := seen[p]; dup {
			continue
		}
		if du := readDiskUsage(p); du != nil {
			seen[p] = struct{}{}
			disks = append(disks, *du)
		}
	}

	directCache := 0
	if s.playback != nil {
		directCache = s.playback.DirectLinkCacheCount()
	}
	embyCache := emby.CacheStats{}
	if s.embyClient != nil {
		embyCache = s.embyClient.CacheStats()
	}
	var uploadStats upload.UploadStats
	if s.upload != nil {
		if st, err := s.upload.Stats(r.Context()); err == nil {
			uploadStats = st
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"uptime_seconds": int64(time.Since(processStartedAt).Seconds()),
		"go_version":     runtime.Version(),
		"os":             runtime.GOOS,
		"arch":           runtime.GOARCH,
		"cpu_cores":      runtime.NumCPU(),
		"cpu_percent":    cpuPct,
		"goroutines":     runtime.NumGoroutine(),
		"memory": map[string]any{
			"go_alloc":   ms.Alloc,
			"go_sys":     ms.Sys,
			"go_rss":     procRSS,
			"host_total": hostTotal,
			"host_used":  hostUsed,
			"host_avail": hostAvail,
			"percent":    hostPct,
		},
		"disks": disks,
		"counts": map[string]any{
			"media_files":      s.countTable(r, `SELECT COUNT(*) FROM media_files`),
			"upload_rules":     s.countTable(r, `SELECT COUNT(*) FROM upload_watch_rules`),
			"strm_rules":       s.countTable(r, `SELECT COUNT(*) FROM strm_rules`),
			"upload_jobs":      s.countTable(r, `SELECT COUNT(*) FROM upload_jobs`),
			"playback_records": s.countTable(r, `SELECT COUNT(*) FROM playback_records`),
			"sync_runs":        s.countTable(r, `SELECT COUNT(*) FROM sync_runs`),
			"accounts":         s.countTable(r, `SELECT COUNT(*) FROM accounts WHERE enabled=1`),
		},
		"cache": map[string]any{
			"direct_link_entries": directCache,
			"pickcode_entries":    embyCache.PickCodeEntries,
			"device_user_entries": embyCache.DeviceUserEntries,
		},
		"upload_stats": uploadStats,
	})
}
