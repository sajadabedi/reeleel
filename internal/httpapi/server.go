package httpapi

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/sajadabedi/reeleel/internal/candidates"
	"github.com/sajadabedi/reeleel/internal/config"
	"github.com/sajadabedi/reeleel/internal/database"
	"github.com/sajadabedi/reeleel/internal/downloader"
	"github.com/sajadabedi/reeleel/internal/jellyfin"
	"github.com/sajadabedi/reeleel/internal/jobs"
	"github.com/sajadabedi/reeleel/internal/scanner"
)

// JellyfinProvider exposes the Jellyfin calls required by the HTTP API.
type JellyfinProvider interface {
	GetSystemInfo(ctx context.Context) (*jellyfin.SystemInfo, error)
	GetItem(ctx context.Context, itemID string) (*jellyfin.MediaItem, error)
}

// ServerOptions configures the HTTP API Server.
type ServerOptions struct {
	Config           config.Config
	DB               *database.DB
	Jellyfin         JellyfinProvider
	Discoverer       *candidates.Discoverer
	Jobs             *jobs.Manager
	Scanner          *scanner.Scanner
	Redactor         *config.Redactor
	Logger           *slog.Logger
	SkipBinaryChecks bool
	Dependencies     *downloader.DependencyReport
}

// Server wraps the HTTP router and graceful shutdown lifecycle.
type Server struct {
	cfg              config.Config
	db               *database.DB
	jf               JellyfinProvider
	discoverer       *candidates.Discoverer
	jobs             *jobs.Manager
	scanner          *scanner.Scanner
	redactor         *config.Redactor
	logger           *slog.Logger
	startedAt        time.Time
	httpServer       *http.Server
	skipBinaryChecks bool

	depMu         sync.Mutex
	cachedDeps    *downloader.DependencyReport
	depsCheckedAt time.Time

	msMu        sync.Mutex
	cachedMSUp  bool
	msCheckedAt time.Time

	bgCtx    context.Context
	bgCancel context.CancelFunc
	bgWG     sync.WaitGroup
}

