package library

import (
	"fmt"
	"path/filepath"
	"strings"
)

type pathMapping struct {
	source []string
	target string
}

// PathMappings translates Windows drive and UNC prefixes before local validation.
type PathMappings []pathMapping

// ParsePathMappings accepts semicolon-separated Windows source=container destination pairs.
func ParsePathMappings(root, raw string) (PathMappings, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	root = filepath.Clean(root)
	var mappings PathMappings
	for _, entry := range strings.Split(raw, ";") {
		from, to, ok := strings.Cut(entry, "=")
		source := windowsParts(strings.TrimSpace(from))
		target := filepath.Clean(strings.TrimSpace(to))
		if !ok || source == nil || !filepath.IsAbs(target) || (target != root && !isStrictlyWithin(root, target)) {
			return nil, fmt.Errorf("invalid mapping %q: expected a Windows path and an absolute destination at or under %q separated by =", entry, root)
		}
		for _, m := range mappings {
			if len(source) == len(m.source) && matchesPrefix(source, m.source) {
				return nil, fmt.Errorf("duplicate Windows path %q", from)
			}
		}
		mappings = append(mappings, pathMapping{source, target})
	}
	return mappings, nil
}

// Parse independently of the container OS. Keep the two empty UNC components.
func windowsParts(name string) []string {
	name = strings.ReplaceAll(name, `\`, "/")
	start := 1
	if strings.HasPrefix(name, "//") {
		start = 2
	} else if len(name) < 3 || name[1:3] != ":/" || !strings.ContainsRune("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz", rune(name[0])) {
		return nil
	}
	parts := strings.Split(strings.TrimRight(name, "/"), "/")
	if start == 2 && len(parts) < 4 {
		return nil
	}
	for _, part := range parts[start:] {
		if part == "" || part == "." || part == ".." || strings.ContainsAny(part, ":?\x00") {
			return nil
		}
	}
	return parts
}

func matchesPrefix(parts, prefix []string) bool {
	if len(parts) < len(prefix) {
		return false
	}
	for i, p := range prefix {
		if !strings.EqualFold(parts[i], p) {
			return false
		}
	}
	return true
}

// ResolveMediaDir uses the longest matching Windows prefix and preserves suffix casing.
func (mappings PathMappings) ResolveMediaDir(root, itemType, name string) (string, error) {
	if len(mappings) == 0 || (strings.HasPrefix(name, "/") && !strings.HasPrefix(name, "//")) {
		return ResolveMediaDir(root, itemType, name)
	}
	parts := windowsParts(name)
	var best pathMapping
	for _, m := range mappings {
		if len(m.source) > len(best.source) && matchesPrefix(parts, m.source) {
			best = m
		}
	}
	if best.source == nil {
		return "", fmt.Errorf("%w: no valid Windows mapping for %q", ErrPathOutsideRoot, name)
	}
	local := filepath.Join(best.target, strings.Join(parts[len(best.source):], "/"))
	return ResolveMediaDir(root, itemType, local)
}
