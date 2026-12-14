package candidates

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/sajadabedi/reeleel/internal/config"
	"github.com/sajadabedi/reeleel/internal/jellyfin"
	"github.com/sajadabedi/reeleel/internal/language"
)

const maxCandidatesToProbe = 8

// ErrNoSuitableCandidate indicates discovery found no non-rejected trailer candidate.
var ErrNoSuitableCandidate = errors.New("no suitable trailer candidate found")

// SeriesLanguageResolver looks up a series's primary audio language from Jellyfin episodes.
type SeriesLanguageResolver interface {
	GetSeriesAudioLanguage(ctx context.Context, seriesID string) (string, error)
}

// DiscovererOptions configures a Discoverer.
type DiscovererOptions struct {
	Prober           *Prober
	TMDB             *TMDBClient
	SeriesLanguage   SeriesLanguageResolver
	DefaultLanguages []string
	DefaultStrict    bool
}

// DiscoverOptions overrides per-request language and download mode discovery settings.
type DiscoverOptions struct {
	Languages           []string
	StrictLanguage      *bool
	TrailerDownloadMode string
	BeforeProbe         func(ctx context.Context, rawURL string) error
}

// DiscoveryResult bundles ranked candidates and the resolved language parameters used.
type DiscoveryResult struct {
	Candidates        []Candidate
	OriginalLanguage  string
	ResolvedLanguages []string
	StrictLanguage    bool
	YouTubeError      error
}

// Discoverer gathers, probes, and scores trailer candidates for a Jellyfin item.
type Discoverer struct {
	prober           *Prober
	tmdb             *TMDBClient
	seriesLang       SeriesLanguageResolver
	defaultLanguages []string
	defaultStrict    bool
}

// NewDiscoverer creates a Discoverer using prober and optional tmdb client with default English preference.
func NewDiscoverer(prober *Prober, tmdb *TMDBClient) *Discoverer {
	return NewDiscovererWithOptions(DiscovererOptions{
		Prober: prober,
		TMDB:   tmdb,
	})
}

// NewDiscovererWithOptions creates a Discoverer configured with default language preferences and resolvers.
func NewDiscovererWithOptions(opts DiscovererOptions) *Discoverer {
	defaults := append([]string(nil), opts.DefaultLanguages...)
	if len(defaults) == 0 {
		defaults = language.DefaultLanguages()
	} else if normalized, err := language.NormalizeConfigList(defaults); err == nil && len(normalized) > 0 {
		defaults = normalized
	}
	return &Discoverer{
		prober:           opts.Prober,
		tmdb:             opts.TMDB,
		seriesLang:       opts.SeriesLanguage,
		defaultLanguages: defaults,
		defaultStrict:    opts.DefaultStrict,
	}
}

// ResolveLanguages resolves the target language list for item, expanding "original" if configured.
func (d *Discoverer) ResolveLanguages(ctx context.Context, item jellyfin.MediaItem, configured []string) (resolved []string, originalLang string, originalTitle string) {
	originalTitle = strings.TrimSpace(item.OriginalTitle)
	prefs := configured
	if len(prefs) == 0 {
		prefs = d.defaultLanguages
	}

	if language.ContainsOriginal(prefs) {
		if d.tmdb != nil {
			if tmdbID := item.TMDBID(); tmdbID != "" {
				if details, err := d.tmdb.FetchDetails(ctx, item.Type, tmdbID); err == nil {
					if details.OriginalLanguage != "" {
						originalLang = details.OriginalLanguage
					}
					if originalTitle == "" {
						originalTitle = cmp.Or(strings.TrimSpace(details.OriginalTitle), strings.TrimSpace(details.OriginalName))
					}
				}
			}
		}
		if originalLang == "" {
			originalLang = item.PrimaryAudioLanguage()
		}
		itemType := strings.ToLower(strings.TrimSpace(item.Type))
		if originalLang == "" && d.seriesLang != nil && (itemType == "series" || itemType == "season") {
			if sLang, err := d.seriesLang.GetSeriesAudioLanguage(ctx, item.Id); err == nil {
				originalLang = sLang
			}
			if originalLang == "" && itemType == "season" && strings.TrimSpace(item.SeriesId) != "" {
				if sLang, err := d.seriesLang.GetSeriesAudioLanguage(ctx, item.SeriesId); err == nil {
					originalLang = sLang
				}
			}
		}
	}

	resolved = language.ResolvePreferences(prefs, originalLang)
	return resolved, originalLang, originalTitle
}

// Discover collects candidates using the Discoverer's default language configuration and ranks them deterministically.
func (d *Discoverer) Discover(ctx context.Context, item jellyfin.MediaItem) ([]Candidate, error) {
	res, err := d.DiscoverWithOptions(ctx, item, DiscoverOptions{})
	if err != nil {
		return nil, err
	}
	return res.Candidates, nil
}

