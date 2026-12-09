package language

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Original is the special language token resolved from each media item's original language.
const Original = "original"

// ErrInvalidLanguage indicates a malformed or unsupported language tag.
var ErrInvalidLanguage = errors.New("invalid language tag")

var tagPattern = regexp.MustCompile(`^[a-z]{2,3}(-[a-z0-9]{2,8}){0,2}$`)
var regionLettersPattern = regexp.MustCompile(`^[a-z]{2}$`)
var regionDigitsPattern = regexp.MustCompile(`^[0-9]{3}$`)
var scriptPattern = regexp.MustCompile(`^[a-z]{4}$`)

// MatchLevel expresses how closely a candidate language tag matches a preferred language tag.
type MatchLevel int

const (
	MatchNone            MatchLevel = 0
	MatchDifferentRegion MatchLevel = 1
	MatchBase            MatchLevel = 2
	MatchExact           MatchLevel = 3
)

// iso639_2To1 maps common ISO-639-2 bibliographic/terminological 3-letter codes to ISO-639-1 2-letter codes.
var iso639_2To1 = map[string]string{
	"afr": "af",
	"alb": "sq",
	"amh": "am",
	"ara": "ar",
	"arm": "hy",
	"aze": "az",
	"baq": "eu",
	"bel": "be",
	"ben": "bn",
	"bos": "bs",
	"bul": "bg",
	"bur": "my",
	"cat": "ca",
	"chi": "zh",
	"cze": "cs",
	"ces": "cs",
	"cym": "cy",
	"dan": "da",
	"deu": "de",
	"dut": "nl",
	"ell": "el",
	"eng": "en",
	"est": "et",
	"eus": "eu",
	"fas": "fa",
	"fin": "fi",
	"fra": "fr",
	"fre": "fr",
	"geo": "ka",
	"ger": "de",
	"gle": "ga",
	"glg": "gl",
	"gre": "el",
	"guj": "gu",
	"heb": "he",
	"hin": "hi",
	"hrv": "hr",
	"hun": "hu",
	"hye": "hy",
	"ice": "is",
	"ind": "id",
	"isl": "is",
	"ita": "it",
	"jpn": "ja",
	"kan": "kn",
	"kat": "ka",
	"kaz": "kk",
	"khm": "km",
	"kor": "ko",
	"kur": "ku",
	"lat": "la",
	"lav": "lv",
	"lit": "lt",
	"mac": "mk",
	"mal": "ml",
	"mar": "mr",
	"may": "ms",
	"mkd": "mk",
	"mlt": "mt",
	"mon": "mn",
	"msa": "ms",
	"mya": "my",
	"nep": "ne",
	"nld": "nl",
	"nob": "no",
	"nno": "no",
	"nor": "no",
	"pan": "pa",
	"per": "fa",
	"pol": "pl",
	"por": "pt",
	"pus": "ps",
	"ron": "ro",
	"rum": "ro",
	"rus": "ru",
	"sin": "si",
	"slk": "sk",
	"slo": "sk",
	"slv": "sl",
	"spa": "es",
	"sqi": "sq",
	"srp": "sr",
	"swa": "sw",
	"swe": "sv",
	"tam": "ta",
	"tel": "te",
	"tgl": "tl",
	"tha": "th",
	"tur": "tr",
	"ukr": "uk",
	"urd": "ur",
	"uzb": "uz",
	"vie": "vi",
	"wel": "cy",
	"zho": "zh",
}

// DefaultLanguages returns the default preferred trailer language list.
func DefaultLanguages() []string {
	return []string{"en"}
}

// NormalizeTag normalizes a language tag to canonical BCP-47 form (converting ISO-639-2 to ISO-639-1).
// Returns "" for empty, "original", undetermined ("und", "zxx", "mul", "mis"), or syntactically invalid tags.
func NormalizeTag(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.ReplaceAll(s, "_", "-")
	if len(s) > 20 || !tagPattern.MatchString(s) {
		return ""
	}
	parts := strings.Split(s, "-")
	switch parts[0] {
	case "und", "zxx", "mul", "mis":
		return ""
	}
	if mapped, ok := iso639_2To1[parts[0]]; ok {
		parts[0] = mapped
	}
	for i := 1; i < len(parts); i++ {
		sub := parts[i]
		if scriptPattern.MatchString(sub) {
			parts[i] = strings.ToUpper(sub[:1]) + sub[1:]
		} else if regionLettersPattern.MatchString(sub) {
			parts[i] = strings.ToUpper(sub)
		}
	}
	return strings.Join(parts, "-")
}

