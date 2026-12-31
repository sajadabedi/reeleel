package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestEmbyConfig(t *testing.T) {
	const key = "secret-emby-key"
	cfg, err := LoadFromEnv(baseEnv(map[string]string{
		"EMBY_URL":         "http://emby:8096/emby/",
		"EMBY_API_KEY":     key,
		"JELLYFIN_URL":     "",
		"JELLYFIN_API_KEY": "",
	}), "test")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.EmbyURL != "http://emby:8096/emby" || filepath.Base(cfg.DBPath()) != "trailers-emby.db" {
		t.Fatal("expected normalized Emby URL and a separate database")
	}
	if cfg.ServerType() != "emby" {
		t.Fatalf("expected ServerType=emby, got %q", cfg.ServerType())
	}
	sum := cfg.Summary()
	if sum.EmbyURL != "http://emby:8096/emby" || !sum.EmbyAPIKeySet {
		t.Fatalf("expected Emby summary fields populated, got %+v", sum)
	}
	sumBytes, err := json.Marshal(sum)
	if err != nil {
		t.Fatal(err)
	}
	var sumMap map[string]any
	if err := json.Unmarshal(sumBytes, &sumMap); err != nil {
		t.Fatal(err)
	}
	if sumMap["emby_url"] != "http://emby:8096/emby" || sumMap["emby_api_key_set"] != true {
		t.Fatalf("unexpected Emby summary JSON: %s", string(sumBytes))
	}
	if _, hasJFURL := sumMap["jellyfin_url"]; hasJFURL {
		t.Fatalf("expected jellyfin_url omitted in Emby summary JSON: %s", string(sumBytes))
	}
	if _, hasJFKey := sumMap["jellyfin_api_key_set"]; hasJFKey {
		t.Fatalf("expected jellyfin_api_key_set omitted in Emby summary JSON: %s", string(sumBytes))
	}
	if cfg.TrailerDirName != "trailers" {
		t.Fatalf("expected Emby default TRAILER_DIR_NAME=trailers, got %q", cfg.TrailerDirName)
	}
	if strings.Contains(cfg.NewRedactor().String("token="+key), key) {
		t.Fatal("Emby API key was not redacted")
	}
}

func TestPlexConfig(t *testing.T) {
	const token = "secret-plex-token"
	cfg, err := LoadFromEnv(baseEnv(map[string]string{
		"PLEX_URL":         "http://plex:32400/",
		"PLEX_TOKEN":       token,
		"JELLYFIN_URL":     "",
		"JELLYFIN_API_KEY": "",
	}), "test")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.PlexURL != "http://plex:32400" || filepath.Base(cfg.DBPath()) != "trailers-plex.db" {
		t.Fatalf("expected normalized Plex URL and trailers-plex.db, got url=%q db=%q", cfg.PlexURL, cfg.DBPath())
	}
	if cfg.ServerType() != "plex" {
		t.Fatalf("expected ServerType=plex, got %q", cfg.ServerType())
	}
	if cfg.TrailerDirName != "Trailers" {
		t.Fatalf("expected Plex default TRAILER_DIR_NAME=Trailers, got %q", cfg.TrailerDirName)
	}
	sum := cfg.Summary()
	if sum.PlexURL != "http://plex:32400" || !sum.PlexTokenSet || sum.TrailerDirName != "Trailers" {
		t.Fatalf("expected Plex summary fields populated, got %+v", sum)
	}
	sumBytes, err := json.Marshal(sum)
	if err != nil {
		t.Fatal(err)
	}
	var sumMap map[string]any
	if err := json.Unmarshal(sumBytes, &sumMap); err != nil {
		t.Fatal(err)
	}
	if sumMap["plex_url"] != "http://plex:32400" || sumMap["plex_token_set"] != true {
		t.Fatalf("unexpected Plex summary JSON: %s", string(sumBytes))
	}
	for _, forbidden := range []string{"jellyfin_url", "jellyfin_api_key_set", "emby_url", "emby_api_key_set"} {
		if _, exists := sumMap[forbidden]; exists {
			t.Fatalf("expected %s omitted in Plex summary JSON: %s", forbidden, string(sumBytes))
		}
	}
	if strings.Contains(cfg.NewRedactor().String("token="+token), token) {
		t.Fatal("Plex token was not redacted")
	}

	customDirCfg, err := LoadFromEnv(baseEnv(map[string]string{
		"PLEX_URL":         "http://plex:32400",
		"PLEX_TOKEN":       token,
		"TRAILER_DIR_NAME": "custom",
		"JELLYFIN_URL":     "",
		"JELLYFIN_API_KEY": "",
	}), "test")
	if err != nil {
		t.Fatal(err)
	}
	if customDirCfg.TrailerDirName != "custom" {
		t.Fatalf("expected explicit TRAILER_DIR_NAME=custom override, got %q", customDirCfg.TrailerDirName)
	}
}

