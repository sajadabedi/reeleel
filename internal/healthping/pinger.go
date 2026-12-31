package healthping

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/sajadabedi/reeleel/internal/config"
)

// CheckFunc evaluates whether Reeleel is healthy and returns an optional failure reason.
type CheckFunc func(ctx context.Context) (ok bool, reason string)

// Options configures a periodic push healthcheck heartbeat reporter.
type Options struct {
	PingURL    string
	Interval   time.Duration
	Version    string
	Check      CheckFunc
	Redactor   *config.Redactor
	Logger     *slog.Logger
	HTTPClient *http.Client
}

// Pinger sends periodic heartbeat HTTP requests to an external push monitor
// (such as Healthchecks.io, Uptime Kuma Push, Cronitor, or Better Stack).
type Pinger struct {
	pingURL  string
	interval time.Duration
	version  string
	check    CheckFunc
	redactor *config.Redactor
	logger   *slog.Logger
	client   *http.Client

	mu     sync.Mutex
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// New creates a Pinger. If PingURL is empty, Start is a no-op.
func New(opts Options) *Pinger {
	interval := opts.Interval
	if interval <= 0 {
		interval = 5 * time.Minute
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	redactor := opts.Redactor
	if redactor == nil {
		redactor = config.NewRedactor()
	}
	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	version := strings.TrimSpace(opts.Version)
	if version == "" {
		version = "dev"
	}
	return &Pinger{
		pingURL:  strings.TrimSpace(opts.PingURL),
		interval: interval,
		version:  version,
		check:    opts.Check,
		redactor: redactor,
		logger:   logger,
		client:   client,
	}
}

// Start begins periodic heartbeat pings in the background.
func (p *Pinger) Start(ctx context.Context) {
	if p.pingURL == "" {
		return
	}
	p.mu.Lock()
	if p.cancel != nil {
		p.mu.Unlock()
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	p.cancel = cancel
	p.wg.Add(1)
	p.mu.Unlock()

	p.logger.Info("healthcheck push heartbeat enabled", "interval", p.interval.String())

	go func() {
		defer p.wg.Done()
		p.PingOnce(runCtx)

		ticker := time.NewTicker(p.interval)
		defer ticker.Stop()
		for {
			select {
			case <-runCtx.Done():
				return
			case <-ticker.C:
				p.PingOnce(runCtx)
			}
		}
	}()
}

// Stop cancels the background pinger and waits for any in-flight ping to finish.
func (p *Pinger) Stop(ctx context.Context) error {
	p.mu.Lock()
	cancel := p.cancel
	p.cancel = nil
	p.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	done := make(chan struct{})
	go func() {
		p.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// PingOnce runs the health check and sends a heartbeat ping when appropriate.
func (p *Pinger) PingOnce(ctx context.Context) {
	if p.pingURL == "" {
		return
	}

	healthy := true
	reason := ""
	if p.check != nil {
		checkCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		healthy, reason = p.check(checkCtx)
		cancel()
		if ctx.Err() != nil {
			return
		}
	}

	targetURL, shouldSend := p.buildTargetURL(healthy, reason)
	if !shouldSend {
		p.logger.Warn("healthcheck push ping skipped because service is not ready", "reason", p.redactor.String(reason))
		return
	}

	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, targetURL, nil)
	if err != nil {
		p.logger.Warn("healthcheck push ping request creation failed", "err", strings.ReplaceAll(p.redactor.Error(err), targetURL, "[REDACTED]"))
		return
	}
	req.Header.Set("User-Agent", "Reeleel/"+p.version)

	resp, err := p.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		p.logger.Warn("healthcheck push ping failed", "err", strings.ReplaceAll(p.redactor.Error(err), targetURL, "[REDACTED]"))
		return
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		p.logger.Warn("healthcheck push ping returned non-2xx status", "status", resp.StatusCode)
		return
	}
	p.logger.Debug("healthcheck push ping sent", "healthy", healthy, "status", resp.StatusCode)
}

func (p *Pinger) buildTargetURL(healthy bool, reason string) (string, bool) {
	if healthy {
		return p.pingURL, true
	}

	// For Uptime Kuma-style push URLs that include a ?status= query parameter,
	// send an explicit status=down&msg=... update immediately.
	if u, err := url.Parse(p.pingURL); err == nil {
		if q := u.Query(); q.Has("status") {
			q.Set("status", "down")
			if msg := p.redactor.String(reason); msg != "" {
				if r := []rune(msg); len(r) > 200 {
					msg = string(r[:200])
				}
				q.Set("msg", msg)
			}
			u.RawQuery = q.Encode()
			return u.String(), true
		}
	}

	// For generic push endpoints (e.g. Healthchecks.io, Cronitor, Better Stack),
	// omit the heartbeat ping so the monitor's grace period triggers an alert
	// without assuming provider-specific /fail URL conventions.
	return "", false
}
