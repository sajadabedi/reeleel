package candidates

import (
	"math"
	"regexp"
	"sort"
	"strings"
)

// MediaContext identifies the Jellyfin item being matched against trailer candidates.
type MediaContext struct {
	ID             string
	Name           string
	Type           string
	ProductionYear int
}

// ScoreReason explains one positive, negative, or rejection rule applied to a candidate.
type ScoreReason struct {
	Code   string `json:"code"`
	Delta  int    `json:"delta"`
	Detail string `json:"detail"`
}

// ScoreResult is the deterministic output of ScoreCandidate.
type ScoreResult struct {
	Score        int           `json:"score"`
	Rejected     bool          `json:"rejected"`
	RejectReason string        `json:"reject_reason,omitempty"`
	Reasons      []ScoreReason `json:"reasons"`
}

// Candidate combines discovery source metadata and yt-dlp probe metadata.
type Candidate struct {
	URL            string        `json:"url"`
	VideoID        string        `json:"video_id,omitempty"`
	Sources        []string      `json:"sources"`
	RemoteName     string        `json:"remote_name,omitempty"`
	TMDBType       string        `json:"tmdb_type,omitempty"`
	TMDBOfficial   bool          `json:"tmdb_official,omitempty"`
	TMDBLanguage   string        `json:"tmdb_language,omitempty"`
	TMDBSize       int           `json:"tmdb_size,omitempty"`
	Title          string        `json:"title,omitempty"`
	Channel        string        `json:"channel,omitempty"`
	Uploader       string        `json:"uploader,omitempty"`
	Duration       float64       `json:"duration,omitempty"`
	Thumbnail      string        `json:"thumbnail,omitempty"`
	Availability   string        `json:"availability,omitempty"`
	Language       string        `json:"language,omitempty"`
	IsLive         bool          `json:"is_live,omitempty"`
	LiveStatus     string        `json:"live_status,omitempty"`
	Extractor      string        `json:"extractor,omitempty"`
	MaxHeight      int           `json:"max_height,omitempty"`
	ProbeError     string        `json:"probe_error,omitempty"`
	Score          int           `json:"score"`
	Rejected       bool          `json:"rejected"`
	RejectReason   string        `json:"reject_reason,omitempty"`
	Reasons        []ScoreReason `json:"reasons,omitempty"`
	Selected       bool          `json:"selected"`
}

var (
	nonAlnumRegex = regexp.MustCompile(`[^a-z0-9]+`)
	spaceRegex    = regexp.MustCompile(`\s+`)

	hardRejectTitleTerms = []struct {
		code  string
		regex *regexp.Regexp
	}{
		{code: "reject_reaction", regex: regexp.MustCompile(`\breactions?\b`)},
		{code: "reject_review", regex: regexp.MustCompile(`\breviews?\b`)},
		{code: "reject_fan_trailer", regex: regexp.MustCompile(`\bfan[\s_-]*(made|trailer|edit)\b`)},
		{code: "reject_concept_trailer", regex: regexp.MustCompile(`\bconcept\s+trailer\b`)},
		{code: "reject_breakdown", regex: regexp.MustCompile(`\bbreakdown\b`)},
		{code: "reject_analysis", regex: regexp.MustCompile(`\banalysis\b`)},
		{code: "reject_parody", regex: regexp.MustCompile(`\bparody\b`)},
		{code: "reject_spoof", regex: regexp.MustCompile(`\bspoof\b`)},
		{code: "reject_ending_explained", regex: regexp.MustCompile(`\bending\s+explained\b`)},
		{code: "reject_full_movie", regex: regexp.MustCompile(`\bfull\s+movie\b`)},
		{code: "reject_interview", regex: regexp.MustCompile(`\binterviews?\b`)},
		{code: "reject_behind_the_scenes", regex: regexp.MustCompile(`\bbehind\s+the\s+scenes\b`)},
		{code: "reject_featurette", regex: regexp.MustCompile(`\bfeaturettes?\b`)},
	}

	clipRegex    = regexp.MustCompile(`\bclips?\b`)
	trailerRegex = regexp.MustCompile(`\btrailers?\b`)
	teaserRegex  = regexp.MustCompile(`\bteasers?\b`)
	tvSpotRegex  = regexp.MustCompile(`\btv\s+spots?\b`)

	knownStudioChannels = []string{
		"warner bros",
		"universal pictures",
		"sony pictures",
		"paramount pictures",
		"walt disney",
		"disney",
		"20th century",
		"marvel entertainment",
		"pixar",
		"a24",
		"lionsgate",
		"focus features",
		"searchlight pictures",
		"mgm",
		"metro goldwyn mayer",
		"miramax",
		"neon",
		"mubi",
		"netflix",
		"hbo",
		"prime video",
		"amazon mgm",
		"apple tv",
		"bbc",
		"studiocanal",
		"dreamworks",
		"illumination",
		"blumhouse",
		"dc",
		"star wars",
		"crunchyroll",
		"peacock",
		"hulu",
		"fx networks",
		"amc",
		"showtime",
		"starz",
		"rotten tomatoes trailers",
		"movieclips trailers",
		"ign",
		"blender",
		"blender foundation",
	}
)

