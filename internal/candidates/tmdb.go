package candidates

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/sajadabedi/reeleel/internal/config"
	"github.com/sajadabedi/reeleel/internal/language"
)

type tmdbHTTPError struct {
	StatusCode int
	Message    string
}

func (e *tmdbHTTPError) Error() string {
	return fmt.Sprintf("tmdb API returned HTTP %d: %s", e.StatusCode, e.Message)
}

// TMDBVideo represents a video result returned by the TMDb videos API.
type TMDBVideo struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Key       string `json:"key"`
	Site      string `json:"site"`
	Type      string `json:"type"`
	Official  bool   `json:"official"`
	ISO639_1  string `json:"iso_639_1"`
	ISO3166_1 string `json:"iso_3166_1"`
	Size      int    `json:"size"`
}

// TMDBDetails captures core language and title metadata for a movie or series in TMDb.
type TMDBDetails struct {
	OriginalLanguage string `json:"original_language"`
	OriginalTitle    string `json:"original_title"`
	OriginalName     string `json:"original_name"`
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

// FetchDetails retrieves core details (such as original_language) for a Movie or Series.
func (c *TMDBClient) FetchDetails(ctx context.Context, itemType, tmdbID string) (TMDBDetails, error) {
	if c == nil || c.apiKey == "" {
		return TMDBDetails{}, nil
	}
	tmdbID = strings.TrimSpace(tmdbID)
	if tmdbID == "" {
		return TMDBDetails{}, nil
	}

	path := fmt.Sprintf("/%s/%s", tmdbMediaKind(itemType), url.PathEscape(tmdbID))
	var details TMDBDetails
	if err := c.doGet(ctx, path, nil, &details); err != nil {
		return TMDBDetails{}, err
	}
	details.OriginalLanguage = language.NormalizeTag(details.OriginalLanguage)
	return details, nil
}

// FetchYouTubeVideos queries TMDb for a Movie or Series and returns YouTube video candidates
// matching the requested languages (plus English/untagged fallbacks when includeFallback is true).
func (c *TMDBClient) FetchYouTubeVideos(ctx context.Context, itemType, tmdbID string, languages []string, includeFallback bool) ([]TMDBVideo, error) {
	tmdbID = strings.TrimSpace(tmdbID)
	if tmdbID == "" {
		return nil, nil
	}

	path := fmt.Sprintf("/%s/%s/videos", tmdbMediaKind(itemType), url.PathEscape(tmdbID))
	return c.fetchYouTubeVideosAtPath(ctx, path, languages, includeFallback)
}

// FetchSeasonYouTubeVideos queries TMDb for a specific TV season's YouTube videos,
// treating HTTP 404 (no season-level videos on TMDb) as an empty slice.
func (c *TMDBClient) FetchSeasonYouTubeVideos(ctx context.Context, seriesTMDBID string, seasonNumber int, languages []string, includeFallback bool) ([]TMDBVideo, error) {
	seriesTMDBID = strings.TrimSpace(seriesTMDBID)
	if seriesTMDBID == "" || seasonNumber < 0 {
		return nil, nil
	}

	path := fmt.Sprintf("/tv/%s/season/%d/videos", url.PathEscape(seriesTMDBID), seasonNumber)
	videos, err := c.fetchYouTubeVideosAtPath(ctx, path, languages, includeFallback)
	if err != nil {
		var httpErr *tmdbHTTPError
		if errors.As(err, &httpErr) && httpErr.StatusCode == http.StatusNotFound {
			return nil, nil
		}
		return nil, err
	}
	return videos, nil
}

func (c *TMDBClient) fetchYouTubeVideosAtPath(ctx context.Context, path string, languages []string, includeFallback bool) ([]TMDBVideo, error) {
	if c == nil || c.apiKey == "" {
		return nil, nil
	}
	q := url.Values{}
	primaryParam := ""
	includeSet := make(map[string]struct{})
	var includeList []string
	addInclude := func(code string) {
		if code == "" {
			return
		}
		if _, ok := includeSet[code]; ok {
			return
		}
		includeSet[code] = struct{}{}
		includeList = append(includeList, code)
	}

	for _, rawLang := range languages {
		bcp := language.NormalizeTag(rawLang)
		if bcp == "" {
			continue
		}
		if primaryParam == "" {
			primaryParam = bcp
		}
		addInclude(language.Primary(bcp))
	}
	if primaryParam != "" {
		q.Set("language", primaryParam)
	}
	if len(includeList) > 0 {
		if includeFallback {
			addInclude("en")
		}
		addInclude("null")
		q.Set("include_video_language", strings.Join(includeList, ","))
	} else if includeFallback {
		q.Set("include_video_language", "en,null")
	}

	var parsed tmdbVideosResponse
	if err := c.doGet(ctx, path, q, &parsed); err != nil {
		return nil, err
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

func (c *TMDBClient) doGet(ctx context.Context, path string, query url.Values, out any) error {
	if query == nil {
		query = url.Values{}
	}
	useBearer := strings.Count(c.apiKey, ".") >= 2
	if !useBearer {
		query.Set("api_key", c.apiKey)
	}

	endpoint := c.baseURL + path
	if encoded := query.Encode(); encoded != "" {
		endpoint += "?" + encoded
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return fmt.Errorf("build tmdb request: %s", c.redactor.Error(err))
	}
	req.Header.Set("Accept", "application/json")
	if useBearer {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("tmdb request: %s", c.redactor.Error(err))
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return fmt.Errorf("read tmdb response: %s", c.redactor.Error(err))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &tmdbHTTPError{
			StatusCode: resp.StatusCode,
			Message:    strings.TrimSpace(c.redactor.String(string(body))),
		}
	}

	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("decode tmdb response: %s", c.redactor.Error(err))
	}
	return nil
}

func tmdbMediaKind(itemType string) string {
	t := strings.ToLower(strings.TrimSpace(itemType))
	if t == "series" || t == "season" {
		return "tv"
	}
	return "movie"
}
