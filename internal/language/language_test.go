package language

import (
	"errors"
	"reflect"
	"testing"
)

func TestNormalizeTag(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"en", "en"},
		{"EN_us", "en-US"},
		{"pt-br", "pt-BR"},
		{"zh_hans_cn", "zh-Hans-CN"},
		{"jpn", "ja"},
		{"ger", "de"},
		{"por-BR", "pt-BR"},
		{"es-419", "es-419"},
		{"original", ""},
		{"und-Latn", ""},
		{"zxx", ""},
		{"", ""},
		{"en[bad]", ""},
	}

	for _, tc := range cases {
		if got := NormalizeTag(tc.in); got != tc.want {
			t.Errorf("NormalizeTag(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestParseListAndValidation(t *testing.T) {
	got, err := ParseList(" de, original , pt_BR , jpn , eng , de ")
	if err != nil {
		t.Fatalf("ParseList failed: %v", err)
	}
	want := []string{"de", "original", "pt-BR", "ja", "en"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ParseList = %v, want %v", got, want)
	}

	empty, err := ParseList("   ")
	if err != nil || len(empty) != 0 {
		t.Fatalf("expected empty nil list, got %v err=%v", empty, err)
	}

	invalidCases := []string{
		"de,,en",
		",en",
		"en,",
		"und",
		"zxx",
		"123",
		"de[bad]",
		"en us",
	}
	for _, raw := range invalidCases {
		if _, err := ParseList(raw); !errors.Is(err, ErrInvalidLanguage) {
			t.Errorf("ParseList(%q) expected ErrInvalidLanguage, got %v", raw, err)
		}
	}
}

func TestResolvePreferences(t *testing.T) {
	got := ResolvePreferences([]string{"original", "de", "en"}, "jpn")
	want := []string{"ja", "de", "en"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ResolvePreferences = %v, want %v", got, want)
	}

	// Deduplicates when original matches a configured fallback.
	dedup := ResolvePreferences([]string{"original", "en", "de"}, "eng")
	if !reflect.DeepEqual(dedup, []string{"en", "de"}) {
		t.Fatalf("ResolvePreferences dedup = %v, want [en de]", dedup)
	}

	// Omits original when original language cannot be determined.
	unresolved := ResolvePreferences([]string{"original", "en"}, "")
	if !reflect.DeepEqual(unresolved, []string{"en"}) {
		t.Fatalf("ResolvePreferences unresolved = %v, want [en]", unresolved)
	}

	onlyUnresolved := ResolvePreferences([]string{"original"}, "")
	if len(onlyUnresolved) != 0 {
		t.Fatalf("expected empty resolved list when only original is unresolved, got %v", onlyUnresolved)
	}
}

func TestMatchAndBestMatch(t *testing.T) {
	if Match("de", "de-DE") != MatchExact {
		t.Fatalf("expected de vs de-DE to be MatchExact")
	}
	if Match("pt-BR", "pt-BR") != MatchExact {
		t.Fatalf("expected pt-BR vs pt-BR to be MatchExact")
	}
	if Match("pt-BR", "pt") != MatchBase {
		t.Fatalf("expected pt-BR vs pt to be MatchBase")
	}
	if Match("pt-BR", "pt-PT") != MatchDifferentRegion {
		t.Fatalf("expected pt-BR vs pt-PT to be MatchDifferentRegion")
	}
	if Match("es-419", "es-419") != MatchExact || Region("es-419") != "419" {
		t.Fatalf("expected es-419 region matching to work")
	}
	if Match("de", "en") != MatchNone {
		t.Fatalf("expected de vs en to be MatchNone")
	}

	idx, pref, cand, lvl := BestMatch([]string{"pt-BR", "en"}, "pt-PT", "pt", "en")
	if idx != 0 || pref != "pt-BR" || cand != "pt" || lvl != MatchBase {
		t.Fatalf("BestMatch got (%d, %q, %q, %d), want (0, pt-BR, pt, MatchBase)", idx, pref, cand, lvl)
	}

	idx, _, _, lvl = BestMatch([]string{"de", "en"}, "fr", "es")
	if idx != -1 || lvl != MatchNone {
		t.Fatalf("expected no match, got idx=%d lvl=%d", idx, lvl)
	}
}

func TestCombineISO(t *testing.T) {
	if got := CombineISO("pt", "BR"); got != "pt-BR" {
		t.Fatalf("CombineISO(pt, BR) = %q, want pt-BR", got)
	}
	if got := CombineISO("en", ""); got != "en" {
		t.Fatalf("CombineISO(en, '') = %q, want en", got)
	}
	if got := CombineISO("xx", "US"); got != "xx-US" {
		t.Fatalf("CombineISO(xx, US) = %q, want xx-US", got)
	}
	if got := CombineISO("", "US"); got != "" {
		t.Fatalf("CombineISO('', US) = %q, want ''", got)
	}
}
