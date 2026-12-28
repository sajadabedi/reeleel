package downloader

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/sajadabedi/reeleel/internal/config"
	"github.com/sajadabedi/reeleel/internal/language"
	"github.com/sajadabedi/reeleel/internal/library"
)

var (
	// ErrReadOnlyDestination indicates the target trailer directory is not writable.
	ErrReadOnlyDestination = errors.New("destination media directory is read-only or not writable")
	// ErrLocalTrailerExists indicates a local trailer appeared before final placement and force=false.
	ErrLocalTrailerExists = errors.New("local trailer already exists")
)

// DownloadRequest describes a single trailer download and placement operation.
type DownloadRequest struct {
	JobID               string
	CandidateURL        string
	MediaRoot           string
	MediaDir            string
	TrailerDirName      string
	TrailerFilename     string
	AllowMultiple       bool
	TrailerToken        string
	MaxHeight           int
	AudioLanguages      []string
	StrictAudioLanguage bool
	Force               bool
	CookiesFile         string
	FileMode            os.FileMode
	SkipChmod           bool
	CommandTimeout      time.Duration
	ProbeTimeout        time.Duration
}

// StagedDownload holds the temporary file produced by yt-dlp prior to validation.
type StagedDownload struct {
	TrailerDir string
	FilePath   string
}

// DownloadResult contains validated media metadata and the final trailer path on disk.
type DownloadResult struct {
	FinalPath       string
	Width           int
	Height          int
	VideoCodec      string
	AudioCodec      string
	AudioLanguage   string
	DurationSeconds float64
	SizeBytes       int64
}

type ffprobeOutput struct {
	Format struct {
		Duration string `json:"duration"`
		Size     string `json:"size"`
	} `json:"format"`
	Streams []struct {
		CodecType string            `json:"codec_type"`
		CodecName string            `json:"codec_name"`
		Width     int               `json:"width"`
		Height    int               `json:"height"`
		Duration  string            `json:"duration"`
		Tags      map[string]string `json:"tags"`
	} `json:"streams"`
}

// Downloader manages yt-dlp execution, ffprobe validation, and atomic placement.
type Downloader struct {
	runner            CommandRunner
	ytdlpBin          string
	ffprobeBin        string
	jsRuntimes        []string
	disableJSRuntimes bool
	redactor          *config.Redactor
}

// WithJSRuntimes configures the external JavaScript runtimes passed to yt-dlp.
func (d *Downloader) WithJSRuntimes(runtimes []string, disable bool) *Downloader {
	d.jsRuntimes = append([]string(nil), runtimes...)
	d.disableJSRuntimes = disable
	return d
}

// NewDownloader creates a Downloader backed by runner.
func NewDownloader(runner CommandRunner, ytdlpBin, ffprobeBin string, redactor *config.Redactor) *Downloader {
	if runner == nil {
		runner = ExecRunner{}
	}
	if strings.TrimSpace(ytdlpBin) == "" {
		ytdlpBin = "yt-dlp"
	}
	if strings.TrimSpace(ffprobeBin) == "" {
		ffprobeBin = "ffprobe"
	}
	if redactor == nil {
		redactor = config.NewRedactor()
	}
	return &Downloader{
		runner:     runner,
		ytdlpBin:   ytdlpBin,
		ffprobeBin: ffprobeBin,
		redactor:   redactor,
	}
}

// DownloadAndValidate downloads, probes, and atomically places a trailer.
func (d *Downloader) DownloadAndValidate(ctx context.Context, req DownloadRequest) (*DownloadResult, error) {
	staged, err := d.Stage(ctx, req)
	if err != nil {
		return nil, err
	}
	return d.ValidateAndCommit(ctx, req, staged)
}

