package silo

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sajadabedi/reeleel/internal/config"
	"github.com/sajadabedi/reeleel/internal/jellyfin"
)

func TestGetSystemInfoAuthNormalizationAndScope(t *testing.T) {
	const apiKey = "super-secret-silo-key"
	var missingPathsScope bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Has("api_key") {
			t.Fatalf("API key leaked in query string: %s", r.URL.String())
		}
		if r.Header.Get("Authorization") != "Bearer "+apiKey {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte("unauthorized key=" + apiKey))
			return
		}
		switch r.URL.Path {
		case "/api/v2/admin/catalog/capabilities":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"item_listing":    true,
				"item_file_paths": !missingPathsScope,
			})
		case "/api/v2/system/info":
			_ = json.NewEncoder(w).Encode(map[string]any{"server_version": "0.9.0-dev"})
		case "/api/v2/system/identity":
			_ = json.NewEncoder(w).Encode(map[string]any{"server_id": "silo-uuid-1"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	for _, rawURL := range []string{srv.URL, srv.URL + "/", srv.URL + "/api/v2/"} {
		client := NewClient(Options{BaseURL: rawURL, APIKey: apiKey, Redactor: config.NewRedactor(apiKey)})
		info, err := client.GetSystemInfo(context.Background())
		if err != nil {
			t.Fatalf("baseURL %q GetSystemInfo failed: %v", rawURL, err)
		}
		if info.ServerName != "Silo" || info.Version != "0.9.0-dev" || info.Id != "silo-uuid-1" {
			t.Fatalf("unexpected SystemInfo: %+v", info)
		}
	}

	missingPathsScope = true
	client := NewClient(Options{BaseURL: srv.URL, APIKey: apiKey, Redactor: config.NewRedactor(apiKey)})
	if _, err := client.GetSystemInfo(context.Background()); err == nil || !strings.Contains(err.Error(), "unscoped admin API key") {
		t.Fatalf("expected missing capability error, got %v", err)
	}

	badClient := NewClient(Options{BaseURL: srv.URL, APIKey: "wrong", Redactor: config.NewRedactor(apiKey)})
	_, err := badClient.GetSystemInfo(context.Background())
	if err == nil || !strings.HasPrefix(err.Error(), "silo ") || strings.Contains(err.Error(), apiKey) {
		t.Fatalf("expected redacted silo error, got %v", err)
	}
}

func TestListMediaItemsPaginationVideosPathsSeasonsAndSort(t *testing.T) {
	const apiKey = "silo-list-key"
	var seenProfileHeader string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+apiKey {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/v2/profiles":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{
					{"id": "p-guest", "is_primary": false},
					{"id": "p-main", "is_primary": true},
				},
			})
		case "/api/v2/admin/catalog/items":
			if r.URL.Query().Get("include_file_paths") != "true" {
				t.Fatalf("expected include_file_paths=true: %s", r.URL.RawQuery)
			}
			switch r.URL.Query().Get("type") {
			case "movie":
				if r.URL.Query().Get("cursor") == "" {
					_ = json.NewEncoder(w).Encode(map[string]any{
						"items": []map[string]any{{
							"content_id": "movie-tmdb-1",
							"type":       "movie",
							"title":      "Older Movie",
							"year":       2020,
							"tmdb_id":    "1",
							"imdb_id":    "tt0000001",
							"added_at":   "2026-01-01T00:00:00Z",
							"versions":   []map[string]any{{"file_path": "/data/Movies/Older (2020)/Older.mkv"}},
						}},
						"page": map[string]any{"has_more": true, "next_cursor": "cur-2"},
					})
				} else {
					_ = json.NewEncoder(w).Encode(map[string]any{
						"items": []map[string]any{{
							"content_id": "movie-tmdb-2",
							"type":       "movie",
							"title":      "Newer Movie",
							"year":       2025,
							"tmdb_id":    "2",
							"added_at":   "2026-03-01T00:00:00Z",
							"versions":   []map[string]any{},
						}},
						"page": map[string]any{"has_more": false},
					})
				}
			case "series":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"items": []map[string]any{
						{
							"content_id": "series-unix",
							"type":       "series",
							"title":      "Unix Show",
							"year":       2023,
							"tmdb_id":    "95396",
							"tvdb_id":    "371980",
							"added_at":   "2026-02-01T00:00:00Z",
							"versions":   []map[string]any{},
						},
						{
							"content_id": "series-win",
							"type":       "series",
							"title":      "Win Flat Show",
							"year":       2022,
							"added_at":   "2026-01-15T00:00:00Z",
							"versions":   []map[string]any{},
						},
					},
					"page": map[string]any{"has_more": false},
				})
			}
		case "/api/v2/catalog/items/movie-tmdb-1":
			seenProfileHeader = r.Header.Get("X-Profile-Id")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"content_id":     "movie-tmdb-1",
				"type":           "movie",
				"original_title": "Viejo",
				"videos": []map[string]any{
					{"kind": "trailer", "site": "YouTube", "site_key": "8g18jFHCLXk", "name": "Official Trailer"},
					{"kind": "teaser", "site": "Vimeo", "site_key": "1084537", "name": "Teaser"},
					{"kind": "featurette", "site": "YouTube", "site_key": "IGNORED0001", "name": "BTS"},
					{"kind": "trailer", "site": "Unknown", "site_key": "xyz", "name": "Skip"},
				},
				"versions": []map[string]any{{
					"audio_tracks": []map[string]any{
						{"language": "deu", "default": true},
					},
				}},
			})
		case "/api/v2/catalog/items/movie-tmdb-2":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"content_id":   "movie-tmdb-2",
				"type":         "movie",
				"folder_paths": []string{"/data/Movies/Newer (2025)"},
			})
		case "/api/v2/catalog/items/series-unix":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"content_id":     "series-unix",
				"type":           "series",
				"original_title": "Unix Orig",
			})
		case "/api/v2/catalog/items/series-win":
			_ = json.NewEncoder(w).Encode(map[string]any{"content_id": "series-win", "type": "series"})
		case "/api/v2/admin/items/series-unix/files":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{
					{"id": "1", "file_path": "/data/TV/Unix Show/Specials/S00E01.mkv", "observed_root_path": "/data/TV", "season_number": 0, "episode_number": 1},
					{"id": "2", "file_path": "/data/TV/Unix Show/Season 01/S01E01.mkv", "observed_root_path": "/data/TV", "season_number": 1, "episode_number": 1},
					{"id": "3", "file_path": "/data/TV/Unix Show/Season 02/S02E01.mkv", "observed_root_path": "/data/TV", "season_number": 2, "episode_number": 1},
				},
				"page": map[string]any{"has_more": false},
			})
		case "/api/v2/admin/items/series-win/files":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{
					{"id": "4", "file_path": `D:\TV\Win Flat Show\S01E01.mkv`, "observed_root_path": `D:\TV`, "season_number": 1, "episode_number": 1},
				},
				"page": map[string]any{"has_more": false},
			})
		case "/api/v2/catalog/series/series-unix/seasons":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{
					{"content_id": "series-unix-S00", "season_number": 0, "is_specials": true, "title": "Specials"},
					{"content_id": "series-unix-real-1", "season_number": 1, "title": "First Season"},
				},
			})
		case "/api/v2/catalog/series/series-win/seasons":
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []map[string]any{}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := NewClient(Options{BaseURL: srv.URL, APIKey: apiKey, PageSize: 1, IncludeSeasons: true})
	items, err := client.ListMediaItems(context.Background())
	if err != nil {
		t.Fatalf("ListMediaItems failed: %v", err)
	}
	if seenProfileHeader != "p-main" {
		t.Fatalf("expected primary X-Profile-Id=p-main, got %q", seenProfileHeader)
	}
	// 2 movies + 2 series + 3 seasons (S01 & S02 of series-unix, S01 virtual of series-win; S00 skipped)
	if len(items) != 7 {
		t.Fatalf("expected 7 items, got %d: %+v", len(items), items)
	}
	if items[0].Id != "movie-tmdb-2" {
		t.Fatalf("expected newest item first (movie-tmdb-2), got %q", items[0].Id)
	}

	byID := make(map[string]jellyfin.MediaItem, len(items))
	for _, it := range items {
		byID[it.Id] = it
	}
	m1 := byID["movie-tmdb-1"]
	if m1.OriginalTitle != "Viejo" || m1.PrimaryAudioLanguage() != "de" || len(m1.RemoteTrailers) != 2 {
		t.Fatalf("unexpected movie-tmdb-1 enrichment: %+v", m1)
	}
	if m1.RemoteTrailers[0].Url != "https://www.youtube.com/watch?v=8g18jFHCLXk" || m1.RemoteTrailers[1].Url != "https://vimeo.com/1084537" {
		t.Fatalf("unexpected RemoteTrailers: %+v", m1.RemoteTrailers)
	}
	if byID["movie-tmdb-2"].Path != "/data/Movies/Newer (2025)" {
		t.Fatalf("expected folder_paths fallback on movie-tmdb-2, got %q", byID["movie-tmdb-2"].Path)
	}
	if byID["series-unix"].Path != "/data/TV/Unix Show" || byID["series-unix"].ProviderIds["Tmdb"] != "95396" {
		t.Fatalf("unexpected series-unix: %+v", byID["series-unix"])
	}
	if byID["series-win"].Path != `D:\TV\Win Flat Show` {
		t.Fatalf("unexpected Windows flat series path: %q", byID["series-win"].Path)
	}
	s1 := byID["series-unix-real-1"]
	if s1.LocationType != "FileSystem" || s1.Path != "/data/TV/Unix Show/Season 01" || s1.Name != "First Season" || s1.SeriesId != "series-unix" {
		t.Fatalf("unexpected season 1: %+v", s1)
	}
	s2 := byID["series-unix-S02"]
	if s2.LocationType != "FileSystem" || s2.Path != "/data/TV/Unix Show/Season 02" || s2.Name != "Season 2" {
		t.Fatalf("unexpected synthesized season 2: %+v", s2)
	}
	sWin := byID["series-win-S01"]
	if sWin.LocationType != "Virtual" || sWin.Path != "" {
		t.Fatalf("expected flat Windows show season marked Virtual, got %+v", sWin)
	}
}

