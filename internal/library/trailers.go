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

var supportedSidecarExts = map[string]struct{}{
	".srt":  {},
	".vtt":  {},
	".ass":  {},
	".ssa":  {},
	".sub":  {},
	".idx":  {},
	".sup":  {},
	".nfo":  {},
	".jpg":  {},
	".jpeg": {},
	".png":  {},
	".webp": {},
	".tbn":  {},
	".bif":  {},
}

var supportedImageSidecarExts = map[string]struct{}{
	".jpg":  {},
	".jpeg": {},
	".png":  {},
	".webp": {},
	".tbn":  {},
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

// DetectInlineTrailers finds Jellyfin-compatible local trailer files placed directly inside
// mediaDir (excluding files already inside trailer subdirectories, hidden/temp files, and directories).
func DetectInlineTrailers(mediaDir string) ([]string, error) {
	entries, err := os.ReadDir(mediaDir)
	if err != nil {
		return nil, err
	}

	var found []string
	for _, entry := range entries {
		name := entry.Name()
		if isIgnoredEntry(name) || entry.IsDir() {
			continue
		}
		fullPath := filepath.Join(mediaDir, name)
		if isSymlinkDir(fullPath, entry) {
			continue
		}
		if isTrailerFile(name) {
			found = append(found, fullPath)
		}
	}

	sort.Strings(found)
	return found, nil
}

// DetectTrailerSidecars finds non-video sidecar files (subtitles, metadata, images) in mediaDir
// belonging specifically to trailerPath without matching main feature sidecars or longer inline trailer stems.
func DetectTrailerSidecars(mediaDir, trailerPath string) ([]string, error) {
	base := filepath.Base(trailerPath)
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	if stem == "" {
		return nil, nil
	}

	entries, err := os.ReadDir(mediaDir)
	if err != nil {
		return nil, err
	}

	var longerTrailerStems []string
	for _, entry := range entries {
		name := entry.Name()
		if name == base || isIgnoredEntry(name) || entry.IsDir() {
			continue
		}
		if isSymlinkDir(filepath.Join(mediaDir, name), entry) || !isTrailerFile(name) {
			continue
		}
		otherStem := strings.TrimSuffix(name, filepath.Ext(name))
		if len(otherStem) > len(stem) && !strings.EqualFold(otherStem, stem) {
			longerTrailerStems = append(longerTrailerStems, otherStem)
		}
	}

	var found []string
	for _, entry := range entries {
		name := entry.Name()
		if name == base || isIgnoredEntry(name) || entry.IsDir() {
			continue
		}
		fullPath := filepath.Join(mediaDir, name)
		if isSymlinkDir(fullPath, entry) || isSupportedVideoFile(name) {
			continue
		}
		entryExt := filepath.Ext(name)
		lowerExt := strings.ToLower(entryExt)
		if _, ok := supportedSidecarExts[lowerExt]; !ok {
			continue
		}
		entryStem := strings.TrimSuffix(name, entryExt)
		_, isImage := supportedImageSidecarExts[lowerExt]
		if !matchesSidecarStem(entryStem, stem, isImage) {
			continue
		}
		claimedByLonger := false
		for _, otherStem := range longerTrailerStems {
			if matchesSidecarStem(entryStem, otherStem, isImage) {
				claimedByLonger = true
				break
			}
		}
		if !claimedByLonger {
			found = append(found, fullPath)
		}
	}

	sort.Strings(found)
	return found, nil
}

func isSymlinkDir(fullPath string, entry os.DirEntry) bool {
	if entry.Type()&os.ModeSymlink == 0 {
		return false
	}
	info, err := os.Stat(fullPath)
	return err == nil && info.IsDir()
}

func matchesSidecarStem(entryStem, stem string, isImage bool) bool {
	if strings.EqualFold(entryStem, stem) {
		return true
	}
	for i := 0; i < len(entryStem); i++ {
		if entryStem[i] == '.' && strings.EqualFold(entryStem[:i], stem) {
			return true
		}
	}
	if isImage {
		for _, suffix := range []string{"-thumb", "-poster", "-fanart"} {
			if strings.EqualFold(entryStem, stem+suffix) {
				return true
			}
		}
	}
	return false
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
	tok := match[1]
	if !strings.HasPrefix(tok, "youtube-") {
		tok = strings.ToLower(tok)
	}
	return tok, true
}

// BuildTrailerFilename formats a safe destination filename. When allowMultiple is true and fileToken
// is non-empty, it produces "<sanitized label> [<fileToken>].<ext>" capped to 255 UTF-8 bytes;
// otherwise it returns defaultFilename.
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

	// Reserve room for any extension swap (e.g. .mpeg/.webm) so the final filename stays <= 255 bytes.
	maxExtBytes := max(len(ext), 5)
	maxLabelBytes := min(180, 255-len(" [")-len(token)-len("]")-maxExtBytes)
	if maxLabelBytes < 1 {
		maxLabelBytes = 1
	}

	label := sanitizeTrailerLabel(trailerName, maxLabelBytes)
	if label == "" {
		label = sanitizeTrailerLabel(defaultStem, maxLabelBytes)
	}
	if label == "" {
		label = sanitizeTrailerLabel("Trailer", maxLabelBytes)
	}
	return fmt.Sprintf("%s [%s]%s", label, token, ext)
}

func sanitizeTrailerLabel(raw string, maxBytes int) string {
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

	var trunc strings.Builder
	runeCount := 0
	for _, r := range cleaned {
		if runeCount >= 80 {
			break
		}
		rBytes := len(string(r))
		if maxBytes > 0 && trunc.Len()+rBytes > maxBytes {
			break
		}
		trunc.WriteRune(r)
		runeCount++
	}
	cleaned = trunc.String()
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
