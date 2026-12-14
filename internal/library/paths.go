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
	// ErrDestinationExists indicates a target file already exists at the migration destination.
	ErrDestinationExists = errors.New("destination file already exists")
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
	return validateTrailerDirAndDest(mediaRoot, mediaDir, trailerDirName, filename, false)
}

// ValidateExistingTrailerDestination ensures trailerDir and finalPath lie safely within mediaRoot
// for an existing on-disk filename (which may legitimately contain ".." such as ellipses "...").
func ValidateExistingTrailerDestination(mediaRoot, mediaDir, trailerDirName, filename string) (string, string, error) {
	return validateTrailerDirAndDest(mediaRoot, mediaDir, trailerDirName, filename, true)
}

func validateTrailerDirAndDest(mediaRoot, mediaDir, trailerDirName, filename string, allowDotDot bool) (string, string, error) {
	if err := validateComponent(trailerDirName, "trailer directory name"); err != nil {
		return "", "", err
	}
	if allowDotDot {
		if err := validateExistingFilename(filename, "trailer filename"); err != nil {
			return "", "", err
		}
	} else if err := validateComponent(filename, "trailer filename"); err != nil {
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

// ResolveExistingTrailerDirName checks mediaDir for an existing trailer directory matching
// configuredName (exact match first, then case-insensitive configuredName, then case-insensitive
// "trailers") so case-sensitive filesystems reuse an existing directory instead of creating a duplicate.
func ResolveExistingTrailerDirName(mediaDir, configuredName string) string {
	entries, err := os.ReadDir(mediaDir)
	if err != nil {
		return configuredName
	}

	var ciConfigMatch, ciDefaultMatch string
	for _, entry := range entries {
		name := entry.Name()
		if name == configuredName {
			return name
		}
		if !entry.IsDir() && entry.Type()&os.ModeSymlink == 0 {
			continue
		}
		if ciConfigMatch == "" && strings.EqualFold(name, configuredName) {
			ciConfigMatch = name
		}
		if ciDefaultMatch == "" && strings.EqualFold(name, "trailers") {
			ciDefaultMatch = name
		}
	}
	if ciConfigMatch != "" {
		return ciConfigMatch
	}
	if ciDefaultMatch != "" {
		return ciDefaultMatch
	}
	return configuredName
}

// ValidateInlineTrailerMove validates moving srcPath from mediaDir into the item's trailer
// subdirectory without traversing symlinks, escaping mediaRoot, or overwriting an existing file.
func ValidateInlineTrailerMove(mediaRoot, mediaDir, srcPath, trailerDirName, dstFilename string) (string, string, error) {
	if strings.TrimSpace(mediaRoot) == "" || !filepath.IsAbs(mediaRoot) {
		return "", "", fmt.Errorf("%w: media root must be an absolute path", ErrPathOutsideRoot)
	}
	if strings.TrimSpace(mediaDir) == "" || !filepath.IsAbs(mediaDir) {
		return "", "", fmt.Errorf("%w: media dir must be an absolute path", ErrPathOutsideRoot)
	}
	if strings.TrimSpace(srcPath) == "" || !filepath.IsAbs(srcPath) {
		return "", "", fmt.Errorf("%w: source path must be an absolute path", ErrPathOutsideRoot)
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

	cleanSrc := filepath.Clean(srcPath)
	srcParentResolved, err := filepath.EvalSymlinks(filepath.Dir(cleanSrc))
	if err != nil {
		return "", "", fmt.Errorf("resolve source directory: %w", err)
	}
	if srcParentResolved != resolvedDir || cleanSrc == resolvedDir {
		return "", "", fmt.Errorf("%w: source %q is not directly inside %q", ErrPathOutsideRoot, srcPath, resolvedDir)
	}

	if err := verifyRegularSource(cleanSrc); err != nil {
		return "", "", err
	}

	effectiveDirName := ResolveExistingTrailerDirName(resolvedDir, trailerDirName)
	trailerDir, dstPath, err := validateTrailerDirAndDest(mediaRoot, resolvedDir, effectiveDirName, dstFilename, true)
	if err != nil {
		return "", "", err
	}

	if _, statErr := os.Lstat(dstPath); statErr == nil {
		return trailerDir, dstPath, fmt.Errorf("%w: %s", ErrDestinationExists, dstPath)
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return "", "", fmt.Errorf("stat destination %q: %w", dstPath, statErr)
	}

	if entries, readErr := os.ReadDir(resolvedDir); readErr == nil {
		for _, entry := range entries {
			name := entry.Name()
			if name == effectiveDirName || !entry.IsDir() {
				continue
			}
			if strings.EqualFold(name, trailerDirName) || strings.EqualFold(name, "trailers") {
				siblingDst := filepath.Join(resolvedDir, name, dstFilename)
				if _, statErr := os.Lstat(siblingDst); statErr == nil {
					return trailerDir, dstPath, fmt.Errorf("%w: %s", ErrDestinationExists, siblingDst)
				} else if !errors.Is(statErr, os.ErrNotExist) {
					return "", "", fmt.Errorf("stat destination %q: %w", siblingDst, statErr)
				}
			}
		}
	}

	return trailerDir, dstPath, nil
}

// VerifyPreRename re-checks immediately before os.Rename that srcPath is still a regular
// non-symlink file and dstPath still does not exist.
func VerifyPreRename(srcPath, dstPath string) error {
	if err := verifyRegularSource(filepath.Clean(srcPath)); err != nil {
		return err
	}
	if _, statErr := os.Lstat(dstPath); statErr == nil {
		return fmt.Errorf("%w: %s", ErrDestinationExists, dstPath)
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return fmt.Errorf("stat destination %q: %w", dstPath, statErr)
	}
	return nil
}

func verifyRegularSource(cleanSrc string) error {
	linfo, err := os.Lstat(cleanSrc)
	if err != nil {
		return fmt.Errorf("stat source %q: %w", cleanSrc, err)
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: source %q is a symlink", ErrSymlinkEscape, cleanSrc)
	}
	if !linfo.Mode().IsRegular() {
		return fmt.Errorf("source %q is not a regular file", cleanSrc)
	}
	return nil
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
	if val == "" || val == "." || val == ".." || strings.ContainsAny(val, `/\`) || strings.Contains(val, "..") || strings.ContainsRune(val, '\x00') {
		return fmt.Errorf("%w: invalid %s %q", ErrPathOutsideRoot, label, val)
	}
	return nil
}

func validateExistingFilename(val, label string) error {
	if val == "" || val == "." || val == ".." || strings.ContainsAny(val, `/\`) || strings.ContainsRune(val, '\x00') {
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
