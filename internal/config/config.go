package config

import (
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"ministrm/internal/pan115"
)

// Default threshold below which files skip delayed rapid-check and upload directly.
const DelayUploadMinBytes int64 = 10 * 1024 * 1024

// WatchRule describes one local directory monitored for uploads to a 115 or CloudDrive2 folder.
type WatchRule struct {
	ID                   int64    `json:"id" yaml:"id"`
	Name                 string   `json:"name" yaml:"name"`
	LocalDir             string   `json:"local_dir" yaml:"local_dir"`
	TargetType           string   `json:"target_type" yaml:"target_type"` // "115" (default) | "cd2"
	RemotePath           string   `json:"remote_path" yaml:"remote_path"`
	STRMDir              string   `json:"strm_dir" yaml:"strm_dir"`
	DeleteLocal          bool     `json:"delete_local" yaml:"delete_local"`
	GenerateSTRM         bool     `json:"generate_strm" yaml:"generate_strm"`
	IncludeExts          []string `json:"include_exts" yaml:"include_exts"`
	IgnorePatterns       []string `json:"ignore_patterns" yaml:"ignore_patterns"`
	DelayUploadEnabled   bool     `json:"delay_upload_enabled" yaml:"delay_upload_enabled"`
	DelayIntervalMinutes int      `json:"delay_interval_minutes" yaml:"delay_interval_minutes"`
	DelayMaxChecks       int      `json:"delay_max_checks" yaml:"delay_max_checks"`
	DelayFallbackPolicy  string   `json:"delay_fallback_policy" yaml:"delay_fallback_policy"` // "upload" | "fail" | "skip"
	ConfigVersion        int      `json:"config_version" yaml:"config_version"`
	Enabled              bool     `json:"enabled" yaml:"enabled"`
}

// NormalizeDelayFallbackPolicy returns "upload" (default), "fail", or "skip".
func NormalizeDelayFallbackPolicy(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "fail":
		return "fail"
	case "skip":
		return "skip"
	default:
		return "upload"
	}
}

// NormalizeUploadTargetType returns "cd2" or "115" (default).
func NormalizeUploadTargetType(raw string) string {
	if strings.EqualFold(strings.TrimSpace(raw), "cd2") {
		return "cd2"
	}
	return "115"
}

// Config holds immutable process-level runtime settings loaded from env/defaults.
type Config struct {
	Host                         string
	Port                         int
	ProxyPort                    int
	ConfigDir                    string
	LogDir                       string
	DBPath                       string
	STRMDir                      string
	StaticDir                    string
	PublicURL                    string
	STRMBaseURL                  string
	STRMContentEncoded           bool
	EmbyUpstream                 string
	EmbyAPIKey                   string
	TrustedProxyIPs              string
	TempFolderPath               string
	PlaybackCopyRetentionMinutes int
	DirectLinkCacheTTL           time.Duration
	DirectLinkCacheMaxSize       int
	RequestTimeout               time.Duration
	SyncInterval                 time.Duration
	SyncEnabled                  bool
	SystemProxyEnabled           bool
	SystemProxy                  string
	Pan115AuthStrategy           string
	Pan115UploadAuth             string
	Pan115DownloadAuth           string
	Pan115FileAuth               string
	UploadWorkers                int
	UploadStableDuration         time.Duration
	UploadPollInterval           time.Duration
	UploadChunkSize              int64
	CD2APIURL                    string
	CD2APIToken                  string
	CD2UploadImmediately         bool
	TelegramEnabled              bool
	TelegramBotToken             string
	TelegramChatID               string
	TelegramThreadID             int64
	TelegramAPIBaseURL           string
	TelegramBatchSeconds         int
	TelegramSilent               bool
}

// DefaultVideoExts matches the video extensions MiniSTRM indexes into STRM files.
var DefaultVideoExts = []string{
	".mkv", ".mp4", ".avi", ".mov", ".wmv", ".flv", ".m4v", ".ts", ".m2ts", ".mpg", ".mpeg", ".webm", ".iso", ".rmvb",
}

// DefaultSubtitleExts matches the companion subtitle extensions MiniSTRM downloads alongside STRM files.
var DefaultSubtitleExts = []string{
	".srt", ".ass", ".ssa", ".sub", ".idx", ".vtt", ".sup", ".lrc",
}