// NewServer constructs the Reeleel HTTP API server.
func NewServer(opts ServerOptions) *Server {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	redactor := opts.Redactor
	if redactor == nil {
		redactor = opts.Config.NewRedactor()
	}
	bgCtx, bgCancel := context.WithCancel(context.Background())

	var cachedDeps *downloader.DependencyReport
	var checkedAt time.Time
	if opts.Dependencies != nil {
		cp := *opts.Dependencies
		cachedDeps = &cp
		checkedAt = time.Now().UTC()
	}

	s := &Server{
		cfg:              opts.Config,
		db:               opts.DB,
		jf:               opts.Jellyfin,
		discoverer:       opts.Discoverer,
		jobs:             opts.Jobs,
		scanner:          opts.Scanner,
		redactor:         redactor,
		logger:           logger,
		startedAt:        time.Now().UTC(),
		skipBinaryChecks: opts.SkipBinaryChecks,
		cachedDeps:       cachedDeps,
		depsCheckedAt:    checkedAt,
		bgCtx:            bgCtx,
		bgCancel:         bgCancel,
	}

	s.httpServer = &http.Server{
		Addr:              opts.Config.ListenAddr,
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      120 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	return s
}

// Handler builds the top-level http.Handler with routing, auth, and logging middleware.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	// Unauthenticated health and favicon endpoints.
	mux.HandleFunc("GET /healthz", s.handleHealthz)
	mux.HandleFunc("GET /readyz", s.handleReadyz)
	mux.HandleFunc("GET /favicon.svg", s.handleFaviconSVG)
	mux.HandleFunc("GET /favicon.ico", s.handleFaviconICO)

	// Read-only status & Prometheus metrics endpoints (accept SERVICE_API_TOKEN or STATUS_API_TOKEN).
	mux.Handle("GET /metrics", s.requireReadAuth(http.HandlerFunc(s.handleMetrics)))
	mux.Handle("GET /api/v1/status", s.requireReadAuth(http.HandlerFunc(s.handleStatus)))

	// Authenticated REST API v1 endpoints.
	mux.Handle("POST /api/v1/scan", s.requireAPIAuth(http.HandlerFunc(s.handleScan)))
	mux.Handle("POST /api/v1/trailers/migrate", s.requireAPIAuth(http.HandlerFunc(s.handleMigrateTrailers)))
	mux.Handle("GET /api/v1/items", s.requireAPIAuth(http.HandlerFunc(s.handleListItems)))
	mux.Handle("GET /api/v1/items/{itemId}", s.requireAPIAuth(http.HandlerFunc(s.handleGetItem)))
	mux.Handle("GET /api/v1/items/{itemId}/candidates", s.requireAPIAuth(http.HandlerFunc(s.handleListCandidates)))
	mux.Handle("POST /api/v1/items/{itemId}/download", s.requireAPIAuth(http.HandlerFunc(s.handleDownloadItem)))
	mux.Handle("GET /api/v1/jobs", s.requireAPIAuth(http.HandlerFunc(s.handleListJobs)))
	mux.Handle("GET /api/v1/jobs/{jobId}", s.requireAPIAuth(http.HandlerFunc(s.handleGetJob)))
	mux.Handle("DELETE /api/v1/jobs/{jobId}", s.requireAPIAuth(http.HandlerFunc(s.handleCancelJob)))
	mux.Handle("POST /api/v1/youtube/resume", s.requireAPIAuth(http.HandlerFunc(s.handleResumeYouTube)))
	mux.Handle("GET /api/v1/openapi.yaml", s.requireAPIAuth(http.HandlerFunc(s.handleOpenAPI)))

	// Webhook endpoints support dedicated WEBHOOK_SECRET or SERVICE_API_TOKEN (Plex also accepts ?secret=WEBHOOK_SECRET).
	mux.Handle("POST /api/v1/webhooks/jellyfin", s.requireWebhookAuth(http.HandlerFunc(s.handleJellyfinWebhook), false))
	if s.cfg.PlexURL != "" {
		mux.Handle("POST /api/v1/webhooks/plex", s.requireWebhookAuth(http.HandlerFunc(s.handlePlexWebhook), true))
	}

	return s.withRequestContext(mux)
}

// ListenAndServe binds the configured ListenAddr and serves until Shutdown or error.
func (s *Server) ListenAndServe() error {
	ln, err := net.Listen("tcp", s.cfg.ListenAddr)
	if err != nil {
		return err
	}
	return s.httpServer.Serve(ln)
}

// Shutdown gracefully closes the HTTP server and waits for background webhook scans.
func (s *Server) Shutdown(ctx context.Context) error {
	s.bgCancel()
	err := s.httpServer.Shutdown(ctx)

	done := make(chan struct{})
	go func() {
		s.bgWG.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		if err == nil {
			err = ctx.Err()
		}
	}
	return err
}

func (s *Server) getDependencies(ctx context.Context) downloader.DependencyReport {
	s.depMu.Lock()
	if s.cachedDeps != nil && time.Since(s.depsCheckedAt) < 60*time.Second {
		cp := *s.cachedDeps
		s.depMu.Unlock()
		return cp
	}
	s.depMu.Unlock()

	rep := downloader.CheckDependencies(ctx, s.cfg)

	s.depMu.Lock()
	s.cachedDeps = &rep
	s.depsCheckedAt = time.Now().UTC()
	s.depMu.Unlock()
	return rep
}

func (s *Server) recordMediaServerUp(up bool) {
	s.msMu.Lock()
	s.cachedMSUp = up
	s.msCheckedAt = time.Now().UTC()
	s.msMu.Unlock()
}

func (s *Server) isMediaServerUp(ctx context.Context) bool {
	s.msMu.Lock()
	if !s.msCheckedAt.IsZero() && time.Since(s.msCheckedAt) < 15*time.Second {
		up := s.cachedMSUp
		s.msMu.Unlock()
		return up
	}
	s.msMu.Unlock()

	jfCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	_, err := s.jf.GetSystemInfo(jfCtx)
	up := err == nil
	if up || ctx.Err() == nil {
		s.recordMediaServerUp(up)
	}
	return up
}
