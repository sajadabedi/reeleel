package candidates

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/sajadabedi/reeleel/internal/jellyfin"
)

const maxCandidatesToProbe = 8

// ErrNoSuitableCandidate indicates discovery found no non-rejected trailer candidate.
var ErrNoSuitableCandidate = errors.New("no suitable trailer candidate found")

// Discoverer gathers, probes, and scores trailer candidates for a Jellyfin item.
type Discoverer struct {
	prober *Prober
	tmdb   *TMDBClient
}

// NewDiscoverer creates a Discoverer using prober and optional tmdb client.
func NewDiscoverer(prober *Prober, tmdb *TMDBClient) *Discoverer {
	return &Discoverer{
		prober: prober,
		tmdb:   tmdb,
	}
}

// Discover collects candidates from Jellyfin RemoteTrailers (and TMDb fallback if empty),
// probes metadata via yt-dlp, and ranks them deterministically.
func (d *Discoverer) Discover(ctx context.Context, item jellyfin.MediaItem) ([]Candidate, error) {
	byKey := make(map[string]int)
	var list []Candidate

	addOrMerge := func(c Candidate) {
		key := c.VideoID
		if key == "" {
			key = c.URL
		}
		if idx, exists := byKey[key]; exists {
			existing := &list[idx]
			existing.Sources = mergeUnique(existing.Sources, c.Sources...)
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
		normURL, vid, err := NormalizeCandidateInput(rt.Url)
		if err != nil {
			continue
		}
		addOrMerge(Candidate{
			URL:        normURL,
			VideoID:    vid,
			Sources:    []string{"jellyfin"},
			RemoteName: strings.TrimSpace(rt.Name),
		})
	}

	if len(list) == 0 && d.tmdb != nil {
		if tmdbID := findProviderID(item.ProviderIds, "tmdb"); tmdbID != "" {
			videos, err := d.tmdb.FetchYouTubeVideos(ctx, item.Type, tmdbID)
			if err != nil {
				return nil, fmt.Errorf("tmdb fallback for %s: %w", item.Id, err)
			}
			for _, v := range videos {
				normURL, vid, normErr := NormalizeCandidateInput(v.Key)
				if normErr != nil {
					continue
				}
				addOrMerge(Candidate{
					URL:          normURL,
					VideoID:      vid,
					Sources:      []string{"tmdb"},
					RemoteName:   strings.TrimSpace(v.Name),
					TMDBType:     strings.TrimSpace(v.Type),
					TMDBOfficial: v.Official,
					TMDBLanguage: strings.TrimSpace(v.ISO639_1),
					TMDBSize:     v.Size,
				})
			}
		}
	}

	limit := len(list)
	if limit > maxCandidatesToProbe {
		limit = maxCandidatesToProbe
	}

	for i := 0; i < limit; i++ {
		if d.prober == nil {
			break
		}
		meta, err := d.prober.Probe(ctx, list[i].URL)
		if err != nil {
			list[i].ProbeError = err.Error()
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
		list[i].IsLive = meta.IsLive
		list[i].LiveStatus = meta.LiveStatus
		list[i].Extractor = meta.Extractor
		list[i].MaxHeight = meta.MaxHeight
	}

	if len(list) > limit {
		for i := limit; i < len(list); i++ {
			list[i].ProbeError = "skipped probe beyond candidate cap"
		}
	}

	mctx := MediaContext{
		ID:             item.Id,
		Name:           item.Name,
		Type:           item.Type,
		ProductionYear: item.ProductionYear,
	}
	return RankCandidates(mctx, list), nil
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

func findProviderID(providers map[string]string, target string) string {
	for k, v := range providers {
		if strings.EqualFold(strings.TrimSpace(k), target) {
			return strings.TrimSpace(v)
		}
	}
	return ""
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