func TestViewerForbiddenGracefulDegradationGetItemSeriesLangAndRefresh(t *testing.T) {
	const apiKey = "silo-admin-only"
	var refreshMethod, refreshPath, refreshBody string
	var viewerDisabledTest bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+apiKey {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/v2/profiles":
			if viewerDisabledTest {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []map[string]any{{"id": "p-1", "is_primary": true}}})
		case "/api/v2/admin/catalog/items":
			id := r.URL.Query().Get("content_ids")
			if id == "movie-1" || (r.URL.Query().Get("type") == "movie" && viewerDisabledTest) {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"items": []map[string]any{{
						"content_id": "movie-1",
						"type":       "movie",
						"title":      "Dune",
						"tmdb_id":    "438631",
						"versions":   []map[string]any{{"file_path": "/data/Movies/Dune/Dune.mkv"}},
					}},
					"page": map[string]any{"has_more": false},
				})
				return
			}
			if id == "series-1" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"items": []map[string]any{{
						"content_id": "series-1",
						"type":       "series",
						"title":      "Dark",
					}},
					"page": map[string]any{"has_more": false},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []map[string]any{}, "page": map[string]any{"has_more": false}})
		case "/api/v2/admin/items/series-1/files":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{
					{"id": "10", "file_path": "/data/TV/Dark/Season 01/Dark S01E01.mkv", "observed_root_path": "/data/TV", "season_number": 1},
				},
				"page": map[string]any{"has_more": false},
			})
		case "/api/v2/catalog/items/series-1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"content_id":      "series-1",
				"play_content_id": "ep-1",
				"type":            "series",
			})
		case "/api/v2/catalog/items/ep-1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"content_id": "ep-1",
				"type":       "episode",
				"versions":   []map[string]any{{"effective_audio_language": "de-DE"}},
			})
		case "/api/v2/catalog/items/movie-1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"content_id":               "movie-1",
				"type":                     "movie",
				"effective_audio_language": "en",
			})
		case "/api/v2/admin/items/movie-1/refresh-metadata":
			refreshMethod = r.Method
			refreshPath = r.URL.Path
			b, _ := io.ReadAll(r.Body)
			refreshBody = strings.TrimSpace(string(b))
			w.WriteHeader(http.StatusAccepted)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	ctx := context.Background()
	client := NewClient(Options{BaseURL: srv.URL, APIKey: apiKey})

	// GetItem movie, season via synthesized ID, and missing -> ErrNotFound
	m, err := client.GetItem(ctx, "movie-1")
	if err != nil || m.Path != "/data/Movies/Dune/Dune.mkv" || m.PrimaryAudioLanguage() != "en" {
		t.Fatalf("unexpected GetItem(movie-1): item=%+v err=%v", m, err)
	}
	se, err := client.GetItem(ctx, "series-1-S01")
	if err != nil || se.Type != "Season" || se.Path != "/data/TV/Dark/Season 01" || se.LocationType != "FileSystem" || se.SeriesName != "Dark" {
		t.Fatalf("unexpected GetItem(series-1-S01): item=%+v err=%v", se, err)
	}
	if _, err := client.GetItem(ctx, "does-not-exist"); !errors.Is(err, jellyfin.ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}

	// GetSeriesAudioLanguage fallback to effective_audio_language
	if lang, err := client.GetSeriesAudioLanguage(ctx, "series-1"); err != nil || lang != "de-DE" {
		t.Fatalf("GetSeriesAudioLanguage(series-1) = (%q, %v), want (de-DE, nil)", lang, err)
	}

	// RefreshItem sends POST {"mode":"quick"} and accepts 202
	if err := client.RefreshItem(ctx, "movie-1"); err != nil {
		t.Fatalf("RefreshItem failed: %v", err)
	}
	if refreshMethod != http.MethodPost || refreshPath != "/api/v2/admin/items/movie-1/refresh-metadata" || refreshBody != `{"mode":"quick"}` {
		t.Fatalf("unexpected refresh request: %s %s body=%q", refreshMethod, refreshPath, refreshBody)
	}

	// Admin-only key where /api/v2/profiles returns 403 still lists movies cleanly
	viewerDisabledTest = true
	adminOnly := NewClient(Options{BaseURL: srv.URL, APIKey: apiKey})
	items, err := adminOnly.ListMediaItems(ctx)
	if err != nil || len(items) != 1 || items[0].Id != "movie-1" {
		t.Fatalf("expected graceful degradation on 403 profiles, got items=%+v err=%v", items, err)
	}
}

