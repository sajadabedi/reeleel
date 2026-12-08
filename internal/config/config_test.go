package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func baseEnv(overrides map[string]string) func(string) string {
	env := map[string]string{
		"JELLYFIN_URL":     "http://jellyfin:8096/",
		"JELLYFIN_API_KEY": "secret-jf-key",
	}
	for k, v := range overrides {
		env[k] = v
	}
	return func(k string) string {
		return env[k]
	}
}

func TestLoadFromEnvDefaults(t *testing.T) {
	cfg, err := LoadFromEnv(baseEnv(nil), "v0.1.0")
	if err != nil {
		t.Fatalf("expected valid defaults, got error: %v", err)
	}

	if cfg.JellyfinURL != "http://jellyfin:8096" {
		t.Fatalf("expected trailing slash stripped from JellyfinURL, got %q", cfg.JellyfinURL)
	}
	if cfg.MediaPath != "/data" {
		t.Fatalf("expected MEDIA_PATH=/data, got %q", cfg.MediaPath)
	}
	if cfg.ConfigPath != "/config" {
		t.Fatalf("expected CONFIG_PATH=/config, got %q", cfg.ConfigPath)
	}
	if cfg.ListenAddr != ":7890" {
		t.Fatalf("expected LISTEN_ADDR=:7890, got %q", cfg.ListenAddr)
	}
	if !cfg.AutoDownload || cfg.AutoDownloadMode != "new" {
		t.Fatalf("expected default AUTO_DOWNLOAD_MODE=new, got mode=%q enabled=%v", cfg.AutoDownloadMode, cfg.AutoDownload)
	}
	if cfg.ScanInterval != 30*time.Minute {
		t.Fatalf("expected SCAN_INTERVAL=30m, got %v", cfg.ScanInterval)
	}
	if cfg.StartupScanDelay != 30*time.Second {
		t.Fatalf("expected STARTUP_SCAN_DELAY=30s, got %v", cfg.StartupScanDelay)
	}
	if cfg.Concurrency != 1 {
		t.Fatalf("expected CONCURRENCY=1, got %d", cfg.Concurrency)
	}
	if cfg.MaxHeight != 1080 {
		t.Fatalf("expected MAX_HEIGHT=1080, got %d", cfg.MaxHeight)
	}
	if cfg.DownloadDelay != 2*time.Minute {
		t.Fatalf("expected DOWNLOAD_DELAY=2m, got %v", cfg.DownloadDelay)
	}
	if cfg.TrailerDirName != "trailers" {
		t.Fatalf("expected TRAILER_DIR_NAME=trailers, got %q", cfg.TrailerDirName)
	}
	if cfg.CookiesFile != "/config/cookies.txt" {
		t.Fatalf("expected COOKIES_FILE=/config/cookies.txt, got %q", cfg.CookiesFile)
	}
	if cfg.TZ != "UTC" {
		t.Fatalf("expected TZ=UTC, got %q", cfg.TZ)
	}
}

func TestAutoDownloadModesAndLegacyCompatibility(t *testing.T) {
	tests := []struct {
		name    string
		env     map[string]string
		mode    string
		enabled bool
	}{
		{name: "default new", env: nil, mode: "new", enabled: true},
		{name: "explicit all", env: map[string]string{"AUTO_DOWNLOAD_MODE": "all"}, mode: "all", enabled: true},
		{name: "explicit off", env: map[string]string{"AUTO_DOWNLOAD_MODE": "off"}, mode: "off", enabled: false},
		{name: "legacy true", env: map[string]string{"AUTO_DOWNLOAD": "true"}, mode: "all", enabled: true},
		{name: "legacy false", env: map[string]string{"AUTO_DOWNLOAD": "false"}, mode: "off", enabled: false},
		{name: "mode wins over legacy", env: map[string]string{"AUTO_DOWNLOAD_MODE": "new", "AUTO_DOWNLOAD": "false"}, mode: "new", enabled: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := LoadFromEnv(baseEnv(tc.env), "test")
			if err != nil {
				t.Fatal(err)
			}
			if cfg.AutoDownloadMode != tc.mode || cfg.AutoDownload != tc.enabled {
				t.Fatalf("got mode=%q enabled=%v", cfg.AutoDownloadMode, cfg.AutoDownload)
			}
		})
	}
	if _, err := LoadFromEnv(baseEnv(map[string]string{"AUTO_DOWNLOAD_MODE": "sometimes"}), "test"); err == nil {
		t.Fatal("expected invalid AUTO_DOWNLOAD_MODE to fail")
	}
}

func TestLoadFromEnvValidationErrors(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
	}{
		{"missing jellyfin url", map[string]string{"JELLYFIN_URL": ""}},
		{"invalid jellyfin scheme", map[string]string{"JELLYFIN_URL": "ftp://jellyfin:8096"}},
		{"missing jellyfin api key", map[string]string{"JELLYFIN_API_KEY": ""}},
		{"relative media path", map[string]string{"MEDIA_PATH": "data/media"}},
		{"relative config path", map[string]string{"CONFIG_PATH": "config"}},
		{"invalid listen addr", map[string]string{"LISTEN_ADDR": "7890"}},
		{"invalid max height", map[string]string{"MAX_HEIGHT": "480"}},
		{"invalid concurrency low", map[string]string{"CONCURRENCY": "0"}},
		{"invalid concurrency high", map[string]string{"CONCURRENCY": "10"}},
		{"negative scan interval", map[string]string{"SCAN_INTERVAL": "-5m"}},
		{"zero command timeout", map[string]string{"COMMAND_TIMEOUT": "0s"}},
		{"traversal trailer dir", map[string]string{"TRAILER_DIR_NAME": "../evil"}},
		{"slash in trailer filename", map[string]string{"TRAILER_FILENAME": "sub/trailer.mp4"}},
		{"invalid log level", map[string]string{"LOG_LEVEL": "verbose"}},
		{"invalid tz", map[string]string{"TZ": "Mars/Olympus"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := LoadFromEnv(baseEnv(tc.env), "v0.1.0"); err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
		})
	}
}

func TestValidatePaths(t *testing.T) {
	tmp := t.TempDir()
	mediaDir := filepath.Join(tmp, "media")
	configDir := filepath.Join(tmp, "config")
	if err := os.MkdirAll(mediaDir, 0o755); err != nil {
		t.Fatal(err)
	}

	cfg, err := LoadFromEnv(baseEnv(map[string]string{
		"MEDIA_PATH":  mediaDir,
		"CONFIG_PATH": configDir,
	}), "v0.1.0")
	if err != nil {
		t.Fatalf("unexpected load error: %v", err)
	}
	if err := cfg.ValidatePaths(); err != nil {
		t.Fatalf("expected ValidatePaths to succeed, got %v", err)
	}
	if _, err := os.Stat(configDir); err != nil {
		t.Fatalf("expected CONFIG_PATH to be created, got %v", err)
	}
}
