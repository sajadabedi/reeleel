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

// MockPlexItem describes a minimal media item served by MockPlex.
type MockPlexItem struct {
	RatingKey       string
	ParentRatingKey string
	ParentTitle     string
	Title           string
	Type            string // "movie", "show", "season", "episode"
	Year            int
	AddedAt         int64
	Index           *int
	Path            string // file path for movie/episode; Location directory path for show
	TMDBID          string
}

// MockPlex simulates a Plex Media Server enforcing X-Plex-Token header auth.
type MockPlex struct {
	Server *httptest.Server

	mu           sync.Mutex
	token        string
	items        []MockPlexItem
	RefreshCalls []string
}

// NewMockPlex starts a local mock Plex HTTP server.
func NewMockPlex(token string, items []MockPlexItem) *MockPlex {
	m := &MockPlex{
		token: token,
		items: items,
	}

	toMetadata := func(it MockPlexItem, includeLocation bool) map[string]any {
		obj := map[string]any{
			"ratingKey":       it.RatingKey,
			"parentRatingKey": it.ParentRatingKey,
			"parentTitle":     it.ParentTitle,
			"title":           it.Title,
			"type":            it.Type,
			"year":            it.Year,
			"addedAt":         it.AddedAt,
		}
		if it.Index != nil {
			obj["index"] = *it.Index
		}
		if it.TMDBID != "" {
			obj["Guid"] = []map[string]string{{"id": "tmdb://" + it.TMDBID}}
		}
		switch it.Type {
		case "movie", "episode":
			if it.Path != "" {
				obj["Media"] = []map[string]any{{
					"Part": []map[string]any{{"file": it.Path}},
				}}
			}
		case "show":
			if includeLocation && it.Path != "" {
				obj["Location"] = []map[string]string{{"path": it.Path}}
			}
		}
		return obj
	}

	m.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Plex-Token") != m.token {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte("unauthorized token=" + m.token))
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"MediaContainer": map[string]any{
					"friendlyName":      "MockPlex",
					"version":           "1.41.5.9522",
					"machineIdentifier": "mock-plex-id",
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/library/sections":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"MediaContainer": map[string]any{
					"Directory": []map[string]any{
						{"key": "1", "type": "movie", "title": "Movies"},
						{"key": "2", "type": "show", "title": "TV Shows"},
					},
				},
			})
		case r.Method == http.MethodGet && (r.URL.Path == "/library/sections/1/all" || r.URL.Path == "/library/sections/2/all"):
			wantType := "movie"
			if r.URL.Path == "/library/sections/2/all" {
				switch r.URL.Query().Get("type") {
				case "3":
					wantType = "season"
				default:
					wantType = "show"
				}
			}
			var meta []map[string]any
			m.mu.Lock()
			for _, it := range m.items {
				if it.Type == wantType {
					meta = append(meta, toMetadata(it, false))
				}
			}
			m.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"MediaContainer": map[string]any{
					"size":      len(meta),
					"totalSize": len(meta),
					"offset":    0,
					"Metadata":  meta,
				},
			})
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/library/metadata/") && strings.HasSuffix(r.URL.Path, "/refresh"):
			key := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/library/metadata/"), "/refresh")
			m.mu.Lock()
			m.RefreshCalls = append(m.RefreshCalls, key)
			m.mu.Unlock()
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/library/metadata/") && strings.HasSuffix(r.URL.Path, "/children"):
			key := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/library/metadata/"), "/children")
			var meta []map[string]any
			m.mu.Lock()
			for _, it := range m.items {
				if it.ParentRatingKey == key {
					meta = append(meta, toMetadata(it, true))
				}
			}
			m.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"MediaContainer": map[string]any{"Metadata": meta}})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/library/metadata/") && strings.HasSuffix(r.URL.Path, "/allLeaves"):
			key := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/library/metadata/"), "/allLeaves")
			var meta []map[string]any
			m.mu.Lock()
			for _, it := range m.items {
				if it.Type == "episode" && (it.ParentRatingKey == key || key != "") {
					meta = append(meta, toMetadata(it, true))
				}
			}
			m.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"MediaContainer": map[string]any{"Metadata": meta}})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/library/metadata/"):
			key := strings.TrimPrefix(r.URL.Path, "/library/metadata/")
			var meta []map[string]any
			m.mu.Lock()
			for _, it := range m.items {
				if it.RatingKey == key {
					meta = append(meta, toMetadata(it, true))
				}
			}
			m.mu.Unlock()
			if len(meta) == 0 {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"MediaContainer": map[string]any{"Metadata": meta}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	return m
}

// Close shuts down the mock Plex server.
func (m *MockPlex) Close() {
	m.Server.Close()
}

