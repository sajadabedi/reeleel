package config

import (
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/sajadabedi/reeleel/internal/language"
	"github.com/sajadabedi/reeleel/internal/library"
)

const (
	// TrailerDownloadModeAll downloads every distinct remote trailer candidate for an item.
	TrailerDownloadModeAll = "all"
	// TrailerDownloadModeBest downloads only the single highest-scoring trailer per item.
	TrailerDownloadModeBest = "best"
	// DefaultFileMode is the default POSIX file mode applied to committed trailer files.
	DefaultFileMode os.FileMode = 0o644
)

// Config holds validated runtime configuration for Reeleel.
type Config struct {
	JellyfinURL        string
	JellyfinAPIKey     string
	JellyfinClientName string
	JellyfinDeviceName string
	JellyfinDeviceID   string
	EmbyURL            string
	EmbyAPIKey         string
	PlexURL            string
	PlexToken          string
	SiloURL            string
	SiloAPIKey         string

	MediaPath             string
	MediaPathMappings     library.PathMappings
	ConfigPath            string
	ListenAddr              string
	ServiceAPIToken         string
	StatusAPIToken          string
	TMDBAPIKey              string
	WebhookSecret           string
	HealthcheckPingURL      string
	HealthcheckPingInterval time.Duration
	AutoDownloadMode        string
	ScanInterval          time.Duration
	StartupScanDelay      time.Duration
	Concurrency           int
	MaxHeight             int
	DownloadDelay         time.Duration
	TrailerDirName        string
	TrailerFilename       string
	TrailerDownloadMode   string
	TrailerLanguages      []string
	TrailerLanguageStrict bool
	SeasonTrailers        bool
	CookiesFile           string
	FileMode              os.FileMode
	FileModeDisabled      bool
	CommandTimeout        time.Duration
	ProbeTimeout          time.Duration
	LogLevel              slog.Level
	LogLevelRaw           string
	TZ                    string
	YTDLPBin              string
	YTDLPJSRuntimes       string
	FFProbeBin            string
	FFmpegBin             string
	Version               string
}

// RedactedSummary returns a safe map of configuration values with secrets masked.
type RedactedSummary struct {
	JellyfinURL           string   `json:"jellyfin_url,omitempty"`
	JellyfinAPIKeySet     bool     `json:"jellyfin_api_key_set,omitempty"`
	EmbyURL               string   `json:"emby_url,omitempty"`
	EmbyAPIKeySet         bool     `json:"emby_api_key_set,omitempty"`
	PlexURL               string   `json:"plex_url,omitempty"`
	PlexTokenSet          bool     `json:"plex_token_set,omitempty"`
	SiloURL               string   `json:"silo_url,omitempty"`
	SiloAPIKeySet         bool     `json:"silo_api_key_set,omitempty"`
	MediaPath             string   `json:"media_path"`
	ConfigPath            string   `json:"config_path"`
	ListenAddr              string   `json:"listen_addr"`
	ServiceAuthEnabled      bool     `json:"service_auth_enabled"`
	StatusAPITokenSet       bool     `json:"status_api_token_set,omitempty"`
	TMDBConfigured          bool     `json:"tmdb_configured"`
	WebhookSecretSet        bool     `json:"webhook_secret_set"`
	HealthcheckPingEnabled  bool     `json:"healthcheck_ping_enabled"`
	HealthcheckPingInterval string   `json:"healthcheck_ping_interval,omitempty"`
	AutoDownload            bool     `json:"auto_download"`
	AutoDownloadMode      string   `json:"auto_download_mode"`
	ScanInterval          string   `json:"scan_interval"`
	StartupScanDelay      string   `json:"startup_scan_delay"`
	Concurrency           int      `json:"concurrency"`
	MaxHeight             int      `json:"max_height"`
	DownloadDelay         string   `json:"download_delay"`
	TrailerDirName        string   `json:"trailer_dir_name"`
	TrailerFilename       string   `json:"trailer_filename"`
	TrailerDownloadMode   string   `json:"trailer_download_mode"`
	TrailerLanguages      []string `json:"trailer_languages"`
	TrailerLanguageStrict bool     `json:"trailer_language_strict"`
	SeasonTrailers        bool     `json:"season_trailers"`
	CookiesFile           string   `json:"cookies_file"`
	CookiesPresent        bool     `json:"cookies_present"`
	FileMode              string   `json:"file_mode"`
	CommandTimeout        string   `json:"command_timeout"`
	ProbeTimeout          string   `json:"probe_timeout"`
	YTDLPJSRuntimes       string   `json:"ytdlp_js_runtimes,omitempty"`
	LogLevel              string   `json:"log_level"`
	TZ                    string   `json:"tz"`
}

