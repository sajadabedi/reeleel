package library

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

var (
	// ErrUnsupportedItemType indicates an item type that does not receive its own trailer.
	ErrUnsupportedItemType = errors.New("unsupported item type")
	// ErrPathOutsideRoot indicates an item or destination path escapes MEDIA_PATH.
	ErrPathOutsideRoot = errors.New("path is outside media root")
	// ErrMediaDirMissing indicates the resolved media directory does not exist.
	ErrMediaDirMissing = errors.New("media directory not found")
	// ErrSymlinkEscape indicates a symlink points outside MEDIA_PATH or at a protected target.
	ErrSymlinkEscape = errors.New("symlink escapes media root")
)

// ResolveMediaDir validates itemType and itemPath against mediaRoot and returns
// the canonical directory where the item's trailers should live.
func ResolveMediaDir(mediaRoot, itemType, itemPath string) (string, error) {
	normType, err := normalizeItemType(itemType)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(mediaRoot) == "" || !filepath.IsAbs(mediaRoot) {
		return "", fmt.Errorf("%w: media root must be an absolute path", ErrPathOutsideRoot)
	}
	if strings.TrimSpace(itemPath) == "" || !filepath.IsAbs(itemPath) {
		return "", fmt.Errorf("%w: item path must be an absolute path, got %q", ErrPathOutsideRoot, itemPath)
	}

	cleanRoot := filepath.Clean(mediaRoot)
	resolvedRoot, err := filepath.EvalSymlinks(cleanRoot)
	if err != nil {
		return "", fmt.Errorf("resolve media root %q: %w", cleanRoot, err)
	}
	rootInfo, err := os.Stat(resolvedRoot)
	if err != nil || !rootInfo.IsDir() {
		return "", fmt.Errorf("media root %q is not an accessible directory", resolvedRoot)
	}

	cleanItem := filepath.Clean(itemPath)
	if !isStrictlyWithin(cleanRoot, cleanItem) && !isStrictlyWithin(resolvedRoot, cleanItem) {
		return "", fmt.Errorf("%w: %q is not within %q", ErrPathOutsideRoot, cleanItem, cleanRoot)
	}

	candidateDir := cleanItem
	if normType == "Movie" {
		if info, statErr := os.Stat(cleanItem); statErr == nil && info.IsDir() {
			candidateDir = cleanItem
		} else {
			candidateDir = filepath.Dir(cleanItem)
		}
	}

	if candidateDir == cleanRoot || candidateDir == resolvedRoot {
		return "", fmt.Errorf("%w: resolved directory cannot be media root itself", ErrPathOutsideRoot)
	}
	if !isStrictlyWithin(cleanRoot, candidateDir) && !isStrictlyWithin(resolvedRoot, candidateDir) {
		return "", fmt.Errorf("%w: directory %q is outside media root %q", ErrPathOutsideRoot, candidateDir, cleanRoot)
	}

	// Ensure candidateDir itself isn't a symlink escaping outside resolvedRoot.
	if linfo, lerr := os.Lstat(candidateDir); lerr == nil && linfo.Mode()&os.ModeSymlink != 0 {
		resolved, rerr := filepath.EvalSymlinks(candidateDir)
		if rerr != nil || !isStrictlyWithin(resolvedRoot, resolved) {
			return "", fmt.Errorf("%w: %q", ErrSymlinkEscape, candidateDir)
		}
	}

	resolvedDir, err := filepath.EvalSymlinks(candidateDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("%w: %q", ErrMediaDirMissing, candidateDir)
		}
		return "", fmt.Errorf("resolve media directory %q: %w", candidateDir, err)
	}
	dirInfo, err := os.Stat(resolvedDir)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrMediaDirMissing, err)
	}
	if !dirInfo.IsDir() {
		return "", fmt.Errorf("%w: %q is not a directory", ErrMediaDirMissing, resolvedDir)
	}
	if !isStrictlyWithin(resolvedRoot, resolvedDir) {
		return "", fmt.Errorf("%w: %q resolved outside %q", ErrSymlinkEscape, resolvedDir, resolvedRoot)
	}
	return resolvedDir, nil
}

// ValidateTrailerDestination ensures trailerDir and finalPath lie safely within mediaRoot
// and refuses to traverse symlinks outside mediaRoot when writing.
func ValidateTrailerDestination(mediaRoot, mediaDir, trailerDirName, filename string) (string, string, error) {
	if err := validateComponent(trailerDirName, "trailer directory name"); err != nil {
		return "", "", err
	}
	if err := validateComponent(filename, "trailer filename"); err != nil {
		return "", "", err
	}

	resolvedRoot, err := filepath.EvalSymlinks(filepath.Clean(mediaRoot))
	if err != nil {
		return "", "", fmt.Errorf("resolve media root: %w", err)
	}
	resolvedDir, err := filepath.EvalSymlinks(filepath.Clean(mediaDir))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", "", fmt.Errorf("%w: %q", ErrMediaDirMissing, mediaDir)
		}
		return "", "", fmt.Errorf("resolve media dir: %w", err)
	}
	if !isStrictlyWithin(resolvedRoot, resolvedDir) {
		return "", "", fmt.Errorf("%w: %q is outside %q", ErrPathOutsideRoot, resolvedDir, resolvedRoot)
	}

	trailerDir := filepath.Join(resolvedDir, trailerDirName)
	if linfo, lerr := os.Lstat(trailerDir); lerr == nil {
		if linfo.Mode()&os.ModeSymlink != 0 {
			return "", "", fmt.Errorf("%w: trailer directory %q is a symlink", ErrSymlinkEscape, trailerDir)
		}
		if !linfo.IsDir() {
			return "", "", fmt.Errorf("trailer path %q exists and is not a directory", trailerDir)
		}
	} else if !errors.Is(lerr, os.ErrNotExist) {
		return "", "", fmt.Errorf("stat trailer directory %q: %w", trailerDir, lerr)
	}

	finalPath := filepath.Join(trailerDir, filename)
	if linfo, lerr := os.Lstat(finalPath); lerr == nil {
		if linfo.Mode()&os.ModeSymlink != 0 {
			return "", "", fmt.Errorf("%w: destination %q is a symlink", ErrSymlinkEscape, finalPath)
		}
		if linfo.IsDir() {
			return "", "", fmt.Errorf("destination %q is a directory", finalPath)
		}
	} else if !errors.Is(lerr, os.ErrNotExist) {
		return "", "", fmt.Errorf("stat destination %q: %w", finalPath, lerr)
	}

	return trailerDir, finalPath, nil
}

func normalizeItemType(itemType string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(itemType)) {
	case "movie":
		return "Movie", nil
	case "series":
		return "Series", nil
	case "season":
		return "Season", nil
	default:
		return "", fmt.Errorf("%w: %q", ErrUnsupportedItemType, itemType)
	}
}

func validateComponent(val, label string) error {
	if val == "" || val == "." || val == ".." || strings.ContainsAny(val, `/\`) || strings.Contains(val, "..") {
		return fmt.Errorf("%w: invalid %s %q", ErrPathOutsideRoot, label, val)
	}
	return nil
}

func isStrictlyWithin(root, target string) bool {
	cleanRoot := filepath.Clean(root)
	cleanTarget := filepath.Clean(target)
	if cleanTarget == cleanRoot {
		return false
	}
	prefix := cleanRoot
	if !strings.HasSuffix(prefix, string(os.PathSeparator)) {
		prefix += string(os.PathSeparator)
	}
	return strings.HasPrefix(cleanTarget, prefix)
}