// Load reads settings from environment variables with safe MiniSTRM defaults.
func Load() (Config, error) {
	configDir := envOr("CONFIG_DIR", "./config")
	logDir := envOr("LOG_DIR", filepath.Join(configDir, "logs"))
	dbPath := envOr("DB_PATH", filepath.Join(configDir, "ministrm.db"))
	strmDir := envOr("STRM_DIR", "/strm")
	port := envInt("PORT", 3005)
	proxyPort := envInt("EMBY_PROXY_PORT", 8090)
	publicURL := strings.TrimRight(envOr("PUBLIC_URL", fmt.Sprintf("http://127.0.0.1:%d", port)), "/")
	strmBaseURL := strings.TrimRight(envOr("STRM_BASE_URL", publicURL), "/")
	embyUpstream := strings.TrimRight(envOr("EMBY_UPSTREAM", ""), "/")
	trusted := envOr("TRUSTED_PROXY_IPS", "")
	if _, err := ParseTrustedProxyPrefixes(trusted); err != nil {
		return Config{}, err
	}
	systemProxy := strings.TrimSpace(os.Getenv("SYSTEM_PROXY"))
	systemProxyEnabled := envBool("SYSTEM_PROXY_ENABLED", systemProxy != "")
	if systemProxyEnabled && systemProxy != "" {
		if _, err := NormalizeProxyURL(systemProxy); err != nil {
			return Config{}, err
		}
	}
	chunkSize := int64(envInt("UPLOAD_CHUNK_SIZE_MB", 10)) * 1024 * 1024
	if chunkSize < 1024*1024 {
		chunkSize = 10 * 1024 * 1024
	}
	authStrategy, err := pan115.NormalizeAuthStrategy(envOr("PAN115_AUTH_STRATEGY", pan115.StrategyAuto))
	if err != nil {
		return Config{}, err
	}
	uploadAuth, err := pan115.NormalizeAuthStrategy(os.Getenv("PAN115_UPLOAD_AUTH"))
	if err != nil {
		return Config{}, err
	}
	downloadAuth, err := pan115.NormalizeAuthStrategy(os.Getenv("PAN115_DOWNLOAD_AUTH"))
	if err != nil {
		return Config{}, err
	}
	fileAuth, err := pan115.NormalizeAuthStrategy(os.Getenv("PAN115_FILE_AUTH"))
	if err != nil {
		return Config{}, err
	}
	cfg := Config{
		Host:                         envOr("HOST", "0.0.0.0"),
		Port:                         port,
		ProxyPort:                    proxyPort,
		ConfigDir:                    configDir,
		LogDir:                       logDir,
		DBPath:                       dbPath,
		STRMDir:                      strmDir,
		StaticDir:                    envOr("STATIC_DIR", ""),
		PublicURL:                    publicURL,
		STRMBaseURL:                  strmBaseURL,
		STRMContentEncoded:           envBool("STRM_CONTENT_ENCODED", false),
		EmbyUpstream:                 embyUpstream,
		EmbyAPIKey:                   strings.TrimSpace(os.Getenv("EMBY_API_KEY")),
		TrustedProxyIPs:              trusted,
		TempFolderPath:               NormalizeCloudPath(envOr("TEMP_FOLDER_PATH", "/ministrm/临时")),
		PlaybackCopyRetentionMinutes: envInt("PLAYBACK_COPY_RETENTION_MINUTES", 30),
		DirectLinkCacheTTL:           time.Duration(envInt("DIRECT_LINK_CACHE_TTL_SECONDS", 600)) * time.Second,
		DirectLinkCacheMaxSize:       envInt("DIRECT_LINK_CACHE_MAX_SIZE", 512),
		RequestTimeout:               time.Duration(envInt("REQUEST_TIMEOUT_SECONDS", 30)) * time.Second,
		SyncInterval:                 time.Duration(envInt("SYNC_INTERVAL_SECONDS", 60)) * time.Second,
		SyncEnabled:                  envBool("SYNC_ENABLED", false),
		SystemProxyEnabled:           systemProxyEnabled,
		SystemProxy:                  systemProxy,
		Pan115AuthStrategy:           authStrategy,
		Pan115UploadAuth:             uploadAuth,
		Pan115DownloadAuth:           downloadAuth,
		Pan115FileAuth:               fileAuth,
		UploadWorkers:                max(envInt("UPLOAD_WORKERS", 2), 1),
		UploadStableDuration:         time.Duration(envInt("UPLOAD_STABLE_SECONDS", 10)) * time.Second,
		UploadPollInterval:           time.Duration(envInt("UPLOAD_POLL_SECONDS", 30)) * time.Second,
		UploadChunkSize:              chunkSize,
		CD2APIURL:                    strings.TrimRight(strings.TrimSpace(os.Getenv("CD2_API_URL")), "/"),
		CD2APIToken:                  strings.TrimSpace(os.Getenv("CD2_API_TOKEN")),
		CD2UploadImmediately:         envBool("CD2_UPLOAD_IMMEDIATELY", false),
		TelegramEnabled:              envBool("TELEGRAM_ENABLED", false),
		TelegramBotToken:             strings.TrimSpace(os.Getenv("TELEGRAM_BOT_TOKEN")),
		TelegramChatID:               strings.TrimSpace(os.Getenv("TELEGRAM_CHAT_ID")),
		TelegramThreadID:             int64(envInt("TELEGRAM_THREAD_ID", 0)),
		TelegramAPIBaseURL:           strings.TrimRight(envOr("TELEGRAM_API_BASE_URL", "https://api.telegram.org"), "/"),
		TelegramBatchSeconds:         envInt("TELEGRAM_BATCH_SECONDS", 15),
		TelegramSilent:               envBool("TELEGRAM_SILENT", false),
	}
	return cfg, nil
}

