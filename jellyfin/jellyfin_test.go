package jellyfin

import "testing"

func TestToken(t *testing.T) {
	p := EpisodePath(1399, 1, 2)
	if p != "/api/play/shows/1399/seasons/1/episodes/2" || MoviePath(603) != "/api/play/movies/603" {
		t.Fatalf("paths: %s %s", p, MoviePath(603))
	}
	tok := Token(p)
	if !ValidToken(p, tok) {
		t.Error("own token rejected")
	}
	if ValidToken(EpisodePath(1399, 1, 3), tok) || ValidToken(p, "") || ValidToken(p, tok[:10]) {
		t.Error("token of another path, empty or cut accepted")
	}
}
