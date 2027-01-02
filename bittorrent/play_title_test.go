package bittorrent

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path"
	"strings"
	"testing"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/database"
	"github.com/elgatito/elementum/util/reqapi"
)

// The list of torrents shows the name of the movie also after a restart while TMDB does not answer, and never the one of
// another movie.
func TestPlayTitleIsSaved(t *testing.T) {
	isDown := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isDown {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		id := path.Base(r.URL.Path)
		fmt.Fprintf(w, `{"id": %s, "original_title": "M%[1]s", "original_name": "S%[1]s", "release_date": "2000-01-01"}`, id)
	}))
	endpoint, noCache := reqapi.TMDBAPI.Endpoint, config.Args.DisableCache
	reqapi.TMDBAPI.Endpoint, config.Args.DisableCache = srv.URL, true
	t.Cleanup(func() {
		srv.Close()
		reqapi.TMDBAPI.Endpoint, config.Args.DisableCache = endpoint, noCache
	})

	hash := strings.Repeat("7", 40)
	for _, step := range []struct {
		id              int
		mediaType       string
		files           []string
		season, episode int
		isDown          bool
		want            string
	}{
		{881, movieType, nil, 0, 0, false, "M881 (2000)"},
		{881, movieType, []string{"a.mkv"}, 0, 0, true, "M881 (2000)"}, // another file, the same movie
		{882, movieType, nil, 0, 0, true, ""},
		{882, movieType, nil, 0, 0, false, "M882 (2000)"},
		{1, episodeType, nil, 2, 3, false, "S883 S02E03"},
		{2, episodeType, nil, 2, 4, false, "S883 S02E04"},
		{2, episodeType, nil, 2, 4, true, "S883 S02E04"},
	} {
		isDown = step.isDown
		showID := 0
		if step.mediaType == episodeType {
			showID = 883
		}
		if err := database.GetStorm().UpdateBTItem(hash, step.id, step.mediaType, step.files, "", showID, step.season, step.episode); err != nil {
			t.Fatal(err)
		}
		tor := &Torrent{infoHash: hash} // as after a restart
		item := tor.FetchDBItem()
		if got := tor.getPlayTitle(); got != step.want || tor.getPlayTitle() != step.want {
			t.Errorf("%+v: %q", step, got)
		}
		if len(item.Files) != len(step.files) {
			t.Errorf("%+v: files %v", step, item.Files)
		}
	}
}
