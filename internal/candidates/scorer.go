package candidates

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/sajadabedi/reeleel/internal/language"
)

const (
	// LanguageSourceNative indicates the trailer itself is in the matched language.
	LanguageSourceNative = "native"
	// LanguageSourceAudioTrack indicates a multi-language video contains an audio track in the matched language.
	LanguageSourceAudioTrack = "audio_track"
)

// MediaContext identifies the Jellyfin item being matched against trailer candidates.
type MediaContext struct {
	ID                 string
	Name               string
	OriginalTitle      string
	SeriesName         string
	SeasonNumber       *int
	Type               string
	ProductionYear     int
	PreferredLanguages []string
	StrictLanguage     bool
	UnresolvedOriginal bool
}

// ScoreReason explains one positive, negative, or rejection rule applied to a candidate.
type ScoreReason struct {
	Code   string `json:"code"`
	Delta  int    `json:"delta"`
	Detail string `json:"detail"`
}

// ScoreResult is the deterministic output of ScoreCandidate.
type ScoreResult struct {
	Score                 int           `json:"score"`
	Rejected              bool          `json:"rejected"`
	RejectReason          string        `json:"reject_reason,omitempty"`
	Reasons               []ScoreReason `json:"reasons"`
	MatchedLanguage       string        `json:"matched_language,omitempty"`
	MatchedLanguageSource string        `json:"matched_language_source,omitempty"`
	SelectedAudioLanguage string        `json:"selected_audio_language,omitempty"`
}

// Candidate combines discovery source metadata and yt-dlp probe metadata.
type Candidate struct {
	URL                   string        `json:"url"`
	VideoID               string        `json:"video_id,omitempty"`
	Provider              string        `json:"provider,omitempty"`
	TrailerKey            string        `json:"trailer_key,omitempty"`
	Sources               []string      `json:"sources"`
	RemoteName            string        `json:"remote_name,omitempty"`
	TMDBType              string        `json:"tmdb_type,omitempty"`
	TMDBOfficial          bool          `json:"tmdb_official,omitempty"`
	TMDBLanguage          string        `json:"tmdb_language,omitempty"`
	TMDBSize              int           `json:"tmdb_size,omitempty"`
	Title                 string        `json:"title,omitempty"`
	Channel               string        `json:"channel,omitempty"`
	Uploader              string        `json:"uploader,omitempty"`
	Duration              float64       `json:"duration,omitempty"`
	Thumbnail             string        `json:"thumbnail,omitempty"`
	Availability          string        `json:"availability,omitempty"`
	Language              string        `json:"language,omitempty"`
	AudioLanguages        []string      `json:"audio_languages,omitempty"`
	MatchedLanguage       string        `json:"matched_language,omitempty"`
	MatchedLanguageSource string        `json:"matched_language_source,omitempty"`
	SelectedAudioLanguage string        `json:"selected_audio_language,omitempty"`
	IsLive                bool          `json:"is_live,omitempty"`
	LiveStatus            string        `json:"live_status,omitempty"`
	Extractor             string        `json:"extractor,omitempty"`
	MaxHeight             int           `json:"max_height,omitempty"`
	ProbeError            string        `json:"probe_error,omitempty"`
	Score                 int           `json:"score"`
	Rejected              bool          `json:"rejected"`
	RejectReason          string        `json:"reject_reason,omitempty"`
	Reasons               []ScoreReason `json:"reasons,omitempty"`
	Selected              bool          `json:"selected"`
}

