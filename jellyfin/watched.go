package jellyfin

import (
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/elgatito/elementum/config"
)

// Ref is a movie or an episode named by a play URL.
type Ref struct {
	Movie           bool
	ID              int // movie TMDB id, or the show's
	Season, Episode int
}

// Key identifies the item in stored state.
func (r Ref) Key() string {
	if r.Movie {
		return fmt.Sprintf("movie/%d", r.ID)
	}
	return fmt.Sprintf("episode/%d/%d/%d", r.ID, r.Season, r.Episode)
}

var (
	movieRe   = regexp.MustCompile(`^/api/play/movies/(\d+)$`)
	episodeRe = regexp.MustCompile(`^/api/play/shows/(\d+)/seasons/(\d+)/episodes/(\d+)$`)
)

// ParsePlayURL recognises Elementum's own play URLs on any host (the address may have changed since the .strm
// was written): only a link whose token signs its path counts.
func ParsePlayURL(s string) (Ref, bool) {
	u, err := url.Parse(s)
	if err != nil {
		return Ref{}, false
	}
	var ref Ref
	var path string
	if m := movieRe.FindStringSubmatch(u.Path); m != nil {
		ref.Movie = true
		ref.ID, _ = strconv.Atoi(m[1])
		path = MoviePath(ref.ID)
	} else if m := episodeRe.FindStringSubmatch(u.Path); m != nil {
		ref.ID, _ = strconv.Atoi(m[1])
		ref.Season, _ = strconv.Atoi(m[2])
		ref.Episode, _ = strconv.Atoi(m[3])
		path = EpisodePath(ref.ID, ref.Season, ref.Episode)
	} else {
		return Ref{}, false
	}
	return ref, ValidToken(path, u.Query().Get("token"))
}

// UserID finds the Jellyfin user whose watched state is synced: the one named JellyfinUser, else the first administrator.
func UserID() (string, error) {
	var users []struct {
		ID     string
		Name   string
		Policy struct{ IsAdministrator bool }
	}
	if err := request(http.MethodGet, "/Users", nil, &users); err != nil {
		return "", err
	}
	name := config.Get().JellyfinUser
	for _, u := range users {
		if name == "" && u.Policy.IsAdministrator || name != "" && strings.EqualFold(u.Name, name) {
			return u.ID, nil
		}
	}
	if name == "" {
		return "", fmt.Errorf("Jellyfin has no administrator user")
	}
	return "", fmt.Errorf("Jellyfin has no user %q", name)
}

// Played is the Jellyfin item of one of our play URLs.
type Played struct {
	Ref    Ref
	ID     string
	Played bool
}

const pageSize = 500

// PlayedItems lists the movies and episodes of the Jellyfin library that hold our play URLs, by Ref.Key.
func PlayedItems(userID string) (map[string]Played, error) {
	out := map[string]Played{}
	for start := 0; ; start += pageSize {
		var page struct {
			Items []struct {
				ID           string
				UserData     struct{ Played bool }
				MediaSources []struct{ Path string }
			}
			TotalRecordCount int
		}
		q := url.Values{
			"userId": {userID}, "recursive": {"true"}, "includeItemTypes": {"Movie,Episode"},
			"fields": {"MediaSources"}, "enableImages": {"false"}, "enableUserData": {"true"},
			"startIndex": {strconv.Itoa(start)}, "limit": {strconv.Itoa(pageSize)},
		}
		if err := request(http.MethodGet, "/Items?"+q.Encode(), nil, &page); err != nil {
			return nil, err
		}
		for _, it := range page.Items {
			for _, ms := range it.MediaSources {
				if ref, ok := ParsePlayURL(ms.Path); ok {
					out[ref.Key()] = Played{ref, it.ID, it.UserData.Played}
					break
				}
			}
		}
		if len(page.Items) == 0 || start+len(page.Items) >= page.TotalRecordCount {
			return out, nil
		}
	}
}

// SetPlayed marks a Jellyfin item played or unplayed for the user.
func SetPlayed(userID, itemID string, played bool) error {
	method := http.MethodDelete
	if played {
		method = http.MethodPost
	}
	return request(method, "/UserPlayedItems/"+url.PathEscape(itemID)+"?userId="+url.QueryEscape(userID), nil, nil)
}
