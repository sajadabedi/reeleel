package candidates

import (
	"reflect"
	"testing"
)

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

func TestLanguagePreferencesAndAudioTracks(t *testing.T) {
	t.Run("prefers primary language native trailer over fallback official studio trailer", func(t *testing.T) {
		item := MediaContext{
			ID:                 "mv-lang-1",
			Name:               "Dune",
			Type:               "Movie",
			PreferredLanguages: []string{"de", "en"},
		}
		englishOfficial := Candidate{
			URL:          "https://www.youtube.com/watch?v=8g18jFHCLXk",
			VideoID:      "8g18jFHCLXk",
			TMDBOfficial: true,
			TMDBType:     "Trailer",
			Title:        "Dune Official Trailer",
			Channel:      "Warner Bros. Pictures",
			Duration:     180,
			Language:     "en",
			MaxHeight:    1080,
		}
		germanTrailer := Candidate{
			URL:       "https://www.youtube.com/watch?v=DE123456789",
			VideoID:   "DE123456789",
			TMDBType:  "Trailer",
			Title:     "Dune Offizieller Trailer",
			Duration:  175,
			Language:  "de",
			MaxHeight: 1080,
		}
		ranked := RankCandidates(item, []Candidate{englishOfficial, germanTrailer})
		if ranked[0].VideoID != "DE123456789" || ranked[0].MatchedLanguage != "de" || ranked[0].MatchedLanguageSource != LanguageSourceNative {
			t.Fatalf("expected German trailer to win, got %+v", ranked[0])
		}
	})

	t.Run("multi-language audio track beats English-only and loses to native German", func(t *testing.T) {
		item := MediaContext{
			ID:                 "mv-lang-2",
			Name:               "Dune",
			Type:               "Movie",
			PreferredLanguages: []string{"de", "en"},
		}
		englishOnly := Candidate{
			URL:            "https://www.youtube.com/watch?v=EN123456789",
			VideoID:        "EN123456789",
			TMDBOfficial:   true,
			TMDBType:       "Trailer",
			Title:          "Dune Official Trailer",
			Duration:       180,
			Language:       "en",
			AudioLanguages: []string{"en"},
			MaxHeight:      1080,
		}
		multiAudio := Candidate{
			URL:            "https://www.youtube.com/watch?v=MA123456789",
			VideoID:        "MA123456789",
			TMDBOfficial:   true,
			TMDBType:       "Trailer",
			Title:          "Dune Official Trailer",
			Duration:       180,
			Language:       "en",
			AudioLanguages: []string{"en", "de-DE"},
			MaxHeight:      1080,
		}
		nativeGerman := Candidate{
			URL:          "https://www.youtube.com/watch?v=DE999999999",
			VideoID:      "DE999999999",
			TMDBOfficial: true,
			TMDBType:     "Trailer",
			Title:        "Dune Offizieller Deutscher Trailer",
			Duration:     180,
			Language:     "de",
			MaxHeight:    1080,
		}

		ranked := RankCandidates(item, []Candidate{englishOnly, multiAudio})
		if ranked[0].VideoID != "MA123456789" || ranked[0].MatchedLanguageSource != LanguageSourceAudioTrack || ranked[0].SelectedAudioLanguage != "de-DE" {
			t.Fatalf("expected multi-audio candidate to beat English-only, got %+v", ranked[0])
		}

		rankedWithNative := RankCandidates(item, []Candidate{multiAudio, nativeGerman})
		if rankedWithNative[0].VideoID != "DE999999999" || rankedWithNative[0].MatchedLanguageSource != LanguageSourceNative {
			t.Fatalf("expected native German trailer to beat dubbed audio track, got %+v", rankedWithNative[0])
		}
	})

	t.Run("regional preference pt-BR orders pt-BR > pt > pt-PT > en", func(t *testing.T) {
		item := MediaContext{
			ID:                 "mv-lang-3",
			Name:               "Dune",
			Type:               "Movie",
			PreferredLanguages: []string{"pt-BR", "en"},
		}
		ptBR := Candidate{VideoID: "PTBR1234567", URL: "https://www.youtube.com/watch?v=PTBR1234567", Title: "Dune Trailer Oficial", Language: "pt-BR", Duration: 150}
		ptBase := Candidate{VideoID: "PT001234567", URL: "https://www.youtube.com/watch?v=PT001234567", Title: "Dune Trailer Oficial", Language: "pt", Duration: 150}
		ptPT := Candidate{VideoID: "PTPT1234567", URL: "https://www.youtube.com/watch?v=PTPT1234567", Title: "Dune Trailer Oficial", Language: "pt-PT", Duration: 150}
		en := Candidate{VideoID: "EN001234567", URL: "https://www.youtube.com/watch?v=EN001234567", Title: "Dune Official Trailer", Language: "en", Duration: 150}

		ranked := RankCandidates(item, []Candidate{en, ptPT, ptBase, ptBR})
		gotOrder := []string{ranked[0].VideoID, ranked[1].VideoID, ranked[2].VideoID, ranked[3].VideoID}
		wantOrder := []string{"PTBR1234567", "PT001234567", "PTPT1234567", "EN001234567"}
		for i := range wantOrder {
			if gotOrder[i] != wantOrder[i] {
				t.Fatalf("order[%d] = %s, want %s (full: %v)", i, gotOrder[i], wantOrder[i], gotOrder)
			}
		}
	})

	t.Run("strict mode rejections and audio track acceptance", func(t *testing.T) {
		item := MediaContext{
			ID:                 "mv-strict",
			Name:               "Dune",
			Type:               "Movie",
			PreferredLanguages: []string{"de"},
			StrictLanguage:     true,
		}
		mismatch := ScoreCandidate(item, Candidate{VideoID: "EN111111111", Title: "Dune Official Trailer", Language: "en", Duration: 150})
		if !mismatch.Rejected || mismatch.Reasons[0].Code != "language_mismatch" {
			t.Fatalf("expected language_mismatch rejection, got %+v", mismatch)
		}

		unknown := ScoreCandidate(item, Candidate{VideoID: "UN111111111", Title: "Dune Official Trailer", Duration: 150})
		if !unknown.Rejected || unknown.Reasons[0].Code != "language_unknown" {
			t.Fatalf("expected language_unknown rejection, got %+v", unknown)
		}

		dubbed := ScoreCandidate(item, Candidate{VideoID: "DB111111111", Title: "Dune Official Trailer", Language: "en", AudioLanguages: []string{"en", "de"}, Duration: 150})
		if dubbed.Rejected || dubbed.MatchedLanguageSource != LanguageSourceAudioTrack || dubbed.SelectedAudioLanguage != "de" {
			t.Fatalf("expected multi-audio match accepted in strict mode, got %+v", dubbed)
		}

		unresolvedItem := MediaContext{ID: "mv-unres", Name: "Unknown", StrictLanguage: true, UnresolvedOriginal: true}
		unres := ScoreCandidate(unresolvedItem, Candidate{VideoID: "JA111111111", Title: "Trailer", Language: "ja", Duration: 150})
		if !unres.Rejected || unres.Reasons[0].Code != "language_unresolved" {
			t.Fatalf("expected language_unresolved rejection, got %+v", unres)
		}
	})

	t.Run("unicode localized trailer titles and original title matching", func(t *testing.T) {
		cases := []struct {
			name     string
			item     MediaContext
			cand     Candidate
			wantCode string
		}{
			{
				name:     "japanese title and original title",
				item:     MediaContext{ID: "jp1", Name: "Spirited Away", OriginalTitle: "千と千尋の神隠し", PreferredLanguages: []string{"ja"}},
				cand:     Candidate{VideoID: "JP123456789", Title: "千と千尋の神隠し 公式予告編", Language: "ja", Duration: 120},
				wantCode: "title_official_trailer",
			},
			{
				name:     "spanish accented trailer",
				item:     MediaContext{ID: "es1", Name: "Dune", PreferredLanguages: []string{"es"}},
				cand:     Candidate{VideoID: "ES123456789", Title: "Dune - Tráiler Oficial", Language: "es", Duration: 120},
				wantCode: "title_official_trailer",
			},
			{
				name:     "french bande annonce",
				item:     MediaContext{ID: "fr1", Name: "Dune", PreferredLanguages: []string{"fr"}},
				cand:     Candidate{VideoID: "FR123456789", Title: "Dune Bande-annonce officielle", Language: "fr", Duration: 120},
				wantCode: "title_official_trailer",
			},
			{
				name:     "persian official trailer",
				item:     MediaContext{ID: "fa1", Name: "A Separation", OriginalTitle: "جدایی نادر از سیمین", PreferredLanguages: []string{"fa"}},
				cand:     Candidate{VideoID: "FA123456789", Title: "جدایی نادر از سیمین تریلر رسمی", Language: "fa", Duration: 120},
				wantCode: "title_official_trailer",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				res := ScoreCandidate(tc.item, tc.cand)
				if res.Rejected {
					t.Fatalf("unexpected rejection: %+v", res)
				}
				foundTitleReason := false
				foundItemReason := false
				for _, r := range res.Reasons {
					if r.Code == tc.wantCode {
						foundTitleReason = true
					}
					if r.Code == "title_matches_item" {
						foundItemReason = true
					}
				}
				if !foundTitleReason {
					t.Fatalf("expected %s in reasons, got %+v", tc.wantCode, res.Reasons)
				}
				if !foundItemReason {
					t.Fatalf("expected title_matches_item in reasons, got %+v", res.Reasons)
				}
			})
		}
	})
}

