package silo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sajadabedi/reeleel/internal/config"
	"github.com/sajadabedi/reeleel/internal/jellyfin"
	"github.com/sajadabedi/reeleel/internal/language"
	"github.com/sajadabedi/reeleel/internal/library"
)

const (
	defaultPageSize       = 200
	maxRateLimitRetries   = 5
	defaultRateLimitDelay = 1 * time.Second
	maxRateLimitDelay     = 30 * time.Second
)

var seasonIDPattern = regexp.MustCompile(`^(.+)-S(\d+)$`)

// Options configures the Silo Media Server native /api/v2 client.
type Options struct {
	BaseURL        string
	APIKey         string
	HTTPClient     *http.Client
	Redactor       *config.Redactor
	PageSize       int
	IncludeSeasons bool
}

// Client interacts with Silo's native /api/v2 HTTP JSON API using Bearer token auth.
type Client struct {
	baseURL        string
	apiKey         string
	httpClient     *http.Client
	redactor       *config.Redactor
	pageSize       int
	includeSeasons bool

	profileMu      sync.Mutex
	profileID      string
	profileRetryAt time.Time

	rateLimitMu    sync.Mutex
	rateLimitUntil time.Time
}

// NewClient creates a configured Silo API v2 client.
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
		redactor = config.NewRedactor(opts.APIKey)
	}
	baseURL := strings.TrimRight(strings.TrimSpace(opts.BaseURL), "/")
	if u, err := url.Parse(baseURL); err == nil {
		cleanPath := strings.TrimRight(u.Path, "/")
		if strings.HasSuffix(strings.ToLower(cleanPath), "/api/v2") {
			u.Path = cleanPath[:len(cleanPath)-len("/api/v2")]
			baseURL = strings.TrimRight(u.String(), "/")
		}
	}
	return &Client{
		baseURL:        baseURL,
		apiKey:         opts.APIKey,
		httpClient:     hc,
		redactor:       redactor,
		pageSize:       pageSize,
		includeSeasons: opts.IncludeSeasons,
	}
}

type pageMeta struct {
	HasMore    bool   `json:"has_more"`
	NextCursor string `json:"next_cursor"`
}

type adminCatalogCapabilities struct {
	ItemListing   bool `json:"item_listing"`
	ItemFilePaths bool `json:"item_file_paths"`
}

type systemInfoResp struct {
	ServerVersion string `json:"server_version"`
}

type systemIdentityResp struct {
	ServerID string `json:"server_id"`
}

type profileItem struct {
	ID        string `json:"id"`
	IsPrimary bool   `json:"is_primary"`
}

type profilesResp struct {
	Items []profileItem `json:"items"`
}

type adminCatalogVersion struct {
	FilePath string `json:"file_path"`
}

type adminCatalogItem struct {
	ContentID string                `json:"content_id"`
	Type      string                `json:"type"`
	Title     string                `json:"title"`
	Year      int                   `json:"year"`
	ImdbID    string                `json:"imdb_id"`
	TmdbID    string                `json:"tmdb_id"`
	TvdbID    string                `json:"tvdb_id"`
	AddedAt   string                `json:"added_at"`
	Versions  []adminCatalogVersion `json:"versions"`
}

type adminCatalogItemsResp struct {
	Items []adminCatalogItem `json:"items"`
	Page  pageMeta           `json:"page"`
}

type adminItemFile struct {
	ID               string `json:"id"`
	FilePath         string `json:"file_path"`
	ObservedRootPath string `json:"observed_root_path"`
	SeasonNumber     int    `json:"season_number"`
	EpisodeNumber    int    `json:"episode_number"`
}

type adminItemFilesResp struct {
	Items []adminItemFile `json:"items"`
	Page  pageMeta        `json:"page"`
}

type itemVideoInfo struct {
	Kind       string `json:"kind"`
	Site       string `json:"site"`
	SiteKey    string `json:"site_key"`
	Name       string `json:"name"`
	Language   string `json:"language"`
	IsOfficial bool   `json:"is_official"`
}

type audioTrack struct {
	Language string `json:"language"`
	Default  bool   `json:"default"`
}