// ScoreCandidate computes a deterministic, explainable score and rejection status for c.
func ScoreCandidate(item MediaContext, c Candidate) ScoreResult {
	var reasons []ScoreReason
	reject := func(code, detail string) ScoreResult {
		reasons = append(reasons, ScoreReason{Code: code, Delta: 0, Detail: detail})
		return ScoreResult{
			Score:        -1000,
			Rejected:     true,
			RejectReason: detail,
			Reasons:      reasons,
		}
	}

	if strings.TrimSpace(c.ProbeError) != "" {
		return reject("probe_failed", "metadata probe failed: "+c.ProbeError)
	}

	avail := strings.ToLower(strings.TrimSpace(c.Availability))
	switch avail {
	case "private", "premium_only", "subscriber_only", "needs_auth", "unavailable":
		return reject("unavailable", "video availability is "+avail)
	}

	liveStatus := strings.ToLower(strings.TrimSpace(c.LiveStatus))
	if c.IsLive || liveStatus == "is_live" || liveStatus == "is_upcoming" || liveStatus == "post_live" {
		return reject("live_or_upcoming", "live streams and upcoming premieres are not valid trailers")
	}

	if c.Duration > 0 {
		if c.Duration < 15 {
			return reject("too_short", "duration under 15 seconds")
		}
		if c.Duration > 600 {
			return reject("too_long", "duration exceeds 10 minutes")
		}
	}

	tmdbType := strings.ToLower(strings.TrimSpace(c.TMDBType))
	switch tmdbType {
	case "clip", "featurette", "behind the scenes", "bloopers":
		return reject("tmdb_non_trailer", "TMDb video type is "+c.TMDBType)
	}

	rawTitle := strings.TrimSpace(c.Title)
	if rawTitle == "" {
		rawTitle = strings.TrimSpace(c.RemoteName)
	}
	normTitle := normalizeText(rawTitle)
	normItemName := normalizeText(item.Name)
	titleWithoutItem := stripItemTitle(normTitle, normItemName)

	for _, rule := range hardRejectTitleTerms {
		if rule.regex.MatchString(titleWithoutItem) {
			return reject(rule.code, "title matched rejected term ("+rule.code+")")
		}
	}
	if clipRegex.MatchString(titleWithoutItem) && !trailerRegex.MatchString(titleWithoutItem) {
		return reject("reject_clip", "title indicates a standalone clip rather than a trailer")
	}

	score := 0
	add := func(code string, delta int, detail string) {
		score += delta
		reasons = append(reasons, ScoreReason{Code: code, Delta: delta, Detail: detail})
	}

	if c.TMDBOfficial {
		add("tmdb_official", 40, "marked official in TMDb")
	}
	if tmdbType == "trailer" {
		add("tmdb_type_trailer", 30, "TMDb type is Trailer")
	} else if tmdbType == "teaser" {
		add("tmdb_type_teaser", -20, "TMDb type is Teaser")
	}

	lang := strings.ToLower(strings.TrimSpace(c.Language))
	if lang == "" {
		lang = strings.ToLower(strings.TrimSpace(c.TMDBLanguage))
	}
	if lang != "" {
		if lang == "en" || strings.HasPrefix(lang, "en-") || strings.HasPrefix(lang, "en_") {
			add("language_english", 20, "English language ("+lang+")")
		} else if lang != "und" && lang != "zxx" {
			add("language_non_english", -15, "non-English language ("+lang+")")
		}
	}

	if strings.Contains(normTitle, "official trailer") ||
		strings.Contains(normTitle, "official hd trailer") ||
		strings.Contains(normTitle, "official theatrical trailer") ||
		strings.Contains(normTitle, "official final trailer") {
		add("title_official_trailer", 35, "title contains official trailer")
	} else if trailerRegex.MatchString(normTitle) {
		add("title_trailer", 15, "title contains trailer")
	}

	if normItemName != "" && strings.Contains(normTitle, normItemName) {
		add("title_matches_item", 15, "title contains item name")
	}

	if teaserRegex.MatchString(titleWithoutItem) && !strings.Contains(titleWithoutItem, "official trailer") {
		add("teaser_penalty", -20, "title indicates teaser rather than primary trailer")
	}
	if tvSpotRegex.MatchString(titleWithoutItem) {
		add("tv_spot_penalty", -25, "title indicates TV spot")
	}

	if c.Duration > 0 {
		if c.Duration >= 30 && c.Duration <= 300 {
			add("duration_ideal", 25, "duration is between 30s and 5m")
			if c.Duration >= 60 && c.Duration <= 210 {
				add("duration_sweet_spot", 5, "duration is in 60s-210s sweet spot")
			}
		} else {
			add("duration_marginal", -15, "duration outside 30s-5m window")
		}
	}

	channel := strings.TrimSpace(c.Channel)
	if channel == "" {
		channel = strings.TrimSpace(c.Uploader)
	}
	if isKnownStudioChannel(channel) {
		add("known_studio_channel", 20, "recognized studio/distributor channel: "+channel)
	}

	height := c.MaxHeight
	if height == 0 {
		height = c.TMDBSize
	}
	if height >= 1080 {
		add("quality_1080p_plus", 15, "1080p or higher available")
	} else if height >= 720 {
		add("quality_720p", 8, "720p available")
	} else if height > 0 {
		add("quality_low", -5, "below 720p max resolution")
	}

	for _, src := range c.Sources {
		if src == "jellyfin" {
			add("source_jellyfin", 5, "present in Jellyfin RemoteTrailers")
			break
		}
	}

	return ScoreResult{
		Score:    score,
		Rejected: false,
		Reasons:  reasons,
	}
}

