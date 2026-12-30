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

// What is cached has only the texts that can be shown, and all the titles.
func TestDropTexts(t *testing.T) {
	left := func(original string, list ...*Translation) string {
		e := &Entity{}
		translations(e, list...)
		title, overview := e.translated("", original, translatedName), e.translated("", original, translatedOverview)
		e.dropTexts("fr-FR")
		if a, b := e.translated("", original, translatedName), e.translated("", original, translatedOverview); a != title || b != overview {
			t.Errorf("shows %q, %q, before %q, %q", a, b, title, overview)
		}
		s := ""
		for _, tr := range list {
			if tr != nil && tr.Data != nil {
				s += tr.Data.Title + ":" + tr.Data.Overview + " "
			}
		}
		return s
	}
	setLanguages(t, "ru", "de", "RU")
	for _, tc := range []struct {
		list []*Translation
		want string
	}{
		// the languages of the request, of the settings, and English
		{[]*Translation{translation("ja", "1", "ja"), nil, {Iso639_1: "ko"}, translation("RU", "2", "ru"), translation("fr", "3", "fr"), translation("de", "4", "de"), translation("en", "5", "en")},
			"1: 2:ru 3:fr 4:de 5:en "},
		// nothing for the user: the text in the original language is shown
		{[]*Translation{translation("ja", "1", "ja"), translation("ru", "2", ""), translation("fr", "3", "fr")}, "1:ja 2: 3:fr "},
		// of two regions only the first is used
		{[]*Translation{translation("ja", "1", "ja"), translation("ru", "2", ""), translation("ru", "3", "ru")}, "1:ja 2: 3:ru "},
	} {
		if got := left("ja", tc.list...); got != tc.want {
			t.Errorf("left %q, want %q", got, tc.want)
		}
	}
	new(Entity).dropTexts("ru") // no translations at all
}

func TestDetailsHaveNoOtherTexts(t *testing.T) {
	setLanguages(t, "ru", "en", "RU")
	serveTMDB(t, map[string]string{"/movie/7 ru": `{"id": 7, "translations": {"translations": [
		{"iso_639_1": "ru", "data": {"title": "1", "overview": "ru"}}, {"iso_639_1": "ko", "data": {"title": "2", "overview": "ko"}}]}}`})
	for _, from := range []string{"TMDB", "the cache"} {
		m := GetMovie(7, "ru")
		if m == nil || len(m.Translations.Translations) != 2 {
			t.Fatalf("from %s: %+v", from, m)
		}
		if d := m.Translations.Translations[1].Data; d.Title != "2" || d.Overview != "" || m.overview() != "ru" {
			t.Errorf("from %s: %+v, %q", from, d, m.overview())
		}
	}
	if m := GetMovie(8, "ru"); m != nil { // not found
		t.Errorf("got %+v", m)
	}
}