type catalogVersion struct {
	EffectiveAudioLanguage string       `json:"effective_audio_language"`
	AudioTracks            []audioTrack `json:"audio_tracks"`
}

type catalogItemDetail struct {
	ContentID              string           `json:"content_id"`
	PlayContentID          string           `json:"play_content_id"`
	Type                   string           `json:"type"`
	Title                  string           `json:"title"`
	OriginalTitle          string           `json:"original_title"`
	Year                   int              `json:"year"`
	SeriesID               string           `json:"series_id"`
	SeasonNumber           *int             `json:"season_number"`
	FolderPaths            []string         `json:"folder_paths"`
	Videos                 []itemVideoInfo  `json:"videos"`
	Versions               []catalogVersion `json:"versions"`
	AudioTracks            []audioTrack     `json:"audio_tracks"`
	EffectiveAudioLanguage string           `json:"effective_audio_language"`
}

type catalogSeason struct {
	ContentID     string `json:"content_id"`
	PlayContentID string `json:"play_content_id"`
	SeasonNumber  int    `json:"season_number"`
	IsSpecials    bool   `json:"is_specials"`
	Title         string `json:"title"`
}

type catalogSeasonsResp struct {
	Items []catalogSeason `json:"items"`
}

type catalogEpisode struct {
	ContentID              string           `json:"content_id"`
	AudioTracks            []audioTrack     `json:"audio_tracks"`
	EffectiveAudioLanguage string           `json:"effective_audio_language"`
	Versions               []catalogVersion `json:"versions"`
}

type catalogEpisodesResp struct {
	Items []catalogEpisode `json:"items"`
}

// GetSystemInfo verifies connectivity, admin API key auth, and file-path scope against Silo /api/v2.
func (c *Client) GetSystemInfo(ctx context.Context) (*jellyfin.SystemInfo, error) {
	var caps adminCatalogCapabilities
	if err := c.doJSON(ctx, http.MethodGet, "/api/v2/admin/catalog/capabilities", nil, nil, nil, &caps); err != nil {
		return nil, err
	}
	if !caps.ItemListing || !caps.ItemFilePaths {
		return nil, fmt.Errorf("silo API key lacks required catalog listing and file-path capabilities (use an unscoped admin API key)")
	}

	var info systemInfoResp
	if err := c.doJSON(ctx, http.MethodGet, "/api/v2/system/info", nil, nil, nil, &info); err != nil {
		return nil, err
	}

	var ident systemIdentityResp
	_ = c.doJSON(ctx, http.MethodGet, "/api/v2/system/identity", nil, nil, nil, &ident)

	return &jellyfin.SystemInfo{
		ServerName: "Silo",
		Version:    info.ServerVersion,
		Id:         ident.ServerID,
	}, nil
}

