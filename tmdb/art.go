package tmdb

import (
	"cmp"
	"slices"
	"strings"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/fanart"
	"github.com/elgatito/elementum/xbmc"
)

// maxArtworks is how many images of a kind Kodi gets to choose from. A popular movie has over a hundred of each,
// which made a page of a list three times bigger, and the add-on hands them to Kodi one by one.
const maxArtworks = 10

// artSource has the images of a title, those of fanart.tv only when it is enabled.
type artSource struct {
	*Entity
	fanart fanart.Art
}

// gallery collects images of one kind, for Kodi to show the first and to offer the others.
type gallery struct {
	languages []string // from the best one
	images    []rankedImage
}

type rankedImage struct {
	path string // a TMDB path or a whole address
	rank int    // lower is better
}

// The ranks after the languages of the user
const (
	rankDefault  = 100 // what TMDB chose, can be in the original language
	rankTextless = 101
)

func (g *gallery) add(path string, rank int) {
	if path != "" {
		g.images = append(g.images, rankedImage{path, rank})
	}
}

// addWithText adds an image that should have the title on it. One in a language the user does not know is left out.
func (g *gallery) addWithText(path, language, region string) {
	if language == "" {
		g.add(path, rankTextless)
		return
	}
	for rank, l := range g.languages {
		if l == language || l == language+"-"+region {
			g.add(path, rank)
			return
		}
	}
}

// addWithoutText adds an image that should have no text.
func (g *gallery) addWithoutText(path, language string) {
	if language == "" {
		g.add(path, 0)
	} else if slices.Contains(g.languages, language) {
		g.add(path, rankTextless)
	}
}

// urls returns addresses of the images from the best one. Images of the same rank stay in the order they were added.
func (g *gallery) urls(quality ImageQualityIdentifier) (urls []string) {
	slices.SortStableFunc(g.images, func(a, b rankedImage) int { return cmp.Compare(a.rank, b.rank) })
	for _, i := range g.images {
		if len(urls) == maxArtworks {
			break
		}
		url := i.path
		if !strings.HasPrefix(url, "http") {
			// Kodi does not support SVG, but TMDB has each of them as PNG too
			if name, svg := strings.CutSuffix(url, ".svg"); svg {
				url = name + ".png"
			}
			url = ImageURL(url, quality)
		}
		if !slices.Contains(urls, url) {
			urls = append(urls, url)
		}
	}
	return urls
}

// imageLanguages is userLanguages with the region of the user first, as Brazilian and Portuguese posters differ only by it.
func imageLanguages() []string {
	languages := userLanguages("")
	return append([]string{languages[0] + "-" + config.Get().Region}, languages...)
}

// posters collects the posters of a title.
func (s artSource) posters(languages []string) *gallery {
	g := &gallery{languages: languages}
	for _, i := range s.fanart.Poster {
		if i != nil {
			g.addWithText(i.URL, i.Language(), config.Get().Region)
		}
	}
	if s.Images != nil {
		for _, i := range s.Images.Posters {
			g.addWithText(i.FilePath, i.Iso639_1, i.Iso3166_1)
		}
	}
	g.add(s.PosterPath, rankDefault)
	return g
}

// setArt sets the images of an item. The sources go from the closest one, like a season and then its show: a poster
// comes from the first that has any, other images from the one that has it in the best language.
func setArt(item *xbmc.ListItem, sources ...artSource) {
	if item.Art == nil {
		item.Art = &xbmc.ListItemArt{}
	}
	if item.Art.AvailableArtworks == nil {
		item.Art.AvailableArtworks = &xbmc.Artworks{}
	}
	art, available, quality := item.Art, item.Art.AvailableArtworks, GetImageQualities()

	languages := imageLanguages()
	newGallery := func() *gallery { return &gallery{languages: languages} }
	poster, banner, background, keyArt := newGallery(), newGallery(), newGallery(), newGallery()
	clearArt, clearLogo, landscape, discArt := newGallery(), newGallery(), newGallery(), newGallery()
	addFanart := func(g *gallery, images []*fanart.Image) {
		for _, i := range images {
			if i != nil {
				g.addWithText(i.URL, i.Language(), config.Get().Region) // fanart.tv does not tell the region
			}
		}
	}

	for _, s := range sources {
		images := s.Images
		if images == nil {
			images = &Images{}
		}
		if len(poster.images) == 0 {
			poster = s.posters(languages)
		}
		for _, i := range s.fanart.Background {
			if i != nil {
				background.addWithoutText(i.URL, i.Language())
				keyArt.addWithoutText(i.URL, i.Language())
			}
		}
		background.add(s.BackdropPath, 0)
		addFanart(landscape, s.fanart.Landscape)
		for _, i := range images.Backdrops {
			background.addWithoutText(i.FilePath, i.Iso639_1)
			if i.Iso639_1 != "" { // without one the skin makes a landscape of the fan art and the logo
				landscape.addWithText(i.FilePath, i.Iso639_1, i.Iso3166_1)
			}
		}
		addFanart(clearLogo, s.fanart.ClearLogo)
		for _, i := range images.Logos {
			clearLogo.addWithText(i.FilePath, i.Iso639_1, i.Iso3166_1)
		}
		addFanart(banner, s.fanart.Banner)
		addFanart(clearArt, s.fanart.ClearArt)
		addFanart(discArt, s.fanart.DiscArt)
	}

	// An empty gallery leaves what the item has
	set := func(image *string, choice *[]string, g *gallery, quality ImageQualityIdentifier) {
		if urls := g.urls(quality); len(urls) > 0 {
			*image, *choice = urls[0], urls
		}
	}
	set(&art.Poster, &available.Poster, poster, quality.Poster)
	set(&art.Banner, &available.Banner, banner, "")
	set(&art.FanArt, &available.FanArt, background, quality.FanArt)
	set(&art.KeyArt, &available.KeyArt, keyArt, "")
	set(&art.ClearArt, &available.ClearArt, clearArt, "")
	set(&art.ClearLogo, &available.ClearLogo, clearLogo, quality.Logo)
	set(&art.Landscape, &available.Landscape, landscape, quality.Landscape)
	set(&art.DiscArt, &available.DiscArt, discArt, "")
	art.FanArts = available.FanArt

	for _, s := range sources {
		if s.BackdropPath != "" {
			art.Thumbnail = ImageURL(s.BackdropPath, quality.Thumbnail)
			break
		}
	}
	item.Thumbnail = art.Thumbnail
}
