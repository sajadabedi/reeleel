package candidates

import (
	"crypto/sha256"
	"encoding/hex"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/sajadabedi/reeleel/internal/jellyfin"
)

var (
	digitsOnlyRegex  = regexp.MustCompile(`^\d+$`)
	dailymotionRegex = regexp.MustCompile(`^[a-z0-9]{1,32}$`)
	imdbVideoRegex   = regexp.MustCompile(`^vi\d+$`)
)

// TrailerIdentity captures the canonical provider identity and safe filename token for a trailer URL.
type TrailerIdentity struct {
	Provider      string
	VideoID       string
	YouTubeID     string
	CanonicalKey  string
	FileToken     string
	NormalizedURL string
}

// RemoteTrailerCandidate represents a deduplicated Jellyfin RemoteTrailers entry.
type RemoteTrailerCandidate struct {
	Identity TrailerIdentity
	Name     string
	RawURL   string
}

// IdentifyTrailer parses and validates a trailer URL or bare YouTube video ID and extracts
// a deterministic provider/video identity used for deduplication and unique filenames.
func IdentifyTrailer(input string) (TrailerIdentity, error) {
	normURL, ytID, err := NormalizeCandidateInput(input)
	if err != nil {
		return TrailerIdentity{}, err
	}
	if ytID != "" {
		return TrailerIdentity{
			Provider:      "youtube",
			VideoID:       ytID,
			YouTubeID:     ytID,
			CanonicalKey:  "youtube:" + ytID,
			FileToken:     "youtube-" + ytID,
			NormalizedURL: normURL,
		}, nil
	}

	u, parseErr := url.Parse(normURL)
	if parseErr != nil {
		return TrailerIdentity{}, parseErr
	}
	host := strings.ToLower(u.Hostname())
	parts := nonEmptyPathSegments(u.Path)

	if id, dlURL, ok := extractVimeoIdentity(host, parts, u); ok {
		return TrailerIdentity{
			Provider:      "vimeo",
			VideoID:       id,
			CanonicalKey:  "vimeo:" + id,
			FileToken:     "vimeo-" + id,
			NormalizedURL: dlURL,
		}, nil
	}

	if id, ok := extractDailymotionID(host, parts); ok {
		return TrailerIdentity{
			Provider:      "dailymotion",
			VideoID:       id,
			CanonicalKey:  "dailymotion:" + id,
			FileToken:     "dailymotion-" + id,
			NormalizedURL: normURL,
		}, nil
	}

	if id, ok := extractIMDbVideoID(host, parts); ok {
		return TrailerIdentity{
			Provider:      "imdb",
			VideoID:       id,
			CanonicalKey:  "imdb:" + id,
			FileToken:     "imdb-" + id,
			NormalizedURL: normURL,
		}, nil
	}

	canonicalURL := canonicalizeGenericURL(u)
	sum := sha256.Sum256([]byte(canonicalURL))
	urlHash := hex.EncodeToString(sum[:])[:12]
	return TrailerIdentity{
		Provider:      "url",
		VideoID:       urlHash,
		CanonicalKey:  "url:" + canonicalURL,
		FileToken:     "url-" + urlHash,
		NormalizedURL: normURL,
	}, nil
}

// DeduplicateRemoteTrailers normalizes and deduplicates Jellyfin RemoteTrailers entries
// by canonical provider/video identity while preserving Jellyfin's original ordering.
func DeduplicateRemoteTrailers(trailers []jellyfin.RemoteTrailer) []RemoteTrailerCandidate {
	out := make([]RemoteTrailerCandidate, 0, len(trailers))
	indexByKey := make(map[string]int, len(trailers))
	for _, rt := range trailers {
		id, err := IdentifyTrailer(rt.Url)
		if err != nil {
			continue
		}
		name := strings.TrimSpace(rt.Name)
		if idx, exists := indexByKey[id.CanonicalKey]; exists {
			if out[idx].Name == "" && name != "" {
				out[idx].Name = name
			}
			if id.Provider == "vimeo" {
				bareVimeoURL := "https://vimeo.com/" + id.VideoID
				if out[idx].Identity.NormalizedURL == bareVimeoURL && id.NormalizedURL != bareVimeoURL {
					out[idx].Identity.NormalizedURL = id.NormalizedURL
					out[idx].RawURL = strings.TrimSpace(rt.Url)
				}
			}
			continue
		}
		indexByKey[id.CanonicalKey] = len(out)
		out = append(out, RemoteTrailerCandidate{
			Identity: id,
			Name:     name,
			RawURL:   strings.TrimSpace(rt.Url),
		})
	}
	return out
}

