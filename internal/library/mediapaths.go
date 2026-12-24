package library

import "strings"

// ParentDir returns the parent directory of a Unix or Windows path string without relying on host OS separators.
func ParentDir(p string) string {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return ""
	}
	trimmed = strings.TrimRight(trimmed, `/\`)
	if trimmed == "" {
		return "/"
	}
	idx := strings.LastIndexAny(trimmed, `/\`)
	if idx < 0 {
		return ""
	}
	if idx == 0 {
		return trimmed[:1]
	}
	parent := trimmed[:idx]
	// Preserve Windows drive root (e.g. "D:\" or "D:/").
	if len(parent) == 2 && parent[1] == ':' {
		return trimmed[:idx+1]
	}
	return parent
}

// BaseName returns the final path segment of a Unix or Windows path string.
func BaseName(p string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(p), `/\`)
	if trimmed == "" {
		return ""
	}
	idx := strings.LastIndexAny(trimmed, `/\`)
	if idx < 0 {
		return trimmed
	}
	return trimmed[idx+1:]
}

// SameDir compares two directory paths across slash styles, treating Windows-style paths case-insensitively.
func SameDir(a, b string) bool {
	na := normalizeComparableDir(a)
	nb := normalizeComparableDir(b)
	if na == "" || nb == "" {
		return false
	}
	if strings.EqualFold(na, nb) && (isWindowsStylePath(a) || isWindowsStylePath(b)) {
		return true
	}
	return na == nb
}

// DeriveSeriesDirFromEpisode infers the series root directory from an episode file path and library root paths.
func DeriveSeriesDirFromEpisode(epFile string, sectionRoots []string) string {
	epDir := ParentDir(epFile)
	if epDir == "" {
		return ""
	}
	epParent := ParentDir(epDir)
	epGrandParent := ParentDir(epParent)
	for _, root := range sectionRoots {
		if epParent != "" && SameDir(epParent, root) {
			return epDir
		}
		if epGrandParent != "" && SameDir(epGrandParent, root) {
			return epParent
		}
	}
	if epParent != "" && looksLikeSeasonDir(BaseName(epDir)) {
		return epParent
	}
	return epDir
}

func looksLikeSeasonDir(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	return lower == "specials" || strings.HasPrefix(lower, "season")
}

func normalizeComparableDir(p string) string {
	s := strings.TrimSpace(p)
	if s == "" {
		return ""
	}
	s = strings.ReplaceAll(s, `\`, "/")
	if s == "/" {
		return "/"
	}
	s = strings.TrimRight(s, "/")
	if len(s) == 2 && s[1] == ':' {
		return s + "/"
	}
	return s
}

func isWindowsStylePath(p string) bool {
	s := strings.TrimSpace(p)
	return strings.ContainsRune(s, '\\') || (len(s) >= 2 && s[1] == ':')
}
