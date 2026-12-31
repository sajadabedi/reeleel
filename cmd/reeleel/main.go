package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sajadabedi/reeleel/internal/candidates"
	"github.com/sajadabedi/reeleel/internal/config"
	"github.com/sajadabedi/reeleel/internal/database"
	"github.com/sajadabedi/reeleel/internal/downloader"
	"github.com/sajadabedi/reeleel/internal/healthping"
	"github.com/sajadabedi/reeleel/internal/httpapi"
	"github.com/sajadabedi/reeleel/internal/jellyfin"
	"github.com/sajadabedi/reeleel/internal/jobs"
	"github.com/sajadabedi/reeleel/internal/plex"
	"github.com/sajadabedi/reeleel/internal/scanner"
	"github.com/sajadabedi/reeleel/internal/silo"
)

type mediaServerClient interface {
	GetSystemInfo(ctx context.Context) (*jellyfin.SystemInfo, error)
	ListMediaItems(ctx context.Context) ([]jellyfin.MediaItem, error)
	GetItem(ctx context.Context, itemID string) (*jellyfin.MediaItem, error)
	GetSeriesAudioLanguage(ctx context.Context, seriesID string) (string, error)
	RefreshItem(ctx context.Context, itemID string) error
}

var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "healthcheck":
			os.Exit(runHealthcheck())
		case "version", "--version", "-v":
			fmt.Printf("reeleel %s (%s %s)\n", version, commit, date)
			return
		case "scan":
			os.Exit(runScanCommand(os.Args[2:]))
		case "migrate":
			os.Exit(runMigrateCommand(os.Args[2:]))
		case "serve":
			// Fall through to normal server startup.
		default:
			fmt.Fprintf(os.Stderr, "unknown command %q; expected serve, scan, migrate, healthcheck, or version\n", os.Args[1])
			os.Exit(2)
		}
	}

	if err := runServer(); err != nil {
		fmt.Fprintf(os.Stderr, "reeleel failed: %v\n", err)
		os.Exit(1)
	}
}

func runScanCommand(args []string) int {
	modeFlags := map[string]string{
		"--all":       "all",
		"--new":       "new",
		"--inventory": "inventory",
		"--off":       "inventory",
	}
	mode := ""
	trailerMode := ""
	limit := 0
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if m, ok := modeFlags[arg]; ok {
			if mode != "" && mode != m {
				fmt.Fprintln(os.Stderr, "scan modes are mutually exclusive")
				return 2
			}
			mode = m
			continue
		}
		if rawLimit, matched, missing := parseFlagValue(args, &i, "--limit"); matched {
			if missing {
				fmt.Fprintln(os.Stderr, "--limit requires a positive integer")
				return 2
			}
			v, err := strconv.Atoi(rawLimit)
			if err != nil || v < 1 {
				fmt.Fprintln(os.Stderr, "--limit requires a positive integer")
				return 2
			}
			limit = v
			continue
		}
		if rawTrailerMode, matched, missing := parseFlagValue(args, &i, "--trailer-mode"); matched {
			if missing {
				fmt.Fprintln(os.Stderr, "--trailer-mode requires all or best")
				return 2
			}
			normalized := strings.ToLower(strings.TrimSpace(rawTrailerMode))
			if normalized != config.TrailerDownloadModeAll && normalized != config.TrailerDownloadModeBest {
				fmt.Fprintf(os.Stderr, "--trailer-mode must be all or best; got %q\n", rawTrailerMode)
				return 2
			}
			trailerMode = normalized
			continue
		}
		fmt.Fprintf(os.Stderr, "unknown scan option %q\n", arg)
		return 2
	}
	if mode == "" {
		fmt.Fprintln(os.Stderr, "usage: reeleel scan --all|--new|--inventory [--limit N] [--trailer-mode all|best]")
		return 2
	}

	payload := struct {
		Mode                string `json:"mode"`
		Limit               int    `json:"limit,omitempty"`
		TrailerDownloadMode string `json:"trailer_download_mode,omitempty"`
	}{Mode: mode, Limit: limit, TrailerDownloadMode: trailerMode}
	return postLocalAPIJSON("/api/v1/scan", payload, "scan request failed:")
}