// Summary produces a non-secret configuration summary suitable for API responses and startup logs.
func (c Config) Summary() RedactedSummary {
	cookiesPresent := false
	if c.CookiesFile != "" {
		if info, err := os.Stat(c.CookiesFile); err == nil && !info.IsDir() {
			cookiesPresent = true
		}
	}
	langs := append([]string(nil), c.TrailerLanguages...)
	if len(langs) == 0 {
		langs = language.DefaultLanguages()
	}
	jsRuntimes := c.YTDLPJSRuntimes
	if strings.TrimSpace(jsRuntimes) == "" {
		jsRuntimes = "auto"
	}
	fileMode := "none"
	if !c.FileModeDisabled {
		mode := c.FileMode
		if mode == 0 {
			mode = DefaultFileMode
		}
		fileMode = fmt.Sprintf("%04o", mode)
	}
	healthPingInterval := ""
	if c.HealthcheckPingURL != "" && c.HealthcheckPingInterval > 0 {
		healthPingInterval = c.HealthcheckPingInterval.String()
	}
	return RedactedSummary{
		JellyfinURL:             c.JellyfinURL,
		JellyfinAPIKeySet:       c.JellyfinAPIKey != "",
		EmbyURL:                 c.EmbyURL,
		EmbyAPIKeySet:           c.EmbyAPIKey != "",
		PlexURL:                 c.PlexURL,
		PlexTokenSet:            c.PlexToken != "",
		SiloURL:                 c.SiloURL,
		SiloAPIKeySet:           c.SiloAPIKey != "",
		MediaPath:               c.MediaPath,
		ConfigPath:              c.ConfigPath,
		ListenAddr:              c.ListenAddr,
		ServiceAuthEnabled:      c.ServiceAPIToken != "",
		StatusAPITokenSet:       c.StatusAPIToken != "",
		TMDBConfigured:          c.TMDBAPIKey != "",
		WebhookSecretSet:        c.WebhookSecret != "",
		HealthcheckPingEnabled:  c.HealthcheckPingURL != "",
		HealthcheckPingInterval: healthPingInterval,
		AutoDownload:            c.AutoDownloadMode == "new" || c.AutoDownloadMode == "all",
		AutoDownloadMode:      c.AutoDownloadMode,
		ScanInterval:          c.ScanInterval.String(),
		StartupScanDelay:      c.StartupScanDelay.String(),
		Concurrency:           c.Concurrency,
		MaxHeight:             c.MaxHeight,
		DownloadDelay:         c.DownloadDelay.String(),
		TrailerDirName:        c.TrailerDirName,
		TrailerFilename:       c.TrailerFilename,
		TrailerDownloadMode:   c.EffectiveTrailerDownloadMode(),
		TrailerLanguages:      langs,
		TrailerLanguageStrict: c.TrailerLanguageStrict,
		SeasonTrailers:        c.SeasonTrailers,
		CookiesFile:           c.CookiesFile,
		CookiesPresent:        cookiesPresent,
		FileMode:              fileMode,
		CommandTimeout:        c.CommandTimeout.String(),
		ProbeTimeout:          c.ProbeTimeout.String(),
		YTDLPJSRuntimes:       jsRuntimes,
		LogLevel:              c.LogLevelRaw,
		TZ:                    c.TZ,
	}
}

// DBPath returns the SQLite database path inside ConfigPath.
func (c Config) DBPath() string {
	if c.EmbyURL != "" {
		return filepath.Join(c.ConfigPath, "trailers-emby.db")
	}
	if c.PlexURL != "" {
		return filepath.Join(c.ConfigPath, "trailers-plex.db")
	}
	if c.SiloURL != "" {
		return filepath.Join(c.ConfigPath, "trailers-silo.db")
	}
	return filepath.Join(c.ConfigPath, "trailers.db")
}

