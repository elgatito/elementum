package tmdb

import (
	"strings"
	"testing"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/fanart"
	"github.com/elgatito/elementum/xbmc"
)

// setLanguages sets the languages of the user for a test.
func setLanguages(t *testing.T, language, second, region string) {
	c := config.Get()
	old := *c
	t.Cleanup(func() { *c = old })
	c.Language, c.SecondLanguage, c.Region = language, second, region
	c.UseFanartTv = false
}

// tmdbImages makes images from "language-REGION" names, the name is the path as well.
func tmdbImages(names ...string) (res []*Image) {
	for _, n := range names {
		language, region, _ := strings.Cut(strings.TrimRight(n, "0123456789"), "-")
		res = append(res, &Image{FilePath: "/" + n + ".jpg", Iso639_1: language, Iso3166_1: region})
	}
	return
}

func fanartImages(languages ...string) (res []*fanart.Image) {
	for _, l := range languages {
		res = append(res, &fanart.Image{URL: "http://f/" + l, Lang: l})
	}
	return
}

func chosen(url string) string {
	return strings.TrimPrefix(url[strings.LastIndex(url, "/")+1:], "/")
}

func TestPosterLanguage(t *testing.T) {
	for name, tc := range map[string]struct {
		language, second, region string
		fanart                   []*fanart.Image
		tmdb                     []*Image
		want                     string
	}{
		"fanart.tv does not replace the user's language": {"ru", "en", "RU", fanartImages("en", "", "00"), tmdbImages("en-US", "ru-RU"), "ru-RU.jpg"},
		"fanart.tv is first in the same language":        {"ru", "en", "RU", fanartImages("en", "ru"), tmdbImages("ru-RU"), "ru"},
		"second language": {"ru", "de", "RU", fanartImages("en"), tmdbImages("en-US", "de-DE"), "de-DE.jpg"},
		"English when it is not the second language": {"ru", "de", "RU", fanartImages("fr", "en"), nil, "en"},
		"an unknown language is not used":            {"ru", "en", "RU", fanartImages("fr", "00"), tmdbImages("fr-FR", ""), "default.jpg"},
		"region":                                     {"pt", "en", "BR", nil, tmdbImages("pt-PT", "pt-BR"), "pt-BR.jpg"},
		"another region":                             {"pt", "en", "AO", nil, tmdbImages("en-US", "pt-PT", "pt-BR"), "pt-PT.jpg"},
		"cached images have no region":               {"pt", "en", "BR", nil, tmdbImages("en", "pt"), "pt.jpg"},
		"language with a region":                     {"pt-BR", "en", "BR", nil, tmdbImages("en-US", "pt-PT", "pt-BR"), "pt-BR.jpg"},
		"codes of fanart.tv":                         {"uk", "cs", "UA", fanartImages("cz", "ua"), tmdbImages("en-US"), "ua"},
	} {
		t.Run(name, func(t *testing.T) {
			setLanguages(t, tc.language, tc.second, tc.region)
			item := &xbmc.ListItem{}
			setArt(item, artSource{&Entity{PosterPath: "/default.jpg", Images: &Images{Posters: tc.tmdb}}, fanart.Art{Poster: tc.fanart}})
			if got := chosen(item.Art.Poster); got != tc.want {
				t.Errorf("poster %s, want %s", got, tc.want)
			}
			if item.Art.AvailableArtworks.Poster[0] != item.Art.Poster {
				t.Errorf("offered posters: %v", item.Art.AvailableArtworks.Poster)
			}
		})
	}
}