// Stage downloads the trailer to a temporary staging file inside the item's trailer directory.
func (d *Downloader) Stage(ctx context.Context, req DownloadRequest) (*StagedDownload, error) {
	if strings.TrimSpace(req.JobID) == "" {
		return nil, fmt.Errorf("job ID is required")
	}
	if strings.TrimSpace(req.CandidateURL) == "" {
		return nil, fmt.Errorf("candidate URL is required")
	}
	maxHeight := req.MaxHeight
	if maxHeight != 720 && maxHeight != 1080 {
		maxHeight = 1080
	}

	trailerDir, _, err := library.ValidateTrailerDestination(req.MediaRoot, req.MediaDir, req.TrailerDirName, req.TrailerFilename)
	if err != nil {
		return nil, err
	}

	if err := os.MkdirAll(trailerDir, 0o755); err != nil {
		return nil, fmt.Errorf("%w: create %q: %v", ErrReadOnlyDestination, trailerDir, err)
	}
	// Re-verify symlink safety after directory creation.
	if _, _, err := library.ValidateTrailerDestination(req.MediaRoot, req.MediaDir, req.TrailerDirName, req.TrailerFilename); err != nil {
		return nil, err
	}

	probeFile, err := os.CreateTemp(trailerDir, ".reeleel-writecheck-*")
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrReadOnlyDestination, err)
	}
	probePath := probeFile.Name()
	_ = probeFile.Close()
	_ = os.Remove(probePath)

	prefix := tempPrefix(req.JobID)
	outputTemplate := filepath.Join(trailerDir, prefix+".%(ext)s")

	args := buildYTDLPArgs(maxHeight, req.AudioLanguages, req.StrictAudioLanguage, req.CookiesFile, d.jsRuntimes, d.disableJSRuntimes, outputTemplate, req.CandidateURL)

	runCtx := ctx
	if req.CommandTimeout > 0 {
		var cancel context.CancelFunc
		runCtx, cancel = context.WithTimeout(ctx, req.CommandTimeout)
		defer cancel()
	}

	stdout, stderr, runErr := d.runner.Run(runCtx, d.ytdlpBin, args...)
	if runErr != nil {
		CleanupJobTempFiles(trailerDir, req.JobID)
		msg := strings.TrimSpace(d.redactor.String(string(stderr)))
		if msg == "" {
			msg = d.redactor.Error(runErr)
		}
		return nil, fmt.Errorf("yt-dlp download failed: %s", msg)
	}

	stagedPath, locateErr := locateStagedFile(trailerDir, req.JobID, stdout)
	if locateErr != nil {
		CleanupJobTempFiles(trailerDir, req.JobID)
		return nil, locateErr
	}

	return &StagedDownload{
		TrailerDir: trailerDir,
		FilePath:   stagedPath,
	}, nil
}

// ValidateAndCommit runs ffprobe on staged, verifies stream/duration integrity,
// re-checks destination safety, and atomically moves the file into place.
func (d *Downloader) ValidateAndCommit(ctx context.Context, req DownloadRequest, staged *StagedDownload) (*DownloadResult, error) {
	if staged == nil || staged.FilePath == "" {
		return nil, fmt.Errorf("staged download is missing")
	}
	defer CleanupJobTempFiles(staged.TrailerDir, req.JobID)

	info, err := os.Stat(staged.FilePath)
	if err != nil {
		return nil, fmt.Errorf("stat staged file: %w", err)
	}
	if info.Size() == 0 {
		return nil, fmt.Errorf("downloaded trailer file is empty")
	}

	probeCtx := ctx
	if req.ProbeTimeout > 0 {
		var cancel context.CancelFunc
		probeCtx, cancel = context.WithTimeout(ctx, req.ProbeTimeout)
		defer cancel()
	}

	probeRes, err := d.probeMediaFile(probeCtx, staged.FilePath)
	if err != nil {
		return nil, err
	}

	finalFilename := chooseFinalFilename(req.TrailerFilename, staged.FilePath)
	_, finalPath, err := library.ValidateTrailerDestination(req.MediaRoot, req.MediaDir, req.TrailerDirName, finalFilename)
	if err != nil {
		return nil, err
	}

	if !req.Force {
		if req.AllowMultiple {
			if req.TrailerToken != "" {
				if existing, detectErr := library.DetectLocalTrailers(req.MediaDir, req.TrailerDirName); detectErr == nil {
					for _, p := range existing {
						if tok, ok := library.ExtractTrailerFileToken(filepath.Base(p)); ok && tok == req.TrailerToken {
							return nil, fmt.Errorf("%w: %s", ErrLocalTrailerExists, p)
						}
					}
				}
			}
			if _, statErr := os.Lstat(finalPath); statErr == nil {
				return nil, fmt.Errorf("%w: %s", ErrLocalTrailerExists, finalPath)
			}
		} else {
			existing, detectErr := library.DetectLocalTrailers(req.MediaDir, req.TrailerDirName)
			if detectErr == nil && len(existing) > 0 {
				return nil, fmt.Errorf("%w: %s", ErrLocalTrailerExists, existing[0])
			}
		}
	}

	if !req.SkipChmod {
		mode := req.FileMode
		if mode == 0 {
			mode = config.DefaultFileMode
		}
		if err := os.Chmod(staged.FilePath, mode); err != nil {
			return nil, fmt.Errorf("chmod staged trailer (set FILE_MODE=none to skip): %w", err)
		}
	}
	if err := os.Rename(staged.FilePath, finalPath); err != nil {
		return nil, fmt.Errorf("move trailer to final path: %w", err)
	}

	probeRes.FinalPath = finalPath
	if probeRes.SizeBytes == 0 {
		probeRes.SizeBytes = info.Size()
	}
	return probeRes, nil
}

