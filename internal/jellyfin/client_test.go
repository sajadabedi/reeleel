package jellyfin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/sajadabedi/reeleel/internal/config"
)

func TestClientAuthPaginationRefreshAndRedaction(t *testing.T) {
	const apiKey = "super-secret-jf-token"
	var refreshedID string
	var authHeaders []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		authHeaders = append(authHeaders, auth)
		if !strings.HasPrefix(auth, "MediaBrowser ") || !strings.Contains(auth, `Token="`+apiKey+`"`) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte("unauthorized token=" + apiKey))
			return
		}
		if r.Header.Get("X-Emby-Token") != "" || r.URL.Query().Get("api_key") != "" {
			t.Fatalf("unexpected legacy token transport on request %s", r.URL.String())
		}

		switch r.URL.Path {
		case "/System/Info":
			_ = json.NewEncoder(w).Encode(SystemInfo{ServerName: "PiFin", Version: "10.10.3", Id: "srv-1"})
		case "/Items":
			if parentID := r.URL.Query().Get("ParentId"); parentID == "series-jp" {
				if r.URL.Query().Get("IncludeItemTypes") != "Episode" || !strings.Contains(r.URL.Query().Get("Fields"), "MediaStreams") {
					t.Fatalf("unexpected series episode query: %s", r.URL.RawQuery)
				}
				_ = json.NewEncoder(w).Encode(itemsResponse{
					Items: []MediaItem{{
						Id:   "ep-1",
						Type: "Episode",
						MediaSources: []MediaSource{{
							MediaStreams: []MediaStream{
								{Type: "Video"},
								{Type: "Audio", Language: "und", IsDefault: true},
								{Type: "Audio", Language: "jpn", IsDefault: false},
							},
						}},
					}},
					TotalRecordCount: 1,
				})
				return
			}
			if ids := r.URL.Query().Get("Ids"); ids != "" {
				if ids == "missing" {
					_ = json.NewEncoder(w).Encode(itemsResponse{Items: nil, TotalRecordCount: 0})
					return
				}
				fields := r.URL.Query().Get("Fields")
				if !strings.Contains(fields, "OriginalTitle") || !strings.Contains(fields, "MediaStreams") || !strings.Contains(fields, "MediaSources") {
					t.Fatalf("expected OriginalTitle, MediaStreams, MediaSources in GetItem Fields, got %q", fields)
				}
				_ = json.NewEncoder(w).Encode(itemsResponse{
					Items: []MediaItem{{
						Id:            ids,
						Name:          "Sintel",
						OriginalTitle: "Sintel Original",
						Type:          "Movie",
						Path:          "/data/Movies/Sintel (2010)/Sintel (2010).mkv",
						MediaSources: []MediaSource{{
							MediaStreams: []MediaStream{
								{Type: "Audio", Language: "eng", IsDefault: false},
								{Type: "Audio", Language: "jpn", IsDefault: true},
							},
						}},
					}},
					TotalRecordCount: 1,
				})
				return
			}
			start, _ := strconv.Atoi(r.URL.Query().Get("StartIndex"))
			if r.URL.Query().Get("SortBy") != "DateCreated,SortName" || r.URL.Query().Get("SortOrder") != "Descending" {
				t.Fatalf("expected DateCreated descending sort params, got SortBy=%q SortOrder=%q", r.URL.Query().Get("SortBy"), r.URL.Query().Get("SortOrder"))
			}
			if !strings.Contains(r.URL.Query().Get("Fields"), "DateCreated") {
				t.Fatalf("expected DateCreated in Fields, got %q", r.URL.Query().Get("Fields"))
			}
			all := []MediaItem{
				{Id: "1", Name: "Movie One", Type: "Movie", ProductionYear: 2024, DateCreated: "2026-12-06T12:00:00Z", Path: "/data/Movies/Movie One/Movie One.mkv"},
				{Id: "2", Name: "Show Two", Type: "Series", ProductionYear: 2023, DateCreated: "2026-12-05T12:00:00Z", Path: "/data/Shows/Show Two"},
				{Id: "3", Name: "Movie Three", Type: "Movie", ProductionYear: 2022, DateCreated: "2026-12-04T12:00:00Z", Path: "/data/Movies/Movie Three/Movie Three.mkv"},
			}
			end := start + 2
			if end > len(all) {
				end = len(all)
			}
			var slice []MediaItem
			if start < len(all) {
				slice = all[start:end]
			}
			_ = json.NewEncoder(w).Encode(itemsResponse{
				Items:            slice,
				TotalRecordCount: len(all),
				StartIndex:       start,
			})
		case "/Items/1/Refresh":
			if r.Method != http.MethodPost {
				t.Fatalf("expected POST for refresh, got %s", r.Method)
			}
			if r.URL.Query().Get("MetadataRefreshMode") != "FullRefresh" || r.URL.Query().Get("ReplaceAllMetadata") != "false" {
				t.Fatalf("unexpected refresh query params: %s", r.URL.RawQuery)
			}
			refreshedID = "1"
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := NewClient(Options{
		BaseURL:  srv.URL,
		APIKey:   apiKey,
		Version:  "v0.1.0",
		PageSize: 2,
		Redactor: config.NewRedactor(apiKey),
	})

	ctx := context.Background()
	info, err := client.GetSystemInfo(ctx)
	if err != nil {
		t.Fatalf("GetSystemInfo failed: %v", err)
	}
	if info.ServerName != "PiFin" {
		t.Fatalf("unexpected server name %q", info.ServerName)
	}

	items, err := client.ListMediaItems(ctx)
	if err != nil {
		t.Fatalf("ListMediaItems failed: %v", err)
	}
	if len(items) != 3 {
		t.Fatalf("expected 3 paginated items, got %d", len(items))
	}

	item, err := client.GetItem(ctx, "1")
	if err != nil {
		t.Fatalf("GetItem failed: %v", err)
	}
	if item.Name != "Sintel" || item.OriginalTitle != "Sintel Original" {
		t.Fatalf("unexpected item fields: %+v", item)
	}
	if gotLang := item.PrimaryAudioLanguage(); gotLang != "ja" {
		t.Fatalf("PrimaryAudioLanguage() = %q, want ja", gotLang)
	}
	seriesLang, err := client.GetSeriesAudioLanguage(ctx, "series-jp")
	if err != nil {
		t.Fatalf("GetSeriesAudioLanguage failed: %v", err)
	}
	if seriesLang != "ja" {
		t.Fatalf("GetSeriesAudioLanguage = %q, want ja", seriesLang)
	}

	if _, err := client.GetItem(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}

	if err := client.RefreshItem(ctx, "1"); err != nil {
		t.Fatalf("RefreshItem failed: %v", err)
	}
	if refreshedID != "1" {
		t.Fatalf("expected item 1 refresh call")
	}

	// Verify secret redaction when server echoes secret on error.
	badClient := NewClient(Options{
		BaseURL:  srv.URL,
		APIKey:   apiKey,
		Redactor: config.NewRedactor(apiKey),
	})
	badClient.apiKey = "wrong-token"
	// Make server leak apiKey in unauthorized body by using a custom client hitting srv with wrong key.
	_, err = badClient.GetSystemInfo(ctx)
	if err == nil {
		t.Fatal("expected error with invalid key")
	}
	if strings.Contains(err.Error(), apiKey) {
		t.Fatalf("error leaked secret: %v", err)
	}
}

