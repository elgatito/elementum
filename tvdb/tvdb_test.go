package tvdb

import (
	"archive/zip"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/elgatito/elementum/config"
)

func TestGetShow(t *testing.T) {
	files := map[string]string{}
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		z := zip.NewWriter(w)
		for name, content := range files {
			f, _ := z.Create(name)
			f.Write([]byte(content))
		}
		z.Close()
	}))
	defer srv.Close()
	c := config.Get()
	oldEndpoint, oldProxy := endpoint, c.InternalProxyEnabled
	endpoint, c.InternalProxyEnabled = srv.URL, false
	defer func() { endpoint, c.InternalProxyEnabled = oldEndpoint, oldProxy }()

	// A show without the language that was asked for
	if show, err := getShow(1, "en"); err == nil {
		t.Errorf("a show from an empty archive: %+v", show)
	}

	files["en.xml"] = `<Data><Series><id>1</id><SeriesName>Show</SeriesName></Series>
<Episode><SeasonNumber>2</SeasonNumber><EpisodeNumber>1</EpisodeNumber><absolute_number>13</absolute_number></Episode></Data>`
	show, err := getShow(1, "en")
	if err != nil {
		t.Fatal(err)
	}
	if e := show.GetSeason(2).GetEpisode(1); show.SeriesName != "Show" || e == nil || e.AbsoluteNumber != 13 {
		t.Errorf("show %+v, episode %+v", show, e)
	}

	status = http.StatusNotFound
	if show, err := getShow(1, "en"); err == nil {
		t.Errorf("a show from an error page: %+v", show)
	}
}
