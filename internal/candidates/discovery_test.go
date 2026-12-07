package candidates

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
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
		_, err := badTMDB.FetchYouTubeVideos(context.Background(), "Movie", "438631")
		if err == nil {
			t.Fatal("expected error")
		}
		if strings.Contains(err.Error(), tmdbSecret) {
			t.Fatalf("TMDB error leaked API key: %v", err)
		}
	})
}
