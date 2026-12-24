package jellyfin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sajadabedi/reeleel/internal/config"
	"github.com/sajadabedi/reeleel/internal/language"
)

const defaultPageSize = 200

// ErrNotFound indicates a requested media server item does not exist.
var ErrNotFound = errors.New("media server item not found")

// APIError represents a non-2xx HTTP response from the media server.
type APIError struct {
	Server     string
	StatusCode int
	Method     string
	Path       string
	Body       string
}

func (e *APIError) Error() string {
	server := e.Server
	if server == "" {
		server = "jellyfin"
	}
	if e.Body != "" {
		return fmt.Sprintf("%s %s %s returned HTTP %d: %s", server, e.Method, e.Path, e.StatusCode, e.Body)
	}
	return fmt.Sprintf("%s %s %s returned HTTP %d", server, e.Method, e.Path, e.StatusCode)
}

// SystemInfo contains core metadata from Jellyfin /System/Info.
type SystemInfo struct {
	ServerName string `json:"ServerName"`
	Version    string `json:"Version"`
	Id         string `json:"Id"`
}

// RemoteTrailer models an entry in Jellyfin's RemoteTrailers array.
type RemoteTrailer struct {
	Name string `json:"Name"`
	Url  string `json:"Url"`
}

// MediaStream models a video, audio, or subtitle stream returned by Jellyfin.
type MediaStream struct {
	Type      string `json:"Type,omitempty"`
	Language  string `json:"Language,omitempty"`
	IsDefault bool   `json:"IsDefault,omitempty"`
	IsForced  bool   `json:"IsForced,omitempty"`
}

// MediaSource models a physical or virtual media source containing streams.
type MediaSource struct {
	MediaStreams []MediaStream `json:"MediaStreams,omitempty"`
}

// MediaItem models a Movie, Series, or Season returned by Jellyfin /Items.
type MediaItem struct {
	Id                string            `json:"Id"`
	Name              string            `json:"Name"`
	OriginalTitle     string            `json:"OriginalTitle,omitempty"`
	Type              string            `json:"Type"`
	ProductionYear    int               `json:"ProductionYear"`
	DateCreated       string            `json:"DateCreated,omitempty"`
	Path              string            `json:"Path"`
	SeriesId          string            `json:"SeriesId,omitempty"`
	SeriesName        string            `json:"SeriesName,omitempty"`
	IndexNumber       *int              `json:"IndexNumber,omitempty"`
	LocationType      string            `json:"LocationType,omitempty"`
	ProviderIds       map[string]string `json:"ProviderIds"`
	SeriesProviderIds map[string]string `json:"-"`
	RemoteTrailers    []RemoteTrailer   `json:"RemoteTrailers"`
	MediaStreams      []MediaStream     `json:"MediaStreams,omitempty"`
	MediaSources      []MediaSource     `json:"MediaSources,omitempty"`
}

// DisplayName returns a human-readable title, qualifying seasons with their parent series name when available.
func (m MediaItem) DisplayName() string {
	series := strings.TrimSpace(m.SeriesName)
	if !strings.EqualFold(strings.TrimSpace(m.Type), "Season") || series == "" {
		return m.Name
	}
	name := strings.TrimSpace(m.Name)
	if name == "" {
		return series
	}
	if strings.Contains(strings.ToLower(name), strings.ToLower(series)) {
		return name
	}
	return series + " - " + name
}

// ApplyParentSeries fills missing parent series metadata on a Season item.
func (m *MediaItem) ApplyParentSeries(name, originalTitle string, providerIDs map[string]string) {
	if len(m.SeriesProviderIds) == 0 && len(providerIDs) > 0 {
		m.SeriesProviderIds = providerIDs
	}
	if strings.TrimSpace(m.SeriesName) == "" {
		m.SeriesName = name
	}
	if strings.TrimSpace(m.OriginalTitle) == "" {
		m.OriginalTitle = originalTitle
	}
}

// TMDBID returns the item's effective TMDb ID (using SeriesProviderIds for Seasons).
func (m MediaItem) TMDBID() string {
	providers := m.ProviderIds
	if strings.EqualFold(strings.TrimSpace(m.Type), "Season") {
		providers = m.SeriesProviderIds
	}
	for k, v := range providers {
		if trimmed := strings.TrimSpace(v); trimmed != "" && strings.EqualFold(strings.TrimSpace(k), "tmdb") {
			return trimmed
		}
	}
	return ""
}

