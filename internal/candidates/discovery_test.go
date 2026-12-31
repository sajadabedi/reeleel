package candidates

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/sajadabedi/reeleel/internal/config"
	"github.com/sajadabedi/reeleel/internal/jellyfin"
)

type fakeProbeRunner struct {
	responses map[string]struct {
		stdout string
		stderr string
		err    error
	}
}

func (f fakeProbeRunner) Run(_ context.Context, _ string, args ...string) ([]byte, []byte, error) {
	target := args[len(args)-1]
	r, ok := f.responses[target]
	if !ok {
		return nil, []byte("not mocked"), errors.New("exit status 1")
	}
	return []byte(r.stdout), []byte(r.stderr), r.err
}

func TestDiscoverDeduplicatesAndUsesTMDBFallback(t *testing.T) {
	const tmdbSecret = "tmdb-secret-key"
	tmdbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/3/movie/438631/videos" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.URL.Query().Get("api_key") != tmdbSecret {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte("bad key " + tmdbSecret))
			return
		}
		_ = json.NewEncoder(w).Encode(tmdbVideosResponse{
			Results: []TMDBVideo{
				{Name: "Official Trailer", Key: "8g18jFHCLXk", Site: "YouTube", Type: "Trailer", Official: true, ISO639_1: "en", Size: 1080},
				{Name: "Featurette", Key: "JJJJJJJJJJJ", Site: "YouTube", Type: "Featurette", Official: true, ISO639_1: "en", Size: 1080},
			},
		})
	}))
	defer tmdbSrv.Close()

	runner := fakeProbeRunner{
		responses: map[string]struct {
			stdout string
			stderr string
			err    error
		}{
			"https://www.youtube.com/watch?v=8g18jFHCLXk": {
				stdout: `{"id":"8g18jFHCLXk","title":"Dune Official Trailer","channel":"Warner Bros. Pictures","duration":184,"language":"en","formats":[{"height":720,"vcodec":"avc1"},{"height":1080,"vcodec":"avc1"}]}`,
			},
			"https://www.youtube.com/watch?v=JJJJJJJJJJJ": {
				stdout: `{"id":"JJJJJJJJJJJ","title":"Dune Featurette","channel":"Warner Bros. Pictures","duration":200,"language":"en","height":1080}`,
			},
		},
	}

	prober := NewProber(runner, "yt-dlp", "", config.NewRedactor(tmdbSecret))
	tmdb := NewTMDBClient(tmdbSecret, tmdbSrv.URL+"/3", nil, config.NewRedactor(tmdbSecret))
	disc := NewDiscoverer(prober, tmdb)

	t.Run("tmdb fallback when RemoteTrailers is empty", func(t *testing.T) {
		item := jellyfin.MediaItem{
			Id:          "jf-1",
			Name:        "Dune",
			Type:        "Movie",
			ProviderIds: map[string]string{"Tmdb": "438631"},
		}
		ranked, err := disc.Discover(context.Background(), item)
		if err != nil {
			t.Fatalf("Discover error: %v", err)
		}
		best, err := SelectBest(ranked)
		if err != nil {
			t.Fatalf("SelectBest error: %v", err)
		}
		if best.VideoID != "8g18jFHCLXk" || !best.TMDBOfficial {
			t.Fatalf("expected official TMDb YouTube trailer, got %+v", best)
		}
		if len(ranked) != 2 || !ranked[1].Rejected {
			t.Fatalf("expected Featurette candidate rejected, got %+v", ranked)
		}
	})

	t.Run("deduplicates duplicate YouTube URL variants from RemoteTrailers", func(t *testing.T) {
		item := jellyfin.MediaItem{
			Id:   "jf-2",
			Name: "Dune",
			Type: "Movie",
			RemoteTrailers: []jellyfin.RemoteTrailer{
				{Name: "Trailer", Url: "https://www.youtube.com/watch?v=8g18jFHCLXk"},
				{Name: "Trailer Mirror", Url: "https://youtu.be/8g18jFHCLXk"},
			},
		}
		ranked, err := disc.Discover(context.Background(), item)
		if err != nil {
			t.Fatalf("Discover error: %v", err)
		}
		if len(ranked) != 1 {
			t.Fatalf("expected deduplicated single candidate, got %d", len(ranked))
		}
	})

	t.Run("tmdb errors redact api key", func(t *testing.T) {
		badTMDB := NewTMDBClient(tmdbSecret, tmdbSrv.URL+"/bad", nil, config.NewRedactor(tmdbSecret))
		_, err := badTMDB.FetchYouTubeVideos(context.Background(), "Movie", "438631", []string{"en"}, true)
		if err == nil {
			t.Fatal("expected error")
		}
		if strings.Contains(err.Error(), tmdbSecret) {
			t.Fatalf("TMDB error leaked API key: %v", err)
		}
	})
}

