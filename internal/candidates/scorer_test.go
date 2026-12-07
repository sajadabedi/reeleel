package candidates

import "testing"

func TestScoreAndRankCandidates(t *testing.T) {
	item := MediaContext{ID: "mv1", Name: "Dune", Type: "Movie", ProductionYear: 2021}

	official := Candidate{
		URL:          "https://www.youtube.com/watch?v=8g18jFHCLXk",
		VideoID:      "8g18jFHCLXk",
		Sources:      []string{"jellyfin", "tmdb"},
		TMDBType:     "Trailer",
		TMDBOfficial: true,
		Title:        "Dune Official Trailer",
		Channel:      "Warner Bros. Pictures",
		Duration:     185,
		Language:     "en",
		MaxHeight:    1080,
	}
	teaser := Candidate{
		URL:       "https://www.youtube.com/watch?v=n9xhJrPXop4",
		VideoID:   "n9xhJrPXop4",
		Sources:   []string{"jellyfin"},
		Title:     "Dune Official Teaser",
		Channel:   "Warner Bros. Pictures",
		Duration:  90,
		Language:  "en",
		MaxHeight: 1080,
	}
	reaction := Candidate{
		URL:       "https://www.youtube.com/watch?v=AAAAAAAAAAA",
		VideoID:   "AAAAAAAAAAA",
		Sources:   []string{"jellyfin"},
		Title:     "Dune Official Trailer REACTION!",
		Channel:   "Random Reactor",
		Duration:  420,
		MaxHeight: 1080,
	}
	tooLong := Candidate{
		URL:       "https://www.youtube.com/watch?v=BBBBBBBBBBB",
		VideoID:   "BBBBBBBBBBB",
		Title:     "Dune Full Analysis",
		Duration:  900,
		MaxHeight: 1080,
	}
	liveStream := Candidate{
		URL:        "https://www.youtube.com/watch?v=CCCCCCCCCCC",
		VideoID:    "CCCCCCCCCCC",
		Title:      "Dune Official Trailer Premiere",
		IsLive:     true,
		LiveStatus: "is_upcoming",
		MaxHeight:  1080,
	}
	unavailable := Candidate{
		URL:          "https://www.youtube.com/watch?v=DDDDDDDDDDD",
		VideoID:      "DDDDDDDDDDD",
		Title:        "Dune Official Trailer",
		Availability: "private",
	}

	ranked := RankCandidates(item, []Candidate{reaction, teaser, tooLong, liveStream, unavailable, official})
	if len(ranked) != 6 {
		t.Fatalf("expected 6 ranked items, got %d", len(ranked))
	}

	if ranked[0].VideoID != official.VideoID || !ranked[0].Selected || ranked[0].Rejected {
		t.Fatalf("expected official trailer to win, got %+v", ranked[0])
	}
	if len(ranked[0].Reasons) == 0 {
		t.Fatal("expected explainable scoring reasons on winner")
	}
	if ranked[1].VideoID != teaser.VideoID || ranked[1].Rejected {
		t.Fatalf("expected teaser in second place and not rejected, got %+v", ranked[1])
	}
	for i := 2; i < len(ranked); i++ {
		if !ranked[i].Rejected {
			t.Fatalf("expected candidate %d (%s) to be rejected", i, ranked[i].VideoID)
		}
	}
}

func TestScoreTeaserFallbackAndTitleWithRejectedWord(t *testing.T) {
	t.Run("teaser survives when no proper trailer exists", func(t *testing.T) {
		item := MediaContext{ID: "mv2", Name: "Odyssey", Type: "Movie"}
		ranked := RankCandidates(item, []Candidate{
			{
				URL:       "https://www.youtube.com/watch?v=EEEEEEEEEEE",
				VideoID:   "EEEEEEEEEEE",
				Title:     "Odyssey Teaser",
				Duration:  65,
				MaxHeight: 1080,
			},
			{
				URL:       "https://www.youtube.com/watch?v=FFFFFFFFFFF",
				VideoID:   "FFFFFFFFFFF",
				Title:     "Odyssey Behind the Scenes",
				Duration:  120,
				MaxHeight: 1080,
			},
		})
		best, err := SelectBest(ranked)
		if err != nil {
			t.Fatalf("expected teaser fallback to be selected, got %v", err)
		}
		if best.VideoID != "EEEEEEEEEEE" {
			t.Fatalf("got %s, want teaser EEEEEEEEEEE", best.VideoID)
		}
	})

	t.Run("movie literally titled The Interview is not rejected by interview keyword", func(t *testing.T) {
		item := MediaContext{ID: "mv3", Name: "The Interview", Type: "Movie"}
		res := ScoreCandidate(item, Candidate{
			URL:       "https://www.youtube.com/watch?v=GGGGGGGGGGG",
			VideoID:   "GGGGGGGGGGG",
			Title:     "The Interview Official Trailer",
			Duration:  150,
			Language:  "en",
			Channel:   "Sony Pictures",
			MaxHeight: 1080,
		})
		if res.Rejected {
			t.Fatalf("unexpected rejection for movie titled The Interview: %+v", res)
		}
	})

	t.Run("real cast interview for normal movie is rejected", func(t *testing.T) {
		item := MediaContext{ID: "mv4", Name: "Arrival", Type: "Movie"}
		res := ScoreCandidate(item, Candidate{
			URL:       "https://www.youtube.com/watch?v=HHHHHHHHHHH",
			VideoID:   "HHHHHHHHHHH",
			Title:     "Arrival Cast Interview",
			Duration:  150,
			MaxHeight: 1080,
		})
		if !res.Rejected {
			t.Fatalf("expected cast interview to be rejected")
		}
	})
}
