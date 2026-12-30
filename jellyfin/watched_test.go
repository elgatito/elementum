package jellyfin

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/elgatito/elementum/config"
)

func TestParsePlayURL(t *testing.T) {
	for _, tt := range []struct {
		url string
		ref Ref
		ok  bool
	}{
		{PlayURL(BaseURL(), MoviePath(603)), Ref{Movie: true, ID: 603}, true},
		{"http://other-host:1/api/play/shows/1399/seasons/1/episodes/2?token=" + Token(EpisodePath(1399, 1, 2)), Ref{ID: 1399, Season: 1, Episode: 2}, true},
		{"http://h/api/play/movies/603?token=bad", Ref{}, false},
		{"http://h/api/play/movies/604?token=" + Token(MoviePath(603)), Ref{}, false},
		{"http://example.com/video.mkv", Ref{}, false},
	} {
		if ref, ok := ParsePlayURL(tt.url); ok != tt.ok || (ok && ref != tt.ref) {
			t.Errorf("%s: %v %v", tt.url, ref, ok)
		}
	}
}

func TestUserIDAndItems(t *testing.T) {
	good := PlayURL(BaseURL(), MoviePath(603))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/Users":
			w.Write([]byte(`[{"Id":"u1","Name":"Kid","Policy":{"IsAdministrator":false}},{"Id":"u2","Name":"Dad","Policy":{"IsAdministrator":true}}]`))
		case "/Items":
			if r.URL.Query().Get("userId") != "u2" {
				w.WriteHeader(400)
				return
			}
			w.Write([]byte(`{"TotalRecordCount":2,"Items":[
				{"Id":"a","UserData":{"Played":true},"MediaSources":[{"Path":"` + good + `"}]},
				{"Id":"b","UserData":{"Played":true},"MediaSources":[{"Path":"http://example.com/x"}]}]}`))
		}
	}))
	defer srv.Close()
	c := config.Get()
	defer func(u, k, n string) { c.JellyfinURL, c.JellyfinAPIKey, c.JellyfinUser = u, k, n }(c.JellyfinURL, c.JellyfinAPIKey, c.JellyfinUser)
	c.JellyfinURL, c.JellyfinAPIKey = srv.URL, "k"

	for name, want := range map[string]string{"": "u2", "kid": "u1"} {
		c.JellyfinUser = name
		if id, err := UserID(); err != nil || id != want {
			t.Errorf("user %q: %q %v", name, id, err)
		}
	}
	c.JellyfinUser = "nobody"
	if _, err := UserID(); err == nil {
		t.Error("unknown user accepted")
	}

	items, err := PlayedItems("u2")
	if err != nil || len(items) != 1 || items["movie/603"].ID != "a" || !items["movie/603"].Played {
		t.Errorf("%v %v", items, err)
	}
	if _, err := PlayedItems("u1"); err == nil {
		t.Error("error answer accepted")
	}
}
