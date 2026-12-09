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