func TestClientIncludeSeasonsAndDisplayName(t *testing.T) {
	var seenTypes []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		incTypes := r.URL.Query().Get("IncludeItemTypes")
		seenTypes = append(seenTypes, incTypes)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"Items": []map[string]any{{
				"Id": "season-1", "Name": "Season 1", "Type": "Season",
				"SeriesId": "series-1", "SeriesName": "Severance", "IndexNumber": 1,
				"Path": "/data/Shows/Severance/Season 01", "LocationType": "FileSystem",
			}},
			"TotalRecordCount": 1,
		})
	}))
	defer srv.Close()

	if _, err := NewClient(Options{BaseURL: srv.URL, APIKey: "k"}).ListMediaItems(context.Background()); err != nil {
		t.Fatal(err)
	}
	items, err := NewClient(Options{BaseURL: srv.URL, APIKey: "k", IncludeSeasons: true}).ListMediaItems(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(seenTypes) != 2 || seenTypes[0] != "Movie,Series" || seenTypes[1] != "Movie,Series,Season" {
		t.Fatalf("unexpected IncludeItemTypes queries: %v", seenTypes)
	}
	s := items[0]
	if s.IndexNumber == nil || *s.IndexNumber != 1 || s.SeriesId != "series-1" || s.LocationType != "FileSystem" {
		t.Fatalf("unexpected season fields: %+v", s)
	}
	if s.DisplayName() != "Severance - Season 1" {
		t.Fatalf("DisplayName() = %q", s.DisplayName())
	}
	if (MediaItem{Type: "Season", SeriesName: "Severance", Name: "Severance: Season 2"}).DisplayName() != "Severance: Season 2" {
		t.Fatal("expected DisplayName to avoid duplicating series name")
	}
	s.ProviderIds = map[string]string{"Tmdb": "999"}
	s.SeriesProviderIds = map[string]string{"Tmdb": "95396"}
	if s.TMDBID() != "95396" {
		t.Fatalf("expected Season TMDBID to prefer SeriesProviderIds, got %q", s.TMDBID())
	}
}