func TestArtWithAndWithoutText(t *testing.T) {
	setLanguages(t, "ru", "en", "RU")
	e := &Entity{BackdropPath: "/backdrop.jpg", Images: &Images{
		Backdrops: tmdbImages("1", "en-US", "2"),
		Logos:     []*Image{{FilePath: "/en.png", Iso639_1: "en"}, {FilePath: "/ru.svg", Iso639_1: "ru"}},
	}}

	item := &xbmc.ListItem{}
	setArt(item, artSource{Entity: e})
	if got := chosen(item.Art.FanArt); got != "backdrop.jpg" {
		t.Errorf("fan art %s", got)
	}
	if got := chosen(item.Art.Landscape); got != "en-US.jpg" {
		t.Errorf("landscape %s, one without text is left to the skin", got)
	}
	if got := chosen(item.Art.ClearLogo); got != "ru.png" {
		t.Errorf("logo %s", got)
	}
	if item.Art.Poster != "" || item.Art.Banner != "" {
		t.Errorf("made up %+v", item.Art)
	}

	item = &xbmc.ListItem{}
	setArt(item, artSource{e, fanart.Art{Background: fanartImages("en", "00"), Landscape: fanartImages("00", "en")}})
	if got := chosen(item.Art.FanArt); got != "00" {
		t.Errorf("fan art %s, want the one without text", got)
	}
	if got := chosen(item.Art.Landscape); got != "en" {
		t.Errorf("landscape %s", got)
	}

	item = &xbmc.ListItem{}
	setArt(item, artSource{Entity: &Entity{Images: &Images{Backdrops: tmdbImages("1", "2")}}})
	if item.Art.Landscape != "" || chosen(item.Art.FanArt) != "1.jpg" {
		t.Errorf("only backdrops without text: landscape %q, fan art %q", item.Art.Landscape, item.Art.FanArt)
	}

	many := &Entity{Images: &Images{Posters: tmdbImages("en1", "en2", "en3", "en4", "en5", "en6", "en7", "en8", "en9", "en10", "en11", "ru12", "ru12")}}
	setArt(item, artSource{Entity: many})
	if got := item.Art.AvailableArtworks.Poster; len(got) != maxArtworks || chosen(got[0]) != "ru12.jpg" || chosen(got[1]) != "en1.jpg" {
		t.Errorf("offered posters: %v", got)
	}
}

func TestSeasonArt(t *testing.T) {
	setLanguages(t, "ru", "en", "RU")
	image := func(season, language string) *fanart.ShowImage {
		return &fanart.ShowImage{Image: fanart.Image{URL: "http://f/" + season + language, Lang: language}, Season: season}
	}
	show := &Show{
		Entity: Entity{PosterPath: "/show.jpg", BackdropPath: "/show-backdrop.jpg", Images: &Images{Posters: tmdbImages("ru-RU"), Backdrops: tmdbImages("ru-RU")}},
		FanArt: &fanart.Show{
			SeasonPoster: []*fanart.ShowImage{image("1", "ru"), image("2", "de")},
			SeasonThumb:  []*fanart.ShowImage{image("1", "en")},
			TVPoster:     []*fanart.ShowImage{image("", "ru")},
		},
	}
	art := func(s *Season) *xbmc.ListItemArt {
		item := &xbmc.ListItem{}
		s.SetArt(show, item)
		if chosen(item.Art.TvShowPoster) != "ru" || item.Thumbnail != item.Art.Thumbnail || chosen(item.Thumbnail) != "show-backdrop.jpg" {
			t.Errorf("season %d: %+v", s.Season, item.Art)
		}
		return item.Art
	}
	if a := art(&Season{Season: 1}); chosen(a.Poster) != "1ru" || chosen(a.Landscape) != "ru-RU.jpg" {
		t.Errorf("season 1: poster %s, landscape %s", a.Poster, a.Landscape)
	}
	// Its own poster in another language still tells the season from the others
	if a := art(&Season{Season: 2, Entity: Entity{PosterPath: "/season2.jpg"}}); chosen(a.Poster) != "season2.jpg" {
		t.Errorf("season 2: poster %s", a.Poster)
	}
	if a := art(&Season{Season: 3}); chosen(a.Poster) != "ru" {
		t.Errorf("season 3 has no poster, and got %s", a.Poster)
	}

	item := &xbmc.ListItem{}
	episode := &Episode{StillPath: "/still.jpg", Entity: Entity{Images: &Images{Stills: tmdbImages("a", "b")}}}
	episode.SetArt(show, &Season{Season: 1}, item)
	if chosen(item.Thumbnail) != "still.jpg" || chosen(item.Art.Poster) != "1ru" || chosen(item.Art.TvShowPoster) != "ru" || len(item.Art.AvailableArtworks.Thumbnail) != 2 {
		t.Errorf("episode: %s %+v", item.Thumbnail, item.Art)
	}
}
