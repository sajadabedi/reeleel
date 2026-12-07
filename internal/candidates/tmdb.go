package candidates

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/sajadabedi/reeleel/internal/config"
)

// TMDBVideo represents a video result returned by the TMDb videos API.
type TMDBVideo struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Key      string `json:"key"`
	Site     string `json:"site"`
	Type     string `json:"type"`
	Official bool   `json:"official"`
	ISO639_1 string `json:"iso_639_1"`
	Size     int    `json:"size"`
}

type tmdbVideosResponse struct {
	Results []TMDBVideo `json:"results"`
}

// TMDBClient fetches fallback trailer candidates from The Movie Database API.
type TMDBClient struct {
	baseURL    string
	apiKey     string
	httpClient *http.Client
	redactor   *config.Redactor
}

// NewTMDBClient creates a TMDb API client. Returns nil if apiKey is empty.
func NewTMDBClient(apiKey string, baseURL string, httpClient *http.Client, redactor *config.Redactor) *TMDBClient {
	apiKey = strings.TrimSpace(apiKey)
	if apiKey == "" {
		return nil
	}
	if strings.TrimSpace(baseURL) == "" {
		baseURL = "https://api.themoviedb.org/3"
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 15 * time.Second}
	}
	if redactor == nil {
		redactor = config.NewRedactor(apiKey)
	}
	return &TMDBClient{
		baseURL:    strings.TrimRight(baseURL, "/"),
		apiKey:     apiKey,
		httpClient: httpClient,
		redactor:   redactor,
	}
}

// FetchYouTubeVideos queries TMDb for a Movie or Series and returns YouTube video candidates.
func (c *TMDBClient) FetchYouTubeVideos(ctx context.Context, itemType, tmdbID string) ([]TMDBVideo, error) {
	if c == nil || c.apiKey == "" {
		return nil, nil
	}
	tmdbID = strings.TrimSpace(tmdbID)
	if tmdbID == "" {
		return nil, nil
	}

	mediaKind := "movie"
	if strings.EqualFold(strings.TrimSpace(itemType), "Series") {
		mediaKind = "tv"
	}

	endpoint := fmt.Sprintf("%s/%s/%s/videos", c.baseURL, mediaKind, url.PathEscape(tmdbID))
	useBearer := strings.Count(c.apiKey, ".") >= 2
	if !useBearer {
		endpoint += "?api_key=" + url.QueryEscape(c.apiKey)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("build tmdb request: %s", c.redactor.Error(err))
	}
	req.Header.Set("Accept", "application/json")
	if useBearer {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("tmdb request: %s", c.redactor.Error(err))
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, fmt.Errorf("read tmdb response: %s", c.redactor.Error(err))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("tmdb API returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(c.redactor.String(string(body))))
	}

	var parsed tmdbVideosResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("decode tmdb response: %s", c.redactor.Error(err))
	}

	out := make([]TMDBVideo, 0, len(parsed.Results))
	for _, v := range parsed.Results {
		if !strings.EqualFold(strings.TrimSpace(v.Site), "YouTube") {
			continue
		}
		if _, ok := ExtractYouTubeID(v.Key); !ok {
			continue
		}
		out = append(out, v)
	}
	return out, nil
}
