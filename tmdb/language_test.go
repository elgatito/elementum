package tmdb

import (
	"testing"
)

func translations(e *Entity, list ...*Translation) {
	e.Translations = &struct {
		Translations []*Translation `json:"translations"`
	}{list}
}

func translation(language, title, overview string) *Translation {
	return &Translation{Iso639_1: language, Data: &TranslationData{Title: title, Name: title, Overview: overview}}
}

func TestTranslated(t *testing.T) {
	movie := &Movie{Entity: Entity{Title: "千と千尋の神隠し", OriginalTitle: "千と千尋の神隠し", OriginalLanguage: "ja"}}
	translations(&movie.Entity,
		nil, translation("fr", "Le Voyage", "fr"), &Translation{Iso639_1: "de"},
		translation("pt", "A Viagem", ""), translation("es", "", ""), translation("es", "El Viaje", ""), translation("en", "Spirited Away", "en"), translation("ja", "千と千尋", "ja"))

	for _, tc := range []struct{ language, second, title, overview string }{
		{"pt", "fr", "A Viagem", "fr"},    // no overview in Portuguese
		{"pt-BR", "fr", "A Viagem", "fr"}, // translations are marked without the region
		{"es", "fr", "Le Voyage", "fr"},   // the title of another region is not taken
		{"ru", "fr", "Le Voyage", "fr"},   // second language
		{"ru", "de", "Spirited Away", "en"},
		{"ja", "en", "千と千尋の神隠し", "ja"}, // the title is in the user's language already
	} {
		setLanguages(t, tc.language, tc.second, "")
		if got := movie.GetTitle(); got != tc.title {
			t.Errorf("%s/%s: title %q, want %q", tc.language, tc.second, got, tc.title)
		}
		if got := movie.overview(); got != tc.overview {
			t.Errorf("%s/%s: overview %q, want %q", tc.language, tc.second, got, tc.overview)
		}
	}

	setLanguages(t, "ru", "en", "RU")
	movie.Title, movie.Overview = "Унесённые призраками", "ru"
	if movie.GetTitle() != "Унесённые призраками" || movie.overview() != "ru" || movie.tagline() != "" {
		t.Errorf("%q, %q, %q", movie.GetTitle(), movie.overview(), movie.tagline())
	}

	// Only the original language is left
	season := &Season{}
	translations(&season.Entity, translation("ja", "シーズン1", ""))
	if got := season.GetName(&Show{Entity: Entity{OriginalLanguage: "ja"}}); got != "シーズン1" {
		t.Errorf("season name %q", got)
	}
}
