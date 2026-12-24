package plex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/sajadabedi/reeleel/internal/config"
	"github.com/sajadabedi/reeleel/internal/jellyfin"
	"github.com/sajadabedi/reeleel/internal/library"
)

const defaultPageSize = 200

// Options configures the Plex Media Server API client.
type Options struct {
	BaseURL        string
	Token          string
	ClientName     string
	DeviceID       string
	Version        string
	HTTPClient     *http.Client
	Redactor       *config.Redactor
	PageSize       int
	IncludeSeasons bool
}

// Client interacts with the Plex Media Server HTTP JSON API using X-Plex-Token header auth.
type Client struct {
	baseURL        string
	token          string
	clientName     string
	deviceID       string
	version        string
	httpClient     *http.Client
	redactor       *config.Redactor
	pageSize       int
	includeSeasons bool
}

// NewClient creates a configured Plex API client.
func NewClient(opts Options) *Client {
	hc := opts.HTTPClient
	if hc == nil {
		hc = &http.Client{
			Timeout: 30 * time.Second,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 10 {
					return errors.New("stopped after 10 redirects")
				}
				if len(via) > 0 && (!strings.EqualFold(req.URL.Scheme, via[0].URL.Scheme) || !strings.EqualFold(req.URL.Host, via[0].URL.Host)) {
					return fmt.Errorf("refusing cross-origin redirect from %s to %s", via[0].URL.Host, req.URL.Host)
				}
				return nil
			},
		}
	}
	pageSize := opts.PageSize
	if pageSize <= 0 {
		pageSize = defaultPageSize
	}
	redactor := opts.Redactor
	if redactor == nil {
		redactor = config.NewRedactor(opts.Token)
	}
	baseURL := strings.TrimRight(strings.TrimSpace(opts.BaseURL), "/")
	if u, err := url.Parse(baseURL); err == nil {
		u.RawQuery = ""
		u.Fragment = ""
		cleanPath := strings.TrimRight(u.Path, "/")
		lowerPath := strings.ToLower(cleanPath)
		switch {
		case strings.HasSuffix(lowerPath, "/web/index.html"):
			u.Path = cleanPath[:len(cleanPath)-len("/web/index.html")]
			baseURL = strings.TrimRight(u.String(), "/")
		case strings.HasSuffix(lowerPath, "/web"):
			u.Path = cleanPath[:len(cleanPath)-len("/web")]
			baseURL = strings.TrimRight(u.String(), "/")
		}
	}
	return &Client{
		baseURL:        baseURL,
		token:          opts.Token,
		clientName:     sanitizeHeaderField(defaultIfEmpty(opts.ClientName, "Reeleel")),
		deviceID:       sanitizeHeaderField(defaultIfEmpty(opts.DeviceID, "reeleel-service")),
		version:        sanitizeHeaderField(defaultIfEmpty(opts.Version, "dev")),
		httpClient:     hc,
		redactor:       redactor,
		pageSize:       pageSize,
		includeSeasons: opts.IncludeSeasons,
	}
}

type flexBool bool

func (b *flexBool) UnmarshalJSON(data []byte) error {
	s := strings.TrimSpace(string(data))
	if s == "" || s == "null" {
		*b = false
		return nil
	}
	s = strings.Trim(s, `"`)
	switch strings.ToLower(s) {
	case "1", "true":
		*b = true
		return nil
	case "0", "false", "":
		*b = false
		return nil
	default:
		return fmt.Errorf("invalid flexBool %q", string(data))
	}
}

type plexContainerEnvelope struct {
	MediaContainer *plexContainer `json:"MediaContainer"`
}

type plexContainer struct {
	FriendlyName      string          `json:"friendlyName"`
	Version           string          `json:"version"`
	MachineIdentifier string          `json:"machineIdentifier"`
	Size              int             `json:"size"`
	TotalSize         int             `json:"totalSize"`
	Offset            int             `json:"offset"`
	Directory         []plexDirectory `json:"Directory"`
	Metadata          []plexMetadata  `json:"Metadata"`
}

