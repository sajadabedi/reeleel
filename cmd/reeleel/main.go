package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/sajadabedi/reeleel/internal/candidates"
	"github.com/sajadabedi/reeleel/internal/config"
	"github.com/sajadabedi/reeleel/internal/database"
	"github.com/sajadabedi/reeleel/internal/downloader"
	"github.com/sajadabedi/reeleel/internal/httpapi"
	"github.com/sajadabedi/reeleel/internal/jellyfin"
	"github.com/sajadabedi/reeleel/internal/jobs"
	"github.com/sajadabedi/reeleel/internal/scanner"
)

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
		case "serve":
			// Fall through to normal server startup.
		default:
			fmt.Fprintf(os.Stderr, "unknown command %q; expected serve, healthcheck, or version\n", os.Args[1])
			os.Exit(2)
		}
	}

	if err := runServer(); err != nil {
		fmt.Fprintf(os.Stderr, "reeleel failed: %v\n", err)
		os.Exit(1)
	}
}

func runHealthcheck() int {
	listenAddr := os.Getenv("LISTEN_ADDR")
	if listenAddr == "" {
		listenAddr = ":7890"
	}
	_, port, err := net.SplitHostPort(listenAddr)
	if err != nil || port == "" {
		port = "7890"
	}

	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get("http://127.0.0.1:" + port + "/healthz")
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

	jfClient := jellyfin.NewClient(jellyfin.Options{
		BaseURL:    cfg.JellyfinURL,
		APIKey:     cfg.JellyfinAPIKey,
		ClientName: cfg.JellyfinClientName,
		DeviceName: cfg.JellyfinDeviceName,
		DeviceID:   cfg.JellyfinDeviceID,
		Version:    cfg.Version,
		Redactor:   redactor,
	})

	runner := downloader.ExecRunner{}
	prober := candidates.NewProber(runner, cfg.YTDLPBin, cfg.CookiesFile, redactor)
	tmdb := candidates.NewTMDBClient(cfg.TMDBAPIKey, "", nil, redactor)
	discoverer := candidates.NewDiscoverer(prober, tmdb)
	dl := downloader.NewDownloader(runner, cfg.YTDLPBin, cfg.FFProbeBin, redactor)

	jobManager := jobs.NewManager(jobs.ManagerOptions{
		Config:     cfg,
		DB:         db,
		Jellyfin:   jfClient,
		Discoverer: discoverer,
		Downloader: dl,
		Redactor:   redactor,
		Logger:     logger,
	})
	if err := jobManager.Start(rootCtx); err != nil {
		return fmt.Errorf("start job manager: %w", err)
	}

	libScanner := scanner.New(cfg, db, jfClient, jobManager, redactor, logger)
	libScanner.StartScheduler(rootCtx)

	httpServer := httpapi.NewServer(httpapi.ServerOptions{
		Config:     cfg,
		DB:         db,
		Jellyfin:   jfClient,
		Discoverer: discoverer,
		Jobs:       jobManager,
		Scanner:    libScanner,
		Redactor:   redactor,
		Logger:     logger,
	})

	errCh := make(chan error, 1)
	go func() {
		logger.Info("starting reeleel server",
			"version", cfg.Version,
			"listen_addr", cfg.ListenAddr,
			"jellyfin_url", cfg.JellyfinURL,
			"media_path", cfg.MediaPath,
			"auto_download", cfg.AutoDownload,
			"max_height", cfg.MaxHeight,
			"concurrency", cfg.Concurrency,
		)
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
		_ = libScanner.StopScheduler(shutdownCtx)
		_ = jobManager.Shutdown(shutdownCtx)
		return serveErr
	case <-rootCtx.Done():
		logger.Info("shutting down gracefully")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()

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