// RefreshedIDs returns a snapshot of refreshed Plex ratingKeys.
func (m *MockPlex) RefreshedIDs() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.RefreshCalls...)
}

// MockSiloVideo describes a remote trailer/teaser video exposed by MockSilo.
type MockSiloVideo struct {
	Kind    string
	Site    string
	SiteKey string
	Name    string
}

// MockSiloItem describes a minimal movie or series item served by MockSilo.
type MockSiloItem struct {
	ContentID        string
	Type             string // "movie" or "series"
	Title            string
	Year             int
	TMDBID           string
	AddedAt          string
	FilePath         string // file path for movie or first episode for series
	ObservedRootPath string
	Videos           []MockSiloVideo
}

// MockSilo simulates a Silo Media Server native /api/v2 endpoint enforcing Bearer token auth.
type MockSilo struct {
	Server *httptest.Server

	mu           sync.Mutex
	apiKey       string
	items        []MockSiloItem
	RefreshCalls []string
}

// NewMockSilo starts a local mock Silo HTTP server.
func NewMockSilo(apiKey string, items []MockSiloItem) *MockSilo {
	m := &MockSilo{
		apiKey: apiKey,
		items:  items,
	}

	toAdmin := func(it MockSiloItem) map[string]any {
		versions := []map[string]any{}
		if it.Type == "movie" && it.FilePath != "" {
			versions = append(versions, map[string]any{"file_path": it.FilePath})
		}
		return map[string]any{
			"content_id": it.ContentID,
			"type":       it.Type,
			"title":      it.Title,
			"year":       it.Year,
			"tmdb_id":    it.TMDBID,
			"added_at":   it.AddedAt,
			"versions":   versions,
		}
	}

	m.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+m.apiKey {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte("unauthorized token=" + m.apiKey))
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/admin/catalog/capabilities":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"item_listing":    true,
				"item_file_paths": true,
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/system/info":
			_ = json.NewEncoder(w).Encode(map[string]any{"server_version": "0.9.0-mock"})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/system/identity":
			_ = json.NewEncoder(w).Encode(map[string]any{"server_id": "mock-silo-id"})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/profiles":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{{"id": "profile-1", "is_primary": true}},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/admin/catalog/items":
			wantType := r.URL.Query().Get("type")
			wantID := r.URL.Query().Get("content_ids")
			var out []map[string]any
			m.mu.Lock()
			for _, it := range m.items {
				if wantID != "" && it.ContentID != wantID {
					continue
				}
				if wantType != "" && it.Type != wantType {
					continue
				}
				out = append(out, toAdmin(it))
			}
			m.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": out,
				"page":  map[string]any{"has_more": false},
			})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v2/admin/items/") && strings.HasSuffix(r.URL.Path, "/files"):
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v2/admin/items/"), "/files")
			var files []map[string]any
			m.mu.Lock()
			for _, it := range m.items {
				if it.ContentID == id && it.FilePath != "" {
					files = append(files, map[string]any{
						"id":                 "1",
						"file_path":          it.FilePath,
						"observed_root_path": it.ObservedRootPath,
						"season_number":      1,
						"episode_number":     1,
					})
				}
			}
			m.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": files,
				"page":  map[string]any{"has_more": false},
			})
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/v2/admin/items/") && strings.HasSuffix(r.URL.Path, "/refresh-metadata"):
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v2/admin/items/"), "/refresh-metadata")
			m.mu.Lock()
			m.RefreshCalls = append(m.RefreshCalls, id)
			m.mu.Unlock()
			w.WriteHeader(http.StatusAccepted)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v2/catalog/series/") && strings.HasSuffix(r.URL.Path, "/seasons"):
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []map[string]any{}})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v2/catalog/items/"):
			id := strings.TrimPrefix(r.URL.Path, "/api/v2/catalog/items/")
			m.mu.Lock()
			var found *MockSiloItem
			for i := range m.items {
				if m.items[i].ContentID == id {
					cp := m.items[i]
					found = &cp
					break
				}
			}
			m.mu.Unlock()
			if found == nil {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			videos := make([]map[string]any, 0, len(found.Videos))
			for _, v := range found.Videos {
				videos = append(videos, map[string]any{
					"kind":     v.Kind,
					"site":     v.Site,
					"site_key": v.SiteKey,
					"name":     v.Name,
				})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"content_id": found.ContentID,
				"type":       found.Type,
				"title":      found.Title,
				"videos":     videos,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	return m
}

// Close shuts down the mock Silo server.
func (m *MockSilo) Close() {
	m.Server.Close()
}

// RefreshedIDs returns a snapshot of refreshed Silo content IDs.
func (m *MockSilo) RefreshedIDs() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.RefreshCalls...)
}
