package library

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode"
)

var trailerFileTokenRegex = regexp.MustCompile(`\[((?:youtube-[A-Za-z0-9_-]{11})|(?:vimeo-\d+)|(?:dailymotion-[A-Za-z0-9]+)|(?:imdb-vi\d+)|(?:url-[0-9a-f]{12}))\]$`)

var supportedVideoExts = map[string]struct{}{
	".mp4":  {},
	".mkv":  {},
	".webm": {},
	".m4v":  {},
	".mov":  {},
	".avi":  {},
	".ts":   {},
	".wmv":  {},
	".flv":  {},
	".mpg":  {},
	".mpeg": {},
}

// DetectLocalTrailers finds existing Jellyfin-compatible local trailer files inside mediaDir.
func DetectLocalTrailers(mediaDir, trailerDirName string) ([]string, error) {
	entries, err := os.ReadDir(mediaDir)
	if err != nil {
		return nil, err
	}

	seen := make(map[string]struct{})
	var found []string
	addPath := func(p string) {
		if _, ok := seen[p]; !ok {
			seen[p] = struct{}{}
			found = append(found, p)
		}
	}

	for _, entry := range entries {
		name := entry.Name()
		if isIgnoredEntry(name) {
			continue
		}

		fullPath := filepath.Join(mediaDir, name)
		isDir := entry.IsDir()
		if entry.Type()&os.ModeSymlink != 0 {
			if info, statErr := os.Stat(fullPath); statErr == nil {
				isDir = info.IsDir()
			}
		}

		if isDir {
			if strings.EqualFold(name, trailerDirName) || strings.EqualFold(name, "trailers") {
				subEntries, subErr := os.ReadDir(fullPath)
				if subErr != nil {
					continue
				}
				for _, sub := range subEntries {
					subName := sub.Name()
					if sub.IsDir() || isIgnoredEntry(subName) {
						continue
					}
					if isSupportedVideoFile(subName) {
						addPath(filepath.Join(fullPath, subName))
					}
				}
			}
			continue
		}

		if isTrailerFile(name) {
			addPath(fullPath)
		}
	}

	sort.Strings(found)
	return found, nil
}

// IsSupportedVideoExtension reports whether ext (with or without leading dot) is a known video container.
func IsSupportedVideoExtension(ext string) bool {
	if ext != "" && !strings.HasPrefix(ext, ".") {
		ext = "." + ext
	}
	_, ok := supportedVideoExts[strings.ToLower(ext)]
	return ok
}

// ExtractTrailerFileToken extracts the embedded provider/video token from a trailer filename
// (e.g., "Official Trailer [youtube-8g18jFHCLXk].mp4" -> "youtube-8g18jFHCLXk").
func ExtractTrailerFileToken(filename string) (string, bool) {
	base := filepath.Base(strings.TrimSpace(filename))
	ext := filepath.Ext(base)
	stem := strings.TrimSpace(strings.TrimSuffix(base, ext))
	match := trailerFileTokenRegex.FindStringSubmatch(stem)
	if len(match) != 2 {
		return "", false
	}
	return match[1], true
}

// BuildTrailerFilename formats a safe destination filename. When allowMultiple is true and fileToken
// is non-empty, it produces "<sanitized label> [<fileToken>].<ext>"; otherwise it returns defaultFilename.
func BuildTrailerFilename(defaultFilename, trailerName, fileToken string, allowMultiple bool) string {
	token := strings.TrimSpace(fileToken)
	if !allowMultiple || token == "" {
		return defaultFilename
	}

	ext := filepath.Ext(defaultFilename)
	if ext == "" {
		ext = ".mp4"
	}
	defaultStem := strings.TrimSpace(strings.TrimSuffix(defaultFilename, filepath.Ext(defaultFilename)))
	if defaultStem == "" {
		defaultStem = "Official Trailer"
	}

	label := sanitizeTrailerLabel(trailerName)
	if label == "" {
		label = sanitizeTrailerLabel(defaultStem)
	}
	if label == "" {
		label = "Official Trailer"
	}
	return fmt.Sprintf("%s [%s]%s", label, token, ext)
}

func sanitizeTrailerLabel(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = trailerFileTokenRegex.ReplaceAllString(s, "")
	s = strings.NewReplacer(
		"/", " - ",
		"\\", " - ",
		":", " - ",
		"|", " - ",
	).Replace(s)

	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			continue
		}
		switch r {
		case '*', '?', '"', '<', '>':
			continue
		default:
			b.WriteRune(r)
		}
	}

	cleaned := strings.Join(strings.Fields(b.String()), " ")
	for strings.Contains(cleaned, "..") {
		cleaned = strings.ReplaceAll(cleaned, "..", " ")
	}
	cleaned = strings.Join(strings.Fields(cleaned), " ")
	cleaned = strings.Trim(cleaned, " .-")

	runes := []rune(cleaned)
	if len(runes) > 80 {
		cleaned = strings.Trim(string(runes[:80]), " .-")
	}
	if cleaned == "" || cleaned == "." || cleaned == ".." {
		return ""
	}
	// Trim any lingering control/space boundaries if truncation split combining characters.
	cleaned = strings.TrimFunc(cleaned, func(r rune) bool {
		return unicode.IsSpace(r) || r == '.' || r == '-'
	})
	if cleaned == "" || cleaned == "." || cleaned == ".." {
		return ""
	}
	return cleaned
}

func isIgnoredEntry(name string) bool {
	if name == "" || strings.HasPrefix(name, ".") {
		return true
	}
	lower := strings.ToLower(name)
	return strings.HasSuffix(lower, ".part") ||
		strings.HasSuffix(lower, ".ytdl") ||
		strings.HasSuffix(lower, ".tmp")
}

func isSupportedVideoFile(name string) bool {
	return IsSupportedVideoExtension(filepath.Ext(name))
}

func isTrailerFile(name string) bool {
	ext := filepath.Ext(name)
	if !IsSupportedVideoExtension(ext) {
		return false
	}
	stem := strings.ToLower(strings.TrimSuffix(name, ext))
	stem = strings.TrimRight(stem, "0123456789")
	if stem == "trailer" {
		return true
	}
	for _, suffix := range []string{"-trailer", ".trailer", "_trailer", " trailer"} {
		if strings.HasSuffix(stem, suffix) {
			return true
		}
	}
	return false
}