func TestSiloConfig(t *testing.T) {
	const key = "secret-silo-key"
	cfg, err := LoadFromEnv(baseEnv(map[string]string{
		"SILO_URL":         "http://silo:8080/",
		"SILO_API_KEY":     key,
		"JELLYFIN_URL":     "",
		"JELLYFIN_API_KEY": "",
	}), "test")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.SiloURL != "http://silo:8080" || filepath.Base(cfg.DBPath()) != "trailers-silo.db" {
		t.Fatalf("expected normalized Silo URL and trailers-silo.db, got url=%q db=%q", cfg.SiloURL, cfg.DBPath())
	}
	if cfg.ServerType() != "silo" {
		t.Fatalf("expected ServerType=silo, got %q", cfg.ServerType())
	}
	if cfg.TrailerDirName != "trailers" {
		t.Fatalf("expected Silo default TRAILER_DIR_NAME=trailers, got %q", cfg.TrailerDirName)
	}
	sum := cfg.Summary()
	if sum.SiloURL != "http://silo:8080" || !sum.SiloAPIKeySet {
		t.Fatalf("expected Silo summary fields populated, got %+v", sum)
	}
	sumBytes, err := json.Marshal(sum)
	if err != nil {
		t.Fatal(err)
	}
	var sumMap map[string]any
	if err := json.Unmarshal(sumBytes, &sumMap); err != nil {
		t.Fatal(err)
	}
	if sumMap["silo_url"] != "http://silo:8080" || sumMap["silo_api_key_set"] != true {
		t.Fatalf("unexpected Silo summary JSON: %s", string(sumBytes))
	}
	for _, forbidden := range []string{"jellyfin_url", "jellyfin_api_key_set", "emby_url", "emby_api_key_set", "plex_url", "plex_token_set"} {
		if _, exists := sumMap[forbidden]; exists {
			t.Fatalf("expected %s omitted in Silo summary JSON: %s", forbidden, string(sumBytes))
		}
	}
	if strings.Contains(cfg.NewRedactor().String("token="+key), key) {
		t.Fatal("Silo API key was not redacted")
	}
}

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
	if cfg.AutoDownloadMode != "new" || !cfg.Summary().AutoDownload {
		t.Fatalf("expected default AUTO_DOWNLOAD_MODE=new, got mode=%q summary_enabled=%v", cfg.AutoDownloadMode, cfg.Summary().AutoDownload)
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
	if cfg.TrailerDownloadMode != TrailerDownloadModeAll || cfg.Summary().TrailerDownloadMode != TrailerDownloadModeAll {
		t.Fatalf("expected default TRAILER_DOWNLOAD_MODE=all, got cfg=%q summary=%q", cfg.TrailerDownloadMode, cfg.Summary().TrailerDownloadMode)
	}
	if cfg.CookiesFile != "/config/cookies.txt" {
		t.Fatalf("expected COOKIES_FILE=/config/cookies.txt, got %q", cfg.CookiesFile)
	}
	if !reflect.DeepEqual(cfg.TrailerLanguages, []string{"en"}) || cfg.TrailerLanguageStrict {
		t.Fatalf("expected default TRAILER_LANGUAGES=[en] strict=false, got langs=%v strict=%v", cfg.TrailerLanguages, cfg.TrailerLanguageStrict)
	}
	if !reflect.DeepEqual(cfg.Summary().TrailerLanguages, []string{"en"}) || cfg.Summary().TrailerLanguageStrict {
		t.Fatalf("expected summary trailer_languages=[en] strict=false, got %+v", cfg.Summary())
	}
	if cfg.SeasonTrailers || cfg.Summary().SeasonTrailers {
		t.Fatalf("expected default SEASON_TRAILERS=false, got cfg=%v summary=%v", cfg.SeasonTrailers, cfg.Summary().SeasonTrailers)
	}
	if cfgSeasons, err := LoadFromEnv(baseEnv(map[string]string{"SEASON_TRAILERS": "true"}), "test"); err != nil || !cfgSeasons.SeasonTrailers || !cfgSeasons.Summary().SeasonTrailers {
		t.Fatalf("expected SEASON_TRAILERS=true to parse, got cfg=%+v err=%v", cfgSeasons, err)
	}
	if cfg.TZ != "UTC" {
		t.Fatalf("expected TZ=UTC, got %q", cfg.TZ)
	}
	if cfg.YTDLPJSRuntimes != "auto" || cfg.Summary().YTDLPJSRuntimes != "auto" {
		t.Fatalf("expected default YTDLP_JS_RUNTIMES=auto, got cfg=%q summary=%q", cfg.YTDLPJSRuntimes, cfg.Summary().YTDLPJSRuntimes)
	}
}

