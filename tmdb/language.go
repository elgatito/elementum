package tmdb

import (
	"slices"
	"strings"

	"github.com/elgatito/elementum/config"
)

// baseLanguage drops the region of a language like "de-DE" or "de_DE": TMDB marks images and translations with ISO 639-1.
func baseLanguage(language string) string {
	language, _, _ = strings.Cut(strings.ReplaceAll(language, "_", "-"), "-")
	return strings.ToLower(language)
}

// userLanguages is the order in which languages are used: the requested one (Kodi passes the configured language,
// the API the caller's lang), the second language, English.
func userLanguages(language string) (languages []string) {
	if language == "" {
		language = config.Get().Language
	}
	for _, l := range []string{language, config.Get().SecondLanguage, "en"} {
		if l = baseLanguage(l); l != "" && !slices.Contains(languages, l) {
			languages = append(languages, l)
		}
	}
	return languages
}

// GetUserLanguages returns list of languages to be used with include_*_language query parameters.
func GetUserLanguages(language string) string {
	return strings.Join(append(userLanguages(language), "null"), ",") // null is for images without text
}

// translated returns the text, or when TMDB has none its first translation in the user's languages or in the original one.
func (e *Entity) translated(text, originalLanguage string, field func(*TranslationData) string) string {
	if text != "" || e.Translations == nil {
		return text
	}
	for _, language := range append(userLanguages(""), baseLanguage(originalLanguage)) {
		i := slices.IndexFunc(e.Translations.Translations, func(tr *Translation) bool {
			return tr != nil && strings.ToLower(tr.Iso639_1) == language
		})
		if i < 0 || e.Translations.Translations[i].Data == nil {
			continue
		}
		// An empty title is one that is the same as the original, not a reason to take that of another region
		if text = field(e.Translations.Translations[i].Data); text != "" {
			return text
		}
	}
	return ""
}

// translatedTitle is translated for a title: TMDB answers with the original one when it has none in the language.
func (e *Entity) translatedTitle(title, original string, field func(*TranslationData) string) string {
	if title != "" && (title != original || e.OriginalLanguage == baseLanguage(config.Get().Language)) {
		return title
	}
	if t := e.translated("", e.OriginalLanguage, field); t != "" {
		return t
	}
	return title
}

func translatedName(d *TranslationData) string     { return d.Name }
func translatedOverview(d *TranslationData) string { return d.Overview }
func translatedTagLine(d *TranslationData) string  { return d.TagLine }