type stubSeriesLangResolver struct {
	langs map[string]string
}

func (s stubSeriesLangResolver) GetSeriesAudioLanguage(_ context.Context, seriesID string) (string, error) {
	return s.langs[seriesID], nil
}

func TestDiscoverLocalizedAndOriginalLanguages(t *testing.T) {
	var seenQueries []string
	tmdbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenQueries = append(seenQueries, r.URL.Path+"?"+r.URL.RawQuery)
		switch r.URL.Path {
		case "/3/movie/438631":
			_ = json.NewEncoder(w).Encode(TMDBDetails{
				OriginalLanguage: "de",
				OriginalTitle:    "Dune Original",
			})
		case "/3/movie/438631/videos":
			langParam := r.URL.Query().Get("include_video_language")
			if strings.Contains(langParam, "de") {
				var results []TMDBVideo
				// Add 10 English clips before 1 German official trailer to verify pre-probe sorting.
				for i := 0; i < 10; i++ {
					results = append(results, TMDBVideo{
						Name:     fmt.Sprintf("Clip %d", i),
						Key:      fmt.Sprintf("CLIP00000%02d", i),
						Site:     "YouTube",
						Type:     "Clip",
						Official: true,
						ISO639_1: "en",
						Size:     1080,
					})
				}
				results = append(results, TMDBVideo{
					Name:      "Offizieller Deutscher Trailer",
					Key:       "DE_OFFICIAL",
					Site:      "YouTube",
					Type:      "Trailer",
					Official:  true,
					ISO639_1:  "de",
					ISO3166_1: "DE",
					Size:      1080,
				})
				_ = json.NewEncoder(w).Encode(tmdbVideosResponse{Results: results})
				return
			}
			_ = json.NewEncoder(w).Encode(tmdbVideosResponse{})
		case "/3/movie/999999/videos":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("tmdb upstream failure"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer tmdbSrv.Close()

	runner := fakeProbeRunner{
		responses: map[string]struct {
			stdout string
			stderr string
			err    error
		}{
			"https://www.youtube.com/watch?v=8g18jFHCLXk": {
				stdout: `{"id":"8g18jFHCLXk","title":"Dune Official Trailer","channel":"Warner Bros. Pictures","duration":184,"language":"en","height":1080}`,
			},
			"https://www.youtube.com/watch?v=DE_OFFICIAL": {
				stdout: `{"id":"DE_OFFICIAL","title":"Dune Offizieller Deutscher Trailer","channel":"Warner Bros. DE","duration":180,"language":"de","height":1080}`,
			},
			"https://www.youtube.com/watch?v=MULTIAUDIO1": {
				stdout: `{"id":"MULTIAUDIO1","title":"Dune Official Trailer","channel":"Warner Bros. Pictures","duration":180,"formats":[{"height":1080,"vcodec":"avc1","acodec":"none"},{"acodec":"mp4a","language":"en","format_note":"original"},{"acodec":"mp4a","language":"de-DE","format_note":"German"}]}`,
			},
		},
	}

	prober := NewProber(runner, "yt-dlp", "", config.NewRedactor())
	tmdb := NewTMDBClient("test-key", tmdbSrv.URL+"/3", nil, config.NewRedactor("test-key"))

	t.Run("queries localized TMDb even when Jellyfin RemoteTrailers is populated and prioritizes pre-probe", func(t *testing.T) {
		seenQueries = nil
		disc := NewDiscovererWithOptions(DiscovererOptions{
			Prober:           prober,
			TMDB:             tmdb,
			DefaultLanguages: []string{"de", "en"},
		})
		item := jellyfin.MediaItem{
			Id:             "jf-dune",
			Name:           "Dune",
			Type:           "Movie",
			ProviderIds:    map[string]string{"Tmdb": "438631"},
			RemoteTrailers: []jellyfin.RemoteTrailer{{Name: "English Trailer", Url: "https://www.youtube.com/watch?v=8g18jFHCLXk"}},
		}
		res, err := disc.DiscoverWithOptions(context.Background(), item, DiscoverOptions{})
		if err != nil {
			t.Fatalf("DiscoverWithOptions error: %v", err)
		}
		best, err := SelectBest(res.Candidates)
		if err != nil {
			t.Fatalf("SelectBest error: %v", err)
		}
		if best.VideoID != "DE_OFFICIAL" || best.MatchedLanguage != "de" || best.TMDBLanguage != "de-DE" {
			t.Fatalf("expected DE_OFFICIAL (matched=de, tmdb=de-DE), got %+v", best)
		}
		if len(seenQueries) == 0 || !strings.Contains(seenQueries[0], "language=de") || !strings.Contains(seenQueries[0], "include_video_language=de%2Cen%2Cnull") {
			t.Fatalf("expected localized TMDb query params, got %v", seenQueries)
		}
	})

	t.Run("gracefully falls back to Jellyfin RemoteTrailers when TMDb fails", func(t *testing.T) {
		disc := NewDiscovererWithOptions(DiscovererOptions{
			Prober:           prober,
			TMDB:             tmdb,
			DefaultLanguages: []string{"de", "en"},
		})
		item := jellyfin.MediaItem{
			Id:             "jf-fallback",
			Name:           "Dune",
			Type:           "Movie",
			ProviderIds:    map[string]string{"Tmdb": "999999"},
			RemoteTrailers: []jellyfin.RemoteTrailer{{Name: "English Trailer", Url: "https://www.youtube.com/watch?v=8g18jFHCLXk"}},
		}
		res, err := disc.DiscoverWithOptions(context.Background(), item, DiscoverOptions{})
		if err != nil {
			t.Fatalf("expected graceful degradation, got err: %v", err)
		}
		best, err := SelectBest(res.Candidates)
		if err != nil || best.VideoID != "8g18jFHCLXk" {
			t.Fatalf("expected Jellyfin fallback candidate selected, got best=%+v err=%v", best, err)
		}
	})

	t.Run("resolves original language via TMDb details, Jellyfin audio streams, and series resolver", func(t *testing.T) {
		discWithTMDB := NewDiscovererWithOptions(DiscovererOptions{
			Prober:           prober,
			TMDB:             tmdb,
			DefaultLanguages: []string{"original", "en"},
		})
		res, err := discWithTMDB.DiscoverWithOptions(context.Background(), jellyfin.MediaItem{
			Id:          "jf-orig-tmdb",
			Name:        "Dune",
			Type:        "Movie",
			ProviderIds: map[string]string{"Tmdb": "438631"},
		}, DiscoverOptions{})
		if err != nil {
			t.Fatalf("DiscoverWithOptions failed: %v", err)
		}
		if res.OriginalLanguage != "de" || !reflect.DeepEqual(res.ResolvedLanguages, []string{"de", "en"}) {
			t.Fatalf("unexpected resolved languages: orig=%q resolved=%v", res.OriginalLanguage, res.ResolvedLanguages)
		}

		// Without TMDb: Jellyfin MediaStreams for movies, SeriesLanguageResolver for series.
		discNoTMDB := NewDiscovererWithOptions(DiscovererOptions{
			Prober:           prober,
			SeriesLanguage:   stubSeriesLangResolver{langs: map[string]string{"series-1": "ja"}},
			DefaultLanguages: []string{"original", "en"},
		})
		resolvedMovie, origMovie, _ := discNoTMDB.ResolveLanguages(context.Background(), jellyfin.MediaItem{
			Id:   "mv-jf-audio",
			Type: "Movie",
			MediaStreams: []jellyfin.MediaStream{
				{Type: "Audio", Language: "fre", IsDefault: true},
			},
		}, nil)
		if origMovie != "fr" || !reflect.DeepEqual(resolvedMovie, []string{"fr", "en"}) {
			t.Fatalf("movie audio resolution got orig=%q resolved=%v", origMovie, resolvedMovie)
		}

		resolvedSeries, origSeries, _ := discNoTMDB.ResolveLanguages(context.Background(), jellyfin.MediaItem{
			Id:   "series-1",
			Type: "Series",
		}, nil)
		if origSeries != "ja" || !reflect.DeepEqual(resolvedSeries, []string{"ja", "en"}) {
			t.Fatalf("series audio resolution got orig=%q resolved=%v", origSeries, resolvedSeries)
		}
	})

	t.Run("detects YouTube multi-language audio tracks via Prober and satisfies strict mode", func(t *testing.T) {
		strict := true
		disc := NewDiscovererWithOptions(DiscovererOptions{
			Prober: prober,
		})
		item := jellyfin.MediaItem{
			Id:             "jf-multi",
			Name:           "Dune",
			Type:           "Movie",
			RemoteTrailers: []jellyfin.RemoteTrailer{{Url: "https://www.youtube.com/watch?v=MULTIAUDIO1"}},
		}
		res, err := disc.DiscoverWithOptions(context.Background(), item, DiscoverOptions{
			Languages:      []string{"de"},
			StrictLanguage: &strict,
		})
		if err != nil {
			t.Fatalf("DiscoverWithOptions failed: %v", err)
		}
		best, err := SelectBest(res.Candidates)
		if err != nil {
			t.Fatalf("expected multi-audio candidate selected in strict mode, got err=%v candidates=%+v", err, res.Candidates)
		}
		if best.MatchedLanguageSource != LanguageSourceAudioTrack || best.SelectedAudioLanguage != "de-DE" {
			t.Fatalf("unexpected multi-audio match metadata: %+v", best)
		}
	})
}

func TestDiscoverSeasonTrailersAndFallback(t *testing.T) {
	intPtr := func(v int) *int { return &v }
	var seenPaths []string

	tmdbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPaths = append(seenPaths, r.URL.Path)
		switch r.URL.Path {
		case "/3/tv/95396":
			_ = json.NewEncoder(w).Encode(TMDBDetails{
				OriginalLanguage: "en",
				OriginalName:     "Severance",
			})
		case "/3/tv/95396/season/1/videos":
			_ = json.NewEncoder(w).Encode(tmdbVideosResponse{
				Results: []TMDBVideo{
					{Name: "Season 1 Official Trailer", Key: "S1TR0000001", Site: "YouTube", Type: "Trailer", Official: true, ISO639_1: "en", Size: 1080},
				},
			})
		case "/3/tv/95396/season/2/videos":
			// Simulate TMDb returning 404 or empty for season 2 videos so series-level fallback kicks in.
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"status_message":"not found"}`))
		case "/3/tv/95396/videos":
			_ = json.NewEncoder(w).Encode(tmdbVideosResponse{
				Results: []TMDBVideo{
					{Name: "Severance Official Trailer", Key: "GEN00000001", Site: "YouTube", Type: "Trailer", Official: true, ISO639_1: "en", Size: 1080},
					{Name: "Severance — Season 1 Official Trailer", Key: "S1DUP000001", Site: "YouTube", Type: "Trailer", Official: true, ISO639_1: "en", Size: 1080},
					{Name: "Severance — Season 2 Official Trailer", Key: "S2FALLBACK1", Site: "YouTube", Type: "Trailer", Official: true, ISO639_1: "en", Size: 1080},
				},
			})
		case "/3/tv/77777":
			_ = json.NewEncoder(w).Encode(TMDBDetails{
				OriginalLanguage: "ja",
				OriginalName:     "進撃の巨人",
			})
		case "/3/tv/77777/season/2/videos":
			_ = json.NewEncoder(w).Encode(tmdbVideosResponse{
				Results: []TMDBVideo{
					{Name: "進撃の巨人 第2期 公式予告", Key: "JP_S2_00001", Site: "YouTube", Type: "Trailer", Official: true, ISO639_1: "ja", Size: 1080},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer tmdbSrv.Close()

	runner := fakeProbeRunner{
		responses: map[string]struct {
			stdout string
			stderr string
			err    error
		}{
			"https://www.youtube.com/watch?v=S1TR0000001": {
				stdout: `{"id":"S1TR0000001","title":"Severance — Season 1 Official Trailer","channel":"Apple TV","duration":145,"language":"en","height":1080}`,
			},
			"https://www.youtube.com/watch?v=S2FALLBACK1": {
				stdout: `{"id":"S2FALLBACK1","title":"Severance — Season 2 Official Trailer","channel":"Apple TV","duration":150,"language":"en","height":1080}`,
			},
			"https://www.youtube.com/watch?v=JP_S2_00001": {
				stdout: `{"id":"JP_S2_00001","title":"進撃の巨人 第2期 公式予告","channel":"PONY CANYON","duration":130,"language":"ja","height":1080}`,
			},
		},
	}

	prober := NewProber(runner, "yt-dlp", "", config.NewRedactor())
	tmdb := NewTMDBClient("test-key", tmdbSrv.URL+"/3", nil, config.NewRedactor("test-key"))

	t.Run("discovers season trailer via season endpoint ignoring season ProviderIds", func(t *testing.T) {
		seenPaths = nil
		disc := NewDiscovererWithOptions(DiscovererOptions{
			Prober: prober,
			TMDB:   tmdb,
		})

		season1 := jellyfin.MediaItem{
			Id:                "season-sev-1",
			Name:              "Season 1",
			Type:              "Season",
			SeriesId:          "series-sev",
			SeriesName:        "Severance",
			IndexNumber:       intPtr(1),
			SeriesProviderIds: map[string]string{"Tmdb": "95396"},
			// Ensure season's own ProviderIds (if ever present) are never used instead of SeriesProviderIds.
			ProviderIds: map[string]string{"Tmdb": "9999999"},
		}
		res, err := disc.DiscoverWithOptions(context.Background(), season1, DiscoverOptions{})
		if err != nil {
			t.Fatalf("DiscoverWithOptions(season 1) failed: %v", err)
		}
		best, err := SelectBest(res.Candidates)
		if err != nil || best.VideoID != "S1TR0000001" {
			t.Fatalf("expected S1TR0000001, got best=%+v err=%v", best, err)
		}
		if len(seenPaths) != 1 || seenPaths[0] != "/3/tv/95396/season/1/videos" {
			t.Fatalf("expected query to /3/tv/95396/season/1/videos, got %v", seenPaths)
		}
	})

	t.Run("handles TMDb 404 on season videos by falling back to season-filtered series videos", func(t *testing.T) {
		seenPaths = nil
		disc := NewDiscovererWithOptions(DiscovererOptions{
			Prober: prober,
			TMDB:   tmdb,
		})

		season2 := jellyfin.MediaItem{
			Id:                "season-sev-2",
			Name:              "Season 2",
			Type:              "Season",
			SeriesId:          "series-sev",
			SeriesName:        "Severance",
			IndexNumber:       intPtr(2),
			SeriesProviderIds: map[string]string{"Tmdb": "95396"},
		}
		res, err := disc.DiscoverWithOptions(context.Background(), season2, DiscoverOptions{})
		if err != nil {
			t.Fatalf("DiscoverWithOptions(season 2) failed: %v", err)
		}
		if len(res.Candidates) != 1 || res.Candidates[0].VideoID != "S2FALLBACK1" || !res.Candidates[0].Selected {
			t.Fatalf("expected only S2FALLBACK1 after strict filtering, got %+v", res.Candidates)
		}
		if !reflect.DeepEqual(seenPaths, []string{"/3/tv/95396/season/2/videos", "/3/tv/95396/videos"}) {
			t.Fatalf("unexpected TMDb paths queried: %v", seenPaths)
		}
	})

	t.Run("resolves original language for seasons via TMDb and episode fallback", func(t *testing.T) {
		discTMDB := NewDiscovererWithOptions(DiscovererOptions{
			Prober:           prober,
			TMDB:             tmdb,
			DefaultLanguages: []string{"original", "en"},
		})
		res, err := discTMDB.DiscoverWithOptions(context.Background(), jellyfin.MediaItem{
			Id:                "aot-s2",
			Name:              "Season 2",
			Type:              "Season",
			SeriesId:          "aot-series",
			SeriesName:        "Attack on Titan",
			IndexNumber:       intPtr(2),
			SeriesProviderIds: map[string]string{"Tmdb": "77777"},
		}, DiscoverOptions{})
		if err != nil {
			t.Fatalf("DiscoverWithOptions(aot-s2) failed: %v", err)
		}
		if res.OriginalLanguage != "ja" || !reflect.DeepEqual(res.ResolvedLanguages, []string{"ja", "en"}) {
			t.Fatalf("unexpected resolved languages for season: orig=%q resolved=%v", res.OriginalLanguage, res.ResolvedLanguages)
		}

		discNoTMDB := NewDiscovererWithOptions(DiscovererOptions{
			Prober:           prober,
			SeriesLanguage:   stubSeriesLangResolver{langs: map[string]string{"series-ko": "ko"}},
			DefaultLanguages: []string{"original", "en"},
		})
		resolved, origLang, _ := discNoTMDB.ResolveLanguages(context.Background(), jellyfin.MediaItem{
			Id:          "season-ko-1",
			Type:        "Season",
			SeriesId:    "series-ko",
			IndexNumber: intPtr(1),
		}, nil)
		if origLang != "ko" || !reflect.DeepEqual(resolved, []string{"ko", "en"}) {
			t.Fatalf("expected ko fallback from parent series, got orig=%q resolved=%v", origLang, resolved)
		}
	})
}

func TestDiscoverAllModeSelectsAndProbesAllJellyfinCandidates(t *testing.T) {
	tmdbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/3/movie/438631/videos" {
			_ = json.NewEncoder(w).Encode(tmdbVideosResponse{
				Results: []TMDBVideo{
					{Name: "TMDb Only Official Trailer", Key: "TMDBONLY001", Site: "YouTube", Type: "Trailer", Official: true, ISO639_1: "en", Size: 1080},
				},
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer tmdbSrv.Close()

	responses := map[string]struct {
		stdout string
		stderr string
		err    error
	}{
		"https://www.youtube.com/watch?v=TMDBONLY001": {
			stdout: `{"id":"TMDBONLY001","title":"Dune Official Trailer","channel":"Warner Bros. Pictures","duration":180,"language":"en","height":1080}`,
		},
	}
	var remoteTrailers []jellyfin.RemoteTrailer
	for i := 1; i <= 10; i++ {
		id := fmt.Sprintf("JFTRAILER%02d", i)
		url := "https://www.youtube.com/watch?v=" + id
		remoteTrailers = append(remoteTrailers, jellyfin.RemoteTrailer{
			Name: fmt.Sprintf("Trailer %d", i),
			Url:  url,
		})
		responses[url] = struct {
			stdout string
			stderr string
			err    error
		}{
			stdout: fmt.Sprintf(`{"id":%q,"title":"Dune Trailer %d","channel":"Indie","duration":120,"language":"en","height":1080}`, id, i),
		}
	}

	prober := NewProber(fakeProbeRunner{responses: responses}, "yt-dlp", "", config.NewRedactor())
	tmdb := NewTMDBClient("test-key", tmdbSrv.URL+"/3", nil, config.NewRedactor("test-key"))
	disc := NewDiscovererWithOptions(DiscovererOptions{Prober: prober, TMDB: tmdb})

	res, err := disc.DiscoverWithOptions(context.Background(), jellyfin.MediaItem{
		Id:             "jf-all",
		Name:           "Dune",
		Type:           "Movie",
		ProviderIds:    map[string]string{"Tmdb": "438631"},
		RemoteTrailers: remoteTrailers,
	}, DiscoverOptions{TrailerDownloadMode: config.TrailerDownloadModeAll})
	if err != nil {
		t.Fatalf("DiscoverWithOptions failed: %v", err)
	}

	jfSelected := 0
	for _, c := range res.Candidates {
		if hasSource(c.Sources, "jellyfin") {
			if c.ProbeError != "" || !c.Selected {
				t.Fatalf("expected every Jellyfin candidate probed and selected in all mode, got %+v", c)
			}
			jfSelected++
		} else if c.Selected {
			t.Fatalf("did not expect TMDb-only candidate selected when Jellyfin RemoteTrailers present: %+v", c)
		}
	}
	if jfSelected != 10 {
		t.Fatalf("expected 10 selected Jellyfin candidates, got %d", jfSelected)
	}

	t.Run("all mode preserves TMDb fallback selection when all Jellyfin candidates are rejected", func(t *testing.T) {
		discFallback := NewDiscovererWithOptions(DiscovererOptions{
			Prober: NewProber(fakeProbeRunner{
				responses: map[string]struct {
					stdout string
					stderr string
					err    error
				}{
					"https://www.youtube.com/watch?v=BADREACTION": {
						stdout: `{"id":"BADREACTION","title":"Dune Trailer Reaction","channel":"Reactor","duration":180,"language":"en","height":1080}`,
					},
					"https://www.youtube.com/watch?v=TMDBONLY001": {
						stdout: `{"id":"TMDBONLY001","title":"Dune Official Trailer","channel":"Warner Bros. Pictures","duration":180,"language":"en","height":1080}`,
					},
				},
			}, "yt-dlp", "", config.NewRedactor()),
			TMDB: tmdb,
		})
		res, err := discFallback.DiscoverWithOptions(context.Background(), jellyfin.MediaItem{
			Id:             "jf-all-fallback",
			Name:           "Dune",
			Type:           "Movie",
			ProviderIds:    map[string]string{"Tmdb": "438631"},
			RemoteTrailers: []jellyfin.RemoteTrailer{{Name: "Reaction", Url: "https://www.youtube.com/watch?v=BADREACTION"}},
		}, DiscoverOptions{TrailerDownloadMode: config.TrailerDownloadModeAll})
		if err != nil {
			t.Fatal(err)
		}
		best, err := SelectBest(res.Candidates)
		if err != nil || best.VideoID != "TMDBONLY001" {
			t.Fatalf("expected TMDb fallback candidate selected when all Jellyfin candidates rejected, got best=%+v err=%v", best, err)
		}
	})
}

func TestProberJSRuntimesArgsAndWarnings(t *testing.T) {
	var seenArgs [][]string
	runner := funcRunner(func(_ context.Context, _ string, args ...string) ([]byte, []byte, error) {
		seenArgs = append(seenArgs, append([]string(nil), args...))
		return []byte(`{"id":"8g18jFHCLXk","title":"Dune Official Trailer","duration":180}`), nil, nil
	})

	p1 := NewProber(runner, "yt-dlp", "", config.NewRedactor()).WithJSRuntimes([]string{"quickjs"}, false)
	if _, err := p1.Probe(context.Background(), "https://www.youtube.com/watch?v=8g18jFHCLXk"); err != nil {
		t.Fatalf("Probe failed: %v", err)
	}
	p2 := NewProber(runner, "yt-dlp", "", config.NewRedactor()).WithJSRuntimes([]string{"quickjs"}, true)
	if _, err := p2.Probe(context.Background(), "https://www.youtube.com/watch?v=8g18jFHCLXk"); err != nil {
		t.Fatalf("Probe failed: %v", err)
	}

	if len(seenArgs) != 2 {
		t.Fatalf("expected 2 probe invocations, got %d", len(seenArgs))
	}
	joined1 := strings.Join(seenArgs[0], " ")
	if !strings.Contains(joined1, "--js-runtimes quickjs") || strings.Contains(joined1, "--no-warnings") {
		t.Fatalf("unexpected probe args with quickjs: %s", joined1)
	}
	joined2 := strings.Join(seenArgs[1], " ")
	if !strings.Contains(joined2, "--no-js-runtimes") || strings.Contains(joined2, "--js-runtimes") {
		t.Fatalf("unexpected probe args with disabled js runtimes: %s", joined2)
	}
}

type funcRunner func(ctx context.Context, name string, args ...string) ([]byte, []byte, error)

func (f funcRunner) Run(ctx context.Context, name string, args ...string) ([]byte, []byte, error) {
	return f(ctx, name, args...)
}

func TestDiscoverShortCircuitsYouTubeBotBlockAndAllowsNonYouTube(t *testing.T) {
	var probed []string
	runner := funcRunner(func(_ context.Context, _ string, args ...string) ([]byte, []byte, error) {
		target := args[len(args)-1]
		probed = append(probed, target)
		if strings.Contains(target, "PRIV0000001") {
			return nil, []byte("ERROR: [youtube] PRIV0000001: Private video. If the owner of this video has granted you access, please sign in. Use --cookies-from-browser or --cookies for the authentication."), errors.New("exit status 1")
		}
		if strings.Contains(target, "PUBL0000002") {
			return []byte(`{"id":"PUBL0000002","title":"Dune Official Trailer","channel":"Warner Bros. Pictures","duration":165,"language":"en","height":1080}`), nil, nil
		}
		if strings.Contains(target, "youtube.com") {
			return nil, []byte("ERROR: [youtube] " + target + ": Sign in to confirm you’re not a bot. Use --cookies-from-browser or --cookies for the authentication."), errors.New("exit status 1")
		}
		if strings.Contains(target, "vimeo.com") {
			return []byte(`{"id":"1084537","title":"Dune Official Trailer","channel":"Warner Bros. Pictures","duration":165,"language":"en","height":1080}`), nil, nil
		}
		return nil, []byte("unexpected"), errors.New("exit status 1")
	})

	disc := NewDiscovererWithOptions(DiscovererOptions{
		Prober: NewProber(runner, "yt-dlp", "", config.NewRedactor()),
	})

	t.Run("stops probing extra YouTube candidates while still probing Vimeo", func(t *testing.T) {
		probed = nil
		item := jellyfin.MediaItem{
			Id:   "mv-mix",
			Name: "Dune",
			Type: "Movie",
			RemoteTrailers: []jellyfin.RemoteTrailer{
				{Name: "YT 1", Url: "https://www.youtube.com/watch?v=YTAAA000001"},
				{Name: "YT 2", Url: "https://www.youtube.com/watch?v=YTBBB000002"},
				{Name: "YT 3", Url: "https://www.youtube.com/watch?v=YTCCC000003"},
				{Name: "Vimeo", Url: "https://vimeo.com/1084537"},
			},
		}
		res, err := disc.DiscoverWithOptions(context.Background(), item, DiscoverOptions{})
		if err != nil {
			t.Fatalf("DiscoverWithOptions failed: %v", err)
		}
		if !errors.Is(res.YouTubeError, ErrYouTubeBotBlocked) {
			t.Fatalf("expected ErrYouTubeBotBlocked, got %v", res.YouTubeError)
		}
		if len(probed) != 2 || !strings.Contains(probed[0], "YTAAA000001") || !strings.Contains(probed[1], "vimeo.com/1084537") {
			t.Fatalf("expected 1 YT probe + 1 Vimeo probe, got %v", probed)
		}
		best, selErr := SelectBest(res.Candidates)
		if selErr != nil || best.Provider != "vimeo" {
			t.Fatalf("expected Vimeo candidate selected despite YT block, got best=%+v err=%v", best, selErr)
		}
	})

	t.Run("BeforeProbe defers YouTube candidates without calling yt-dlp", func(t *testing.T) {
		probed = nil
		cooldownErr := errors.New("youtube cooldown active")
		item := jellyfin.MediaItem{
			Id:   "mv-bp",
			Name: "Dune",
			Type: "Movie",
			RemoteTrailers: []jellyfin.RemoteTrailer{
				{Name: "YT 1", Url: "https://www.youtube.com/watch?v=YTAAA000001"},
				{Name: "YT 2", Url: "https://www.youtube.com/watch?v=YTBBB000002"},
			},
		}
		res, err := disc.DiscoverWithOptions(context.Background(), item, DiscoverOptions{
			BeforeProbe: func(_ context.Context, _ string) error {
				return cooldownErr
			},
		})
		if err != nil {
			t.Fatalf("DiscoverWithOptions failed: %v", err)
		}
		if len(probed) != 0 {
			t.Fatalf("expected zero yt-dlp probe invocations when BeforeProbe rejects, got %v", probed)
		}
		if !errors.Is(res.YouTubeError, cooldownErr) {
			t.Fatalf("expected YouTubeError=%v, got %v", cooldownErr, res.YouTubeError)
		}
		if _, selErr := SelectBest(res.Candidates); !errors.Is(selErr, ErrNoSuitableCandidate) {
			t.Fatalf("expected ErrNoSuitableCandidate, got %v", selErr)
		}
	})

	t.Run("skips private YouTube video with cookies advice and selects public trailer", func(t *testing.T) {
		probed = nil
		item := jellyfin.MediaItem{
			Id:   "mv-priv",
			Name: "Dune",
			Type: "Movie",
			RemoteTrailers: []jellyfin.RemoteTrailer{
				{Name: "Private Trailer", Url: "https://www.youtube.com/watch?v=PRIV0000001"},
				{Name: "Public Trailer", Url: "https://www.youtube.com/watch?v=PUBL0000002"},
			},
		}
		res, err := disc.DiscoverWithOptions(context.Background(), item, DiscoverOptions{})
		if err != nil {
			t.Fatalf("DiscoverWithOptions failed: %v", err)
		}
		if res.YouTubeError != nil || len(probed) != 2 {
			t.Fatalf("expected nil YouTubeError and 2 probes, got err=%v probed=%v", res.YouTubeError, probed)
		}
		best, selErr := SelectBest(res.Candidates)
		if selErr != nil || best.VideoID != "PUBL0000002" {
			t.Fatalf("expected public trailer PUBL0000002 selected, got best=%+v err=%v", best, selErr)
		}
		if len(res.Candidates) < 2 || !res.Candidates[1].Rejected || !strings.Contains(res.Candidates[1].ProbeError, "Private video") {
			t.Fatalf("expected private candidate rejected with ProbeError, got %+v", res.Candidates)
		}
	})
}
