package testutil

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/sajadabedi/reeleel/internal/jellyfin"
)

// MockJellyfin simulates a Jellyfin HTTP server enforcing MediaBrowser Token auth.
type MockJellyfin struct {
	Server *httptest.Server

	mu             sync.Mutex
	apiKey         string
	items          []jellyfin.MediaItem
	RefreshCalls   []string
	AuthHeaderSeen []string
}

// NewMockJellyfin starts a local mock Jellyfin HTTP server.
func NewMockJellyfin(apiKey string, items []jellyfin.MediaItem) *MockJellyfin {
	m := &MockJellyfin{
		apiKey: apiKey,
		items:  items,
	}

	m.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		m.mu.Lock()
		m.AuthHeaderSeen = append(m.AuthHeaderSeen, auth)
		m.mu.Unlock()

		if !strings.HasPrefix(auth, "MediaBrowser ") || !strings.Contains(auth, `Token="`+m.apiKey+`"`) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte("unauthorized"))
			return
		}

		switch {
		case r.URL.Path == "/System/Info":
			_ = json.NewEncoder(w).Encode(jellyfin.SystemInfo{
				ServerName: "MockJellyfin",
				Version:    "10.10.3",
				Id:         "mock-jf-id",
			})
		case r.URL.Path == "/Items":
			m.mu.Lock()
			snapshot := append([]jellyfin.MediaItem(nil), m.items...)
			m.mu.Unlock()

			if ids := r.URL.Query().Get("Ids"); ids != "" {
				var matched []jellyfin.MediaItem
				for _, it := range snapshot {
					if it.Id == ids {
						matched = append(matched, it)
					}
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"Items":            matched,
					"TotalRecordCount": len(matched),
					"StartIndex":       0,
				})
				return
			}
			filtered := snapshot
			if rawTypes := strings.TrimSpace(r.URL.Query().Get("IncludeItemTypes")); rawTypes != "" {
				allowed := strings.Split(strings.ToLower(rawTypes), ",")
				filtered = nil
				for _, it := range snapshot {
					if slices.Contains(allowed, strings.ToLower(strings.TrimSpace(it.Type))) {
						filtered = append(filtered, it)
					}
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Items":            filtered,
				"TotalRecordCount": len(filtered),
				"StartIndex":       0,
			})
		case strings.HasPrefix(r.URL.Path, "/Items/") && strings.HasSuffix(r.URL.Path, "/Refresh"):
			trimmed := strings.TrimPrefix(r.URL.Path, "/Items/")
			itemID := strings.TrimSuffix(trimmed, "/Refresh")
			m.mu.Lock()
			m.RefreshCalls = append(m.RefreshCalls, itemID)
			m.mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	return m
}

// Close shuts down the mock Jellyfin server.
func (m *MockJellyfin) Close() {
	m.Server.Close()
}

// RefreshedIDs returns a snapshot of refreshed Jellyfin item IDs.
func (m *MockJellyfin) RefreshedIDs() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.RefreshCalls...)
}

// AuthHeaders returns a thread-safe snapshot of Authorization headers received.
func (m *MockJellyfin) AuthHeaders() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.AuthHeaderSeen...)
}

// FakeMediaRunner simulates yt-dlp and ffprobe without external network calls.
type FakeMediaRunner struct {
	mu           sync.Mutex
	Calls        []string
	ProbePayload map[string]string
	FailDownload map[string]string
}

// Run handles yt-dlp (--dump-single-json and download) and ffprobe invocations.
func (f *FakeMediaRunner) Run(_ context.Context, name string, args ...string) ([]byte, []byte, error) {
	f.mu.Lock()
	f.Calls = append(f.Calls, name+" "+strings.Join(args, " "))
	f.mu.Unlock()

	if name == "ffprobe" {
		return []byte(`{"format":{"duration":"124.5","size":"2048"},"streams":[{"codec_type":"video","codec_name":"h264","width":1920,"height":1080},{"codec_type":"audio","codec_name":"aac"}]}`), nil, nil
	}

	if name == "yt-dlp" {
		isProbe := false
		var outTpl string
		for i, a := range args {
			if a == "--dump-single-json" {
				isProbe = true
			}
			if a == "--output" && i+1 < len(args) {
				outTpl = args[i+1]
			}
		}
		targetURL := args[len(args)-1]

		if isProbe {
			if f.ProbePayload != nil {
				if payload, ok := f.ProbePayload[targetURL]; ok {
					return []byte(payload), nil, nil
				}
			}
			return []byte(`{"id":"8g18jFHCLXk","title":"Official Trailer","channel":"Warner Bros. Pictures","duration":124,"language":"en","height":1080}`), nil, nil
		}

		if f.FailDownload != nil {
			if errMsg, ok := f.FailDownload[targetURL]; ok {
				return nil, []byte(errMsg), fmt.Errorf("exit status 1")
			}
		}

		staged := strings.ReplaceAll(outTpl, "%(ext)s", "mp4")
		if err := os.MkdirAll(filepath.Dir(staged), 0o755); err != nil {
			return nil, nil, err
		}
		if err := os.WriteFile(staged, make([]byte, 2048), 0o644); err != nil {
			return nil, nil, err
		}
		return []byte(staged + "\n"), nil, nil
	}

	return nil, []byte("unsupported command"), fmt.Errorf("unsupported command %s", name)
}