func TestTrailerLanguageConfig(t *testing.T) {
	cases := []struct {
		name       string
		env        map[string]string
		wantLangs  []string
		wantStrict bool
	}{
		{
			name:       "german fallback english",
			env:        map[string]string{"TRAILER_LANGUAGES": "de,en"},
			wantLangs:  []string{"de", "en"},
			wantStrict: false,
		},
		{
			name:       "original with region and 3-letter normalization",
			env:        map[string]string{"TRAILER_LANGUAGES": "original, pt_br, jpn, eng, de, en", "TRAILER_LANGUAGE_STRICT": "true"},
			wantLangs:  []string{"original", "pt-BR", "ja", "en", "de"},
			wantStrict: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := LoadFromEnv(baseEnv(tc.env), "test")
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !reflect.DeepEqual(cfg.TrailerLanguages, tc.wantLangs) || cfg.TrailerLanguageStrict != tc.wantStrict {
				t.Fatalf("got langs=%v strict=%v, want langs=%v strict=%v", cfg.TrailerLanguages, cfg.TrailerLanguageStrict, tc.wantLangs, tc.wantStrict)
			}
			sum := cfg.Summary()
			if !reflect.DeepEqual(sum.TrailerLanguages, tc.wantLangs) || sum.TrailerLanguageStrict != tc.wantStrict {
				t.Fatalf("summary got langs=%v strict=%v", sum.TrailerLanguages, sum.TrailerLanguageStrict)
			}
		})
	}
}

func TestTrailerDownloadModeConfig(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
		want string
	}{
		{name: "explicit best uppercase", raw: "BEST", want: TrailerDownloadModeBest},
		{name: "explicit all mixed", raw: "All", want: TrailerDownloadModeAll},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := LoadFromEnv(baseEnv(map[string]string{"TRAILER_DOWNLOAD_MODE": tc.raw}), "test")
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if cfg.TrailerDownloadMode != tc.want || cfg.Summary().TrailerDownloadMode != tc.want {
				t.Fatalf("got cfg=%q summary=%q, want %q", cfg.TrailerDownloadMode, cfg.Summary().TrailerDownloadMode, tc.want)
			}
			sumBytes, err := json.Marshal(cfg.Summary())
			if err != nil {
				t.Fatal(err)
			}
			var sumMap map[string]any
			if err := json.Unmarshal(sumBytes, &sumMap); err != nil {
				t.Fatal(err)
			}
			if sumMap["trailer_download_mode"] != tc.want {
				t.Fatalf("summary JSON trailer_download_mode=%v, want %q", sumMap["trailer_download_mode"], tc.want)
			}
		})
	}
}

func TestAutoDownloadModesAndLegacyCompatibility(t *testing.T) {
	tests := []struct {
		name    string
		env     map[string]string
		mode    string
		enabled bool
	}{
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
			if cfg.AutoDownloadMode != tc.mode || cfg.Summary().AutoDownload != tc.enabled {
				t.Fatalf("got mode=%q summary_enabled=%v", cfg.AutoDownloadMode, cfg.Summary().AutoDownload)
			}
		})
	}
}