func TestEmbyClientURLNormalizationAndRequests(t *testing.T) {
	urlCases := []struct {
		raw  string
		want string
	}{
		{raw: "http://emby", want: "http://emby/emby"},
		{raw: "https://emby/", want: "https://emby/emby"},
		{raw: "http://emby:8096/Emby/", want: "http://emby:8096/Emby"},
		{raw: "http://emby:8096/myemby", want: "http://emby:8096/myemby/emby"},
		{raw: "http://emby:8096/media/emby/", want: "http://emby:8096/media/emby"},
	}
	for _, tc := range urlCases {
		client := NewClient(Options{BaseURL: tc.raw, APIKey: "k", Emby: true})
		if client.baseURL != tc.want {
			t.Errorf("BaseURL %q normalized to %q, want %q", tc.raw, client.baseURL, tc.want)
		}
	}

	const apiKey = "emby-test-token"
	var seenRefresh bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Emby-Token") != apiKey || r.Header.Get("Authorization") != "" || r.URL.Query().Has("api_key") {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte("unauthorized token=" + apiKey))
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/media/emby/System/Info":
			_, _ = w.Write([]byte(`{"ServerName":"Emby","Version":"4.10.3","Id":"emby-1"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/media/emby/Items" && r.URL.Query().Get("ParentId") == "series-1":
			_ = json.NewEncoder(w).Encode(itemsResponse{
				Items: []MediaItem{{
					Id:   "ep-1",
					Type: "Episode",
					MediaSources: []MediaSource{{
						MediaStreams: []MediaStream{{Type: "Audio", Language: "jpn", IsDefault: true}},
					}},
				}},
				TotalRecordCount: 1,
			})
		case r.Method == http.MethodGet && r.URL.Path == "/media/emby/Items" && r.URL.Query().Get("Ids") == "item-1":
			_ = json.NewEncoder(w).Encode(itemsResponse{
				Items:            []MediaItem{{Id: "item-1", Name: "Dune", Type: "Movie", Path: "/data/Movies/Dune (2021)/Dune (2021).mkv"}},
				TotalRecordCount: 1,
			})
		case r.Method == http.MethodGet && r.URL.Path == "/media/emby/Items":
			_ = json.NewEncoder(w).Encode(itemsResponse{
				Items:            []MediaItem{{Id: "item-1", Name: "Dune", Type: "Movie", Path: "/data/Movies/Dune (2021)/Dune (2021).mkv"}},
				TotalRecordCount: 1,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/media/emby/Items/item-1/Refresh":
			seenRefresh = true
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	ctx := context.Background()
	for _, basePath := range []string{"/media", "/media/emby/"} {
		seenRefresh = false
		client := NewClient(Options{
			BaseURL:  srv.URL + basePath,
			APIKey:   apiKey,
			Emby:     true,
			Redactor: config.NewRedactor(apiKey),
		})
		if _, err := client.GetSystemInfo(ctx); err != nil {
			t.Errorf("base path %q GetSystemInfo: %v", basePath, err)
		}
		if items, err := client.ListMediaItems(ctx); err != nil || len(items) != 1 {
			t.Errorf("base path %q ListMediaItems: items=%d err=%v", basePath, len(items), err)
		}
		if item, err := client.GetItem(ctx, "item-1"); err != nil || item.Name != "Dune" {
			t.Errorf("base path %q GetItem: item=%+v err=%v", basePath, item, err)
		}
		if lang, err := client.GetSeriesAudioLanguage(ctx, "series-1"); err != nil || lang != "ja" {
			t.Errorf("base path %q GetSeriesAudioLanguage: lang=%q err=%v", basePath, lang, err)
		}
		if err := client.RefreshItem(ctx, "item-1"); err != nil || !seenRefresh {
			t.Errorf("base path %q RefreshItem: seen=%v err=%v", basePath, seenRefresh, err)
		}
	}

	badClient := NewClient(Options{
		BaseURL:  srv.URL + "/media",
		APIKey:   "wrong-token",
		Emby:     true,
		Redactor: config.NewRedactor(apiKey),
	})
	_, err := badClient.GetSystemInfo(ctx)
	if err == nil {
		t.Fatal("expected error with invalid Emby token")
	}
	if !strings.HasPrefix(err.Error(), "emby ") || strings.Contains(err.Error(), "jellyfin") {
		t.Fatalf("expected emby error prefix without jellyfin, got %q", err.Error())
	}
	if strings.Contains(err.Error(), apiKey) {
		t.Fatalf("Emby error leaked secret: %q", err.Error())
	}
}
