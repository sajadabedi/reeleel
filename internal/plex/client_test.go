package plex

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
	"github.com/sajadabedi/reeleel/internal/jellyfin"
)

func TestClientAuthSystemInfoAndRedaction(t *testing.T) {
	const token = "super-secret-plex-token"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Has("X-Plex-Token") {
			t.Fatalf("token leaked into query string: %s", r.URL.String())
		}
		if got := r.Header.Get("X-Plex-Token"); got != token {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte("unauthorized token=" + token))
			return
		}
		if r.Header.Get("Accept") != "application/json" {
			t.Fatalf("expected Accept: application/json, got %q", r.Header.Get("Accept"))
		}
		if r.Header.Get("X-Plex-Product") == "" || r.Header.Get("X-Plex-Client-Identifier") == "" || r.Header.Get("X-Plex-Version") == "" {
			t.Fatalf("missing Plex client headers: %v", r.Header)
		}
		if r.URL.Path == "/" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"MediaContainer": map[string]any{
					"friendlyName":      "HomePlex",
					"version":           "1.41.5.9522",
					"machineIdentifier": "plex-machine-1",
				},
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	client := NewClient(Options{
		BaseURL:  srv.URL + "/",
		Token:    token,
		Version:  "v0.9.0",
		Redactor: config.NewRedactor(token),
	})

	info, err := client.GetSystemInfo(context.Background())
	if err != nil {
		t.Fatalf("GetSystemInfo failed: %v", err)
	}
	if info.ServerName != "HomePlex" || info.Version != "1.41.5.9522" || info.Id != "plex-machine-1" {
		t.Fatalf("unexpected SystemInfo: %+v", info)
	}

	badClient := NewClient(Options{
		BaseURL:  srv.URL,
		Token:    "wrong-token",
		Redactor: config.NewRedactor(token),
	})
	_, err = badClient.GetSystemInfo(context.Background())
	if err == nil {
		t.Fatal("expected error with invalid token")
	}
	if !strings.HasPrefix(err.Error(), "plex ") {
		t.Fatalf("expected plex error prefix, got %q", err.Error())
	}
	if strings.Contains(err.Error(), token) {
		t.Fatalf("error leaked Plex token: %q", err.Error())
	}
}