// CleanupJobTempFiles removes any temporary staging files belonging to jobID in trailerDir.
func CleanupJobTempFiles(trailerDir, jobID string) {
	if trailerDir == "" || jobID == "" {
		return
	}
	prefix := tempPrefix(jobID)
	entries, err := os.ReadDir(trailerDir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		if strings.HasPrefix(entry.Name(), prefix) {
			_ = os.Remove(filepath.Join(trailerDir, entry.Name()))
		}
	}
}

func buildYTDLPArgs(maxHeight int, audioLanguages []string, strictAudio bool, cookiesFile string, jsRuntimes []string, disableJS bool, outputTemplate, candidateURL string) []string {
	formatSpec := buildYTDLPFormatSpec(maxHeight, audioLanguages, strictAudio)
	sortSpec := fmt.Sprintf("res:%d,vcodec:h264,acodec:aac", maxHeight)

	args := []string{
		"-f", formatSpec,
		"-S", sortSpec,
		"--merge-output-format", "mp4",
		"--no-playlist",
		"--no-overwrites",
		"--no-progress",
		"--newline",
		"--print", "after_move:filepath",
	}
	if disableJS {
		args = append(args, "--no-js-runtimes")
	} else {
		for _, rt := range jsRuntimes {
			if trimmed := strings.TrimSpace(rt); trimmed != "" {
				args = append(args, "--js-runtimes", trimmed)
			}
		}
	}
	if strings.TrimSpace(cookiesFile) != "" {
		if info, err := os.Stat(cookiesFile); err == nil && !info.IsDir() {
			args = append(args, "--cookies", cookiesFile)
		}
	}
	args = append(args,
		"--output", outputTemplate,
		"--", candidateURL,
	)
	return args
}