func runMigrateCommand(args []string) int {
	mode := ""
	limit := 0
	var itemIDs []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--dry-run" || arg == "--apply" {
			if mode != "" && mode != arg {
				fmt.Fprintln(os.Stderr, "--dry-run and --apply are mutually exclusive")
				return 2
			}
			mode = arg
			continue
		}
		if rawLimit, matched, missing := parseFlagValue(args, &i, "--limit"); matched {
			if missing {
				fmt.Fprintln(os.Stderr, "--limit requires a positive integer")
				return 2
			}
			v, err := strconv.Atoi(rawLimit)
			if err != nil || v < 1 {
				fmt.Fprintln(os.Stderr, "--limit requires a positive integer")
				return 2
			}
			limit = v
			continue
		}
		if rawID, matched, missing := parseFlagValue(args, &i, "--item-id"); matched {
			if missing || strings.TrimSpace(rawID) == "" {
				fmt.Fprintln(os.Stderr, "--item-id requires a non-empty item ID")
				return 2
			}
			itemIDs = append(itemIDs, strings.TrimSpace(rawID))
			continue
		}
		fmt.Fprintf(os.Stderr, "unknown migrate option %q\n", arg)
		return 2
	}
	if mode == "" {
		fmt.Fprintln(os.Stderr, "usage: reeleel migrate --dry-run|--apply [--limit N] [--item-id ID]...")
		return 2
	}

	payload := struct {
		DryRun  bool     `json:"dry_run"`
		Limit   int      `json:"limit,omitempty"`
		ItemIDs []string `json:"item_ids,omitempty"`
	}{
		DryRun:  mode == "--dry-run",
		Limit:   limit,
		ItemIDs: itemIDs,
	}
	return postLocalAPIJSON("/api/v1/trailers/migrate", payload, "migrate request failed:")
}

func parseFlagValue(args []string, idx *int, flag string) (val string, matched, missing bool) {
	arg := args[*idx]
	if v, ok := strings.CutPrefix(arg, flag+"="); ok {
		return v, true, false
	}
	if arg == flag {
		if *idx+1 >= len(args) {
			return "", true, true
		}
		*idx++
		return args[*idx], true, false
	}
	return "", false, false
}

func postLocalAPIJSON(path string, payload any, errPrefix string) int {
	body, _ := json.Marshal(payload)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, localBaseURL()+path, bytes.NewReader(body))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	req.Header.Set("Content-Type", "application/json")
	if token := os.Getenv("SERVICE_API_TOKEN"); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		fmt.Fprintln(os.Stderr, errPrefix, err)
		return 1
	}
	defer resp.Body.Close()
	_, _ = io.Copy(os.Stdout, resp.Body)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return 1
	}
	return 0
}

func localBaseURL() string {
	_, port, err := net.SplitHostPort(os.Getenv("LISTEN_ADDR"))
	if err != nil || port == "" {
		port = "7890"
	}
	return "http://127.0.0.1:" + port
}

func runHealthcheck() int {
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get(localBaseURL() + "/healthz")
	if err != nil {
		return 1
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 1
	}
	return 0
}