func TestListMediaItemsPaginationGuidsPathsSeasonsAndSort(t *testing.T) {
	const token = "plex-list-token"

	movies := []map[string]any{
		{
			"ratingKey":     "101",
			"title":         "Older Movie",
			"originalTitle": "Viejo Film",
			"type":          "movie",
			"year":          2020,
			"addedAt":       1700000100,
			"Guid": []map[string]string{
				{"id": "imdb://tt1111111"},
				{"id": "tmdb://550"},
			},
			"Media": []map[string]any{{
				"Part": []map[string]any{{
					"file": "/data/Movies/Older Movie (2020)/Older Movie (2020).mkv",
				}},
			}},
		},
		{
			"ratingKey": "102",
			"title":     "Legacy GUID Movie",
			"type":      "movie",
			"year":      2022,
			"addedAt":   1700000300,
			"guid":      "com.plexapp.agents.themoviedb://999?lang=en",
			"Media": []map[string]any{{
				"Part": []map[string]any{{
					"file": "/data/Movies/Legacy (2022)/Legacy.mkv",
				}},
			}},
		},
		{
			"ratingKey": "103",
			"title":     "Alpha Movie",
			"type":      "movie",
			"year":      2024,
			"addedAt":   1700000300,
			"guid":      "com.plexapp.agents.imdb://tt2222222?lang=en",
			"Media": []map[string]any{{
				"Part": []map[string]any{{
					"file": "/data/Movies/Alpha (2024)/Alpha.mkv",
				}},
			}},
		},
	}

	shows := []map[string]any{
		{
			"ratingKey": "201",
			"title":     "Show With Location",
			"type":      "show",
			"year":      2023,
			"addedAt":   1700000500,
			"Guid":      []map[string]string{{"id": "tvdb://12345"}, {"id": "tmdb://95396"}},
		},
		{
			"ratingKey": "202",
			"title":     "Windows Fallback Show",
			"type":      "show",
			"year":      2021,
			"addedAt":   1700000200,
			"guid":      "com.plexapp.agents.thetvdb://77777?lang=en",
		},
		{
			"ratingKey": "203",
			"title":     "Flat Folder Show",
			"type":      "show",
			"year":      2019,
			"addedAt":   1700000050,
		},
	}

	seasons := []map[string]any{
		{
			"ratingKey":       "300",
			"parentRatingKey": "201",
			"parentTitle":     "Show With Location",
			"title":           "Specials",
			"type":            "season",
			"index":           0,
			"addedAt":         1700000400,
		},
		{
			"ratingKey":       "301",
			"parentRatingKey": "201",
			"parentTitle":     "Show With Location",
			"title":           "Season 1",
			"type":            "season",
			"index":           1,
			"addedAt":         1700000450,
		},
		{
			"ratingKey":       "302",
			"parentRatingKey": "201",
			"parentTitle":     "Show With Location",
			"title":           "Season 2 Empty",
			"type":            "season",
			"index":           2,
			"addedAt":         1700000460,
		},
		{
			"ratingKey":       "303",
			"parentRatingKey": "203",
			"parentTitle":     "Flat Folder Show",
			"title":           "Season 1",
			"type":            "season",
			"index":           1,
			"addedAt":         1700000060,
		},
	}

	var requestedSpecialsChildren bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Plex-Token") != token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		paginate := func(items []map[string]any) map[string]any {
			start, _ := strconv.Atoi(r.URL.Query().Get("X-Plex-Container-Start"))
			size, _ := strconv.Atoi(r.URL.Query().Get("X-Plex-Container-Size"))
			if size <= 0 {
				size = len(items)
			}
			end := start + size
			if end > len(items) {
				end = len(items)
			}
			var page []map[string]any
			if start < len(items) {
				page = items[start:end]
			}
			return map[string]any{
				"MediaContainer": map[string]any{
					"size":      len(page),
					"totalSize": len(items),
					"offset":    start,
					"Metadata":  page,
				},
			}
		}

		switch r.URL.Path {
		case "/library/sections":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"MediaContainer": map[string]any{
					"Directory": []map[string]any{
						{"key": "1", "type": "movie", "title": "Movies", "Location": []map[string]string{{"path": "/data/Movies"}}},
						{"key": "2", "type": "show", "title": "TV", "Location": []map[string]string{{"path": "/data/TV"}, {"path": `D:\TV`}}},
						{"key": "3", "type": "artist", "title": "Music"},
					},
				},
			})
		case "/library/sections/1/all":
			if r.URL.Query().Get("includeGuids") != "1" || r.URL.Query().Get("type") != "1" {
				t.Fatalf("unexpected movie section query: %s", r.URL.RawQuery)
			}
			_ = json.NewEncoder(w).Encode(paginate(movies))
		case "/library/sections/2/all":
			if r.URL.Query().Get("includeGuids") != "1" {
				t.Fatalf("expected includeGuids=1 on show query: %s", r.URL.RawQuery)
			}
			switch r.URL.Query().Get("type") {
			case "2":
				_ = json.NewEncoder(w).Encode(paginate(shows))
			case "3":
				_ = json.NewEncoder(w).Encode(paginate(seasons))
			default:
				t.Fatalf("unexpected show section type: %s", r.URL.RawQuery)
			}
		case "/library/metadata/201":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"MediaContainer": map[string]any{
					"Metadata": []map[string]any{{
						"ratingKey":     "201",
						"title":         "Show With Location",
						"originalTitle": "Show Orig",
						"type":          "show",
						"year":          2023,
						"addedAt":       1700000500,
						"Location":      []map[string]string{{"path": "/data/TV/Show With Location"}},
						"Guid":          []map[string]string{{"id": "tvdb://12345"}, {"id": "tmdb://95396"}},
					}},
				},
			})
		case "/library/metadata/202":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"MediaContainer": map[string]any{
					"Metadata": []map[string]any{{
						"ratingKey": "202",
						"title":     "Windows Fallback Show",
						"type":      "show",
						"year":      2021,
						"addedAt":   1700000200,
					}},
				},
			})
		case "/library/metadata/202/allLeaves":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"MediaContainer": map[string]any{
					"Metadata": []map[string]any{{
						"ratingKey": "2021",
						"type":      "episode",
						"Media": []map[string]any{{
							"Part": []map[string]any{{
								"file": `D:\TV\Windows Fallback Show\Season 01\ep1.mkv`,
							}},
						}},
					}},
				},
			})
		case "/library/metadata/203":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"MediaContainer": map[string]any{
					"Metadata": []map[string]any{{
						"ratingKey": "203",
						"title":     "Flat Folder Show",
						"type":      "show",
						"year":      2019,
						"addedAt":   1700000050,
						"Location":  []map[string]string{{"path": "/data/TV/Flat Folder Show"}},
					}},
				},
			})
		case "/library/metadata/300/children":
			requestedSpecialsChildren = true
			w.WriteHeader(http.StatusNotFound)
		case "/library/metadata/301/children":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"MediaContainer": map[string]any{
					"Metadata": []map[string]any{{
						"ratingKey": "3011",
						"type":      "episode",
						"Media": []map[string]any{{
							"Part": []map[string]any{{
								"file": "/data/TV/Show With Location/Season 01/S01E01.mkv",
							}},
						}},
					}},
				},
			})
		case "/library/metadata/302/children":
			_ = json.NewEncoder(w).Encode(map[string]any{"MediaContainer": map[string]any{"Metadata": []map[string]any{}}})
		case "/library/metadata/303/children":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"MediaContainer": map[string]any{
					"Metadata": []map[string]any{{
						"ratingKey": "3031",
						"type":      "episode",
						"Media": []map[string]any{{
							"Part": []map[string]any{{
								"file": "/data/TV/Flat Folder Show/Flat - S01E01.mkv",
							}},
						}},
					}},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// Without IncludeSeasons
	baseClient := NewClient(Options{BaseURL: srv.URL, Token: token, PageSize: 2})
	items, err := baseClient.ListMediaItems(context.Background())
	if err != nil {
		t.Fatalf("ListMediaItems failed: %v", err)
	}
	if len(items) != 6 {
		t.Fatalf("expected 6 items (3 movies + 3 shows, music ignored), got %d: %+v", len(items), items)
	}
	// Verify descending DateCreated, then Name asc tie-break.
	wantOrder := []string{"201", "103", "102", "202", "101", "203"}
	var gotOrder []string
	for _, it := range items {
		gotOrder = append(gotOrder, it.Id)
	}
	for i := range wantOrder {
		if gotOrder[i] != wantOrder[i] {
			t.Fatalf("unexpected sort order: got %v, want %v", gotOrder, wantOrder)
		}
	}

	byID := make(map[string]jellyfin.MediaItem, len(items))
	for _, it := range items {
		byID[it.Id] = it
	}
	if byID["101"].ProviderIds["Tmdb"] != "550" || byID["101"].ProviderIds["Imdb"] != "tt1111111" || byID["101"].OriginalTitle != "Viejo Film" {
		t.Fatalf("unexpected modern movie metadata: %+v", byID["101"])
	}
	if byID["102"].ProviderIds["Tmdb"] != "999" || byID["103"].ProviderIds["Imdb"] != "tt2222222" {
		t.Fatalf("unexpected legacy GUID parsing: 102=%+v 103=%+v", byID["102"].ProviderIds, byID["103"].ProviderIds)
	}
	if byID["201"].Path != "/data/TV/Show With Location" || byID["201"].OriginalTitle != "Show Orig" || byID["201"].ProviderIds["Tvdb"] != "12345" {
		t.Fatalf("unexpected show metadata: %+v", byID["201"])
	}
	if byID["202"].Path != `D:\TV\Windows Fallback Show` || byID["202"].ProviderIds["Tvdb"] != "77777" {
		t.Fatalf("unexpected Windows fallback show path/guid: %+v", byID["202"])
	}

	// With IncludeSeasons
	seasonClient := NewClient(Options{BaseURL: srv.URL, Token: token, PageSize: 2, IncludeSeasons: true})
	allItems, err := seasonClient.ListMediaItems(context.Background())
	if err != nil {
		t.Fatalf("ListMediaItems(IncludeSeasons) failed: %v", err)
	}
	if requestedSpecialsChildren {
		t.Fatal("expected Specials (index 0) to skip extra /children call")
	}
	if len(allItems) != 10 {
		t.Fatalf("expected 10 items with seasons, got %d", len(allItems))
	}
	byID = make(map[string]jellyfin.MediaItem, len(allItems))
	for _, it := range allItems {
		byID[it.Id] = it
	}
	if byID["300"].LocationType != "Virtual" || byID["300"].Path != "" {
		t.Fatalf("expected Specials marked Virtual, got %+v", byID["300"])
	}
	if byID["301"].LocationType != "FileSystem" || byID["301"].Path != "/data/TV/Show With Location/Season 01" || byID["301"].SeriesId != "201" || byID["301"].SeriesName != "Show With Location" {
		t.Fatalf("unexpected Season 1: %+v", byID["301"])
	}
	if byID["302"].LocationType != "Virtual" || byID["302"].Path != "" {
		t.Fatalf("expected empty season marked Virtual, got %+v", byID["302"])
	}
	if byID["303"].LocationType != "Virtual" || byID["303"].Path != "" {
		t.Fatalf("expected flat-folder season marked Virtual, got %+v", byID["303"])
	}
}