// DiscoverWithOptions collects candidates from Jellyfin RemoteTrailers and localized TMDb videos,
// probes top metadata via yt-dlp, and ranks them deterministically for the effective language preferences.
func (d *Discoverer) DiscoverWithOptions(ctx context.Context, item jellyfin.MediaItem, opts DiscoverOptions) (DiscoveryResult, error) {
	configured := opts.Languages
	if len(configured) == 0 {
		configured = d.defaultLanguages
	}
	strict := d.defaultStrict
	if opts.StrictLanguage != nil {
		strict = *opts.StrictLanguage
	}

	resolvedLangs, originalLang, originalTitle := d.ResolveLanguages(ctx, item, configured)
	unresolvedOriginal := language.ContainsOriginal(configured) && len(resolvedLangs) == 0

	byKey := make(map[string]int)
	var list []Candidate

	addOrMerge := func(c Candidate) {
		key := c.TrailerKey
		if key == "" {
			key = c.VideoID
		}
		if key == "" {
			key = c.URL
		}
		if idx, exists := byKey[key]; exists {
			existing := &list[idx]
			existing.Sources = mergeUnique(existing.Sources, c.Sources...)
			if existing.Provider == "" {
				existing.Provider = c.Provider
			}
			if existing.TrailerKey == "" {
				existing.TrailerKey = c.TrailerKey
			}
			if existing.RemoteName == "" {
				existing.RemoteName = c.RemoteName
			}
			if c.TMDBOfficial {
				existing.TMDBOfficial = true
			}
			if existing.TMDBType == "" {
				existing.TMDBType = c.TMDBType
			}
			if existing.TMDBLanguage == "" {
				existing.TMDBLanguage = c.TMDBLanguage
			}
			if c.TMDBSize > existing.TMDBSize {
				existing.TMDBSize = c.TMDBSize
			}
			return
		}
		byKey[key] = len(list)
		list = append(list, c)
	}

	for _, rt := range item.RemoteTrailers {
		id, err := IdentifyTrailer(rt.Url)
		if err != nil {
			continue
		}
		addOrMerge(Candidate{
			URL:        id.NormalizedURL,
			VideoID:    id.YouTubeID,
			Provider:   id.Provider,
			TrailerKey: id.CanonicalKey,
			Sources:    []string{"jellyfin"},
			RemoteName: strings.TrimSpace(rt.Name),
		})
	}
	hadJellyfin := len(list) > 0

	if tmdbID := item.TMDBID(); d.tmdb != nil && tmdbID != "" {
		var videos []TMDBVideo
		var err error
		if strings.EqualFold(strings.TrimSpace(item.Type), "Season") {
			if item.IndexNumber != nil && *item.IndexNumber > 0 {
				seasonNum := *item.IndexNumber
				videos, err = d.tmdb.FetchSeasonYouTubeVideos(ctx, tmdbID, seasonNum, resolvedLangs, !strict)
				if err == nil && len(videos) == 0 {
					if seriesVideos, seriesErr := d.tmdb.FetchYouTubeVideos(ctx, "Series", tmdbID, resolvedLangs, !strict); seriesErr == nil {
						for _, v := range seriesVideos {
							if mentioned := extractMentionedSeasons(stripSeriesFromRawTitle(v.Name, item.SeriesName, originalTitle)); len(mentioned) == 1 && mentioned[0] == seasonNum {
								videos = append(videos, v)
							}
						}
					}
				}
			}
		} else {
			videos, err = d.tmdb.FetchYouTubeVideos(ctx, item.Type, tmdbID, resolvedLangs, !strict)
		}

		if err != nil {
			if !hadJellyfin {
				return DiscoveryResult{}, fmt.Errorf("tmdb fallback for %s: %w", item.Id, err)
			}
		} else {
			for _, v := range videos {
				id, normErr := IdentifyTrailer("https://www.youtube.com/watch?v=" + strings.TrimSpace(v.Key))
				if normErr != nil {
					continue
				}
				addOrMerge(Candidate{
					URL:          id.NormalizedURL,
					VideoID:      id.YouTubeID,
					Provider:     id.Provider,
					TrailerKey:   id.CanonicalKey,
					Sources:      []string{"tmdb"},
					RemoteName:   strings.TrimSpace(v.Name),
					TMDBType:     strings.TrimSpace(v.Type),
					TMDBOfficial: v.Official,
					TMDBLanguage: language.CombineISO(v.ISO639_1, v.ISO3166_1),
					TMDBSize:     v.Size,
				})
			}
		}
	}

	prioritizeForProbe(list, resolvedLangs)

	allMode := strings.EqualFold(strings.TrimSpace(opts.TrailerDownloadMode), config.TrailerDownloadModeAll) && hadJellyfin
	limit := len(list)
	if limit > maxCandidatesToProbe {
		limit = maxCandidatesToProbe
	}

	var ytBackoffErr error
	for i := 0; i < len(list); i++ {
		shouldProbe := i < limit || (allMode && hasSource(list[i].Sources, "jellyfin"))
		if !shouldProbe {
			list[i].ProbeError = "skipped probe beyond candidate cap"
			continue
		}
		if d.prober == nil {
			continue
		}
		isYT := IsYouTubeURL(list[i].URL)
		if isYT {
			if ytBackoffErr != nil {
				list[i].ProbeError = ytBackoffErr.Error()
				continue
			}
			if opts.BeforeProbe != nil {
				if bpErr := opts.BeforeProbe(ctx, list[i].URL); bpErr != nil {
					ytBackoffErr = bpErr
					list[i].ProbeError = bpErr.Error()
					continue
				}
			}
		}
		meta, err := d.prober.Probe(ctx, list[i].URL)
		if err != nil {
			list[i].ProbeError = err.Error()
			if isYT && (errors.Is(err, ErrYouTubeBotBlocked) || errors.Is(err, ErrYouTubeRateLimited)) {
				ytBackoffErr = err
			}
			continue
		}
		if list[i].VideoID == "" && IsYouTubeURL(list[i].URL) && meta.ID != "" {
			if vid, ok := ExtractYouTubeID(meta.ID); ok {
				list[i].VideoID = vid
			}
		}
		list[i].Title = meta.Title
		list[i].Channel = meta.Channel
		list[i].Uploader = meta.Uploader
		list[i].Duration = meta.Duration
		list[i].Thumbnail = meta.Thumbnail
		list[i].Availability = meta.Availability
		list[i].Language = meta.Language
		list[i].AudioLanguages = meta.AudioLanguages
		list[i].IsLive = meta.IsLive
		list[i].LiveStatus = meta.LiveStatus
		list[i].Extractor = meta.Extractor
		list[i].MaxHeight = meta.MaxHeight
	}

	mctx := MediaContext{
		ID:                 item.Id,
		Name:               item.Name,
		OriginalTitle:      originalTitle,
		SeriesName:         item.SeriesName,
		SeasonNumber:       item.IndexNumber,
		Type:               item.Type,
		ProductionYear:     item.ProductionYear,
		PreferredLanguages: resolvedLangs,
		StrictLanguage:     strict,
		UnresolvedOriginal: unresolvedOriginal,
	}
	ranked := RankCandidates(mctx, list)
	if allMode {
		hasSelectedJellyfin := false
		for i := range ranked {
			if !ranked[i].Rejected && hasSource(ranked[i].Sources, "jellyfin") {
				hasSelectedJellyfin = true
				break
			}
		}
		if hasSelectedJellyfin {
			for i := range ranked {
				ranked[i].Selected = !ranked[i].Rejected && hasSource(ranked[i].Sources, "jellyfin")
			}
		}
	}
	return DiscoveryResult{
		Candidates:        ranked,
		OriginalLanguage:  originalLang,
		ResolvedLanguages: resolvedLangs,
		StrictLanguage:    strict,
		YouTubeError:      ytBackoffErr,
	}, nil
}

