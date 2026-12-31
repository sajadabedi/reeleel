package healthping

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sajadabedi/reeleel/internal/config"
)

func TestPingerHealthyAndUnhealthyGenericURL(t *testing.T) {
	var hits atomic.Int32
	var gotUA atomic.Value

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		gotUA.Store(r.Header.Get("User-Agent"))
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	var healthy atomic.Bool
	healthy.Store(true)

	p := New(Options{
		PingURL:    ts.URL + "/uuid-1234",
		Interval:   time.Hour,
		Version:    "v1.0.0",
		HTTPClient: ts.Client(),
		Check: func(_ context.Context) (bool, string) {
			if healthy.Load() {
				return true, ""
			}
			return false, "jellyfin: connection refused"
		},
	})

	p.PingOnce(context.Background())
	if hits.Load() != 1 {
		t.Fatalf("expected 1 ping when healthy, got %d", hits.Load())
	}
	if ua, _ := gotUA.Load().(string); ua != "Reeleel/v1.0.0" {
		t.Fatalf("User-Agent = %q, want Reeleel/v1.0.0", ua)
	}

	// Unhealthy check on generic URL should skip pinging so the external monitor's grace period fires.
	healthy.Store(false)
	p.PingOnce(context.Background())
	if hits.Load() != 1 {
		t.Fatalf("expected unhealthy generic ping to be skipped, got %d total hits", hits.Load())
	}
}

func TestPingerUptimeKumaDownQueryUpdate(t *testing.T) {
	var lastStatus, lastMsg atomic.Value
	var hits atomic.Int32

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		lastStatus.Store(r.URL.Query().Get("status"))
		lastMsg.Store(r.URL.Query().Get("msg"))
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	const secretKey = "super-secret-jf-key"
	red := config.NewRedactor(secretKey)

	p := New(Options{
		PingURL:    ts.URL + "/api/push/abc123?status=up&msg=OK&ping=",
		Interval:   time.Hour,
		Version:    "v1.0.0",
		Redactor:   red,
		HTTPClient: ts.Client(),
		Check: func(_ context.Context) (bool, string) {
			return false, "jellyfin error with " + secretKey
		},
	})

	p.PingOnce(context.Background())
	if hits.Load() != 1 {
		t.Fatalf("expected 1 down ping for Uptime Kuma URL, got %d", hits.Load())
	}
	if st, _ := lastStatus.Load().(string); st != "down" {
		t.Fatalf("status query = %q, want down", st)
	}
	if msg, _ := lastMsg.Load().(string); strings.Contains(msg, secretKey) || !strings.Contains(msg, "[REDACTED]") {
		t.Fatalf("expected redacted msg query, got %q", msg)
	}
}

func TestPingerStartStopLifecycle(t *testing.T) {
	var hits atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	p := New(Options{
		PingURL:    ts.URL + "/ping",
		Interval:   25 * time.Millisecond,
		HTTPClient: ts.Client(),
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p.Start(ctx)

	deadline := time.Now().Add(2 * time.Second)
	for hits.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if hits.Load() < 2 {
		t.Fatalf("expected at least 2 periodic pings, got %d", hits.Load())
	}

	stopCtx, stopCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer stopCancel()
	if err := p.Stop(stopCtx); err != nil {
		t.Fatalf("Stop returned error: %v", err)
	}
}

func TestPingerCancelledContextSkipsDownPing(t *testing.T) {
	var hits atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	ctx, cancel := context.WithCancel(context.Background())
	p := New(Options{
		PingURL:    ts.URL + "/api/push/abc123?status=up&msg=OK",
		Interval:   time.Hour,
		HTTPClient: ts.Client(),
		Check: func(_ context.Context) (bool, string) {
			cancel()
			return false, "context canceled"
		},
	})

	p.PingOnce(ctx)
	if hits.Load() != 0 {
		t.Fatalf("expected cancelled context to skip ping, got %d hits", hits.Load())
	}
}

type errRoundTripper struct{ err error }

func (e errRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	return nil, e.err
}

func TestPingerErrorRedactionNon2xxUTF8AndEmptyURL(t *testing.T) {
	// Empty PingURL is a clean no-op.
	empty := New(Options{})
	empty.Start(context.Background())
	empty.PingOnce(context.Background())
	if err := empty.Stop(context.Background()); err != nil {
		t.Fatalf("Stop on empty pinger failed: %v", err)
	}

	// Mutated Uptime Kuma URL must be scrubbed from transport error logs.
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn}))
	const pushToken = "ultra-secret-kuma-token"
	p := New(Options{
		PingURL:  "https://kuma.example/api/push/" + pushToken + "?status=up&msg=OK",
		Interval: time.Hour,
		Logger:   logger,
		HTTPClient: &http.Client{
			Transport: errRoundTripper{err: errors.New("dial tcp: connection refused")},
		},
		Check: func(_ context.Context) (bool, string) {
			return false, "db down"
		},
	})
	p.PingOnce(context.Background())
	if strings.Contains(logBuf.String(), pushToken) {
		t.Fatalf("expected mutated push URL token to be redacted from logs, got: %s", logBuf.String())
	}

	// Non-2xx response logs warning without leaking URL, and UTF-8 reasons truncate on rune boundaries.
	var gotMsg atomic.Value
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMsg.Store(r.URL.Query().Get("msg"))
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer ts.Close()

	logBuf.Reset()
	longUTF8 := strings.Repeat("é", 250)
	p2 := New(Options{
		PingURL:    ts.URL + "/api/push/" + pushToken + "?status=up&msg=OK",
		Interval:   time.Hour,
		Logger:     logger,
		HTTPClient: ts.Client(),
		Check: func(_ context.Context) (bool, string) {
			return false, longUTF8
		},
	})
	p2.PingOnce(context.Background())
	msg, _ := gotMsg.Load().(string)
	if !utf8.ValidString(msg) || len([]rune(msg)) != 200 {
		t.Fatalf("expected valid 200-rune UTF-8 msg, got valid=%v runes=%d", utf8.ValidString(msg), len([]rune(msg)))
	}
	if !strings.Contains(logBuf.String(), "502") || strings.Contains(logBuf.String(), pushToken) {
		t.Fatalf("unexpected non-2xx log output: %s", logBuf.String())
	}
}