func parseConfigTag(raw string) (string, error) {
	if strings.EqualFold(strings.TrimSpace(raw), Original) {
		return Original, nil
	}
	if norm := NormalizeTag(raw); norm != "" {
		return norm, nil
	}
	return "", fmt.Errorf("%w: %q", ErrInvalidLanguage, raw)
}

// ParseList parses a comma-separated list of language tags, validating and deduplicating while preserving order.
func ParseList(raw string) ([]string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	return NormalizeConfigList(strings.Split(raw, ","))
}

// NormalizeConfigList validates and deduplicates a slice of configured language tags while preserving order.
func NormalizeConfigList(tags []string) ([]string, error) {
	if len(tags) == 0 {
		return nil, nil
	}
	out := make([]string, 0, len(tags))
	seen := make(map[string]struct{}, len(tags))
	for _, raw := range tags {
		parsed, err := parseConfigTag(raw)
		if err != nil {
			return nil, err
		}
		key := strings.ToLower(parsed)
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, parsed)
	}
	return out, nil
}

// Primary returns the lowercase primary language subtag (before any '-'), or "" if invalid.
func Primary(tag string) string {
	norm := NormalizeTag(tag)
	if idx := strings.IndexByte(norm, '-'); idx >= 0 {
		return norm[:idx]
	}
	return norm
}

// Region returns the lowercase region subtag (2-letter ISO-3166-1 or 3-digit UN M.49) if present, else "".
func Region(tag string) string {
	norm := strings.ToLower(NormalizeTag(tag))
	if norm == "" {
		return ""
	}
	parts := strings.Split(norm, "-")
	for i := 1; i < len(parts); i++ {
		if regionLettersPattern.MatchString(parts[i]) || regionDigitsPattern.MatchString(parts[i]) {
			return parts[i]
		}
	}
	return ""
}

// CombineISO builds a canonical BCP-47 tag from separate ISO-639-1 language and ISO-3166-1 region codes.
func CombineISO(iso639_1, iso3166_1 string) string {
	normLang := NormalizeTag(iso639_1)
	if normLang == "" {
		return ""
	}
	reg := strings.ToLower(strings.TrimSpace(iso3166_1))
	if !strings.Contains(normLang, "-") && regionLettersPattern.MatchString(reg) {
		return normLang + "-" + strings.ToUpper(reg)
	}
	return normLang
}

// ContainsOriginal reports whether any element in langs is the "original" token.
func ContainsOriginal(langs []string) bool {
	for _, l := range langs {
		if strings.EqualFold(strings.TrimSpace(l), Original) {
			return true
		}
	}
	return false
}

// ResolvePreferences expands "original" into originalLang (if known) and deduplicates while preserving order.
func ResolvePreferences(configured []string, originalLang string) []string {
	if len(configured) == 0 {
		return nil
	}
	resolvedOriginal := NormalizeTag(originalLang)
	out := make([]string, 0, len(configured))
	seen := make(map[string]struct{}, len(configured))

	for _, entry := range configured {
		var val string
		if strings.EqualFold(strings.TrimSpace(entry), Original) {
			val = resolvedOriginal
		} else {
			val = NormalizeTag(entry)
		}
		if val == "" {
			continue
		}
		key := strings.ToLower(val)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, val)
	}
	return out
}

// Match compares a preferred language tag against a candidate language tag.
func Match(pref, cand string) MatchLevel {
	pNorm := NormalizeTag(pref)
	cNorm := NormalizeTag(cand)
	if pNorm == "" || cNorm == "" || Primary(pNorm) != Primary(cNorm) {
		return MatchNone
	}
	pReg := Region(pNorm)
	cReg := Region(cNorm)
	if pReg == "" || pReg == cReg {
		return MatchExact
	}
	if cReg == "" {
		return MatchBase
	}
	return MatchDifferentRegion
}

// BestMatch returns the highest-priority preference index and candidate match across candidates.
// If no candidate matches any preferred language, prefIndex is -1 and level is MatchNone.
func BestMatch(preferred []string, candidates ...string) (prefIndex int, matchedPref string, matchedCand string, level MatchLevel) {
	for idx, pref := range preferred {
		bestLevel := MatchNone
		bestCand := ""
		for _, cand := range candidates {
			lvl := Match(pref, cand)
			if lvl > bestLevel {
				bestLevel = lvl
				bestCand = cand
			}
		}
		if bestLevel > MatchNone {
			return idx, pref, bestCand, bestLevel
		}
	}
	return -1, "", "", MatchNone
}