func TestLoadFromEnvValidationErrors(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
	}{
		{"invalid auto download mode", map[string]string{"AUTO_DOWNLOAD_MODE": "sometimes"}},
		{"missing jellyfin url", map[string]string{"JELLYFIN_URL": ""}},
		{"invalid jellyfin scheme", map[string]string{"JELLYFIN_URL": "ftp://jellyfin:8096"}},
		{"missing jellyfin api key", map[string]string{"JELLYFIN_API_KEY": ""}},
		{"mixed media servers", map[string]string{"EMBY_URL": "http://emby:8096", "EMBY_API_KEY": "emby-key"}},
		{"partial mix emby url and jellyfin key", map[string]string{"JELLYFIN_URL": "", "EMBY_URL": "http://emby:8096"}},
		{"partial mix emby key and jellyfin url", map[string]string{"JELLYFIN_API_KEY": "", "EMBY_API_KEY": "emby-key"}},
		{"missing emby api key", map[string]string{"JELLYFIN_URL": "", "JELLYFIN_API_KEY": "", "EMBY_URL": "http://emby:8096"}},
		{"missing emby url", map[string]string{"JELLYFIN_URL": "", "JELLYFIN_API_KEY": "", "EMBY_API_KEY": "emby-key"}},
		{"invalid emby scheme", map[string]string{"JELLYFIN_URL": "", "JELLYFIN_API_KEY": "", "EMBY_URL": "ftp://emby:8096", "EMBY_API_KEY": "emby-key"}},
		{"mixed jellyfin and plex", map[string]string{"PLEX_URL": "http://plex:32400", "PLEX_TOKEN": "plex-tok"}},
		{"mixed emby and plex", map[string]string{"JELLYFIN_URL": "", "JELLYFIN_API_KEY": "", "EMBY_URL": "http://emby:8096", "EMBY_API_KEY": "emby-key", "PLEX_URL": "http://plex:32400", "PLEX_TOKEN": "plex-tok"}},
		{"partial mix plex url and jellyfin key", map[string]string{"JELLYFIN_URL": "", "PLEX_URL": "http://plex:32400"}},
		{"partial mix plex token and emby url", map[string]string{"JELLYFIN_URL": "", "JELLYFIN_API_KEY": "", "EMBY_URL": "http://emby:8096", "PLEX_TOKEN": "plex-tok"}},
		{"missing plex token", map[string]string{"JELLYFIN_URL": "", "JELLYFIN_API_KEY": "", "PLEX_URL": "http://plex:32400"}},
		{"missing plex url", map[string]string{"JELLYFIN_URL": "", "JELLYFIN_API_KEY": "", "PLEX_TOKEN": "plex-tok"}},
		{"invalid plex scheme", map[string]string{"JELLYFIN_URL": "", "JELLYFIN_API_KEY": "", "PLEX_URL": "ftp://plex:32400", "PLEX_TOKEN": "plex-tok"}},
		{"mixed jellyfin and silo", map[string]string{"SILO_URL": "http://silo:8080", "SILO_API_KEY": "silo-key"}},
		{"mixed emby and silo", map[string]string{"JELLYFIN_URL": "", "JELLYFIN_API_KEY": "", "EMBY_URL": "http://emby:8096", "EMBY_API_KEY": "emby-key", "SILO_URL": "http://silo:8080", "SILO_API_KEY": "silo-key"}},
		{"mixed plex and silo", map[string]string{"JELLYFIN_URL": "", "JELLYFIN_API_KEY": "", "PLEX_URL": "http://plex:32400", "PLEX_TOKEN": "plex-tok", "SILO_URL": "http://silo:8080", "SILO_API_KEY": "silo-key"}},
		{"partial mix silo url and jellyfin key", map[string]string{"JELLYFIN_URL": "", "SILO_URL": "http://silo:8080"}},
		{"missing silo api key", map[string]string{"JELLYFIN_URL": "", "JELLYFIN_API_KEY": "", "SILO_URL": "http://silo:8080"}},
		{"missing silo url", map[string]string{"JELLYFIN_URL": "", "JELLYFIN_API_KEY": "", "SILO_API_KEY": "silo-key"}},
		{"invalid silo scheme", map[string]string{"JELLYFIN_URL": "", "JELLYFIN_API_KEY": "", "SILO_URL": "ftp://silo:8080", "SILO_API_KEY": "silo-key"}},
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
		{"empty element in trailer languages", map[string]string{"TRAILER_LANGUAGES": "en,,de"}},
		{"invalid trailer language strict", map[string]string{"TRAILER_LANGUAGE_STRICT": "maybe"}},
		{"invalid season trailers", map[string]string{"SEASON_TRAILERS": "maybe"}},
		{"invalid trailer download mode", map[string]string{"TRAILER_DOWNLOAD_MODE": "some"}},
		{"unknown js runtime", map[string]string{"YTDLP_JS_RUNTIMES": "v8"}},
		{"empty js runtime segment", map[string]string{"YTDLP_JS_RUNTIMES": "quickjs,,node"}},
		{"empty js runtime path", map[string]string{"YTDLP_JS_RUNTIMES": "quickjs:"}},
		{"js runtime path starts with dash", map[string]string{"YTDLP_JS_RUNTIMES": "quickjs:-bad"}},
		{"file mode zero", map[string]string{"FILE_MODE": "0"}},
		{"file mode non-octal digit", map[string]string{"FILE_MODE": "0688"}},
		{"file mode special bits", map[string]string{"FILE_MODE": "4755"}},
		{"file mode prefix only", map[string]string{"FILE_MODE": "0o"}},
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

func TestYTDLPJSRuntimesConfig(t *testing.T) {
	cases := []struct {
		name     string
		raw      string
		want     string
		wantMode string
		wantArgs []string
	}{
		{name: "auto default", raw: "", want: "auto", wantMode: "auto"},
		{name: "auto case insensitive", raw: "AUTO", want: "auto", wantMode: "auto"},
		{name: "none case insensitive", raw: "None", want: "none", wantMode: "none"},
		{name: "single quickjs", raw: "QuickJS", want: "quickjs", wantMode: "explicit", wantArgs: []string{"quickjs"}},
		{name: "explicit path and dedup", raw: " quickjs:/usr/bin/qjs , DENO , quickjs:/usr/bin/qjs ", want: "quickjs:/usr/bin/qjs,deno", wantMode: "explicit", wantArgs: []string{"quickjs:/usr/bin/qjs", "deno"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := LoadFromEnv(baseEnv(map[string]string{"YTDLP_JS_RUNTIMES": tc.raw}), "test")
			if err != nil {
				t.Fatalf("LoadFromEnv failed: %v", err)
			}
			if cfg.YTDLPJSRuntimes != tc.want {
				t.Fatalf("YTDLPJSRuntimes = %q, want %q", cfg.YTDLPJSRuntimes, tc.want)
			}
			if cfg.Summary().YTDLPJSRuntimes != tc.want {
				t.Fatalf("Summary().YTDLPJSRuntimes = %q, want %q", cfg.Summary().YTDLPJSRuntimes, tc.want)
			}
			mode, specs, err := ParseJSRuntimes(cfg.YTDLPJSRuntimes)
			if err != nil {
				t.Fatalf("ParseJSRuntimes failed: %v", err)
			}
			if mode != tc.wantMode {
				t.Fatalf("mode = %q, want %q", mode, tc.wantMode)
			}
			var gotArgs []string
			for _, sp := range specs {
				gotArgs = append(gotArgs, sp.Arg())
			}
			if !reflect.DeepEqual(gotArgs, tc.wantArgs) {
				t.Fatalf("args = %v, want %v", gotArgs, tc.wantArgs)
			}
		})
	}
}

func TestFileModeConfig(t *testing.T) {
	cases := []struct {
		name         string
		raw          string
		wantMode     os.FileMode
		wantDisabled bool
		wantSummary  string
	}{
		{name: "default empty", raw: "", wantMode: 0o644, wantDisabled: false, wantSummary: "0644"},
		{name: "explicit 0644", raw: "0644", wantMode: 0o644, wantDisabled: false, wantSummary: "0644"},
		{name: "3-digit octal 664", raw: "664", wantMode: 0o664, wantDisabled: false, wantSummary: "0664"},
		{name: "0o prefix", raw: "0o660", wantMode: 0o660, wantDisabled: false, wantSummary: "0660"},
		{name: "NONE uppercase with spaces", raw: "  NONE  ", wantMode: 0, wantDisabled: true, wantSummary: "none"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := LoadFromEnv(baseEnv(map[string]string{"FILE_MODE": tc.raw}), "test")
			if err != nil {
				t.Fatalf("LoadFromEnv failed: %v", err)
			}
			if cfg.FileMode != tc.wantMode || cfg.FileModeDisabled != tc.wantDisabled {
				t.Fatalf("got (mode=%04o, disabled=%v), want (mode=%04o, disabled=%v)", cfg.FileMode, cfg.FileModeDisabled, tc.wantMode, tc.wantDisabled)
			}
			if cfg.Summary().FileMode != tc.wantSummary {
				t.Fatalf("Summary().FileMode = %q, want %q", cfg.Summary().FileMode, tc.wantSummary)
			}
		})
	}
}