func locateStagedFile(trailerDir, jobID string, stdout []byte) (string, error) {
	prefix := tempPrefix(jobID)
	lines := strings.Split(strings.TrimSpace(string(stdout)), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		clean := filepath.Clean(line)
		base := filepath.Base(clean)
		if filepath.Dir(clean) == trailerDir && strings.HasPrefix(base, prefix) && !isTempPartial(base) {
			if info, err := os.Stat(clean); err == nil && !info.IsDir() {
				return clean, nil
			}
		}
	}

	entries, err := os.ReadDir(trailerDir)
	if err != nil {
		return "", fmt.Errorf("read trailer dir after download: %w", err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasPrefix(name, prefix) || isTempPartial(name) {
			continue
		}
		return filepath.Join(trailerDir, name), nil
	}
	return "", fmt.Errorf("yt-dlp completed but staged output file was not found in %q", trailerDir)
}

func (d *Downloader) probeMediaFile(ctx context.Context, path string) (*DownloadResult, error) {
	stdout, stderr, err := d.runner.Run(
		ctx,
		d.ffprobeBin,
		"-v", "error",
		"-print_format", "json",
		"-show_format",
		"-show_streams",
		path,
	)
	if err != nil {
		msg := strings.TrimSpace(d.redactor.String(string(stderr)))
		if msg == "" {
			msg = d.redactor.Error(err)
		}
		return nil, fmt.Errorf("ffprobe validation failed: %s", msg)
	}

	var parsed ffprobeOutput
	if err := json.Unmarshal(stdout, &parsed); err != nil {
		return nil, fmt.Errorf("parse ffprobe JSON: %w", err)
	}

	res := &DownloadResult{}
	hasVideo := false
	for _, s := range parsed.Streams {
		switch strings.ToLower(s.CodecType) {
		case "video":
			if s.Width > 0 && s.Height > 0 {
				hasVideo = true
				res.Width = s.Width
				res.Height = s.Height
				res.VideoCodec = s.CodecName
				if res.DurationSeconds == 0 && s.Duration != "" {
					res.DurationSeconds, _ = strconv.ParseFloat(s.Duration, 64)
				}
			}
		case "audio":
			if res.AudioCodec == "" {
				res.AudioCodec = s.CodecName
			}
			if res.AudioLanguage == "" {
				for k, v := range s.Tags {
					if strings.EqualFold(k, "language") {
						if norm := language.NormalizeTag(v); norm != "" {
							res.AudioLanguage = norm
						}
						break
					}
				}
			}
		}
	}

	if !hasVideo {
		return nil, fmt.Errorf("ffprobe validation failed: no valid video stream found")
	}

	if parsed.Format.Duration != "" {
		if dur, parseErr := strconv.ParseFloat(parsed.Format.Duration, 64); parseErr == nil && dur > 0 {
			res.DurationSeconds = dur
		}
	}
	if res.DurationSeconds <= 0 {
		return nil, fmt.Errorf("ffprobe validation failed: non-positive duration")
	}

	if parsed.Format.Size != "" {
		res.SizeBytes, _ = strconv.ParseInt(parsed.Format.Size, 10, 64)
	}
	return res, nil
}

func buildYTDLPFormatSpec(maxHeight int, audioLanguages []string, strictAudio bool) string {
	filters := buildAudioLanguageFilters(audioLanguages)
	if len(filters) == 0 {
		return fmt.Sprintf("bv*[height<=%d]+ba/b[height<=%d]/bv*+ba/b", maxHeight, maxHeight)
	}

	baSelectors := make([]string, 0, len(filters)+1)
	for _, f := range filters {
		baSelectors = append(baSelectors, "ba"+f)
	}

	if strictAudio {
		audioExpr := strings.Join(baSelectors, "/")
		bHeightSelectors := make([]string, 0, len(filters))
		bAnySelectors := make([]string, 0, len(filters))
		for _, f := range filters {
			bHeightSelectors = append(bHeightSelectors, fmt.Sprintf("b[height<=%d]%s", maxHeight, f))
			bAnySelectors = append(bAnySelectors, "b"+f)
		}
		return fmt.Sprintf(
			"bv*[height<=%d]+(%s)/%s/bv*+(%s)/%s",
			maxHeight, audioExpr, strings.Join(bHeightSelectors, "/"), audioExpr, strings.Join(bAnySelectors, "/"),
		)
	}

	baSelectors = append(baSelectors, "ba")
	audioExpr := strings.Join(baSelectors, "/")
	return fmt.Sprintf("bv*[height<=%d]+(%s)/b[height<=%d]/bv*+(%s)/b", maxHeight, audioExpr, maxHeight, audioExpr)
}

func buildAudioLanguageFilters(audioLanguages []string) []string {
	var filters []string
	seen := make(map[string]struct{})
	add := func(expr string) {
		if _, ok := seen[expr]; ok {
			return
		}
		seen[expr] = struct{}{}
		filters = append(filters, expr)
	}

	for _, raw := range audioLanguages {
		bcp := language.NormalizeTag(raw)
		if bcp == "" {
			continue
		}
		base := language.Primary(bcp)
		if bcp != base {
			add("[language=" + bcp + "]")
			add("[language^=" + bcp + "-]")
			if lower := strings.ToLower(bcp); lower != bcp {
				add("[language=" + lower + "]")
				add("[language^=" + lower + "-]")
			}
		}
		add("[language=" + base + "]")
		add("[language^=" + base + "-]")
	}
	return filters
}

func chooseFinalFilename(configuredName, stagedPath string) string {
	stagedExt := strings.ToLower(filepath.Ext(stagedPath))
	configExt := strings.ToLower(filepath.Ext(configuredName))
	if stagedExt != "" && stagedExt != configExt && library.IsSupportedVideoExtension(stagedExt) {
		return strings.TrimSuffix(configuredName, filepath.Ext(configuredName)) + stagedExt
	}
	return configuredName
}

func tempPrefix(jobID string) string {
	safe := strings.NewReplacer("/", "_", "\\", "_", "..", "_").Replace(jobID)
	return ".reeleel-tmp-" + safe
}

func isTempPartial(name string) bool {
	lower := strings.ToLower(name)
	return strings.HasSuffix(lower, ".part") || strings.HasSuffix(lower, ".ytdl")
}
