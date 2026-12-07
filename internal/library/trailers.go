package library

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
)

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