// RankCandidates scores, deterministically sorts, and marks the best non-rejected candidate as Selected.
func RankCandidates(item MediaContext, list []Candidate) []Candidate {
	out := make([]Candidate, len(list))
	for i, c := range list {
		res := ScoreCandidate(item, c)
		c.Score = res.Score
		c.Rejected = res.Rejected
		c.RejectReason = res.RejectReason
		c.Reasons = res.Reasons
		c.Selected = false
		out[i] = c
	}

	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Rejected != b.Rejected {
			return !a.Rejected
		}
		if a.Score != b.Score {
			return a.Score > b.Score
		}
		if a.MaxHeight != b.MaxHeight {
			return a.MaxHeight > b.MaxHeight
		}
		da := math.Abs(a.Duration - 135.0)
		db := math.Abs(b.Duration - 135.0)
		if a.Duration > 0 && b.Duration > 0 && da != db {
			return da < db
		}
		if a.VideoID != b.VideoID {
			return a.VideoID < b.VideoID
		}
		return a.URL < b.URL
	})

	for i := range out {
		if !out[i].Rejected {
			out[i].Selected = true
			break
		}
	}
	return out
}

func normalizeText(s string) string {
	lower := strings.ToLower(strings.TrimSpace(s))
	replaced := nonAlnumRegex.ReplaceAllString(lower, " ")
	return strings.TrimSpace(spaceRegex.ReplaceAllString(replaced, " "))
}

func stripItemTitle(normTitle, normItemName string) string {
	if normItemName == "" || len(normItemName) < 3 {
		return normTitle
	}
	stripped := strings.ReplaceAll(normTitle, normItemName, " ")
	return strings.TrimSpace(spaceRegex.ReplaceAllString(stripped, " "))
}

func isKnownStudioChannel(channel string) bool {
	if channel == "" {
		return false
	}
	norm := normalizeText(channel)
	for _, studio := range knownStudioChannels {
		if norm == studio || strings.Contains(norm, studio) {
			return true
		}
	}
	return false
}