type plexDirectory struct {
	Key      string         `json:"key"`
	Type     string         `json:"type"`
	Title    string         `json:"title"`
	Location []plexLocation `json:"Location"`
}

type plexLocation struct {
	Path string `json:"path"`
}

type plexGUID struct {
	ID string `json:"id"`
}

type plexStream struct {
	StreamType   int      `json:"streamType"`
	Language     string   `json:"language"`
	LanguageCode string   `json:"languageCode"`
	LanguageTag  string   `json:"languageTag"`
	Default      flexBool `json:"default"`
	Selected     flexBool `json:"selected"`
}

type plexPart struct {
	File   string       `json:"file"`
	Stream []plexStream `json:"Stream"`
}

type plexMedia struct {
	Part []plexPart `json:"Part"`
}

type plexMetadata struct {
	RatingKey       string         `json:"ratingKey"`
	ParentRatingKey string         `json:"parentRatingKey"`
	ParentTitle     string         `json:"parentTitle"`
	Title           string         `json:"title"`
	OriginalTitle   string         `json:"originalTitle"`
	Type            string         `json:"type"`
	Year            int            `json:"year"`
	AddedAt         int64          `json:"addedAt"`
	Index           *int           `json:"index"`
	GUID            string         `json:"guid"`
	Guid            []plexGUID     `json:"Guid"`
	Location        []plexLocation `json:"Location"`
	Media           []plexMedia    `json:"Media"`
}

// GetSystemInfo verifies connectivity and authentication against Plex GET /.
func (c *Client) GetSystemInfo(ctx context.Context) (*jellyfin.SystemInfo, error) {
	mc, err := c.fetchContainer(ctx, "/", nil)
	if err != nil {
		return nil, err
	}
	return &jellyfin.SystemInfo{
		ServerName: mc.FriendlyName,
		Version:    mc.Version,
		Id:         mc.MachineIdentifier,
	}, nil
}

// ListMediaItems fetches all Movie, Show (Series), and optionally Season items across Plex sections.
func (c *Client) ListMediaItems(ctx context.Context) ([]jellyfin.MediaItem, error) {
	mc, err := c.fetchContainer(ctx, "/library/sections", nil)
	if err != nil {
		return nil, err
	}

	var all []jellyfin.MediaItem
	showDirByID := make(map[string]string)

	for _, sec := range mc.Directory {
		secKey := strings.TrimSpace(sec.Key)
		if secKey == "" {
			continue
		}
		secRoots := locationPaths(sec.Location)
		secType := strings.ToLower(strings.TrimSpace(sec.Type))

		switch secType {
		case "movie":
			movies, err := c.listSectionItems(ctx, secKey, "1")
			if err != nil {
				return nil, err
			}
			for _, m := range movies {
				all = append(all, baseMediaItem(m, "Movie"))
			}

		case "show":
			shows, err := c.listSectionItems(ctx, secKey, "2")
			if err != nil {
				return nil, err
			}
			for _, m := range shows {
				item := c.mapShow(ctx, m, secRoots)
				if item.Id != "" && item.Path != "" {
					showDirByID[item.Id] = item.Path
				}
				all = append(all, item)
			}

			if c.includeSeasons {
				seasons, err := c.listSectionItems(ctx, secKey, "3")
				if err != nil {
					return nil, err
				}
				for _, m := range seasons {
					parentDirPath := showDirByID[strings.TrimSpace(m.ParentRatingKey)]
					season, err := c.mapSeason(ctx, m, parentDirPath)
					if err != nil {
						return nil, err
					}
					all = append(all, season)
				}
			}
		}
	}

	jellyfin.SortMediaItems(all)
	return all, nil
}