// SelectBest picks the single selected candidate from ranked results.
func SelectBest(ranked []Candidate) (Candidate, error) {
	for _, c := range ranked {
		if c.Selected && !c.Rejected {
			return c, nil
		}
	}
	return Candidate{}, ErrNoSuitableCandidate
}

func mergeUnique(existing []string, extras ...string) []string {
	seen := make(map[string]struct{}, len(existing)+len(extras))
	out := make([]string, 0, len(existing)+len(extras))
	for _, s := range existing {
		if _, ok := seen[s]; !ok {
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	for _, s := range extras {
		if _, ok := seen[s]; !ok {
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	return out
}

func prioritizeForProbe(list []Candidate, preferred []string) {
	if len(list) <= 1 {
		return
	}
	sort.SliceStable(list, func(i, j int) bool {
		a, b := list[i], list[j]
		ba, pa, la := preProbeRank(a, preferred)
		bb, pb, lb := preProbeRank(b, preferred)
		if ba != bb {
			return ba < bb
		}
		if pa != pb {
			return pa < pb
		}
		if la != lb {
			return la > lb
		}
		ta := strings.EqualFold(strings.TrimSpace(a.TMDBType), "Trailer")
		tb := strings.EqualFold(strings.TrimSpace(b.TMDBType), "Trailer")
		if ta != tb {
			return ta
		}
		if a.TMDBOfficial != b.TMDBOfficial {
			return a.TMDBOfficial
		}
		return a.TMDBSize > b.TMDBSize
	})
}

func preProbeRank(c Candidate, preferred []string) (bucket int, prefIdx int, matchLevel language.MatchLevel) {
	switch strings.ToLower(strings.TrimSpace(c.TMDBType)) {
	case "clip", "featurette", "behind the scenes", "bloopers":
		return 5, len(preferred), language.MatchNone
	}

	idx, _, _, lvl := language.BestMatch(preferred, c.TMDBLanguage)
	if idx == 0 {
		return 0, idx, lvl
	}
	if slices.Contains(c.Sources, "jellyfin") {
		if idx < 0 {
			idx = len(preferred)
		}
		return 1, idx, lvl
	}
	if idx > 0 {
		return 2, idx, lvl
	}
	if c.TMDBLanguage == "" {
		return 3, len(preferred), language.MatchNone
	}
	return 4, len(preferred), language.MatchNone
}