// PrimaryAudioLanguage returns the normalized BCP-47 language of the default (or first known) audio stream.
func (m MediaItem) PrimaryAudioLanguage() string {
	firstValid := ""
	checkStreams := func(streams []MediaStream) string {
		for _, s := range streams {
			if !strings.EqualFold(strings.TrimSpace(s.Type), "Audio") {
				continue
			}
			norm := language.NormalizeTag(s.Language)
			if norm == "" {
				continue
			}
			if s.IsDefault {
				return norm
			}
			if firstValid == "" {
				firstValid = norm
			}
		}
		return ""
	}
	if def := checkStreams(m.MediaStreams); def != "" {
		return def
	}
	for _, src := range m.MediaSources {
		if def := checkStreams(src.MediaStreams); def != "" {
			return def
		}
	}
	return firstValid
}

// NormalizeTimestamp converts a Jellyfin ISO-8601 timestamp into canonical UTC RFC3339Nano
// so lexicographical sorting in SQLite preserves chronological order across sub-second formats.
func NormalizeTimestamp(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, raw); err == nil {
			return t.UTC().Format("2006-01-02T15:04:05.000000000Z")
		}
	}
	return raw
}

// SortMediaItems orders media items newest DateCreated first, then Name ascending (case-insensitive), then Id ascending.
func SortMediaItems(items []MediaItem) {
	sort.SliceStable(items, func(i, j int) bool {
		di := NormalizeTimestamp(items[i].DateCreated)
		dj := NormalizeTimestamp(items[j].DateCreated)
		if di != dj {
			return di > dj
		}
		ni := strings.ToLower(items[i].Name)
		nj := strings.ToLower(items[j].Name)
		if ni != nj {
			return ni < nj
		}
		return items[i].Id < items[j].Id
	})
}

type itemsResponse struct {
	Items            []MediaItem `json:"Items"`
	TotalRecordCount int         `json:"TotalRecordCount"`
	StartIndex       int         `json:"StartIndex"`
}

// Client interacts with the Jellyfin HTTP API using MediaBrowser header auth.
type Client struct {
	emby           bool
	baseURL        string
	apiKey         string
	clientName     string
	deviceName     string
	deviceID       string
	version        string
	httpClient     *http.Client
	redactor       *config.Redactor
	pageSize       int
	includeSeasons bool
}

// Options configures the media server API client.
type Options struct {
	Emby           bool
	BaseURL        string
	APIKey         string
	ClientName     string
	DeviceName     string
	DeviceID       string
	Version        string
	HTTPClient     *http.Client
	Redactor       *config.Redactor
	PageSize       int
	IncludeSeasons bool
}

// NewClient creates a configured Jellyfin API client.
func NewClient(opts Options) *Client {
	hc := opts.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	pageSize := opts.PageSize
	if pageSize <= 0 {
		pageSize = defaultPageSize
	}
	redactor := opts.Redactor
	if redactor == nil {
		redactor = config.NewRedactor(opts.APIKey)
	}
	baseURL := strings.TrimRight(opts.BaseURL, "/")
	if opts.Emby {
		u, err := url.Parse(baseURL)
		if err != nil || !strings.HasSuffix(strings.ToLower(strings.TrimRight(u.Path, "/")), "/emby") {
			baseURL += "/emby"
		}
	}
	return &Client{
		baseURL:        baseURL,
		emby:           opts.Emby,
		apiKey:         opts.APIKey,
		clientName:     sanitizeHeaderField(defaultIfEmpty(opts.ClientName, "Reeleel")),
		deviceName:     sanitizeHeaderField(defaultIfEmpty(opts.DeviceName, "Reeleel")),
		deviceID:       sanitizeHeaderField(defaultIfEmpty(opts.DeviceID, "reeleel-service")),
		version:        sanitizeHeaderField(defaultIfEmpty(opts.Version, "dev")),
		httpClient:     hc,
		redactor:       redactor,
		pageSize:       pageSize,
		includeSeasons: opts.IncludeSeasons,
	}
}

// GetSystemInfo verifies connectivity and authentication against Jellyfin /System/Info.
func (c *Client) GetSystemInfo(ctx context.Context) (*SystemInfo, error) {
	var info SystemInfo
	if err := c.doJSON(ctx, http.MethodGet, "/System/Info", nil, &info); err != nil {
		return nil, err
	}
	return &info, nil
}

// ListMediaItems fetches all Movie, Series, and optionally Season items across paginated Jellyfin queries.
func (c *Client) ListMediaItems(ctx context.Context) ([]MediaItem, error) {
	var all []MediaItem
	startIndex := 0
	itemTypes := "Movie,Series"
	if c.includeSeasons {
		itemTypes = "Movie,Series,Season"
	}

	for {
		q := url.Values{}
		q.Set("Recursive", "true")
		q.Set("IncludeItemTypes", itemTypes)
		q.Set("Fields", "Path,ProviderIds,RemoteTrailers,ProductionYear,DateCreated,OriginalTitle")
		q.Set("SortBy", "DateCreated,SortName")
		q.Set("SortOrder", "Descending")
		q.Set("StartIndex", strconv.Itoa(startIndex))
		q.Set("Limit", strconv.Itoa(c.pageSize))

		var page itemsResponse
		if err := c.doJSON(ctx, http.MethodGet, "/Items", q, &page); err != nil {
			return nil, err
		}
		all = append(all, page.Items...)

		if len(page.Items) == 0 {
			break
		}
		startIndex += len(page.Items)
		if page.TotalRecordCount > 0 && startIndex >= page.TotalRecordCount {
			break
		}
		if page.TotalRecordCount == 0 && len(page.Items) < c.pageSize {
			break
		}
	}

	return all, nil
}