func runServer() error {
	cfg, err := config.Load(version)
	if err != nil {
		return fmt.Errorf("configuration error: %w", err)
	}
	if err := cfg.ValidatePaths(); err != nil {
		return fmt.Errorf("path validation error: %w", err)
	}

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: cfg.LogLevel,
	}))
	slog.SetDefault(logger)

	redactor := cfg.NewRedactor()
	rootCtx, stopSignals := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stopSignals()

	db, err := database.Open(rootCtx, cfg.DBPath())
	if err != nil {
		return fmt.Errorf("database error: %w", err)
	}
	defer func() {
		if closeErr := db.Close(); closeErr != nil {
			logger.Warn("failed closing database", "err", redactor.Error(closeErr))
		}
	}()

	var msClient mediaServerClient
	serverURL := cfg.JellyfinURL
	if cfg.PlexURL != "" {
		serverURL = cfg.PlexURL
		msClient = plex.NewClient(plex.Options{
			BaseURL:        cfg.PlexURL,
			Token:          cfg.PlexToken,
			ClientName:     cfg.JellyfinClientName,
			DeviceID:       cfg.JellyfinDeviceID,
			Version:        cfg.Version,
			Redactor:       redactor,
			IncludeSeasons: cfg.SeasonTrailers,
		})
	} else if cfg.SiloURL != "" {
		serverURL = cfg.SiloURL
		msClient = silo.NewClient(silo.Options{
			BaseURL:        cfg.SiloURL,
			APIKey:         cfg.SiloAPIKey,
			Redactor:       redactor,
			IncludeSeasons: cfg.SeasonTrailers,
		})
	} else {
		serverOptions := jellyfin.Options{
			BaseURL:        cfg.JellyfinURL,
			APIKey:         cfg.JellyfinAPIKey,
			ClientName:     cfg.JellyfinClientName,
			DeviceName:     cfg.JellyfinDeviceName,
			DeviceID:       cfg.JellyfinDeviceID,
			Version:        cfg.Version,
			Redactor:       redactor,
			IncludeSeasons: cfg.SeasonTrailers,
		}
		if cfg.EmbyURL != "" {
			serverURL = cfg.EmbyURL
			serverOptions.BaseURL = cfg.EmbyURL
			serverOptions.APIKey = cfg.EmbyAPIKey
			serverOptions.Emby = true
		}
		msClient = jellyfin.NewClient(serverOptions)
	}

	runner := downloader.ExecRunner{}
	depCtx, depCancel := context.WithTimeout(rootCtx, 5*time.Second)
	depReport := downloader.CheckDependencies(depCtx, cfg)
	depCancel()
	jsArgs, jsDisable := depReport.ResolvedJSRuntimes()

	logger.Info("checked external dependencies",
		"yt_dlp", depReport.YTDLP.Version,
		"ffprobe", depReport.FFProbe.Version,
		"ffmpeg", depReport.FFmpeg.Version,
		"js_runtime", depReport.JSRuntime.Runtime,
		"js_runtime_version", depReport.JSRuntime.Version,
		"js_runtime_configured", depReport.JSRuntime.Configured,
		"js_runtime_supported", depReport.JSRuntime.Supported,
		"js_runtime_args", jsArgs,
	)
	for _, bin := range []struct {
		name string
		st   downloader.BinaryStatus
	}{
		{"yt-dlp", depReport.YTDLP},
		{"ffprobe", depReport.FFProbe},
		{"ffmpeg", depReport.FFmpeg},
	} {
		if !bin.st.Found || !bin.st.Supported {
			logger.Warn("dependency check issue", "binary", bin.name, "error", bin.st.Error)
		}
	}
	if depReport.JSRuntime.Warning != "" {
		logger.Warn("yt-dlp JavaScript runtime warning", "runtime", depReport.JSRuntime.Runtime, "warning", depReport.JSRuntime.Warning)
	} else if !jsDisable && (!depReport.JSRuntime.Found || !depReport.JSRuntime.Supported) {
		logger.Warn("yt-dlp JavaScript runtime missing or unsupported; YouTube extraction may be degraded", "configured", depReport.JSRuntime.Configured, "error", depReport.JSRuntime.Error)
	}

	prober := candidates.NewProber(runner, cfg.YTDLPBin, cfg.CookiesFile, redactor).WithJSRuntimes(jsArgs, jsDisable)
	tmdb := candidates.NewTMDBClient(cfg.TMDBAPIKey, "", nil, redactor)
	discoverer := candidates.NewDiscovererWithOptions(candidates.DiscovererOptions{
		Prober:           prober,
		TMDB:             tmdb,
		SeriesLanguage:   msClient,
		DefaultLanguages: cfg.TrailerLanguages,
		DefaultStrict:    cfg.TrailerLanguageStrict,
	})
	dl := downloader.NewDownloader(runner, cfg.YTDLPBin, cfg.FFProbeBin, redactor).WithJSRuntimes(jsArgs, jsDisable)

	jobManager := jobs.NewManager(jobs.ManagerOptions{
		Config:               cfg,
		DB:                   db,
		Jellyfin:             msClient,
		Discoverer:           discoverer,
		Downloader:           dl,
		Redactor:             redactor,
		Logger:               logger,
		JSRuntimeFingerprint: depReport.JSRuntimeFingerprint(),
	})
	if err := jobManager.Start(rootCtx); err != nil {
		return fmt.Errorf("start job manager: %w", err)
	}

	libScanner := scanner.New(cfg, db, msClient, jobManager, redactor, logger)
	libScanner.StartScheduler(rootCtx)

	healthPinger := healthping.New(healthping.Options{
		PingURL:  cfg.HealthcheckPingURL,
		Interval: cfg.HealthcheckPingInterval,
		Version:  cfg.Version,
		Redactor: redactor,
		Logger:   logger,
		Check: func(ctx context.Context) (bool, string) {
			if err := db.Ping(ctx); err != nil {
				return false, "database: " + redactor.Error(err)
			}
			if info, err := os.Stat(cfg.MediaPath); err != nil || !info.IsDir() {
				if err != nil {
					return false, "media_path: " + redactor.Error(err)
				}
				return false, "media_path: not a directory"
			}
			if _, err := msClient.GetSystemInfo(ctx); err != nil {
				return false, cfg.ServerType() + ": " + redactor.Error(err)
			}
			return true, ""
		},
	})
	healthPinger.Start(rootCtx)

	httpServer := httpapi.NewServer(httpapi.ServerOptions{
		Config:       cfg,
		DB:           db,
		Jellyfin:     msClient,
		Discoverer:   discoverer,
		Jobs:         jobManager,
		Scanner:      libScanner,
		Redactor:     redactor,
		Logger:       logger,
		Dependencies: &depReport,
	})

	errCh := make(chan error, 1)
	go func() {
		logger.Info("starting reeleel server",
			"version", cfg.Version,
			"listen_addr", cfg.ListenAddr,
			cfg.ServerType()+"_url", serverURL,
			"media_path", cfg.MediaPath,
			"auto_download_mode", cfg.AutoDownloadMode,
			"max_height", cfg.MaxHeight,
			"concurrency", cfg.Concurrency,
			"trailer_download_mode", cfg.EffectiveTrailerDownloadMode(),
			"trailer_languages", cfg.TrailerLanguages,
			"trailer_language_strict", cfg.TrailerLanguageStrict,
			"season_trailers", cfg.SeasonTrailers,
		)
		if cfg.PlexURL != "" && cfg.TMDBAPIKey == "" {
			logger.Warn("Plex does not expose remote trailer URLs; configure TMDB_API_KEY for automatic trailer discovery")
		}
		if cfg.SeasonTrailers && cfg.TMDBAPIKey == "" {
			logger.Warn("SEASON_TRAILERS is enabled without TMDB_API_KEY; automatic season discovery requires TMDb when the server has no trailer links")
		}
		if serveErr := httpServer.ListenAndServe(); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			errCh <- serveErr
			return
		}
		errCh <- nil
	}()

	select {
	case serveErr := <-errCh:
		stopSignals()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_ = healthPinger.Stop(shutdownCtx)
		_ = libScanner.StopScheduler(shutdownCtx)
		_ = jobManager.Shutdown(shutdownCtx)
		return serveErr
	case <-rootCtx.Done():
		logger.Info("shutting down gracefully")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()

		if err := healthPinger.Stop(shutdownCtx); err != nil {
			logger.Warn("healthcheck pinger shutdown error", "err", redactor.Error(err))
		}
		if err := httpServer.Shutdown(shutdownCtx); err != nil {
			logger.Warn("http server shutdown error", "err", redactor.Error(err))
		}
		if err := libScanner.StopScheduler(shutdownCtx); err != nil {
			logger.Warn("scanner shutdown error", "err", redactor.Error(err))
		}
		if err := jobManager.Shutdown(shutdownCtx); err != nil {
			logger.Warn("job manager shutdown error", "err", redactor.Error(err))
		}
		return nil
	}
}
