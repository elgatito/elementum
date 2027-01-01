package mcpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
)

const testHash = "08ada5a7a6183aae1e09d831df6748d566095a10"

func TestTorrentTools(t *testing.T) {
	h := `"info_hash":"` + testHash + `"`
	base := "/api/torrents/" + testHash
	checkTools(t, []toolCall{
		{"list_torrents", `{}`, []string{"GET /api/torrents"}},
		{"add_torrent", `{"torrent":"` + testHash + `"}`, []string{"POST /api/torrents"}},
		{"add_torrent", `{"torrent":"magnet:?xt=urn:btih:` + testHash + `","tmdb_id":5,"all_files":true}`, []string{"POST /api/torrents"}},
		{"control_torrent", `{"action":"pause",` + h + `}`, []string{"POST " + base + "/pause"}},
		{"control_torrent", `{"action":"resume",` + h + `}`, []string{"POST " + base + "/resume"}},
		{"control_torrent", `{"action":"recheck",` + h + `}`, []string{"POST " + base + "/recheck"}},
		{"control_torrent", `{"action":"pause"}`, []string{"POST /api/torrents/pause"}},
		{"control_torrent", `{"action":"resume"}`, []string{"POST /api/torrents/resume"}},
		{"list_torrent_files", `{` + h + `}`, []string{"GET " + base + "/files"}},
		{"set_torrent_files", `{` + h + `,"indexes":[2,0],"download":false}`, []string{"PUT " + base + "/files/2", "PUT " + base + "/files/0"}},
		{"assign_torrent", `{` + h + `,"tmdb_id":5}`, []string{"PUT " + base + "/item"}},
		{"assign_torrent", `{` + h + `,"tmdb_id":5,"season":0}`, []string{"PUT " + base + "/item"}},
		{"remove_torrent", `{` + h + `,"delete_files":false}`, []string{"DELETE " + base + "?delete_files=false"}},
		{"remove_torrent", `{` + h + `,"delete_files":true}`, []string{"DELETE " + base + "?delete_files=true"}},
	})
}

func TestBodies(t *testing.T) {
	f, s := newClient(t)
	for _, tt := range []struct{ tool, args, body string }{
		{"add_torrent", `{"torrent":"` + testHash + `","tmdb_id":5,"season":0,"episode":3}`,
			`{"item":{"episode":3,"media_type":"episode","season":0,"tmdb_id":5},"uri":"magnet:?xt=urn:btih:` + testHash + `"}`},
		{"add_torrent", `{"torrent":"magnet:?xt=urn:btih:` + testHash + `&dn=a"}`, `{"uri":"magnet:?xt=urn:btih:` + testHash + `\u0026dn=a"}`},
		{"add_torrent", `{"torrent":"` + testHash + `","tmdb_id":5,"all_files":true}`,
			`{"all_files":true,"item":{"media_type":"movie","tmdb_id":5},"uri":"magnet:?xt=urn:btih:` + testHash + `"}`},
		{"set_torrent_files", `{"info_hash":"` + testHash + `","indexes":[2],"download":false}`, `{"download":false}`},
		{"set_watched", `{"kind":"episode","tmdb_id":5,"season":0,"episode":3,"watched":true}`, `{"episode":3,"season":0,"tmdb_id":5}`},
		{"assign_torrent", `{"info_hash":"` + testHash + `","tmdb_id":5,"season":2,"episode":3}`,
			`{"episode":3,"media_type":"episode","season":2,"tmdb_id":5}`},
	} {
		f.bodies = nil
		if text, isError := callTool(t, s, tt.tool, tt.args); isError {
			t.Errorf("%s %s: %s", tt.tool, tt.args, text)
		}
		if !slices.Equal(f.bodies, []string{tt.body}) {
			t.Errorf("%s: bodies %q, want %q", tt.tool, f.bodies, tt.body)
		}
	}
}

