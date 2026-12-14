package candidates

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/sajadabedi/reeleel/internal/config"
	"github.com/sajadabedi/reeleel/internal/downloader"
	"github.com/sajadabedi/reeleel/internal/language"
)

var (
	// ErrYouTubeBotBlocked indicates YouTube rejected probing with a bot-check challenge.
	ErrYouTubeBotBlocked = errors.New("youtube bot check detected")
	// ErrYouTubeRateLimited indicates YouTube rejected probing due to rate limiting.
	ErrYouTubeRateLimited = errors.New("youtube rate limit detected")
)

// CommandRunner executes external CLI binaries with isolated stdout/stderr capture.
type CommandRunner interface {
	Run(ctx context.Context, name string, args ...string) (stdout []byte, stderr []byte, err error)
}

// ProbeMetadata holds normalized yt-dlp metadata for a candidate URL.
type ProbeMetadata struct {
	ID             string   `json:"id"`
	Title          string   `json:"title"`
	Channel        string   `json:"channel"`
	Uploader       string   `json:"uploader"`
	Duration       float64  `json:"duration"`
	Thumbnail      string   `json:"thumbnail"`
	Availability   string   `json:"availability"`
	Language       string   `json:"language"`
	AudioLanguages []string `json:"audio_languages,omitempty"`
	IsLive         bool     `json:"is_live"`
	LiveStatus     string   `json:"live_status"`
	Extractor      string   `json:"extractor"`
	MaxHeight      int      `json:"max_height"`
}

type ytdlpJSON struct {
	ID           string  `json:"id"`
	Title        string  `json:"title"`
	Channel      string  `json:"channel"`
	Uploader     string  `json:"uploader"`
	Duration     float64 `json:"duration"`
	Thumbnail    string  `json:"thumbnail"`
	Availability string  `json:"availability"`
	Language     string  `json:"language"`
	IsLive       bool    `json:"is_live"`
	LiveStatus   string  `json:"live_status"`
	Extractor    string  `json:"extractor"`
	ExtractorKey string  `json:"extractor_key"`
	Height       int     `json:"height"`
	Formats      []struct {
		Height     int    `json:"height"`
		VCodec     string `json:"vcodec"`
		ACodec     string `json:"acodec"`
		Language   string `json:"language"`
		FormatNote string `json:"format_note"`
	} `json:"formats"`
}

// Prober extracts candidate metadata using yt-dlp without downloading video bytes.
type Prober struct {
	runner            CommandRunner
	ytdlpBin          string
	cookiesFile       string
	jsRuntimes        []string
	disableJSRuntimes bool
	redactor          *config.Redactor
}

// WithJSRuntimes configures external JavaScript runtimes passed to yt-dlp during probing.
func (p *Prober) WithJSRuntimes(runtimes []string, disable bool) *Prober {
	p.jsRuntimes = append([]string(nil), runtimes...)
	p.disableJSRuntimes = disable
	return p
}

// NewProber creates a Prober backed by runner.
func NewProber(runner CommandRunner, ytdlpBin, cookiesFile string, redactor *config.Redactor) *Prober {
	if strings.TrimSpace(ytdlpBin) == "" {
		ytdlpBin = "yt-dlp"
	}
	if redactor == nil {
		redactor = config.NewRedactor()
	}
	return &Prober{
		runner:      runner,
		ytdlpBin:    ytdlpBin,
		cookiesFile: strings.TrimSpace(cookiesFile),
		redactor:    redactor,
	}
}