// EnsureDirectories creates required runtime directories without touching user files.
func (c Config) EnsureDirectories() error {
	for _, dir := range []string{c.ConfigDir, c.LogDir, filepath.Dir(c.DBPath), c.STRMDir} {
		if dir == "" {
			continue
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create dir %s: %w", dir, err)
		}
	}
	return nil
}

// EffectiveSTRMBaseURL returns the configured STRM resolver origin.
func (c Config) EffectiveSTRMBaseURL() string {
	if c.STRMBaseURL != "" {
		return strings.TrimRight(c.STRMBaseURL, "/")
	}
	return strings.TrimRight(c.PublicURL, "/")
}

// EffectivePan115Strategy returns the configured override strategy for op ("upload", "download", "file", or "default").
func (c Config) EffectivePan115Strategy(op string) string {
	var specific string
	switch strings.ToLower(strings.TrimSpace(op)) {
	case pan115.OpUpload:
		specific = c.Pan115UploadAuth
	case pan115.OpDownload:
		specific = c.Pan115DownloadAuth
	case pan115.OpFile:
		specific = c.Pan115FileAuth
	}
	if specific != "" && specific != pan115.StrategyAuto {
		return specific
	}
	if c.Pan115AuthStrategy != "" {
		return c.Pan115AuthStrategy
	}
	return pan115.StrategyAuto
}

// NormalizeCloudPath normalizes a 115 absolute folder path (leading slash, no trailing slash except "/").
func NormalizeCloudPath(raw string) string {
	p := strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/")
	if p == "" || p == "/" {
		return "/"
	}
	parts := strings.Split(p, "/")
	cleaned := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" || part == "." {
			continue
		}
		if part == ".." {
			if len(cleaned) > 0 {
				cleaned = cleaned[:len(cleaned)-1]
			}
			continue
		}
		cleaned = append(cleaned, part)
	}
	if len(cleaned) == 0 {
		return "/"
	}
	return "/" + strings.Join(cleaned, "/")
}

// NormalizeProxyURL validates an http:// or socks5:// proxy URL.
func NormalizeProxyURL(raw string) (string, error) {
	proxy := strings.TrimSpace(raw)
	if proxy == "" {
		return "", nil
	}
	u, err := url.Parse(proxy)
	if err != nil {
		return "", fmt.Errorf("invalid system_proxy: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if (scheme != "http" && scheme != "socks5") || u.Hostname() == "" {
		return "", fmt.Errorf("system_proxy must be an http:// or socks5:// URL")
	}
	if p := u.Port(); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			return "", fmt.Errorf("system_proxy has invalid port: %s", p)
		}
	}
	return proxy, nil
}

// ParseTrustedProxyPrefixes parses comma/semicolon/whitespace separated IP or CIDR entries.
func ParseTrustedProxyPrefixes(raw string) ([]netip.Prefix, error) {
	fields := strings.FieldsFunc(strings.TrimSpace(raw), func(r rune) bool {
		return r == ',' || r == ';' || r == ' ' || r == '\t' || r == '\n'
	})
	out := make([]netip.Prefix, 0, len(fields))
	for _, item := range fields {
		if strings.Contains(item, "/") {
			p, err := netip.ParsePrefix(item)
			if err != nil {
				return nil, fmt.Errorf("invalid trusted_proxy_ips CIDR %q: %w", item, err)
			}
			out = append(out, p.Masked())
			continue
		}
		addr, err := netip.ParseAddr(item)
		if err != nil {
			return nil, fmt.Errorf("invalid trusted_proxy_ips IP %q: %w", item, err)
		}
		out = append(out, netip.PrefixFrom(addr, addr.BitLen()))
	}
	return out, nil
}

func envOr(key, fallback string) string {
	if v, ok := os.LookupEnv(key); ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return fallback
}

func envInt(key string, fallback int) int {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return fallback
	}
	return n
}

func envBool(key string, fallback bool) bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(key)))
	switch v {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		return fallback
	}
}