// GetItem fetches a single Plex item by ratingKey.
func (c *Client) GetItem(ctx context.Context, itemID string) (*jellyfin.MediaItem, error) {
	itemID = strings.TrimSpace(itemID)
	if itemID == "" {
		return nil, fmt.Errorf("itemID is required")
	}

	m, err := c.fetchMetadata(ctx, itemID)
	if err != nil {
		return nil, err
	}

	var item jellyfin.MediaItem
	switch strings.ToLower(strings.TrimSpace(m.Type)) {
	case "movie":
		item = baseMediaItem(*m, "Movie")
	case "show":
		item = c.mapShow(ctx, *m, nil)
	case "season":
		var parentShowDir string
		if parentKey := strings.TrimSpace(m.ParentRatingKey); parentKey != "" {
			parentMeta, err := c.fetchMetadata(ctx, parentKey)
			if err != nil && !errors.Is(err, jellyfin.ErrNotFound) {
				return nil, err
			}
			if parentMeta != nil {
				parentShowDir = c.mapShow(ctx, *parentMeta, nil).Path
			}
		}
		item, err = c.mapSeason(ctx, *m, parentShowDir)
		if err != nil {
			return nil, err
		}
	default:
		item = baseMediaItem(*m, m.Type)
	}
	return &item, nil
}

// GetSeriesAudioLanguage queries the first episode of a show to determine its primary audio language.
func (c *Client) GetSeriesAudioLanguage(ctx context.Context, seriesID string) (string, error) {
	seriesID = strings.TrimSpace(seriesID)
	if seriesID == "" {
		return "", nil
	}

	ep, err := c.fetchFirstChild(ctx, "/library/metadata/"+url.PathEscape(seriesID)+"/allLeaves")
	if err != nil || ep == nil {
		ep, err = c.fetchFirstChild(ctx, "/library/metadata/"+url.PathEscape(seriesID)+"/children")
		if err != nil || ep == nil {
			return "", nil
		}
	}

	item := jellyfin.MediaItem{MediaStreams: extractAudioStreams(ep.Media)}
	if lang := item.PrimaryAudioLanguage(); lang != "" {
		return lang, nil
	}
	if strings.TrimSpace(ep.RatingKey) == "" {
		return "", nil
	}
	full, err := c.fetchMetadata(ctx, ep.RatingKey)
	if err != nil || full == nil {
		return "", nil
	}
	fullItem := jellyfin.MediaItem{MediaStreams: extractAudioStreams(full.Media)}
	return fullItem.PrimaryAudioLanguage(), nil
}

// RefreshItem triggers a Plex metadata refresh for a specific ratingKey.
func (c *Client) RefreshItem(ctx context.Context, itemID string) error {
	itemID = strings.TrimSpace(itemID)
	if itemID == "" {
		return fmt.Errorf("itemID is required")
	}
	path := "/library/metadata/" + url.PathEscape(itemID) + "/refresh"
	return c.doJSON(ctx, http.MethodPut, path, nil, nil)
}

func (c *Client) listSectionItems(ctx context.Context, sectionKey, plexType string) ([]plexMetadata, error) {
	var all []plexMetadata
	seen := make(map[string]struct{})
	start := 0
	path := "/library/sections/" + url.PathEscape(sectionKey) + "/all"

	for {
		q := url.Values{}
		q.Set("type", plexType)
		q.Set("includeGuids", "1")
		q.Set("X-Plex-Container-Start", strconv.Itoa(start))
		q.Set("X-Plex-Container-Size", strconv.Itoa(c.pageSize))

		mc, err := c.fetchContainer(ctx, path, q)
		if err != nil {
			return nil, err
		}
		items := mc.Metadata
		if len(items) == 0 {
			if mc.TotalSize > 0 && start < mc.TotalSize {
				return nil, fmt.Errorf("plex %s returned empty page at offset %d of %d", path, start, mc.TotalSize)
			}
			break
		}

		added := 0
		for _, it := range items {
			key := strings.TrimSpace(it.RatingKey)
			if key != "" {
				if _, dup := seen[key]; dup {
					continue
				}
				seen[key] = struct{}{}
			}
			all = append(all, it)
			added++
		}
		if added == 0 {
			return nil, fmt.Errorf("plex %s returned repeated page at offset %d", path, start)
		}

		start += len(items)
		if mc.TotalSize > 0 && start >= mc.TotalSize {
			break
		}
		if mc.TotalSize == 0 && len(items) < c.pageSize {
			break
		}
	}
	return all, nil
}