var (
	nonAlnumRegex = regexp.MustCompile(`[^\p{L}\p{N}]+`)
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

	seasonKeywordAfterRegex  = regexp.MustCompile(`(?i)(?:^|[^\p{L}\p{N}])(?:season|staffel|saison|temporada|stagione|seizoen|sezon|сезон)\s*#?\s*0*([1-9]\d?)(?:$|[^\p{L}\p{N}])`)
	seasonShorthandRegex     = regexp.MustCompile(`(?i)\bs0*([1-9]\d?)([.\s_-]*e\d+)?\b`)
	seasonKeywordBeforeRegex = regexp.MustCompile(`(?i)(?:^|[^\p{L}\p{N}])0*([1-9]\d?)(?:st|nd|rd|th|\.)?\s*(?:season|staffel|saison|temporada|stagione|seizoen|sezon|сезон)(?:$|[^\p{L}\p{N}])`)
	seasonCJKPrefixRegex     = regexp.MustCompile(`(?:シーズン|시즌)\s*0*([1-9]\d?)(?:$|\D)`)
	seasonCJKBracketRegex    = regexp.MustCompile(`第\s*0*([1-9]\d?)\s*[期季]`)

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

	officialTrailerPhrases = []string{
		"official trailer",
		"official hd trailer",
		"official theatrical trailer",
		"official final trailer",
		"offizieller trailer",
		"offizieller deutscher trailer",
		"offizieller hd trailer",
		"deutscher trailer",
		"bande annonce officielle",
		"trailer officiel",
		"tráiler oficial",
		"trailer oficial",
		"trailer ufficiale",
		"officiële trailer",
		"officiele trailer",
		"oficjalny zwiastun",
		"официальный трейлер",
		"公式予告",
		"本予告",
		"공식 예고편",
		"메인 예고편",
		"官方預告",
		"官方预告",
		"正式預告",
		"正式预告",
		"تریلر رسمی",
		"تیزر رسمی",
		"الإعلان الرسمي",
		"اعلان رسمي",
		"resmi fragman",
	}

	localizedTrailerWords = []string{
		"tráiler",
		"bande annonce",
		"zwiastun",
		"fragman",
		"voorstukje",
	}

	localizedTrailerSubstrings = []string{
		"трейлер",
		"予告",
		"예고편",
		"預告",
		"预告",
		"تریلر",
		"إعلان",
	}

	nativeTierScores = []int{140, 55, 25, 10}
	audioTierScores  = []int{105, 40, 15, 6}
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
	normOriginalTitle := normalizeText(item.OriginalTitle)
	normSeriesName := normalizeText(item.SeriesName)
	titleWithoutItem := stripItemTitles(normTitle, normItemName, normOriginalTitle, normSeriesName)

	for _, rule := range hardRejectTitleTerms {
		if rule.regex.MatchString(titleWithoutItem) {
			return reject(rule.code, "title matched rejected term ("+rule.code+")")
		}
	}
	if clipRegex.MatchString(titleWithoutItem) && !hasTrailerTitle(titleWithoutItem) {
		return reject("reject_clip", "title indicates a standalone clip rather than a trailer")
	}

	prefs := item.PreferredLanguages
	if len(prefs) == 0 && !item.StrictLanguage && !item.UnresolvedOriginal {
		prefs = language.DefaultLanguages()
	}
	if item.StrictLanguage && len(prefs) == 0 {
		return reject("language_unresolved", "strict language mode enabled, but target language could not be determined for this item")
	}

	nativeIdx, nativePref, nativeCand, nativeLevel := language.BestMatch(prefs, c.Language, c.TMDBLanguage)
	audioIdx, audioPref, audioCand, audioLevel := language.BestMatch(prefs, c.AudioLanguages...)

	if item.StrictLanguage && nativeIdx < 0 && audioIdx < 0 {
		if knownLangs := collectKnownLanguages(c); len(knownLangs) > 0 {
			return reject("language_mismatch", fmt.Sprintf("candidate language (%s) does not match required languages (%s)", strings.Join(knownLangs, ","), strings.Join(prefs, ",")))
		}
		return reject("language_unknown", fmt.Sprintf("candidate language is unknown in strict mode (required: %s)", strings.Join(prefs, ",")))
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

	var matchedLang, matchedSource, selectedAudioLang string
	if len(prefs) > 0 {
		useNative := nativeIdx >= 0 && (audioIdx < 0 || nativeIdx <= audioIdx)
		useAudio := audioIdx >= 0 && !useNative

		if useNative {
			delta := nativeTierScores[min(nativeIdx, len(nativeTierScores)-1)] + regionScoreAdjustment(nativePref, nativeLevel)
			code := "language_preferred"
			if nativeIdx > 0 {
				code = "language_fallback"
			}
			add(code, delta, fmt.Sprintf("matches preferred language %s (%s)", nativePref, nativeCand))
			matchedLang = language.NormalizeTag(nativeCand)
			matchedSource = LanguageSourceNative
			if audioIdx == nativeIdx && audioCand != "" {
				selectedAudioLang = language.NormalizeTag(audioCand)
			} else {
				selectedAudioLang = language.NormalizeTag(nativePref)
			}
		} else if useAudio {
			delta := audioTierScores[min(audioIdx, len(audioTierScores)-1)] + regionScoreAdjustment(audioPref, audioLevel)
			code := "audio_language_preferred"
			if audioIdx > 0 {
				code = "audio_language_fallback"
			}
			add(code, delta, fmt.Sprintf("has audio track matching preferred language %s (%s)", audioPref, audioCand))
			matchedLang = language.NormalizeTag(audioCand)
			matchedSource = LanguageSourceAudioTrack
			selectedAudioLang = matchedLang
		} else if knownLangs := collectKnownLanguages(c); len(knownLangs) > 0 {
			add("language_unmatched", -30, fmt.Sprintf("language (%s) does not match preferred languages (%s)", strings.Join(knownLangs, ","), strings.Join(prefs, ",")))
		}
	}

	if hasOfficialTrailerTitle(normTitle) {
		add("title_official_trailer", 35, "title contains official trailer")
	} else if hasTrailerTitle(normTitle) {
		add("title_trailer", 15, "title contains trailer")
	}

	isSeason := strings.EqualFold(strings.TrimSpace(item.Type), "Season")
	primaryName := normItemName
	if isSeason && normSeriesName != "" {
		primaryName = normSeriesName
	}
	if (primaryName != "" && strings.Contains(normTitle, primaryName)) ||
		(normOriginalTitle != "" && strings.Contains(normTitle, normOriginalTitle)) {
		add("title_matches_item", 15, "title contains item name")
	}

	if isSeason && item.SeasonNumber != nil && *item.SeasonNumber > 0 {
		targetSeason := *item.SeasonNumber
		mentioned := extractMentionedSeasons(stripSeriesFromRawTitle(rawTitle, item.SeriesName, item.OriginalTitle))
		if len(mentioned) == 1 && mentioned[0] == targetSeason {
			add("title_matches_season", 15, fmt.Sprintf("title mentions season %d", targetSeason))
		} else if len(mentioned) > 0 && !slices.Contains(mentioned, targetSeason) {
			add("wrong_season_penalty", -40, fmt.Sprintf("title references a different season than season %d", targetSeason))
		}
	}

	if teaserRegex.MatchString(titleWithoutItem) && !hasOfficialTrailerTitle(titleWithoutItem) {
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
		Score:                 score,
		Rejected:              false,
		Reasons:               reasons,
		MatchedLanguage:       matchedLang,
		MatchedLanguageSource: matchedSource,
		SelectedAudioLanguage: selectedAudioLang,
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
		c.MatchedLanguage = res.MatchedLanguage
		c.MatchedLanguageSource = res.MatchedLanguageSource
		c.SelectedAudioLanguage = res.SelectedAudioLanguage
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

func stripItemTitles(normTitle string, itemTitles ...string) string {
	stripped := normTitle
	for _, t := range itemTitles {
		if utf8.RuneCountInString(t) < 3 {
			continue
		}
		stripped = strings.ReplaceAll(stripped, t, " ")
	}
	return strings.TrimSpace(spaceRegex.ReplaceAllString(stripped, " "))
}

func hasOfficialTrailerTitle(normTitle string) bool {
	for _, phrase := range officialTrailerPhrases {
		if strings.Contains(normTitle, phrase) {
			return true
		}
	}
	return false
}

func hasTrailerTitle(normTitle string) bool {
	if trailerRegex.MatchString(normTitle) {
		return true
	}
	padded := " " + normTitle + " "
	for _, word := range localizedTrailerWords {
		if strings.Contains(padded, " "+word+" ") {
			return true
		}
	}
	for _, sub := range localizedTrailerSubstrings {
		if strings.Contains(normTitle, sub) {
			return true
		}
	}
	return false
}

func regionScoreAdjustment(pref string, level language.MatchLevel) int {
	if language.Region(pref) == "" {
		return 0
	}
	switch level {
	case language.MatchExact:
		return 10
	case language.MatchDifferentRegion:
		return -10
	default:
		return 0
	}
}

func collectKnownLanguages(c Candidate) []string {
	var out []string
	seen := make(map[string]struct{})
	add := func(raw string) {
		formatted := language.NormalizeTag(raw)
		if formatted == "" {
			return
		}
		key := strings.ToLower(formatted)
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		out = append(out, formatted)
	}
	add(c.Language)
	add(c.TMDBLanguage)
	for _, al := range c.AudioLanguages {
		add(al)
	}
	return out
}

func stripSeriesFromRawTitle(rawTitle string, seriesTitles ...string) string {
	out := strings.ToLower(rawTitle)
	for _, title := range seriesTitles {
		if trimmed := strings.ToLower(strings.TrimSpace(title)); utf8.RuneCountInString(trimmed) >= 3 {
			out = strings.ReplaceAll(out, trimmed, " ")
		}
	}
	return out
}

func extractMentionedSeasons(rawTitle string) []int {
	seen := make(map[int]struct{})
	addSeason := func(rawNum string) {
		if n, err := strconv.Atoi(rawNum); err == nil {
			seen[n] = struct{}{}
		}
	}

	for _, re := range []*regexp.Regexp{
		seasonKeywordAfterRegex,
		seasonKeywordBeforeRegex,
		seasonCJKPrefixRegex,
		seasonCJKBracketRegex,
	} {
		for _, match := range re.FindAllStringSubmatch(rawTitle, -1) {
			addSeason(match[1])
		}
	}

	for _, match := range seasonShorthandRegex.FindAllStringSubmatch(rawTitle, -1) {
		if match[2] == "" {
			addSeason(match[1])
		}
	}

	if len(seen) == 0 {
		return nil
	}
	out := make([]int, 0, len(seen))
	for n := range seen {
		out = append(out, n)
	}
	slices.Sort(out)
	return out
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