func TestGetItemAudioStreamsSeriesLanguageAndRefresh(t *testing.T) {
	const token = "plex-item-token"
	var refreshedID string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Plex-Token") != token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/library/metadata/1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"MediaContainer": map[string]any{
					"Metadata": []map[string]any{{
						"ratingKey":     "1",
						"title":         "Parasite",
						"originalTitle": "Gisaengchung",
						"type":          "movie",
						"year":          2019,
						"addedAt":       1700000000,
						"Guid":          []map[string]string{{"id": "tmdb://496243"}},
						"Media": []map[string]any{{
							"Part": []map[string]any{{
								"file": "/data/Movies/Parasite (2019)/Parasite.mkv",
								"Stream": []map[string]any{
									{"streamType": 1, "languageCode": "eng", "default": true},
									{"streamType": 2, "languageCode": "eng", "default": 0},
									{"streamType": 2, "languageCode": "kor", "default": 1},
								},
							}},
						}},
					}},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/library/metadata/2":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"MediaContainer": map[string]any{
					"Metadata": []map[string]any{{
						"ratingKey": "2",
						"title":     "BoolStream",
						"type":      "movie",
						"Media": []map[string]any{{
							"Part": []map[string]any{{
								"file": "/data/Movies/Bool/Bool.mkv",
								"Stream": []map[string]any{
									{"streamType": 2, "languageTag": "fr-FR", "selected": true},
								},
							}},
						}},
					}},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/library/metadata/missing":
			w.WriteHeader(http.StatusNotFound)
		case r.Method == http.MethodGet && r.URL.Path == "/library/metadata/show-inline/allLeaves":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"MediaContainer": map[string]any{
					"Metadata": []map[string]any{{
						"ratingKey": "ep-1",
						"type":      "episode",
						"Media": []map[string]any{{
							"Part": []map[string]any{{
								"Stream": []map[string]any{
									{"streamType": 2, "languageCode": "jpn", "default": "1"},
								},
							}},
						}},
					}},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/library/metadata/show-fallback/allLeaves":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"MediaContainer": map[string]any{
					"Metadata": []map[string]any{{
						"ratingKey": "ep-full",
						"type":      "episode",
					}},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/library/metadata/ep-full":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"MediaContainer": map[string]any{
					"Metadata": []map[string]any{{
						"ratingKey": "ep-full",
						"type":      "episode",
						"Media": []map[string]any{{
							"Part": []map[string]any{{
								"Stream": []map[string]any{
									{"streamType": 2, "languageCode": "deu", "default": true},
								},
							}},
						}},
					}},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/library/metadata/season-1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"MediaContainer": map[string]any{
					"Metadata": []map[string]any{{
						"ratingKey":       "season-1",
						"parentRatingKey": "show-1",
						"parentTitle":     "Dark",
						"title":           "Season 1",
						"type":            "season",
						"index":           1,
					}},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/library/metadata/season-1/children":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"MediaContainer": map[string]any{
					"Metadata": []map[string]any{{
						"ratingKey": "dark-ep-1",
						"type":      "episode",
						"Media": []map[string]any{{
							"Part": []map[string]any{{"file": "/data/TV/Dark/Season 01/Dark S01E01.mkv"}},
						}},
					}},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/library/metadata/show-1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"MediaContainer": map[string]any{
					"Metadata": []map[string]any{{
						"ratingKey": "show-1",
						"title":     "Dark",
						"type":      "show",
						"Location":  []map[string]string{{"path": "/data/TV/Dark"}},
					}},
				},
			})
		case r.Method == http.MethodPut && r.URL.Path == "/library/metadata/1/refresh":
			refreshedID = "1"
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := NewClient(Options{BaseURL: srv.URL, Token: token})
	ctx := context.Background()

	item1, err := client.GetItem(ctx, "1")
	if err != nil {
		t.Fatalf("GetItem(1) failed: %v", err)
	}
	if got := item1.PrimaryAudioLanguage(); got != "ko" {
		t.Fatalf("PrimaryAudioLanguage(1) = %q, want ko", got)
	}
	item2, err := client.GetItem(ctx, "2")
	if err != nil {
		t.Fatalf("GetItem(2) failed: %v", err)
	}
	if got := item2.PrimaryAudioLanguage(); got != "fr-FR" {
		t.Fatalf("PrimaryAudioLanguage(2) = %q, want fr-FR", got)
	}
	season1, err := client.GetItem(ctx, "season-1")
	if err != nil {
		t.Fatalf("GetItem(season-1) failed: %v", err)
	}
	if season1.Type != "Season" || season1.Path != "/data/TV/Dark/Season 01" || season1.LocationType != "FileSystem" {
		t.Fatalf("unexpected GetItem(season-1): %+v", season1)
	}
	if _, err := client.GetItem(ctx, "missing"); !errors.Is(err, jellyfin.ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}

	if lang, err := client.GetSeriesAudioLanguage(ctx, "show-inline"); err != nil || lang != "ja" {
		t.Fatalf("GetSeriesAudioLanguage(show-inline) = (%q, %v), want (ja, nil)", lang, err)
	}
	if lang, err := client.GetSeriesAudioLanguage(ctx, "show-fallback"); err != nil || lang != "de" {
		t.Fatalf("GetSeriesAudioLanguage(show-fallback) = (%q, %v), want (de, nil)", lang, err)
	}

	if err := client.RefreshItem(ctx, "1"); err != nil {
		t.Fatalf("RefreshItem failed: %v", err)
	}
	if refreshedID != "1" {
		t.Fatalf("expected refresh call for item 1, got %q", refreshedID)
	}
}