func (c *Client) fetchContainer(ctx context.Context, path string, query url.Values) (*plexContainer, error) {
	var env plexContainerEnvelope
	if err := c.doJSON(ctx, http.MethodGet, path, query, &env); err != nil {
		return nil, err
	}
	if env.MediaContainer == nil {
		return nil, fmt.Errorf("plex GET %s response missing MediaContainer", path)
	}
	return env.MediaContainer, nil
}

func (c *Client) fetchMetadata(ctx context.Context, itemID string) (*plexMetadata, error) {
	q := url.Values{}
	q.Set("includeGuids", "1")
	path := "/library/metadata/" + url.PathEscape(itemID)

	mc, err := c.fetchContainer(ctx, path, q)
	if err != nil {
		var apiErr *jellyfin.APIError
		if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound {
			return nil, fmt.Errorf("%w: %s", jellyfin.ErrNotFound, itemID)
		}
		return nil, err
	}
	if len(mc.Metadata) == 0 {
		return nil, fmt.Errorf("%w: %s", jellyfin.ErrNotFound, itemID)
	}
	m := mc.Metadata[0]
	return &m, nil
}

func (c *Client) fetchFirstChild(ctx context.Context, path string) (*plexMetadata, error) {
	q := url.Values{}
	q.Set("X-Plex-Container-Start", "0")
	q.Set("X-Plex-Container-Size", "1")

	mc, err := c.fetchContainer(ctx, path, q)
	if err != nil {
		return nil, err
	}
	if len(mc.Metadata) == 0 {
		return nil, nil
	}
	m := mc.Metadata[0]
	return &m, nil
}

func baseMediaItem(m plexMetadata, itemType string) jellyfin.MediaItem {
	return jellyfin.MediaItem{
		Id:             strings.TrimSpace(m.RatingKey),
		Name:           m.Title,
		OriginalTitle:  m.OriginalTitle,
		Type:           itemType,
		ProductionYear: m.Year,
		DateCreated:    unixSecondsToRFC3339(m.AddedAt),
		Path:           firstPartFile(m.Media),
		ProviderIds:    parseGuids(m.Guid, m.GUID),
		MediaStreams:   extractAudioStreams(m.Media),
	}
}

func (c *Client) mapShow(ctx context.Context, m plexMetadata, sectionRoots []string) jellyfin.MediaItem {
	item := baseMediaItem(m, "Series")
	item.Path = firstLocationPath(m.Location)
	item.MediaStreams = nil

	if item.Path == "" && item.Id != "" {
		if detail, err := c.fetchMetadata(ctx, item.Id); err == nil && detail != nil {
			item.Path = firstLocationPath(detail.Location)
			if strings.TrimSpace(item.OriginalTitle) == "" {
				item.OriginalTitle = detail.OriginalTitle
			}
			for k, v := range parseGuids(detail.Guid, detail.GUID) {
				if item.ProviderIds == nil {
					item.ProviderIds = make(map[string]string)
				}
				if _, exists := item.ProviderIds[k]; !exists {
					item.ProviderIds[k] = v
				}
			}
		}
	}

	if item.Path == "" && item.Id != "" {
		if ep, err := c.fetchFirstChild(ctx, "/library/metadata/"+url.PathEscape(item.Id)+"/allLeaves"); err == nil && ep != nil {
			item.Path = library.DeriveSeriesDirFromEpisode(firstPartFile(ep.Media), sectionRoots)
		}
	}

	return item
}