func TestSeasonScoringAndExtraction(t *testing.T) {
	intPtr := func(v int) *int { return &v }

	t.Run("extractMentionedSeasons formats and episode-code exclusion", func(t *testing.T) {
		cases := []struct {
			title string
			want  []int
		}{
			{"Severance Season 2 Official Trailer", []int{2}},
			{"Dark Staffel 3 Offizieller Trailer", []int{3}},
			{"Мажор Сезон 3 Трейлер", []int{3}},
			{"Severance - S02 Official Trailer", []int{2}},
			{"Severance 2nd Season Trailer", []int{2}},
			{"進撃の巨人 第2期 予告", []int{2}},
			{"오징어 게임 시즌2 공식 예고편", []int{2}},
			{"Severance S02E01 Sneak Peek", nil},
			{"Severance Season 1 & Season 2 Recap", []int{1, 2}},
			{"Severance Official Trailer", nil},
		}
		for _, tc := range cases {
			got := extractMentionedSeasons(tc.title)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("extractMentionedSeasons(%q) = %v, want %v", tc.title, got, tc.want)
			}
		}
	})

	t.Run("season scoring rewards matching season and penalizes wrong season", func(t *testing.T) {
		item := MediaContext{
			ID:           "season-2",
			Name:         "Season 2",
			SeriesName:   "Severance",
			SeasonNumber: intPtr(2),
			Type:         "Season",
		}

		s2 := Candidate{
			VideoID:      "S2_OFFICIAL1",
			URL:          "https://www.youtube.com/watch?v=S2_OFFICIAL1",
			Title:        "Severance — Season 2 Official Trailer | Apple TV+",
			TMDBOfficial: true,
			TMDBType:     "Trailer",
			Channel:      "Apple TV",
			Duration:     140,
			Language:     "en",
			MaxHeight:    1080,
		}
		s1 := Candidate{
			VideoID:      "S1_OFFICIAL1",
			URL:          "https://www.youtube.com/watch?v=S1_OFFICIAL1",
			Title:        "Severance — Season 1 Official Trailer | Apple TV+",
			TMDBOfficial: true,
			TMDBType:     "Trailer",
			Channel:      "Apple TV",
			Duration:     140,
			Language:     "en",
			MaxHeight:    1080,
		}
		generic := Candidate{
			VideoID:      "SERIES_TRAIL",
			URL:          "https://www.youtube.com/watch?v=SERIES_TRAIL",
			Title:        "Severance Official Trailer",
			TMDBOfficial: true,
			TMDBType:     "Trailer",
			Channel:      "Apple TV",
			Duration:     140,
			Language:     "en",
			MaxHeight:    1080,
		}

		ranked := RankCandidates(item, []Candidate{s1, generic, s2})
		if ranked[0].VideoID != "S2_OFFICIAL1" || ranked[1].VideoID != "SERIES_TRAIL" || ranked[2].VideoID != "S1_OFFICIAL1" {
			t.Fatalf("unexpected season ranking order: %s > %s > %s", ranked[0].VideoID, ranked[1].VideoID, ranked[2].VideoID)
		}

		hasReason := func(c Candidate, code string) bool {
			for _, r := range c.Reasons {
				if r.Code == code {
					return true
				}
			}
			return false
		}
		if !hasReason(ranked[0], "title_matches_item") || !hasReason(ranked[0], "title_matches_season") {
			t.Fatalf("expected title_matches_item and title_matches_season on S2 winner, got %+v", ranked[0].Reasons)
		}
		if !hasReason(ranked[2], "wrong_season_penalty") {
			t.Fatalf("expected wrong_season_penalty on S1 candidate, got %+v", ranked[2].Reasons)
		}
	})
}