// ServerType returns the configured media server name used in status responses.
func (c Config) ServerType() string {
	if c.EmbyURL != "" {
		return "emby"
	}
	if c.PlexURL != "" {
		return "plex"
	}
	if c.SiloURL != "" {
		return "silo"
	}
	return "jellyfin"
}

// EffectiveTrailerDownloadMode returns the normalized trailer download mode ("all" or "best").
func (c Config) EffectiveTrailerDownloadMode() string {
	if strings.EqualFold(strings.TrimSpace(c.TrailerDownloadMode), TrailerDownloadModeBest) {
		return TrailerDownloadModeBest
	}
	return TrailerDownloadModeAll
}

// Load reads configuration from the process environment using os.Getenv and validates all settings.
func Load(version string) (Config, error) {
	return LoadFromEnv(os.Getenv, version)
}

// LoadFromEnv reads configuration from a lookup function and validates all settings.
func LoadFromEnv(getenv func(string) string, version string) (Config, error) {
	get := func(key, def string) string {
		if v := strings.TrimSpace(getenv(key)); v != "" {
			return v
		}
		return def
	}

	plexURL := strings.TrimSpace(getenv("PLEX_URL"))
	plexToken := strings.TrimSpace(getenv("PLEX_TOKEN"))
	defaultTrailerDir := "trailers"
	if plexURL != "" || plexToken != "" {
		defaultTrailerDir = "Trailers"
	}

	cfg := Config{
		JellyfinURL:         strings.TrimSpace(getenv("JELLYFIN_URL")),
		JellyfinAPIKey:      strings.TrimSpace(getenv("JELLYFIN_API_KEY")),
		JellyfinClientName:  get("JELLYFIN_CLIENT_NAME", "Reeleel"),
		JellyfinDeviceName:  get("JELLYFIN_DEVICE_NAME", "Reeleel"),
		JellyfinDeviceID:    get("JELLYFIN_DEVICE_ID", "reeleel-service"),
		EmbyURL:             strings.TrimSpace(getenv("EMBY_URL")),
		EmbyAPIKey:          strings.TrimSpace(getenv("EMBY_API_KEY")),
		PlexURL:             plexURL,
		PlexToken:           plexToken,
		SiloURL:             strings.TrimSpace(getenv("SILO_URL")),
		SiloAPIKey:          strings.TrimSpace(getenv("SILO_API_KEY")),
		MediaPath:           get("MEDIA_PATH", "/data"),
		ConfigPath:          get("CONFIG_PATH", "/config"),
		ListenAddr:          get("LISTEN_ADDR", ":7890"),
		ServiceAPIToken:     strings.TrimSpace(getenv("SERVICE_API_TOKEN")),
		StatusAPIToken:      strings.TrimSpace(getenv("STATUS_API_TOKEN")),
		TMDBAPIKey:          strings.TrimSpace(getenv("TMDB_API_KEY")),
		WebhookSecret:       strings.TrimSpace(getenv("WEBHOOK_SECRET")),
		HealthcheckPingURL:  strings.TrimSpace(getenv("HEALTHCHECK_PING_URL")),
		TrailerDirName:      get("TRAILER_DIR_NAME", defaultTrailerDir),
		TrailerFilename:     get("TRAILER_FILENAME", "Official Trailer.mp4"),
		TrailerDownloadMode: strings.ToLower(get("TRAILER_DOWNLOAD_MODE", TrailerDownloadModeAll)),
		CookiesFile:         get("COOKIES_FILE", "/config/cookies.txt"),
		LogLevelRaw:         strings.ToLower(get("LOG_LEVEL", "info")),
		TZ:                  get("TZ", "UTC"),
		YTDLPBin:            get("YTDLP_BIN", "yt-dlp"),
		YTDLPJSRuntimes:     get("YTDLP_JS_RUNTIMES", "auto"),
		FFProbeBin:          get("FFPROBE_BIN", "ffprobe"),
		FFmpegBin:           get("FFMPEG_BIN", "ffmpeg"),
		Version:             version,
	}

	var err error
	cfg.MediaPathMappings, err = library.ParsePathMappings(cfg.MediaPath, getenv("MEDIA_PATH_MAPPINGS"))
	if err != nil {
		return Config{}, fmt.Errorf("MEDIA_PATH_MAPPINGS: %w", err)
	}
	modeRaw := strings.ToLower(strings.TrimSpace(getenv("AUTO_DOWNLOAD_MODE")))
	if modeRaw == "" {
		legacyRaw := strings.TrimSpace(getenv("AUTO_DOWNLOAD"))
		if legacyRaw == "" {
			modeRaw = "new"
		} else {
			legacyEnabled, parseErr := parseBool(legacyRaw, "AUTO_DOWNLOAD")
			if parseErr != nil {
				return Config{}, parseErr
			}
			if legacyEnabled {
				modeRaw = "all"
			} else {
				modeRaw = "off"
			}
		}
	}
	if modeRaw != "new" && modeRaw != "all" && modeRaw != "off" {
		return Config{}, fmt.Errorf("AUTO_DOWNLOAD_MODE must be one of new, all, off; got %q", modeRaw)
	}
	if cfg.TrailerDownloadMode != TrailerDownloadModeAll && cfg.TrailerDownloadMode != TrailerDownloadModeBest {
		return Config{}, fmt.Errorf("TRAILER_DOWNLOAD_MODE must be one of all, best; got %q", cfg.TrailerDownloadMode)
	}
	cfg.AutoDownloadMode = modeRaw
	if cfg.ScanInterval, err = parseDuration(get("SCAN_INTERVAL", "30m"), "SCAN_INTERVAL", true); err != nil {
		return Config{}, err
	}
	if cfg.StartupScanDelay, err = parseDuration(get("STARTUP_SCAN_DELAY", "30s"), "STARTUP_SCAN_DELAY", true); err != nil {
		return Config{}, err
	}
	if cfg.Concurrency, err = parseInt(get("CONCURRENCY", "1"), "CONCURRENCY"); err != nil {
		return Config{}, err
	}
	if cfg.MaxHeight, err = parseInt(get("MAX_HEIGHT", "1080"), "MAX_HEIGHT"); err != nil {
		return Config{}, err
	}
	if cfg.DownloadDelay, err = parseDuration(get("DOWNLOAD_DELAY", "2m"), "DOWNLOAD_DELAY", true); err != nil {
		return Config{}, err
	}
	if cfg.CommandTimeout, err = parseDuration(get("COMMAND_TIMEOUT", "15m"), "COMMAND_TIMEOUT", false); err != nil {
		return Config{}, err
	}
	if cfg.ProbeTimeout, err = parseDuration(get("PROBE_TIMEOUT", "45s"), "PROBE_TIMEOUT", false); err != nil {
		return Config{}, err
	}
	if cfg.HealthcheckPingInterval, err = parseDuration(get("HEALTHCHECK_PING_INTERVAL", "5m"), "HEALTHCHECK_PING_INTERVAL", false); err != nil {
		return Config{}, err
	}
	if cfg.LogLevel, err = parseLogLevel(cfg.LogLevelRaw); err != nil {
		return Config{}, err
	}
	if rawLangs := strings.TrimSpace(getenv("TRAILER_LANGUAGES")); rawLangs != "" {
		cfg.TrailerLanguages = strings.Split(rawLangs, ",")
	}
	if rawStrict := strings.TrimSpace(getenv("TRAILER_LANGUAGE_STRICT")); rawStrict != "" {
		strict, strictErr := parseBool(rawStrict, "TRAILER_LANGUAGE_STRICT")
		if strictErr != nil {
			return Config{}, strictErr
		}
		cfg.TrailerLanguageStrict = strict
	}
	if rawSeasons := strings.TrimSpace(getenv("SEASON_TRAILERS")); rawSeasons != "" {
		seasonTrailers, seasonErr := parseBool(rawSeasons, "SEASON_TRAILERS")
		if seasonErr != nil {
			return Config{}, seasonErr
		}
		cfg.SeasonTrailers = seasonTrailers
	}
	if mode, disabled, modeErr := parseFileMode(getenv("FILE_MODE")); modeErr != nil {
		return Config{}, modeErr
	} else {
		cfg.FileMode = mode
		cfg.FileModeDisabled = disabled
	}

	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// Validate validates and normalizes all configuration fields.
func (c *Config) Validate() error {
	servers := []struct {
		set    bool
		url    *string
		key    string
		urlEnv string
		keyEnv string
	}{
		{c.JellyfinURL != "" || c.JellyfinAPIKey != "", &c.JellyfinURL, c.JellyfinAPIKey, "JELLYFIN_URL", "JELLYFIN_API_KEY"},
		{c.EmbyURL != "" || c.EmbyAPIKey != "", &c.EmbyURL, c.EmbyAPIKey, "EMBY_URL", "EMBY_API_KEY"},
		{c.PlexURL != "" || c.PlexToken != "", &c.PlexURL, c.PlexToken, "PLEX_URL", "PLEX_TOKEN"},
		{c.SiloURL != "" || c.SiloAPIKey != "", &c.SiloURL, c.SiloAPIKey, "SILO_URL", "SILO_API_KEY"},
	}
	selected := servers[0]
	configured := 0
	for _, s := range servers {
		if s.set {
			configured++
			selected = s
		}
	}
	if configured > 1 {
		return fmt.Errorf("configure only one media server: JELLYFIN_URL/JELLYFIN_API_KEY, EMBY_URL/EMBY_API_KEY, PLEX_URL/PLEX_TOKEN, or SILO_URL/SILO_API_KEY")
	}
	serverURL, apiKey, urlEnv, keyEnv := selected.url, selected.key, selected.urlEnv, selected.keyEnv
	if *serverURL == "" {
		return fmt.Errorf("%s is required", urlEnv)
	}
	u, err := url.Parse(*serverURL)
	if err != nil {
		return fmt.Errorf("%s is invalid: %w", urlEnv, err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("%s must be an http or https URL with a host", urlEnv)
	}
	u.RawQuery = ""
	u.Fragment = ""
	*serverURL = strings.TrimRight(u.String(), "/")

	if apiKey == "" {
		return fmt.Errorf("%s is required", keyEnv)
	}

	if !filepath.IsAbs(c.MediaPath) {
		return fmt.Errorf("MEDIA_PATH must be an absolute path, got %q", c.MediaPath)
	}
	c.MediaPath = filepath.Clean(c.MediaPath)

	if !filepath.IsAbs(c.ConfigPath) {
		return fmt.Errorf("CONFIG_PATH must be an absolute path, got %q", c.ConfigPath)
	}
	c.ConfigPath = filepath.Clean(c.ConfigPath)

	if _, _, err := net.SplitHostPort(c.ListenAddr); err != nil {
		return fmt.Errorf("LISTEN_ADDR must be host:port or :port, got %q: %w", c.ListenAddr, err)
	}

	if c.Concurrency < 1 || c.Concurrency > 4 {
		return fmt.Errorf("CONCURRENCY must be between 1 and 4, got %d", c.Concurrency)
	}
	if c.MaxHeight != 720 && c.MaxHeight != 1080 {
		return fmt.Errorf("MAX_HEIGHT must be 720 or 1080, got %d", c.MaxHeight)
	}
	if c.ScanInterval < 0 {
		return fmt.Errorf("SCAN_INTERVAL must be >= 0")
	}
	if c.StartupScanDelay < 0 {
		return fmt.Errorf("STARTUP_SCAN_DELAY must be >= 0")
	}
	if c.DownloadDelay < 0 {
		return fmt.Errorf("DOWNLOAD_DELAY must be >= 0")
	}
	if c.CommandTimeout <= 0 {
		return fmt.Errorf("COMMAND_TIMEOUT must be > 0")
	}
	if c.ProbeTimeout <= 0 {
		return fmt.Errorf("PROBE_TIMEOUT must be > 0")
	}
	if c.StatusAPIToken != "" && c.ServiceAPIToken == "" {
		return fmt.Errorf("STATUS_API_TOKEN requires SERVICE_API_TOKEN to be set so admin endpoints are not left unauthenticated")
	}
	if c.HealthcheckPingURL != "" {
		hu, err := url.Parse(c.HealthcheckPingURL)
		if err != nil {
			return fmt.Errorf("HEALTHCHECK_PING_URL is invalid: %w", err)
		}
		if (hu.Scheme != "http" && hu.Scheme != "https") || hu.Host == "" {
			return fmt.Errorf("HEALTHCHECK_PING_URL must be an http or https URL with a host")
		}
		if c.HealthcheckPingInterval > 0 && c.HealthcheckPingInterval < 10*time.Second {
			return fmt.Errorf("HEALTHCHECK_PING_INTERVAL must be >= 10s when HEALTHCHECK_PING_URL is set, got %s", c.HealthcheckPingInterval)
		}
	}

	if err := validateSafeName(c.TrailerDirName, "TRAILER_DIR_NAME"); err != nil {
		return err
	}
	if err := validateSafeName(c.TrailerFilename, "TRAILER_FILENAME"); err != nil {
		return err
	}
	if strings.TrimSpace(c.TrailerDownloadMode) == "" {
		c.TrailerDownloadMode = TrailerDownloadModeAll
	} else {
		c.TrailerDownloadMode = strings.ToLower(strings.TrimSpace(c.TrailerDownloadMode))
	}
	if c.TrailerDownloadMode != TrailerDownloadModeAll && c.TrailerDownloadMode != TrailerDownloadModeBest {
		return fmt.Errorf("TRAILER_DOWNLOAD_MODE must be one of all, best; got %q", c.TrailerDownloadMode)
	}
	if len(c.TrailerLanguages) == 0 {
		c.TrailerLanguages = language.DefaultLanguages()
	} else {
		normalizedLangs, err := language.NormalizeConfigList(c.TrailerLanguages)
		if err != nil {
			return fmt.Errorf("TRAILER_LANGUAGES: %w", err)
		}
		c.TrailerLanguages = normalizedLangs
	}
	if c.CookiesFile != "" && !filepath.IsAbs(c.CookiesFile) {
		return fmt.Errorf("COOKIES_FILE must be an absolute path, got %q", c.CookiesFile)
	}
	if c.CookiesFile != "" {
		c.CookiesFile = filepath.Clean(c.CookiesFile)
	}
	if c.FileModeDisabled {
		c.FileMode = 0
	} else if c.FileMode == 0 {
		c.FileMode = DefaultFileMode
	} else if c.FileMode > 0o777 {
		return fmt.Errorf("FILE_MODE must be an octal permission mode between 0001 and 0777 (e.g. 0644, 0664) or \"none\", got %04o", c.FileMode)
	}
	jsMode, jsSpecs, err := ParseJSRuntimes(c.YTDLPJSRuntimes)
	if err != nil {
		return err
	}
	if jsMode == "explicit" {
		parts := make([]string, len(jsSpecs))
		for i, sp := range jsSpecs {
			parts[i] = sp.Arg()
		}
		c.YTDLPJSRuntimes = strings.Join(parts, ",")
	} else {
		c.YTDLPJSRuntimes = jsMode
	}
	if _, err := time.LoadLocation(c.TZ); err != nil {
		return fmt.Errorf("TZ %q is invalid: %w", c.TZ, err)
	}
	return nil
}

// JSRuntimeSpec describes a configured yt-dlp external JavaScript runtime.
type JSRuntimeSpec struct {
	Name string
	Path string
}

// Arg returns the yt-dlp --js-runtimes flag argument value ("name" or "name:path").
func (s JSRuntimeSpec) Arg() string {
	if s.Path != "" {
		return s.Name + ":" + s.Path
	}
	return s.Name
}

// DefaultBinary returns the executable name or explicit path for this JS runtime.
func (s JSRuntimeSpec) DefaultBinary() string {
	if s.Path != "" {
		return s.Path
	}
	if s.Name == "quickjs" {
		return "qjs"
	}
	return s.Name
}

func parseFileMode(raw string) (mode os.FileMode, disabled bool, err error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return DefaultFileMode, false, nil
	}
	if strings.EqualFold(trimmed, "none") {
		return 0, true, nil
	}
	octal := trimmed
	if strings.HasPrefix(octal, "0o") || strings.HasPrefix(octal, "0O") {
		octal = octal[2:]
	}
	parsed, parseErr := strconv.ParseUint(octal, 8, 32)
	if parseErr != nil || parsed == 0 || parsed > 0o777 {
		return 0, false, fmt.Errorf("FILE_MODE must be an octal permission mode between 0001 and 0777 (e.g. 0644, 0664) or \"none\", got %q", raw)
	}
	return os.FileMode(parsed), false, nil
}

// ParseJSRuntimes validates and normalizes YTDLP_JS_RUNTIMES into mode ("auto", "none", or "explicit") and specs.
func ParseJSRuntimes(raw string) (mode string, specs []JSRuntimeSpec, err error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.EqualFold(trimmed, "auto") {
		return "auto", nil, nil
	}
	if strings.EqualFold(trimmed, "none") {
		return "none", nil, nil
	}

	parts := strings.Split(trimmed, ",")
	seen := make(map[string]struct{}, len(parts))
	out := make([]JSRuntimeSpec, 0, len(parts))
	for _, part := range parts {
		item := strings.TrimSpace(part)
		if item == "" {
			return "", nil, fmt.Errorf("YTDLP_JS_RUNTIMES must not contain empty runtime entries, got %q", raw)
		}
		rawName, rawPath, hasColon := strings.Cut(item, ":")
		name := strings.ToLower(strings.TrimSpace(rawName))
		path := strings.TrimSpace(rawPath)

		switch name {
		case "quickjs", "deno", "node", "bun":
		default:
			return "", nil, fmt.Errorf("YTDLP_JS_RUNTIMES contains unsupported runtime %q (supported: auto, none, quickjs, deno, node, bun)", name)
		}

		if hasColon {
			if path == "" {
				return "", nil, fmt.Errorf("YTDLP_JS_RUNTIMES runtime %q has empty path", name)
			}
			if strings.ContainsAny(path, " \t\r\n") {
				return "", nil, fmt.Errorf("YTDLP_JS_RUNTIMES path for %q must not contain whitespace", name)
			}
			if strings.HasPrefix(path, "-") {
				return "", nil, fmt.Errorf("YTDLP_JS_RUNTIMES path for %q must not start with '-'", name)
			}
		}

		spec := JSRuntimeSpec{Name: name, Path: path}
		arg := spec.Arg()
		if _, dup := seen[arg]; !dup {
			seen[arg] = struct{}{}
			out = append(out, spec)
		}
	}
	return "explicit", out, nil
}

// ValidatePaths verifies runtime filesystem directories exist or can be created safely.
func (c Config) ValidatePaths() error {
	info, err := os.Stat(c.MediaPath)
	if err != nil {
		return fmt.Errorf("MEDIA_PATH %q is not accessible: %w", c.MediaPath, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("MEDIA_PATH %q is not a directory", c.MediaPath)
	}
	if err := os.MkdirAll(c.ConfigPath, 0o750); err != nil {
		return fmt.Errorf("CONFIG_PATH %q cannot be created/accessed: %w", c.ConfigPath, err)
	}
	return nil
}

// NewRedactor constructs a Redactor configured with all active secrets.
func (c Config) NewRedactor() *Redactor {
	secrets := []string{c.JellyfinAPIKey, c.EmbyAPIKey, c.PlexToken, c.SiloAPIKey, c.ServiceAPIToken, c.StatusAPIToken, c.TMDBAPIKey, c.WebhookSecret, c.HealthcheckPingURL}
	if c.HealthcheckPingURL != "" {
		if u, err := url.Parse(c.HealthcheckPingURL); err == nil && u.Host != "" {
			u.RawQuery = ""
			u.Fragment = ""
			secrets = append(secrets, u.String())
		}
	}
	return NewRedactor(secrets...)
}

func validateSafeName(val, envName string) error {
	if val == "" || val == "." || val == ".." {
		return fmt.Errorf("%s must be a non-empty single path component", envName)
	}
	if strings.ContainsAny(val, `/\`) || strings.Contains(val, "..") {
		return fmt.Errorf("%s must not contain path separators or traversal sequences, got %q", envName, val)
	}
	return nil
}

func parseBool(raw, name string) (bool, error) {
	b, err := strconv.ParseBool(raw)
	if err != nil {
		return false, fmt.Errorf("%s must be a boolean, got %q", name, raw)
	}
	return b, nil
}

func parseInt(raw, name string) (int, error) {
	v, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("%s must be an integer, got %q", name, raw)
	}
	return v, nil
}

func parseDuration(raw, name string, allowZero bool) (time.Duration, error) {
	d, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("%s must be a valid duration (e.g. 30m, 45s), got %q", name, raw)
	}
	if (!allowZero && d <= 0) || (allowZero && d < 0) {
		return 0, fmt.Errorf("%s out of range: %s", name, d)
	}
	return d, nil
}

func parseLogLevel(raw string) (slog.Level, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "debug":
		return slog.LevelDebug, nil
	case "info":
		return slog.LevelInfo, nil
	case "warn", "warning":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	default:
		return slog.LevelInfo, fmt.Errorf("LOG_LEVEL must be one of debug, info, warn, error; got %q", raw)
	}
}