func (c *Client) mapSeason(ctx context.Context, m plexMetadata, parentShowDir string) (jellyfin.MediaItem, error) {
	item := baseMediaItem(m, "Season")
	item.Path = ""
	item.MediaStreams = nil
	item.SeriesId = strings.TrimSpace(m.ParentRatingKey)
	item.SeriesName = m.ParentTitle
	item.IndexNumber = m.Index
	item.LocationType = "Virtual"

	if parentShowDir == "" || m.Index == nil || *m.Index <= 0 || item.Id == "" {
		return item, nil
	}

	ep, err := c.fetchFirstChild(ctx, "/library/metadata/"+url.PathEscape(item.Id)+"/children")
	if err != nil {
		var apiErr *jellyfin.APIError
		if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound {
			return item, nil
		}
		return jellyfin.MediaItem{}, err
	}
	if ep == nil {
		return item, nil
	}
	seasonDir := library.ParentDir(firstPartFile(ep.Media))
	if seasonDir == "" || library.SameDir(seasonDir, parentShowDir) {
		return item, nil
	}

	item.Path = seasonDir
	item.LocationType = "FileSystem"
	return item, nil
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
	req.Header.Set("X-Plex-Token", c.token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Plex-Product", c.clientName)
	req.Header.Set("X-Plex-Version", c.version)
	req.Header.Set("X-Plex-Client-Identifier", c.deviceID)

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
		return &jellyfin.APIError{
			Server:     "plex",
			StatusCode: resp.StatusCode,
			Method:     method,
			Path:       path,
			Body:       snippet,
		}
	}

	if out == nil {
		return nil
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		return fmt.Errorf("empty response body from plex %s %s", method, path)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("decode response %s %s: %s", method, path, c.redactor.Error(err))
	}
	return nil
}

func parseGuids(guids []plexGUID, legacyGUID string) map[string]string {
	var out map[string]string
	set := func(key, val string) {
		val = strings.TrimSpace(val)
		if idx := strings.IndexByte(val, '?'); idx >= 0 {
			val = strings.TrimSpace(val[:idx])
		}
		val = strings.TrimRight(val, "/")
		if val == "" {
			return
		}
		if out == nil {
			out = make(map[string]string)
		}
		if _, exists := out[key]; !exists {
			out[key] = val
		}
	}

	parseOne := func(raw string) {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			return
		}
		lower := strings.ToLower(raw)
		prefixes := []struct {
			prefix string
			key    string
		}{
			{"tmdb://", "Tmdb"},
			{"imdb://", "Imdb"},
			{"tvdb://", "Tvdb"},
			{"com.plexapp.agents.themoviedb://", "Tmdb"},
			{"com.plexapp.agents.imdb://", "Imdb"},
			{"com.plexapp.agents.thetvdb://", "Tvdb"},
		}
		for _, p := range prefixes {
			if strings.HasPrefix(lower, p.prefix) {
				set(p.key, raw[len(p.prefix):])
				return
			}
		}
	}

	for _, g := range guids {
		parseOne(g.ID)
	}
	parseOne(legacyGUID)
	return out
}

func extractAudioStreams(media []plexMedia) []jellyfin.MediaStream {
	var streams []jellyfin.MediaStream
	for _, m := range media {
		for _, part := range m.Part {
			for _, st := range part.Stream {
				if st.StreamType != 2 {
					continue
				}
				lang := strings.TrimSpace(st.LanguageTag)
				if lang == "" {
					lang = strings.TrimSpace(st.LanguageCode)
				}
				if lang == "" {
					lang = strings.TrimSpace(st.Language)
				}
				streams = append(streams, jellyfin.MediaStream{
					Type:      "Audio",
					Language:  lang,
					IsDefault: bool(st.Default) || bool(st.Selected),
				})
			}
		}
	}
	return streams
}

func firstLocationPath(locs []plexLocation) string {
	for _, l := range locs {
		if p := strings.TrimSpace(l.Path); p != "" {
			return p
		}
	}
	return ""
}

func locationPaths(locs []plexLocation) []string {
	var out []string
	for _, l := range locs {
		if p := strings.TrimSpace(l.Path); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func firstPartFile(media []plexMedia) string {
	for _, m := range media {
		for _, p := range m.Part {
			if f := strings.TrimSpace(p.File); f != "" {
				return f
			}
		}
	}
	return ""
}

func unixSecondsToRFC3339(sec int64) string {
	if sec <= 0 {
		return ""
	}
	return time.Unix(sec, 0).UTC().Format(time.RFC3339)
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