// Probe invokes yt-dlp --dump-single-json for rawURL and parses metadata.
func (p *Prober) Probe(ctx context.Context, rawURL string) (ProbeMetadata, error) {
	normURL, _, err := NormalizeCandidateInput(rawURL)
	if err != nil {
		return ProbeMetadata{}, err
	}

	args := []string{
		"--dump-single-json",
		"--no-playlist",
	}
	if p.disableJSRuntimes {
		args = append(args, "--no-js-runtimes")
	} else {
		for _, rt := range p.jsRuntimes {
			if trimmed := strings.TrimSpace(rt); trimmed != "" {
				args = append(args, "--js-runtimes", trimmed)
			}
		}
	}
	if p.cookiesFile != "" {
		if info, statErr := os.Stat(p.cookiesFile); statErr == nil && !info.IsDir() {
			args = append(args, "--cookies", p.cookiesFile)
		}
	}
	args = append(args, "--", normURL)

	stdout, stderr, runErr := p.runner.Run(ctx, p.ytdlpBin, args...)
	if runErr != nil {
		errText := strings.TrimSpace(p.redactor.String(string(stderr)))
		if errText == "" {
			errText = p.redactor.Error(runErr)
		}
		if IsYouTubeURL(normURL) {
			switch downloader.ClassifyError(runErr, errText) {
			case downloader.ErrorClassBotBlocked:
				return ProbeMetadata{}, fmt.Errorf("%w: yt-dlp probe failed: %s", ErrYouTubeBotBlocked, errText)
			case downloader.ErrorClassRateLimited:
				return ProbeMetadata{}, fmt.Errorf("%w: yt-dlp probe failed: %s", ErrYouTubeRateLimited, errText)
			}
		}
		return ProbeMetadata{}, fmt.Errorf("yt-dlp probe failed: %s", errText)
	}

	trimmed := strings.TrimSpace(string(stdout))
	if trimmed == "" || trimmed == "null" {
		errText := strings.TrimSpace(p.redactor.String(string(stderr)))
		if errText != "" {
			return ProbeMetadata{}, fmt.Errorf("yt-dlp returned empty metadata: %s", errText)
		}
		return ProbeMetadata{}, fmt.Errorf("yt-dlp returned empty metadata")
	}

	var raw ytdlpJSON
	if err := json.Unmarshal([]byte(trimmed), &raw); err != nil {
		return ProbeMetadata{}, fmt.Errorf("parse yt-dlp JSON: %s", p.redactor.Error(err))
	}

	maxHeight := raw.Height
	for _, f := range raw.Formats {
		if f.Height > maxHeight && !strings.EqualFold(strings.TrimSpace(f.VCodec), "none") {
			maxHeight = f.Height
		}
	}
	// Fallback if a generic extractor only put height in formats without vcodec metadata.
	if maxHeight == 0 {
		for _, f := range raw.Formats {
			if f.Height > maxHeight {
				maxHeight = f.Height
			}
		}
	}

	channel := strings.TrimSpace(raw.Channel)
	if channel == "" {
		channel = strings.TrimSpace(raw.Uploader)
	}
	extractor := strings.TrimSpace(raw.Extractor)
	if extractor == "" {
		extractor = strings.TrimSpace(raw.ExtractorKey)
	}

	var audioLangs []string
	seenAudio := make(map[string]struct{})
	originalAudioLang := ""
	for _, f := range raw.Formats {
		acodec := strings.TrimSpace(f.ACodec)
		vcodec := strings.TrimSpace(f.VCodec)
		if strings.EqualFold(acodec, "none") || strings.EqualFold(vcodec, "images") {
			continue
		}
		if acodec == "" && vcodec != "" && !strings.EqualFold(vcodec, "none") {
			continue
		}
		norm := language.NormalizeTag(f.Language)
		if norm == "" {
			continue
		}
		key := strings.ToLower(norm)
		if _, exists := seenAudio[key]; !exists {
			seenAudio[key] = struct{}{}
			audioLangs = append(audioLangs, norm)
		}
		if originalAudioLang == "" && strings.Contains(strings.ToLower(f.FormatNote), "original") {
			originalAudioLang = norm
		}
	}

	lang := language.NormalizeTag(raw.Language)
	if lang == "" {
		if originalAudioLang != "" {
			lang = originalAudioLang
		} else if len(audioLangs) == 1 {
			lang = audioLangs[0]
		}
	}

	return ProbeMetadata{
		ID:             strings.TrimSpace(raw.ID),
		Title:          strings.TrimSpace(raw.Title),
		Channel:        channel,
		Uploader:       strings.TrimSpace(raw.Uploader),
		Duration:       raw.Duration,
		Thumbnail:      strings.TrimSpace(raw.Thumbnail),
		Availability:   strings.TrimSpace(raw.Availability),
		Language:       lang,
		AudioLanguages: audioLangs,
		IsLive:         raw.IsLive,
		LiveStatus:     strings.TrimSpace(raw.LiveStatus),
		Extractor:      extractor,
		MaxHeight:      maxHeight,
	}, nil
}