func TestMonitoringConfigAndRedaction(t *testing.T) {
	const adminTok = "admin-service-secret-888"
	const statusTok = "readonly-status-secret-999"
	const pingURL = "https://kuma.example/api/push/secret-push-token?status=up&msg=OK"

	cfg, err := LoadFromEnv(baseEnv(map[string]string{
		"SERVICE_API_TOKEN":         adminTok,
		"STATUS_API_TOKEN":          statusTok,
		"HEALTHCHECK_PING_URL":      pingURL,
		"HEALTHCHECK_PING_INTERVAL": "2m",
	}), "v0.9.1")
	if err != nil {
		t.Fatalf("LoadFromEnv failed: %v", err)
	}
	if cfg.StatusAPIToken != statusTok {
		t.Fatalf("StatusAPIToken = %q, want %q", cfg.StatusAPIToken, statusTok)
	}
	if cfg.HealthcheckPingURL != pingURL {
		t.Fatalf("HealthcheckPingURL = %q, want %q", cfg.HealthcheckPingURL, pingURL)
	}
	if cfg.HealthcheckPingInterval != 2*time.Minute {
		t.Fatalf("HealthcheckPingInterval = %s, want 2m", cfg.HealthcheckPingInterval)
	}

	sum := cfg.Summary()
	if !sum.StatusAPITokenSet {
		t.Fatalf("expected StatusAPITokenSet=true")
	}
	if !sum.HealthcheckPingEnabled {
		t.Fatalf("expected HealthcheckPingEnabled=true")
	}
	if sum.HealthcheckPingInterval != "2m0s" {
		t.Fatalf("Summary().HealthcheckPingInterval = %q, want 2m0s", sum.HealthcheckPingInterval)
	}

	red := cfg.NewRedactor()
	mutatedURL := "https://kuma.example/api/push/secret-push-token?msg=down&status=down"
	if got := red.String("failed calling " + mutatedURL + " with " + statusTok); strings.Contains(got, "secret-push-token") || strings.Contains(got, statusTok) {
		t.Fatalf("expected redactor to scrub mutated ping URL and status token, got %q", got)
	}

	// STATUS_API_TOKEN without SERVICE_API_TOKEN must fail.
	if _, err := LoadFromEnv(baseEnv(map[string]string{
		"STATUS_API_TOKEN": statusTok,
	}), "v0.9.1"); err == nil {
		t.Fatalf("expected error when STATUS_API_TOKEN is set without SERVICE_API_TOKEN")
	}

	// Invalid ping URL scheme or missing host must fail.
	for _, badURL := range []string{"ftp://example.com/ping", "https:///ping"} {
		if _, err := LoadFromEnv(baseEnv(map[string]string{
			"HEALTHCHECK_PING_URL": badURL,
		}), "v0.9.1"); err == nil {
			t.Fatalf("expected error for invalid HEALTHCHECK_PING_URL %q", badURL)
		}
	}

	// Zero or too-short interval must fail.
	for _, badInterval := range []string{"0s", "5s"} {
		if _, err := LoadFromEnv(baseEnv(map[string]string{
			"HEALTHCHECK_PING_URL":      pingURL,
			"HEALTHCHECK_PING_INTERVAL": badInterval,
		}), "v0.9.1"); err == nil {
			t.Fatalf("expected error for HEALTHCHECK_PING_INTERVAL=%q", badInterval)
		}
	}
}