// GetItem fetches a single Jellyfin item by ID.
func (c *Client) GetItem(ctx context.Context, itemID string) (*MediaItem, error) {
	if strings.TrimSpace(itemID) == "" {
		return nil, fmt.Errorf("itemID is required")
	}
	q := url.Values{}
	q.Set("Ids", itemID)
	q.Set("Fields", "Path,ProviderIds,RemoteTrailers,ProductionYear,DateCreated,OriginalTitle,MediaStreams,MediaSources")

	var resp itemsResponse
	if err := c.doJSON(ctx, http.MethodGet, "/Items", q, &resp); err != nil {
		return nil, err
	}
	if len(resp.Items) == 0 {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, itemID)
	}
	item := resp.Items[0]
	return &item, nil
}

// GetSeriesAudioLanguage queries the first episode of a series to determine its primary audio language.
func (c *Client) GetSeriesAudioLanguage(ctx context.Context, seriesID string) (string, error) {
	if strings.TrimSpace(seriesID) == "" {
		return "", nil
	}
	q := url.Values{}
	q.Set("ParentId", seriesID)
	q.Set("Recursive", "true")
	q.Set("IncludeItemTypes", "Episode")
	q.Set("Fields", "MediaStreams,MediaSources")
	q.Set("SortBy", "SortName")
	q.Set("SortOrder", "Ascending")
	q.Set("Limit", "1")

	var resp itemsResponse
	if err := c.doJSON(ctx, http.MethodGet, "/Items", q, &resp); err != nil {
		return "", err
	}
	if len(resp.Items) == 0 {
		return "", nil
	}
	return resp.Items[0].PrimaryAudioLanguage(), nil
}

// RefreshItem triggers a Jellyfin metadata refresh for a specific item.
func (c *Client) RefreshItem(ctx context.Context, itemID string) error {
	if strings.TrimSpace(itemID) == "" {
		return fmt.Errorf("itemID is required")
	}
	q := url.Values{}
	q.Set("MetadataRefreshMode", "FullRefresh")
	q.Set("ImageRefreshMode", "Default")
	q.Set("ReplaceAllMetadata", "false")
	q.Set("ReplaceAllImages", "false")

	path := "/Items/" + url.PathEscape(itemID) + "/Refresh"
	return c.doJSON(ctx, http.MethodPost, path, q, nil)
}

func (c *Client) serverName() string {
	if c.emby {
		return "emby"
	}
	return "jellyfin"
}

func (c *Client) authHeader() string {
	return fmt.Sprintf(
		`MediaBrowser Client="%s", Device="%s", DeviceId="%s", Version="%s", Token="%s"`,
		c.clientName,
		c.deviceName,
		c.deviceID,
		c.version,
		sanitizeHeaderField(c.apiKey),
	)
}

func (c *Client) doJSON(ctx context.Context, method, path string, query url.Values, out any) error {
	endpoint := c.baseURL + path
	if len(query) > 0 {
		endpoint += "?" + query.Encode()
	}

	req, err := http.NewRequestWithContext(ctx, method, endpoint, nil)
	if err != nil {
		return fmt.Errorf("build request %s %s: %s", method, path, c.redactor.Error(err))
	}
	if c.emby {
		req.Header.Set("X-Emby-Token", c.apiKey)
	} else {
		req.Header.Set("Authorization", c.authHeader())
	}
	req.Header.Set("Accept", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("request %s %s: %s", method, path, c.redactor.Error(err))
	}
	defer resp.Body.Close()

	body, readErr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if readErr != nil {
		return fmt.Errorf("read response %s %s: %s", method, path, c.redactor.Error(readErr))
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet := strings.TrimSpace(c.redactor.String(string(body)))
		if len(snippet) > 512 {
			snippet = snippet[:512]
		}
		return &APIError{
			Server:     c.serverName(),
			StatusCode: resp.StatusCode,
			Method:     method,
			Path:       path,
			Body:       snippet,
		}
	}

	if out == nil || len(body) == 0 {
		return nil
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("decode response %s %s: %s", method, path, c.redactor.Error(err))
	}
	return nil
}

func sanitizeHeaderField(s string) string {
	return strings.NewReplacer(`"`, "", "\r", "", "\n", "").Replace(s)
}

func defaultIfEmpty(v, def string) string {
	if strings.TrimSpace(v) == "" {
		return def
	}
	return v
}