func extractVimeoIdentity(host string, parts []string, u *url.URL) (videoID string, downloadURL string, ok bool) {
	switch host {
	case "vimeo.com", "www.vimeo.com", "player.vimeo.com":
	default:
		return "", "", false
	}

	var unlistedSeg string
	switch {
	case len(parts) >= 1 && digitsOnlyRegex.MatchString(parts[0]):
		videoID = parts[0]
		if len(parts) >= 2 && parts[1] != "" {
			unlistedSeg = parts[1]
		}
	case len(parts) >= 2 && parts[0] == "video" && digitsOnlyRegex.MatchString(parts[1]):
		videoID = parts[1]
		if len(parts) >= 3 && parts[2] != "" {
			unlistedSeg = parts[2]
		}
	case len(parts) >= 3 && (parts[0] == "channels" || parts[0] == "ondemand") && digitsOnlyRegex.MatchString(parts[2]):
		videoID = parts[2]
	case len(parts) >= 3 && parts[0] == "manage" && parts[1] == "videos" && digitsOnlyRegex.MatchString(parts[2]):
		videoID = parts[2]
		if len(parts) >= 4 && parts[3] != "" {
			unlistedSeg = parts[3]
		}
	default:
		return "", "", false
	}

	downloadURL = "https://vimeo.com/" + videoID
	if h := strings.TrimSpace(u.Query().Get("h")); h != "" {
		q := url.Values{}
		q.Set("h", h)
		downloadURL += "?" + q.Encode()
	} else if unlistedSeg != "" {
		downloadURL += "/" + unlistedSeg
	}
	return videoID, downloadURL, true
}

func extractDailymotionID(host string, parts []string) (string, bool) {
	var rawID string
	switch host {
	case "dai.ly", "www.dai.ly":
		if len(parts) >= 1 {
			rawID = parts[0]
		}
	case "dailymotion.com", "www.dailymotion.com":
		switch {
		case len(parts) >= 2 && parts[0] == "video":
			rawID = parts[1]
		case len(parts) >= 3 && parts[0] == "embed" && parts[1] == "video":
			rawID = parts[2]
		}
	default:
		return "", false
	}

	if idx := strings.IndexByte(rawID, '_'); idx > 0 {
		rawID = rawID[:idx]
	}
	rawID = strings.ToLower(strings.TrimSpace(rawID))
	if !dailymotionRegex.MatchString(rawID) {
		return "", false
	}
	return rawID, true
}

func extractIMDbVideoID(host string, parts []string) (string, bool) {
	switch host {
	case "imdb.com", "www.imdb.com", "m.imdb.com":
	default:
		return "", false
	}
	for i := 0; i+1 < len(parts); i++ {
		if parts[i] == "video" || parts[i] == "videoplayer" {
			cand := strings.ToLower(strings.TrimSpace(parts[i+1]))
			if imdbVideoRegex.MatchString(cand) {
				return cand, true
			}
		}
	}
	return "", false
}

func canonicalizeGenericURL(u *url.URL) string {
	clone := *u
	clone.Scheme = strings.ToLower(clone.Scheme)
	hostname := strings.ToLower(clone.Hostname())
	port := clone.Port()
	if (clone.Scheme == "http" && port == "80") || (clone.Scheme == "https" && port == "443") {
		port = ""
	}
	if port != "" {
		clone.Host = net.JoinHostPort(hostname, port)
	} else if strings.Contains(hostname, ":") {
		clone.Host = "[" + hostname + "]"
	} else {
		clone.Host = hostname
	}
	clone.Fragment = ""

	if clone.Path == "" {
		clone.Path = "/"
	} else if clone.Path != "/" {
		trimmed := strings.TrimRight(clone.Path, "/")
		if trimmed == "" {
			trimmed = "/"
		}
		clone.Path = trimmed
	}
	clone.RawPath = ""

	q := clone.Query()
	for key := range q {
		lower := strings.ToLower(key)
		if strings.HasPrefix(lower, "utm_") || lower == "si" || lower == "feature" {
			q.Del(key)
		}
	}
	clone.RawQuery = q.Encode()
	return clone.String()
}

func nonEmptyPathSegments(p string) []string {
	raw := strings.Split(strings.Trim(p, "/"), "/")
	out := make([]string, 0, len(raw))
	for _, seg := range raw {
		if seg != "" {
			out = append(out, seg)
		}
	}
	return out
}

func hasSource(sources []string, target string) bool {
	return slices.Contains(sources, target)
}