// ListMediaItems fetches all movies, series, and optionally seasons from Silo /api/v2.
func (c *Client) ListMediaItems(ctx context.Context) ([]jellyfin.MediaItem, error) {
	movies, err := c.listAdminCatalogItems(ctx, "movie")
	if err != nil {
		return nil, err
	}
	seriesRows, err := c.listAdminCatalogItems(ctx, "series")
	if err != nil {
		return nil, err
	}

	const maxWorkers = 4
	type workItem struct {
		isMovie bool
		row     adminCatalogItem
	}
	work := make([]workItem, 0, len(movies)+len(seriesRows))
	for _, row := range movies {
		work = append(work, workItem{isMovie: true, row: row})
	}
	for _, row := range seriesRows {
		work = append(work, workItem{row: row})
	}
	if len(work) == 0 {
		return nil, nil
	}

	workerCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	jobsCh := make(chan workItem, len(work))
	for _, w := range work {
		jobsCh <- w
	}
	close(jobsCh)

	var (
		mu       sync.Mutex
		firstErr error
		all      []jellyfin.MediaItem
		wg       sync.WaitGroup
	)
	workers := maxWorkers
	if len(work) < workers {
		workers = len(work)
	}
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for w := range jobsCh {
				if workerCtx.Err() != nil {
					return
				}
				if w.isMovie {
					item := c.buildMovieItem(workerCtx, w.row)
					mu.Lock()
					all = append(all, item)
					mu.Unlock()
					continue
				}
				seriesItem, seasons, err := c.buildSeriesAndSeasons(workerCtx, w.row, c.includeSeasons)
				if err != nil {
					mu.Lock()
					if firstErr == nil {
						firstErr = err
						cancel()
					}
					mu.Unlock()
					return
				}
				mu.Lock()
				all = append(all, seriesItem)
				all = append(all, seasons...)
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if firstErr != nil {
		return nil, firstErr
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	jellyfin.SortMediaItems(all)
	return all, nil
}

// GetItem fetches a single Silo movie, series, or season by content_id.
func (c *Client) GetItem(ctx context.Context, itemID string) (*jellyfin.MediaItem, error) {
	itemID = strings.TrimSpace(itemID)
	if itemID == "" {
		return nil, fmt.Errorf("itemID is required")
	}

	q := url.Values{}
	q.Set("content_ids", itemID)
	q.Set("include_file_paths", "true")
	q.Set("limit", "1")

	var resp adminCatalogItemsResp
	if err := c.doJSON(ctx, http.MethodGet, "/api/v2/admin/catalog/items", q, nil, nil, &resp); err != nil {
		return nil, err
	}

	if len(resp.Items) > 0 {
		row := resp.Items[0]
		switch strings.ToLower(strings.TrimSpace(row.Type)) {
		case "movie":
			item := c.buildMovieItem(ctx, row)
			return &item, nil
		case "series":
			item, _, err := c.buildSeriesAndSeasons(ctx, row, false)
			if err != nil {
				return nil, err
			}
			return &item, nil
		default:
			item := baseMediaItem(row)
			item.Path = firstVersionFilePath(row.Versions)
			return &item, nil
		}
	}

	// Attempt season resolution via viewer detail or synthesized <seriesID>-S<NN> ID.
	var seriesID string
	var seasonNum int
	var seasonTitle string
	foundSeason := false

	if detail, err := c.fetchViewerItem(ctx, itemID); err == nil && detail != nil {
		if strings.EqualFold(strings.TrimSpace(detail.Type), "season") {
			seriesID = strings.TrimSpace(detail.SeriesID)
			if detail.SeasonNumber != nil {
				seasonNum = *detail.SeasonNumber
				foundSeason = true
			}
			seasonTitle = detail.Title
		}
	}

	if !foundSeason {
		if m := seasonIDPattern.FindStringSubmatch(itemID); len(m) == 3 {
			if n, convErr := strconv.Atoi(m[2]); convErr == nil {
				seriesID = strings.TrimSpace(m[1])
				seasonNum = n
				foundSeason = true
			}
		}
	}

	if !foundSeason || seriesID == "" {
		return nil, fmt.Errorf("%w: %s", jellyfin.ErrNotFound, itemID)
	}

	idxNum := seasonNum
	item := jellyfin.MediaItem{
		Id:           itemID,
		Name:         defaultIfEmpty(seasonTitle, fmt.Sprintf("Season %d", seasonNum)),
		Type:         "Season",
		SeriesId:     seriesID,
		IndexNumber:  &idxNum,
		LocationType: "Virtual",
	}

	sq := url.Values{}
	sq.Set("content_ids", seriesID)
	sq.Set("include_file_paths", "true")
	sq.Set("limit", "1")
	var sResp adminCatalogItemsResp
	if sErr := c.doJSON(ctx, http.MethodGet, "/api/v2/admin/catalog/items", sq, nil, nil, &sResp); sErr == nil && len(sResp.Items) > 0 {
		item.SeriesName = sResp.Items[0].Title
	}

	if seasonNum <= 0 {
		return &item, nil
	}

	files, err := c.listAdminItemFiles(ctx, seriesID, false)
	if err != nil {
		var apiErr *jellyfin.APIError
		if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound {
			return nil, fmt.Errorf("%w: %s", jellyfin.ErrNotFound, itemID)
		}
		return nil, err
	}
	seriesDir := deriveSeriesDirFromFiles(files)
	for _, f := range files {
		if f.SeasonNumber == seasonNum && strings.TrimSpace(f.FilePath) != "" {
			seasonDir := library.ParentDir(f.FilePath)
			if seasonDir != "" && (seriesDir == "" || !library.SameDir(seasonDir, seriesDir)) {
				item.Path = seasonDir
				item.LocationType = "FileSystem"
			}
			break
		}
	}
	return &item, nil
}

// GetSeriesAudioLanguage queries a series's playable episode (via play_content_id or first
// season's episodes, falling back to series detail) to resolve its primary audio language
// for TRAILER_LANGUAGES=original.
func (c *Client) GetSeriesAudioLanguage(ctx context.Context, seriesID string) (string, error) {
	seriesID = strings.TrimSpace(seriesID)
	if seriesID == "" {
		return "", nil
	}

	triedEpisode := ""
	if detail, err := c.fetchViewerItem(ctx, seriesID); err == nil && detail != nil {
		if lang := extractCatalogAudioLanguage(detail.AudioTracks, detail.Versions, detail.EffectiveAudioLanguage); lang != "" {
			return lang, nil
		}
		if playID := strings.TrimSpace(detail.PlayContentID); playID != "" && playID != seriesID {
			triedEpisode = playID
			if epDetail, dErr := c.fetchViewerItem(ctx, playID); dErr == nil && epDetail != nil {
				if lang := extractCatalogAudioLanguage(epDetail.AudioTracks, epDetail.Versions, epDetail.EffectiveAudioLanguage); lang != "" {
					return lang, nil
				}
			}
		}
	}

	var seasonsResp catalogSeasonsResp
	if err := c.doViewerJSON(ctx, "/api/v2/catalog/series/"+url.PathEscape(seriesID)+"/seasons", nil, &seasonsResp); err == nil && len(seasonsResp.Items) > 0 {
		chosen := seasonsResp.Items[0]
		for _, s := range seasonsResp.Items {
			if s.SeasonNumber > 0 && !s.IsSpecials {
				chosen = s
				break
			}
		}
		if playID := strings.TrimSpace(chosen.PlayContentID); playID != "" && playID != triedEpisode && playID != seriesID {
			triedEpisode = playID
			if epDetail, dErr := c.fetchViewerItem(ctx, playID); dErr == nil && epDetail != nil {
				if lang := extractCatalogAudioLanguage(epDetail.AudioTracks, epDetail.Versions, epDetail.EffectiveAudioLanguage); lang != "" {
					return lang, nil
				}
			}
		}
		if seasonID := strings.TrimSpace(chosen.ContentID); seasonID != "" {
			var epResp catalogEpisodesResp
			if epErr := c.doViewerJSON(ctx, "/api/v2/catalog/items/"+url.PathEscape(seasonID)+"/episodes", nil, &epResp); epErr == nil && len(epResp.Items) > 0 {
				ep := epResp.Items[0]
				if lang := extractCatalogAudioLanguage(ep.AudioTracks, ep.Versions, ep.EffectiveAudioLanguage); lang != "" {
					return lang, nil
				}
				if epID := strings.TrimSpace(ep.ContentID); epID != "" && epID != triedEpisode {
					if epDetail, dErr := c.fetchViewerItem(ctx, epID); dErr == nil && epDetail != nil {
						if lang := extractCatalogAudioLanguage(epDetail.AudioTracks, epDetail.Versions, epDetail.EffectiveAudioLanguage); lang != "" {
							return lang, nil
						}
					}
				}
			}
		}
	}
	return "", nil
}

// RefreshItem queues a quick metadata and local-folder refresh for an item in Silo.
// If a synthesized season ID returns 404, it falls back to refreshing the parent series.
func (c *Client) RefreshItem(ctx context.Context, itemID string) error {
	itemID = strings.TrimSpace(itemID)
	if itemID == "" {
		return fmt.Errorf("itemID is required")
	}
	body := []byte(`{"mode":"quick"}`)
	path := "/api/v2/admin/items/" + url.PathEscape(itemID) + "/refresh-metadata"
	err := c.doJSON(ctx, http.MethodPost, path, nil, body, nil, nil)
	if err == nil {
		return nil
	}
	var apiErr *jellyfin.APIError
	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound {
		if m := seasonIDPattern.FindStringSubmatch(itemID); len(m) == 3 {
			parentID := strings.TrimSpace(m[1])
			if parentID != "" && parentID != itemID {
				parentPath := "/api/v2/admin/items/" + url.PathEscape(parentID) + "/refresh-metadata"
				return c.doJSON(ctx, http.MethodPost, parentPath, nil, body, nil, nil)
			}
		}
	}
	return err
}

func (c *Client) buildMovieItem(ctx context.Context, row adminCatalogItem) jellyfin.MediaItem {
	item := baseMediaItem(row)
	item.Type = "Movie"
	item.Path = firstVersionFilePath(row.Versions)

	if detail, err := c.fetchViewerItem(ctx, row.ContentID); err == nil && detail != nil {
		applyViewerDetail(&item, detail)
	}
	return item
}

func (c *Client) buildSeriesAndSeasons(ctx context.Context, row adminCatalogItem, includeSeasons bool) (jellyfin.MediaItem, []jellyfin.MediaItem, error) {
	item := baseMediaItem(row)
	item.Type = "Series"

	if detail, err := c.fetchViewerItem(ctx, row.ContentID); err == nil && detail != nil {
		applyViewerDetail(&item, detail)
	}

	var files []adminItemFile
	if item.Path == "" || includeSeasons {
		limitOne := !includeSeasons
		fetched, err := c.listAdminItemFiles(ctx, row.ContentID, limitOne)
		if err != nil {
			return jellyfin.MediaItem{}, nil, err
		}
		files = fetched
		if item.Path == "" {
			item.Path = deriveSeriesDirFromFiles(files)
		}
	}

	if !includeSeasons || len(files) == 0 {
		return item, nil, nil
	}

	// Group first file per positive season number.
	firstFileBySeason := make(map[int]adminItemFile)
	var seasonNums []int
	for _, f := range files {
		if f.SeasonNumber <= 0 || strings.TrimSpace(f.FilePath) == "" {
			continue
		}
		if _, exists := firstFileBySeason[f.SeasonNumber]; !exists {
			firstFileBySeason[f.SeasonNumber] = f
			seasonNums = append(seasonNums, f.SeasonNumber)
		}
	}
	sort.Ints(seasonNums)

	metaBySeason := make(map[int]catalogSeason)
	var seasonsResp catalogSeasonsResp
	if err := c.doViewerJSON(ctx, "/api/v2/catalog/series/"+url.PathEscape(row.ContentID)+"/seasons", nil, &seasonsResp); err == nil {
		for _, s := range seasonsResp.Items {
			if s.SeasonNumber > 0 && !s.IsSpecials {
				metaBySeason[s.SeasonNumber] = s
			}
		}
	}

	seasons := make([]jellyfin.MediaItem, 0, len(seasonNums))
	for _, num := range seasonNums {
		f := firstFileBySeason[num]
		id := fmt.Sprintf("%s-S%02d", row.ContentID, num)
		title := fmt.Sprintf("Season %d", num)
		if sm, ok := metaBySeason[num]; ok {
			if strings.TrimSpace(sm.ContentID) != "" {
				id = strings.TrimSpace(sm.ContentID)
			}
			if strings.TrimSpace(sm.Title) != "" {
				title = sm.Title
			}
		}

		sItem := jellyfin.MediaItem{
			Id:           id,
			Name:         title,
			Type:         "Season",
			DateCreated:  item.DateCreated,
			SeriesId:     item.Id,
			SeriesName:   item.Name,
			IndexNumber:  &num,
			LocationType: "Virtual",
		}
		seasonDir := library.ParentDir(f.FilePath)
		if seasonDir != "" && (item.Path == "" || !library.SameDir(seasonDir, item.Path)) {
			sItem.Path = seasonDir
			sItem.LocationType = "FileSystem"
		}
		seasons = append(seasons, sItem)
	}
	return item, seasons, nil
}

func baseMediaItem(row adminCatalogItem) jellyfin.MediaItem {
	var providers map[string]string
	set := func(k, v string) {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			if providers == nil {
				providers = make(map[string]string)
			}
			providers[k] = trimmed
		}
	}
	set("Tmdb", row.TmdbID)
	set("Imdb", row.ImdbID)
	set("Tvdb", row.TvdbID)

	return jellyfin.MediaItem{
		Id:             strings.TrimSpace(row.ContentID),
		Name:           row.Title,
		ProductionYear: row.Year,
		DateCreated:    row.AddedAt,
		ProviderIds:    providers,
	}
}

func applyViewerDetail(item *jellyfin.MediaItem, detail *catalogItemDetail) {
	if strings.TrimSpace(item.OriginalTitle) == "" && strings.TrimSpace(detail.OriginalTitle) != "" {
		item.OriginalTitle = strings.TrimSpace(detail.OriginalTitle)
	}
	if strings.TrimSpace(item.Path) == "" {
		for _, p := range detail.FolderPaths {
			if trimmed := strings.TrimSpace(p); trimmed != "" {
				item.Path = trimmed
				break
			}
		}
	}
	if trailers := mapRemoteTrailers(detail.Videos); len(trailers) > 0 {
		item.RemoteTrailers = trailers
	}
	if streams := extractMediaStreams(detail.AudioTracks, detail.Versions, detail.EffectiveAudioLanguage); len(streams) > 0 {
		item.MediaStreams = streams
	}
}

func mapRemoteTrailers(videos []itemVideoInfo) []jellyfin.RemoteTrailer {
	var out []jellyfin.RemoteTrailer
	for _, v := range videos {
		kind := strings.ToLower(strings.TrimSpace(v.Kind))
		if kind != "" && kind != "trailer" && kind != "teaser" {
			continue
		}
		siteKey := strings.TrimSpace(v.SiteKey)
		if siteKey == "" {
			continue
		}
		var u string
		switch strings.ToLower(strings.TrimSpace(v.Site)) {
		case "youtube":
			u = "https://www.youtube.com/watch?v=" + siteKey
		case "vimeo":
			u = "https://vimeo.com/" + siteKey
		default:
			continue
		}
		out = append(out, jellyfin.RemoteTrailer{
			Name: strings.TrimSpace(v.Name),
			Url:  u,
		})
	}
	return out
}

func extractMediaStreams(topTracks []audioTrack, versions []catalogVersion, effectiveLang string) []jellyfin.MediaStream {
	var out []jellyfin.MediaStream
	addTracks := func(tracks []audioTrack) {
		for _, tr := range tracks {
			if norm := language.NormalizeTag(tr.Language); norm != "" {
				out = append(out, jellyfin.MediaStream{
					Type:      "Audio",
					Language:  norm,
					IsDefault: tr.Default,
				})
			}
		}
	}
	addTracks(topTracks)
	for _, v := range versions {
		addTracks(v.AudioTracks)
	}
	if len(out) == 0 {
		if norm := language.NormalizeTag(effectiveLang); norm != "" {
			out = append(out, jellyfin.MediaStream{Type: "Audio", Language: norm, IsDefault: true})
		} else {
			for _, v := range versions {
				if norm := language.NormalizeTag(v.EffectiveAudioLanguage); norm != "" {
					out = append(out, jellyfin.MediaStream{Type: "Audio", Language: norm, IsDefault: true})
					break
				}
			}
		}
	}
	return out
}

func extractCatalogAudioLanguage(topTracks []audioTrack, versions []catalogVersion, effectiveLang string) string {
	item := jellyfin.MediaItem{MediaStreams: extractMediaStreams(topTracks, versions, effectiveLang)}
	return item.PrimaryAudioLanguage()
}

func (c *Client) listAdminCatalogItems(ctx context.Context, itemType string) ([]adminCatalogItem, error) {
	var all []adminCatalogItem
	cursor := ""
	seen := make(map[string]bool)

	for {
		q := url.Values{}
		q.Set("type", itemType)
		q.Set("include_file_paths", "true")
		q.Set("limit", strconv.Itoa(c.pageSize))
		if cursor != "" {
			q.Set("cursor", cursor)
		}

		var page adminCatalogItemsResp
		if err := c.doJSON(ctx, http.MethodGet, "/api/v2/admin/catalog/items", q, nil, nil, &page); err != nil {
			return nil, err
		}
		all = append(all, page.Items...)

		if !page.Page.HasMore {
			break
		}
		next := strings.TrimSpace(page.Page.NextCursor)
		if next == "" || seen[next] || len(page.Items) == 0 {
			return nil, fmt.Errorf("silo /api/v2/admin/catalog/items returned incomplete pagination cursor")
		}
		seen[next] = true
		cursor = next
	}
	return all, nil
}

func (c *Client) listAdminItemFiles(ctx context.Context, itemID string, limitOne bool) ([]adminItemFile, error) {
	var all []adminItemFile
	cursor := ""
	seen := make(map[string]bool)
	limit := c.pageSize
	if limitOne {
		limit = 1
	}

	path := "/api/v2/admin/items/" + url.PathEscape(itemID) + "/files"
	for {
		q := url.Values{}
		q.Set("limit", strconv.Itoa(limit))
		if cursor != "" {
			q.Set("cursor", cursor)
		}

		var page adminItemFilesResp
		if err := c.doJSON(ctx, http.MethodGet, path, q, nil, nil, &page); err != nil {
			return nil, err
		}
		all = append(all, page.Items...)

		if limitOne || !page.Page.HasMore {
			break
		}
		next := strings.TrimSpace(page.Page.NextCursor)
		if next == "" || seen[next] || len(page.Items) == 0 {
			return nil, fmt.Errorf("silo %s returned incomplete pagination cursor", path)
		}
		seen[next] = true
		cursor = next
	}
	return all, nil
}

func (c *Client) fetchViewerItem(ctx context.Context, itemID string) (*catalogItemDetail, error) {
	var detail catalogItemDetail
	if err := c.doViewerJSON(ctx, "/api/v2/catalog/items/"+url.PathEscape(itemID), nil, &detail); err != nil {
		return nil, err
	}
	return &detail, nil
}

func (c *Client) resolveProfileID(ctx context.Context) (string, bool) {
	c.profileMu.Lock()
	if time.Now().Before(c.profileRetryAt) {
		c.profileMu.Unlock()
		return "", false
	}
	if c.profileID != "" {
		pid := c.profileID
		c.profileMu.Unlock()
		return pid, true
	}
	c.profileMu.Unlock()

	var resp profilesResp
	if err := c.doJSON(ctx, http.MethodGet, "/api/v2/profiles", nil, nil, nil, &resp); err != nil {
		var apiErr *jellyfin.APIError
		if errors.As(err, &apiErr) && (apiErr.StatusCode == http.StatusUnauthorized || apiErr.StatusCode == http.StatusForbidden) {
			c.profileMu.Lock()
			c.profileRetryAt = time.Now().Add(5 * time.Minute)
			c.profileMu.Unlock()
		}
		return "", false
	}

	picked := ""
	for _, p := range resp.Items {
		id := strings.TrimSpace(p.ID)
		if id == "" {
			continue
		}
		if p.IsPrimary {
			picked = id
			break
		}
		if picked == "" {
			picked = id
		}
	}

	c.profileMu.Lock()
	defer c.profileMu.Unlock()
	if picked == "" {
		c.profileRetryAt = time.Now().Add(5 * time.Minute)
		return "", false
	}
	c.profileID = picked
	return picked, true
}

func (c *Client) doViewerJSON(ctx context.Context, path string, query url.Values, out any) error {
	pid, ok := c.resolveProfileID(ctx)
	if !ok {
		return errors.New("silo viewer api unavailable")
	}
	headers := map[string]string{"X-Profile-Id": pid}
	err := c.doJSON(ctx, http.MethodGet, path, query, nil, headers, out)
	if err != nil {
		var apiErr *jellyfin.APIError
		if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound {
			return jellyfin.ErrNotFound
		}
		return err
	}
	return nil
}

func (c *Client) doJSON(ctx context.Context, method, path string, query url.Values, body []byte, extraHeaders map[string]string, out any) error {
	endpoint := c.baseURL + path
	if len(query) > 0 {
		endpoint += "?" + query.Encode()
	}

	for attempt := 0; attempt <= maxRateLimitRetries; attempt++ {
		if err := c.waitRateLimit(ctx); err != nil {
			return fmt.Errorf("request %s %s: %w", method, path, err)
		}

		var reader io.Reader
		if len(body) > 0 {
			reader = bytes.NewReader(body)
		}
		req, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
		if err != nil {
			return fmt.Errorf("build request %s %s: %s", method, path, c.redactor.Error(err))
		}
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
		req.Header.Set("Accept", "application/json")
		if len(body) > 0 {
			req.Header.Set("Content-Type", "application/json")
		}
		for k, v := range extraHeaders {
			req.Header.Set(k, v)
		}

		resp, err := c.httpClient.Do(req)
		if err != nil {
			return fmt.Errorf("request %s %s: %s", method, path, c.redactor.Error(err))
		}

		respBody, readErr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		resp.Body.Close()
		if readErr != nil {
			return fmt.Errorf("read response %s %s: %s", method, path, c.redactor.Error(readErr))
		}

		if resp.StatusCode == http.StatusTooManyRequests && attempt < maxRateLimitRetries {
			delay := parseRetryAfter(resp.Header.Get("Retry-After"), attempt)
			c.noteRateLimit(delay)
			continue
		}

		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			snippet := strings.TrimSpace(c.redactor.String(string(respBody)))
			if len(snippet) > 512 {
				snippet = snippet[:512]
			}
			return &jellyfin.APIError{
				Server:     "silo",
				StatusCode: resp.StatusCode,
				Method:     method,
				Path:       path,
				Body:       snippet,
			}
		}

		if out == nil {
			return nil
		}
		if len(bytes.TrimSpace(respBody)) == 0 {
			return fmt.Errorf("empty response body from silo %s %s", method, path)
		}
		if err := json.Unmarshal(respBody, out); err != nil {
			return fmt.Errorf("decode response %s %s: %s", method, path, c.redactor.Error(err))
		}
		return nil
	}
	return fmt.Errorf("request %s %s: exceeded rate-limit retries", method, path)
}

