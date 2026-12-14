package jobs

import (
	"cmp"
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/sajadabedi/reeleel/internal/candidates"
	"github.com/sajadabedi/reeleel/internal/database"
	"github.com/sajadabedi/reeleel/internal/library"
)

// LocalTrailerIndex summarizes validated trailer files present on disk and their canonical identities.
type LocalTrailerIndex struct {
	Records     []database.DownloadedTrailerRecord
	PathByKey   map[string]string
	PathByToken map[string]string
}

// Find returns the local file path matching id by canonical key or filename token, if present on disk.
func (idx LocalTrailerIndex) Find(id candidates.TrailerIdentity) (string, bool) {
	if id.CanonicalKey != "" {
		if p, ok := idx.PathByKey[id.CanonicalKey]; ok {
			return p, true
		}
	}
	if id.FileToken != "" {
		if p, ok := idx.PathByToken[id.FileToken]; ok {
			return p, true
		}
	}
	return "", false
}

// ReconcileDownloadedTrailers prunes DB provenance rows whose files were removed from disk and
// indexes all remaining DB provenance rows and filename-tagged files found in localTrailers.
func ReconcileDownloadedTrailers(ctx context.Context, db *database.DB, itemID string, localTrailers []string) (LocalTrailerIndex, error) {
	idx := LocalTrailerIndex{
		PathByKey:   make(map[string]string),
		PathByToken: make(map[string]string),
	}

	// Index disk filename tokens first so callers retain disk-token visibility even if DB queries fail.
	for _, p := range localTrailers {
		if tok, ok := library.ExtractTrailerFileToken(filepath.Base(p)); ok {
			if _, exists := idx.PathByToken[tok]; !exists {
				idx.PathByToken[tok] = p
			}
		}
	}

	if db != nil {
		records, err := db.ListDownloadedTrailers(ctx, itemID)
		if err != nil {
			return idx, err
		}
		for _, rec := range records {
			if rec.FinalMediaPath == "" {
				_ = db.DeleteDownloadedTrailer(ctx, itemID, rec.TrailerKey)
				continue
			}
			if _, statErr := os.Stat(rec.FinalMediaPath); statErr != nil {
				if errors.Is(statErr, os.ErrNotExist) {
					_ = db.DeleteDownloadedTrailer(ctx, itemID, rec.TrailerKey)
					continue
				}
			}
			idx.Records = append(idx.Records, rec)
			if rec.TrailerKey != "" {
				idx.PathByKey[rec.TrailerKey] = rec.FinalMediaPath
			}
			if id, idErr := candidates.IdentifyTrailer(cmp.Or(rec.CandidateURL, rec.YouTubeVideoID)); idErr == nil {
				if id.CanonicalKey != "" {
					idx.PathByKey[id.CanonicalKey] = rec.FinalMediaPath
				}
				if id.FileToken != "" {
					idx.PathByToken[id.FileToken] = rec.FinalMediaPath
				}
			}
			if tok, ok := library.ExtractTrailerFileToken(filepath.Base(rec.FinalMediaPath)); ok {
				idx.PathByToken[tok] = rec.FinalMediaPath
			}
		}
	}

	return idx, nil
}