func TestRefusedArguments(t *testing.T) {
	f, s := newClient(t)
	h := `"info_hash":"` + testHash + `"`
	for _, tt := range [][2]string{
		{"search_torrents", `{"tmdb_id":5,"season":1}`},
		{"search_torrents", `{"tmdb_id":5,"episode":1}`},
		{"add_torrent", `{"torrent":"abc"}`},
		{"add_torrent", `{"torrent":"http://example.org/a.torrent"}`},
		{"add_torrent", `{"torrent":"` + testHash + `","season":1}`},
		{"add_torrent", `{"torrent":"` + testHash + `","tmdb_id":5,"episode":1}`},
		{"assign_torrent", `{` + h + `,"tmdb_id":5,"episode":1}`},
		{"control_torrent", `{"action":"recheck"}`},
		{"discover_titles", `{"media":"shows","cast":[1]}`},
		{"list_torrent_files", `{"info_hash":"../x"}`},
		{"set_torrent_files", `{` + h + `,"indexes":[],"download":true}`},
		{"remove_torrent", `{` + h + `}`},
	} {
		if text, isError := callTool(t, s, tt[0], tt[1]); !isError {
			t.Errorf("%s %s accepted: %s", tt[0], tt[1], text)
		}
	}
	if len(f.requests) != 0 {
		t.Errorf("requests for bad arguments: %q", f.requests)
	}

	f.status, f.answer = 404, `{"error":{"code":"not_found","message":"file not found"}}`
	text, isError := callTool(t, s, "set_torrent_files", `{`+h+`,"indexes":[7,8],"download":true}`)
	if !isError || text != "file 7: not_found: file not found" || len(f.requests) != 1 {
		t.Errorf("got %q (error %v), requests %q", text, isError, f.requests)
	}
}

func TestSearchTorrents(t *testing.T) {
	f, s := newClient(t)
	one := `{"uri":"magnet:?secret","info_hash":"` + testHash + `","name":"n","provider":"p","size_bytes":1,"seeds":1,"peers":1,` +
		`"resolution":null,"rip":null,"codec":null,"audio":null,"language":null,"multi_provider":false}`
	f.answer = "[" + strings.TrimSuffix(strings.Repeat(one+",", 70), ",") + "]"

	const episode = "GET /api/shows/5/seasons/0/episodes/2/streams"
	for _, tt := range []struct {
		args, request      string
		page, pages, items int
	}{
		{`{"tmdb_id":5}`, "GET /api/movies/5/streams", 1, 3, 30},
		{`{"tmdb_id":5,"season":0,"episode":2,"page":3}`, episode, 3, 3, 10},
		{`{"tmdb_id":5,"page":4}`, "", 4, 3, 0},
		{`{"tmdb_id":5,"page":2000000000,"limit":100}`, "", 2000000000, 1, 0},
		{`{"tmdb_id":5,"limit":1000,"page":-1}`, "GET /api/movies/5/streams", 1, 1, 70},
		{`{"tmdb_id":5,"limit":-1}`, "GET /api/movies/5/streams", 1, 70, 1},
	} {
		f.requests = nil
		text, isError := callTool(t, s, "search_torrents", tt.args)
		var got struct {
			Total, Page int
			Pages       int `json:"total_pages"`
			Items       []any
		}
		if err := json.Unmarshal([]byte(text), &got); isError || err != nil {
			t.Errorf("%s: %s", tt.args, text)
			continue
		}
		if got.Total != 70 || got.Page != tt.page || got.Pages != tt.pages || got.Items == nil || len(got.Items) != tt.items {
			t.Errorf("%s: total %d, page %d of %d, %d items", tt.args, got.Total, got.Page, got.Pages, len(got.Items))
		}
		if strings.Contains(text, `"uri"`) || strings.Contains(text, "secret") {
			t.Errorf("%s: torrent link in %s", tt.args, text)
		}
		if strings.Join(f.requests, " ") != tt.request {
			t.Errorf("%s: requests %q", tt.args, f.requests)
		}
	}
}

// A torrent is added with the link of its search, which has the trackers, however the client writes the hash.
func TestFoundLink(t *testing.T) {
	f, s := newClient(t)
	const link = `magnet:?xt=urn:btih:` + testHash + `&tr=udp://tracker`
	search := func(id int, answer string) {
		f.answer = answer
		callTool(t, s, "search_torrents", fmt.Sprintf(`{"tmdb_id":%d}`, id))
	}
	added := func() string {
		f.bodies = nil
		callTool(t, s, "add_torrent", `{"torrent":"`+strings.ToUpper(testHash)+`"}`)
		var b struct{ URI string }
		json.Unmarshal([]byte(f.bodies[0]), &b)
		return b.URI
	}
	search(5, `[{"uri":"`+link+`","info_hash":"`+testHash+`"}]`)
	if got := added(); got != link {
		t.Errorf("got %s, want %s", got, link)
	}
	for id := range maxFound {
		search(100+id, `[]`)
	}
	if got := added(); got != "magnet:?xt=urn:btih:"+testHash {
		t.Errorf("after %d other searches: %s", maxFound, got)
	}
}

func TestCancelledSearch(t *testing.T) {
	s := newServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, `[]`) }), "1")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if v, err := s.searchTorrents(ctx, searchTorrentsArgs{TmdbID: 5}, nil); err == nil || len(s.found) != 0 {
		t.Errorf("got %v, kept %v", v, s.found)
	}
}