func TestHelpers(t *testing.T) {
	guids := parseGuids([]plexGUID{{ID: "imdb://tt1234567"}, {ID: "tmdb://42?lang=en"}}, "com.plexapp.agents.thetvdb://999?lang=en")
	if guids["Imdb"] != "tt1234567" || guids["Tmdb"] != "42" || guids["Tvdb"] != "999" {
		t.Fatalf("unexpected parseGuids result: %+v", guids)
	}
}

func TestRejectsCrossOriginRedirect(t *testing.T) {
	var leaked bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Plex-Token") != "" {
			leaked = true
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()

	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/steal", http.StatusFound)
	}))
	defer origin.Close()

	client := NewClient(Options{BaseURL: origin.URL, Token: "secret-plex-token"})
	if _, err := client.GetSystemInfo(context.Background()); err == nil || !strings.Contains(err.Error(), "cross-origin redirect") {
		t.Fatalf("expected cross-origin redirect error, got %v", err)
	}
	if leaked {
		t.Fatal("X-Plex-Token leaked to redirect target")
	}
}

func TestInvalidResponsesAndPaginationGuards(t *testing.T) {
	t.Run("empty 200 body rejected", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()
		client := NewClient(Options{BaseURL: srv.URL, Token: "tok"})
		if _, err := client.ListMediaItems(context.Background()); err == nil || !strings.Contains(err.Error(), "empty response body") {
			t.Fatalf("expected empty response body error, got %v", err)
		}
	})

	t.Run("missing MediaContainer rejected", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{}`))
		}))
		defer srv.Close()
		client := NewClient(Options{BaseURL: srv.URL, Token: "tok"})
		if _, err := client.ListMediaItems(context.Background()); err == nil || !strings.Contains(err.Error(), "missing MediaContainer") {
			t.Fatalf("expected missing MediaContainer error, got %v", err)
		}
	})

	t.Run("repeated page rejected", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/library/sections" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"MediaContainer": map[string]any{
						"Directory": []map[string]any{{"key": "1", "type": "movie"}},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"MediaContainer": map[string]any{
					"Metadata": []map[string]any{{"ratingKey": "1", "title": "Loop", "type": "movie"}},
				},
			})
		}))
		defer srv.Close()
		client := NewClient(Options{BaseURL: srv.URL, Token: "tok", PageSize: 1})
		if _, err := client.ListMediaItems(context.Background()); err == nil || !strings.Contains(err.Error(), "repeated page") {
			t.Fatalf("expected repeated page error, got %v", err)
		}
	})

	t.Run("premature empty page rejected", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/library/sections" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"MediaContainer": map[string]any{
						"Directory": []map[string]any{{"key": "1", "type": "movie"}},
					},
				})
				return
			}
			if r.URL.Query().Get("X-Plex-Container-Start") == "0" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"MediaContainer": map[string]any{
						"totalSize": 2,
						"Metadata":  []map[string]any{{"ratingKey": "1", "title": "One", "type": "movie"}},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"MediaContainer": map[string]any{
					"totalSize": 2,
					"Metadata":  []map[string]any{},
				},
			})
		}))
		defer srv.Close()
		client := NewClient(Options{BaseURL: srv.URL, Token: "tok", PageSize: 1})
		if _, err := client.ListMediaItems(context.Background()); err == nil || !strings.Contains(err.Error(), "empty page") {
			t.Fatalf("expected premature empty page error, got %v", err)
		}
	})

	t.Run("legitimately empty library succeeds", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/library/sections" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"MediaContainer": map[string]any{
						"Directory": []map[string]any{{"key": "1", "type": "movie"}},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"MediaContainer": map[string]any{
					"totalSize": 0,
					"Metadata":  []map[string]any{},
				},
			})
		}))
		defer srv.Close()
		client := NewClient(Options{BaseURL: srv.URL, Token: "tok"})
		items, err := client.ListMediaItems(context.Background())
		if err != nil || len(items) != 0 {
			t.Fatalf("expected empty list with nil error, got (%d, %v)", len(items), err)
		}
	})

	t.Run("season children 500 error propagates", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/library/metadata/season-err":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"MediaContainer": map[string]any{
						"Metadata": []map[string]any{{
							"ratingKey":       "season-err",
							"parentRatingKey": "show-1",
							"title":           "Season 1",
							"type":            "season",
							"index":           1,
						}},
					},
				})
			case "/library/metadata/show-1":
				_, _ = w.Write([]byte(`{"MediaContainer":{"Metadata":[{"ratingKey":"show-1","Location":[{"path":"/TV/Show"}]}]}}`))
			case "/library/metadata/season-err/children":
				w.WriteHeader(http.StatusInternalServerError)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()
		client := NewClient(Options{BaseURL: srv.URL, Token: "tok"})
		if _, err := client.GetItem(context.Background(), "season-err"); err == nil || !strings.Contains(err.Error(), "HTTP 500") {
			t.Fatalf("expected HTTP 500 propagation from season /children, got %v", err)
		}
	})
}

func TestSeasonWithoutKnownParentDirectoryStaysVirtual(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/library/metadata/season":
			_, _ = w.Write([]byte(`{"MediaContainer":{"Metadata":[{"ratingKey":"season","parentRatingKey":"missing","type":"season","index":1}]}}`))
		case "/library/metadata/season/children":
			_, _ = w.Write([]byte(`{"MediaContainer":{"Metadata":[{"Media":[{"Part":[{"file":"/TV/Show/Episode.mkv"}]}]}]}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	item, err := NewClient(Options{BaseURL: srv.URL, Token: "tok"}).GetItem(context.Background(), "season")
	if err != nil || item.LocationType != "Virtual" || item.Path != "" {
		t.Fatalf("expected virtual season, got %+v, %v", item, err)
	}
}

func TestClientStripsTrailingWebSuffix(t *testing.T) {
	cases := []struct {
		name     string
		suffix   string
		wantPath string
	}{
		{name: "plain root", suffix: "", wantPath: "/"},
		{name: "web", suffix: "/web", wantPath: "/"},
		{name: "web trailing slash", suffix: "/web/", wantPath: "/"},
		{name: "web index html", suffix: "/web/index.html", wantPath: "/"},
		{name: "uppercase web index with fragment", suffix: "/WEB/index.html#!/media/1", wantPath: "/"},
		{name: "subpath with web", suffix: "/plex/web", wantPath: "/plex/"},
		{name: "non-matching suffix preserved", suffix: "/myweb", wantPath: "/myweb/"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotPath string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotPath = r.URL.Path
				_ = json.NewEncoder(w).Encode(map[string]any{
					"MediaContainer": map[string]any{
						"friendlyName":      "HomePlex",
						"version":           "1.43.6",
						"machineIdentifier": "plex-id",
					},
				})
			}))
			defer srv.Close()

			client := NewClient(Options{BaseURL: srv.URL + tc.suffix, Token: "tok"})
			if _, err := client.GetSystemInfo(context.Background()); err != nil {
				t.Fatalf("GetSystemInfo(%q) failed: %v", tc.suffix, err)
			}
			if gotPath != tc.wantPath {
				t.Fatalf("suffix %q: got request path %q, want %q", tc.suffix, gotPath, tc.wantPath)
			}
		})
	}
}