func (c *Client) noteRateLimit(delay time.Duration) {
	until := time.Now().Add(delay)
	c.rateLimitMu.Lock()
	if until.After(c.rateLimitUntil) {
		c.rateLimitUntil = until
	}
	c.rateLimitMu.Unlock()
}

func (c *Client) waitRateLimit(ctx context.Context) error {
	c.rateLimitMu.Lock()
	until := c.rateLimitUntil
	c.rateLimitMu.Unlock()

	wait := time.Until(until)
	if wait <= 0 {
		return nil
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func parseRetryAfter(header string, attempt int) time.Duration {
	header = strings.TrimSpace(header)
	var d time.Duration
	if header != "" {
		if secs, err := strconv.Atoi(header); err == nil {
			if secs <= 0 {
				d = 250 * time.Millisecond
			} else {
				d = time.Duration(secs) * time.Second
			}
		} else if t, err := http.ParseTime(header); err == nil {
			d = time.Until(t)
		}
	}
	if d <= 0 {
		d = defaultRateLimitDelay << attempt
	}
	if d < 100*time.Millisecond {
		d = 100 * time.Millisecond
	}
	if d > maxRateLimitDelay {
		d = maxRateLimitDelay
	}
	return d
}

func firstVersionFilePath(versions []adminCatalogVersion) string {
	for _, v := range versions {
		if p := strings.TrimSpace(v.FilePath); p != "" {
			return p
		}
	}
	return ""
}

func deriveSeriesDirFromFiles(files []adminItemFile) string {
	for _, f := range files {
		fp := strings.TrimSpace(f.FilePath)
		if fp == "" {
			continue
		}
		var roots []string
		if root := strings.TrimSpace(f.ObservedRootPath); root != "" {
			roots = []string{root}
		}
		if dir := library.DeriveSeriesDirFromEpisode(fp, roots); dir != "" {
			return dir
		}
	}
	return ""
}

func defaultIfEmpty(v, def string) string {
	if strings.TrimSpace(v) == "" {
		return def
	}
	return v
}