func TestSiloGuardsAndFallbacks(t *testing.T) {
	t.Run("missing item_listing capability rejected", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v2/admin/catalog/capabilities" {
				_ = json.NewEncoder(w).Encode(map[string]any{"item_listing": false, "item_file_paths": true})
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		defer srv.Close()
		client := NewClient(Options{BaseURL: srv.URL, APIKey: "k"})
		if _, err := client.GetSystemInfo(context.Background()); err == nil || !strings.Contains(err.Error(), "capabilities") {
			t.Fatalf("expected capability error, got %v", err)
		}
	})

	t.Run("empty 200 body rejected", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()
		client := NewClient(Options{BaseURL: srv.URL, APIKey: "k"})
		if _, err := client.ListMediaItems(context.Background()); err == nil || !strings.Contains(err.Error(), "empty response body") {
			t.Fatalf("expected empty body error, got %v", err)
		}
	})

	t.Run("has_more with stalled or empty cursor rejected", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			cursor string
		}{
			{"empty", ""},
			{"stalled", "c1"},
			{"cycle", "c2"},
		} {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("cursor") != "c1" {
					_ = json.NewEncoder(w).Encode(map[string]any{
						"items": []map[string]any{{"content_id": "m1", "type": "movie", "title": "One"}},
						"page":  map[string]any{"has_more": true, "next_cursor": "c1"},
					})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"items": []map[string]any{{"content_id": "m2", "type": "movie", "title": "Two"}},
					"page":  map[string]any{"has_more": true, "next_cursor": tc.cursor},
				})
			}))
			client := NewClient(Options{BaseURL: srv.URL, APIKey: "k"})
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_, err := client.ListMediaItems(ctx)
			cancel()
			srv.Close()
			if err == nil || !strings.Contains(err.Error(), "incomplete pagination cursor") {
				t.Fatalf("%s: expected pagination cursor error, got %v", tc.name, err)
			}
		}
	})

	for _, status := range []int{http.StatusForbidden, http.StatusInternalServerError} {
		t.Run("files "+http.StatusText(status), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v2/profiles":
					w.WriteHeader(http.StatusForbidden)
				case "/api/v2/admin/catalog/items":
					if r.URL.Query().Get("type") == "series" || r.URL.Query().Get("content_ids") == "s1" {
						_ = json.NewEncoder(w).Encode(map[string]any{
							"items": []map[string]any{{"content_id": "s1", "type": "series", "title": "Show"}},
							"page":  map[string]any{"has_more": false},
						})
						return
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"items": []map[string]any{}, "page": map[string]any{"has_more": false}})
				case "/api/v2/admin/items/s1/files":
					w.WriteHeader(status)
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()
			client := NewClient(Options{BaseURL: srv.URL, APIKey: "k", IncludeSeasons: true})
			var apiErr *jellyfin.APIError
			if _, err := client.ListMediaItems(context.Background()); !errors.As(err, &apiErr) || apiErr.StatusCode != status {
				t.Fatalf("ListMediaItems expected HTTP %d, got %v", status, err)
			}
			if _, err := client.GetItem(context.Background(), "s1-S01"); !errors.As(err, &apiErr) || apiErr.StatusCode != status {
				t.Fatalf("GetItem(season) expected HTTP %d, got %v", status, err)
			}
		})

	}

	t.Run("empty profiles recover after retry interval", func(t *testing.T) {
		calls := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			if calls == 1 {
				io.WriteString(w, `{"items":[]}`)
				return
			}
			io.WriteString(w, `{"items":[{"id":"available"}]}`)
		}))
		defer srv.Close()
		client := NewClient(Options{BaseURL: srv.URL, APIKey: "k"})
		if _, ok := client.resolveProfileID(context.Background()); ok || client.profileRetryAt.IsZero() {
			t.Fatal("expected a temporary pause after an empty profile list")
		}
		client.profileRetryAt = time.Time{}
		if id, ok := client.resolveProfileID(context.Background()); !ok || id != "available" {
			t.Fatal("expected profile discovery to recover")
		}
	})

	t.Run("per-item viewer 403 does not disable subsequent items", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v2/profiles":
				_ = json.NewEncoder(w).Encode(map[string]any{"items": []map[string]any{{"id": "p-1", "is_primary": true}}})
			case "/api/v2/admin/catalog/items":
				if r.URL.Query().Get("type") == "movie" {
					_ = json.NewEncoder(w).Encode(map[string]any{
						"items": []map[string]any{
							{"content_id": "restricted", "type": "movie", "title": "Restricted", "added_at": "2026-01-01T00:00:00Z"},
							{"content_id": "allowed", "type": "movie", "title": "Allowed", "added_at": "2026-02-01T00:00:00Z"},
						},
						"page": map[string]any{"has_more": false},
					})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"items": []map[string]any{}, "page": map[string]any{"has_more": false}})
			case "/api/v2/catalog/items/restricted":
				w.WriteHeader(http.StatusForbidden)
			case "/api/v2/catalog/items/allowed":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"content_id":     "allowed",
					"type":           "movie",
					"original_title": "Allowed Orig",
				})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()
		client := NewClient(Options{BaseURL: srv.URL, APIKey: "k"})
		items, err := client.ListMediaItems(context.Background())
		if err != nil || len(items) != 2 {
			t.Fatalf("expected 2 movies, got (%d, %v)", len(items), err)
		}
		var sawAllowedOrig bool
		for _, it := range items {
			if it.Id == "allowed" && it.OriginalTitle == "Allowed Orig" {
				sawAllowedOrig = true
			}
		}
		if !sawAllowedOrig {
			t.Fatalf("per-item 403 disabled viewer enrichment for subsequent items: %+v", items)
		}
	})

	t.Run("RefreshItem falls back to parent series on 404 synthetic season ID", func(t *testing.T) {
		var paths []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			paths = append(paths, r.URL.Path)
			if r.URL.Path == "/api/v2/admin/items/series-1-S02/refresh-metadata" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if r.URL.Path == "/api/v2/admin/items/series-1/refresh-metadata" {
				w.WriteHeader(http.StatusAccepted)
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		defer srv.Close()
		client := NewClient(Options{BaseURL: srv.URL, APIKey: "k"})
		if err := client.RefreshItem(context.Background(), "series-1-S02"); err != nil {
			t.Fatalf("RefreshItem fallback failed: %v", err)
		}
		if len(paths) != 2 || paths[1] != "/api/v2/admin/items/series-1/refresh-metadata" {
			t.Fatalf("unexpected refresh paths: %v", paths)
		}
	})

	t.Run("GetSeriesAudioLanguage falls back to season episodes without limit param", func(t *testing.T) {
		var sawLimitParam bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v2/profiles":
				_ = json.NewEncoder(w).Encode(map[string]any{"items": []map[string]any{{"id": "p-1", "is_primary": true}}})
			case "/api/v2/catalog/items/series-2":
				_ = json.NewEncoder(w).Encode(map[string]any{"content_id": "series-2", "type": "series"})
			case "/api/v2/catalog/series/series-2/seasons":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"items": []map[string]any{
						{"content_id": "season-2-0", "season_number": 0, "is_specials": true},
						{"content_id": "season-2-1", "season_number": 1, "is_specials": false},
					},
				})
			case "/api/v2/catalog/items/season-2-1/episodes":
				if r.URL.Query().Has("limit") {
					sawLimitParam = true
					w.WriteHeader(http.StatusUnprocessableEntity)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"items": []map[string]any{{"content_id": "ep-2-1"}},
				})
			case "/api/v2/catalog/items/ep-2-1":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"content_id": "ep-2-1",
					"versions":   []map[string]any{{"effective_audio_language": "ja"}},
				})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()
		client := NewClient(Options{BaseURL: srv.URL, APIKey: "k"})
		lang, err := client.GetSeriesAudioLanguage(context.Background(), "series-2")
		if err != nil || lang != "ja" {
			t.Fatalf("GetSeriesAudioLanguage(series-2) = (%q, %v), want (ja, nil)", lang, err)
		}
		if sawLimitParam {
			t.Fatal("episodes endpoint must not receive unsupported limit query parameter")
		}
	})

	t.Run("HTTP 429 retries after Retry-After header", func(t *testing.T) {
		var attempts int
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v2/admin/catalog/capabilities" {
				attempts++
				if attempts <= 2 {
					w.Header().Set("Retry-After", "0")
					w.WriteHeader(http.StatusTooManyRequests)
					_, _ = io.WriteString(w, `{"status":429,"detail":"Too many requests"}`)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"item_listing": true, "item_file_paths": true})
				return
			}
			if r.URL.Path == "/api/v2/system/info" {
				_ = json.NewEncoder(w).Encode(map[string]any{"server_version": "2.0.0"})
				return
			}
			if r.URL.Path == "/api/v2/system/identity" {
				_ = json.NewEncoder(w).Encode(map[string]any{"server_id": "srv-1"})
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		defer srv.Close()
		client := NewClient(Options{BaseURL: srv.URL, APIKey: "k"})
		info, err := client.GetSystemInfo(context.Background())
		if err != nil {
			t.Fatalf("expected 429 retry to succeed, got %v", err)
		}
		if attempts != 3 || info.Version != "2.0.0" {
			t.Fatalf("unexpected attempts=%d info=%+v", attempts, info)
		}
	})

	t.Run("cross-origin redirect rejected", func(t *testing.T) {
		var leaked bool
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "" {
				leaked = true
			}
			w.WriteHeader(http.StatusOK)
		}))
		defer target.Close()
		origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL+"/steal", http.StatusFound)
		}))
		defer origin.Close()
		client := NewClient(Options{BaseURL: origin.URL, APIKey: "secret-silo-key"})
		if _, err := client.GetSystemInfo(context.Background()); err == nil || !strings.Contains(err.Error(), "cross-origin redirect") {
			t.Fatalf("expected cross-origin redirect error, got %v", err)
		}
		if leaked {
			t.Fatal("Authorization header leaked to redirect target")
		}
	})
}
