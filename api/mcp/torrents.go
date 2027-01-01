package mcpapi

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var hashRe = regexp.MustCompile(`^[0-9a-fA-F]{40}$`)

type searchTorrentsArgs struct {
	TmdbID  int `json:"tmdb_id" jsonschema:"of the movie or the show"`
	Season  int `json:"season,omitempty" jsonschema:"shows only, with episode; 0 is specials"`
	Episode int `json:"episode,omitempty"`
	Page    int `json:"page,omitempty" jsonschema:"from 1"`
	Limit   int `json:"limit,omitempty" jsonschema:"page size, 1-100, default 30"`
}

type addTorrentArgs struct {
	Torrent  string `json:"torrent" jsonschema:"info_hash from search_torrents, or a magnet link"`
	TmdbID   int    `json:"tmdb_id,omitempty" jsonschema:"of the movie or the show"`
	Season   int    `json:"season,omitempty" jsonschema:"shows only; 0 is specials"`
	Episode  int    `json:"episode,omitempty" jsonschema:"leave out for a whole season"`
	AllFiles bool   `json:"all_files,omitempty" jsonschema:"download all files instead of choosing"`
}

type controlTorrentArgs struct {
	Action   torrentAction `json:"action"`
	InfoHash infoHash      `json:"info_hash,omitempty" jsonschema:"leave out to pause or resume all torrents"`
}

type torrentArgs struct {
	InfoHash infoHash `json:"info_hash"`
}

type setTorrentFilesArgs struct {
	InfoHash infoHash `json:"info_hash"`
	Indexes  []int    `json:"indexes" jsonschema:"file indexes from list_torrent_files"`
	Download bool     `json:"download"`
}

type assignTorrentArgs struct {
	InfoHash infoHash `json:"info_hash"`
	TmdbID   int      `json:"tmdb_id" jsonschema:"of the movie or the show"`
	Season   int      `json:"season,omitempty" jsonschema:"shows only; 0 is specials"`
	Episode  int      `json:"episode,omitempty" jsonschema:"leave out for a whole season"`
}

type removeTorrentArgs struct {
	InfoHash    infoHash `json:"info_hash"`
	DeleteFiles bool     `json:"delete_files" jsonschema:"also delete the downloaded data from the disk"`
}

func torrentTools(s *server) {
	handle(s, &mcp.Tool{Name: "search_torrents", Annotations: readOnly(),
		Description: "Find torrents for a movie (tmdb_id) or an episode (with season and episode). " +
			"It can take a minute; further pages are of the same search. Pass an item's info_hash to add_torrent.",
	}, s.searchTorrents)

	add(s, &mcp.Tool{Name: "list_torrents", Annotations: readOnly(),
		Description: "List active torrents with state and progress (0-1). Rates are bytes per second.",
	}, route[struct{}]("GET /torrents"))

	handle(s, &mcp.Tool{Name: "add_torrent", Annotations: changing(),
		Description: "Download a torrent. Give the tmdb_id, season and episode it is for, so that Elementum picks the right file and " +
			"plays it from this torrent; for a whole season leave out episode and give all_files=true. " +
			"Status: downloading; choose_files: call list_torrent_files, then set_torrent_files; " +
			"resolving: still looking for peers, check list_torrents later; exists: it was added before.",
	}, func(ctx context.Context, in addTorrentArgs, args map[string]any) (any, error) {
		uri := in.Torrent
		if hashRe.MatchString(uri) {
			uri = s.link(uri)
		} else if !strings.HasPrefix(uri, "magnet:") {
			return nil, errors.New("torrent must be a 40 digit info hash or a magnet link")
		}
		body := map[string]any{"uri": uri}
		if in.AllFiles {
			body["all_files"] = true
		}
		_, hasID := args["tmdb_id"]
		_, hasSeason := args["season"]
		_, hasEpisode := args["episode"]
		switch {
		case hasEpisode && !hasSeason:
			return nil, errors.New("episode needs a season")
		case hasSeason && !hasID:
			return nil, errors.New("season and episode need a tmdb_id")
		case hasID:
			body["item"] = torrentItem(args, in.TmdbID, in.Season, in.Episode)
		}
		return s.call(ctx, "POST /torrents", nil, body)
	})

	handle(s, &mcp.Tool{Name: "control_torrent", Annotations: changing(),
		Description: "Pause, resume or recheck the files of a torrent. Without info_hash, pause or resume all; " +
			"resuming all leaves those paused one by one.",
	}, func(ctx context.Context, in controlTorrentArgs, args map[string]any) (any, error) {
		if in.InfoHash != "" {
			return s.call(ctx, "POST /torrents/{info_hash}/{action}", args, nil)
		}
		if in.Action == "recheck" {
			return nil, errors.New("recheck needs an info_hash")
		}
		return s.call(ctx, "POST /torrents/{action}", args, nil)
	})

	add(s, &mcp.Tool{Name: "list_torrent_files", Annotations: readOnly(),
		Description: "List a torrent's files and which are chosen for download; right after a change it can show the old state. " +
			"If switchable is false (memory storage), files cannot be chosen.",
	}, route[torrentArgs]("GET /torrents/{info_hash}/files"))

	handle(s, &mcp.Tool{Name: "set_torrent_files", Annotations: changing(),
		Description: "Start or stop downloading files of a torrent. A paused one stays paused, then also resume it with control_torrent.",
	}, func(ctx context.Context, in setTorrentFilesArgs, _ map[string]any) (any, error) {
		if len(in.Indexes) == 0 {
			return nil, errors.New("indexes must not be empty")
		}
		for _, i := range in.Indexes {
			if _, err := s.call(ctx, "PUT /torrents/{info_hash}/files/{index}",
				map[string]any{"info_hash": in.InfoHash, "index": i}, map[string]any{"download": in.Download}); err != nil {
				return nil, fmt.Errorf("file %d: %w", i, err)
			}
		}
		return "done", nil
	})

	handle(s, &mcp.Tool{Name: "assign_torrent", Annotations: changing(),
		Description: "Tell Elementum which movie, season or episode a torrent is for, so that playing it uses this torrent.",
	}, func(ctx context.Context, in assignTorrentArgs, args map[string]any) (any, error) {
		_, hasSeason := args["season"]
		if _, ok := args["episode"]; ok && !hasSeason {
			return nil, errors.New("episode needs a season")
		}
		return s.call(ctx, "PUT /torrents/"+string(in.InfoHash)+"/item", nil, torrentItem(args, in.TmdbID, in.Season, in.Episode))
	})

	add(s, &mcp.Tool{Name: "remove_torrent", Annotations: destructive(),
		Description: "Remove a torrent; its playback, if any, stops. Ask the user first, above all before delete_files=true.",
	}, route[removeTorrentArgs]("DELETE /torrents/{info_hash}"))
}

// torrentItem is the API's TorrentItem; args tell season 0 from none.
func torrentItem(args map[string]any, id, season, episode int) map[string]any {
	item := map[string]any{"media_type": "movie", "tmdb_id": id}
	if _, ok := args["season"]; ok {
		item["media_type"], item["season"] = "episode", season
	}
	if _, ok := args["episode"]; ok {
		item["episode"] = episode
	}
	return item
}

// found is the result of a search. Elementum's own search cache is off by default, and the client gets no links, as they
// can hold passkeys.
type found struct {
	key   string
	items []any
	links map[string]string // by info hash
}

const maxFound = 10

func (s *server) keepFound(f found) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.found = append(slices.DeleteFunc(s.found, func(old found) bool { return old.key == f.key }), f)
	if len(s.found) > maxFound {
		s.found = slices.Delete(s.found, 0, 1)
	}
}

// link is a found torrent's with its trackers, or a bare magnet.
func (s *server) link(hash string) string {
	hash = strings.ToLower(hash)
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, f := range slices.Backward(s.found) {
		if link := f.links[hash]; link != "" {
			return link
		}
	}
	return "magnet:?xt=urn:btih:" + hash
}

// foundItems returns an earlier search's results, nil when there are none.
func (s *server) foundItems(key string) []any {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, f := range s.found {
		if f.key == key {
			return f.items
		}
	}
	return nil
}

// searchTorrents pages here: the API returns all results.
func (s *server) searchTorrents(ctx context.Context, in searchTorrentsArgs, args map[string]any) (any, error) {
	_, hasSeason := args["season"]
	_, hasEpisode := args["episode"]
	if hasSeason != hasEpisode {
		return nil, errors.New("give both season and episode, or neither")
	}
	route, title := "GET /movies/{tmdb_id}/streams", map[string]any{"tmdb_id": in.TmdbID}
	if hasSeason {
		route = "GET /shows/{tmdb_id}/seasons/{season}/episodes/{episode}/streams"
		title["season"], title["episode"] = in.Season, in.Episode
	}
	limit, page := in.Limit, max(in.Page, 1)
	if limit == 0 {
		limit = 30
	}
	limit = min(max(limit, 1), 100)

	key := fmt.Sprint(title)
	var list []any
	if page > 1 {
		list = s.foundItems(key)
	}
	if list == nil {
		v, err := s.request(ctx, route, title, nil)
		if err = cmp.Or(err, ctx.Err()); err != nil { // the API answers a client that left with an empty list
			return nil, err
		}
		list, _ = v.([]any)
		f := found{key: key, items: list, links: map[string]string{}}
		for _, item := range list {
			if item, ok := item.(map[string]any); ok {
				hash, _ := item["info_hash"].(string)
				f.links[strings.ToLower(hash)], _ = item["uri"].(string)
			}
		}
		slim(v)
		s.keepFound(f)
	}

	pages := (len(list) + limit - 1) / limit
	items := []any{}
	if page <= pages { // also keeps (page-1)*limit from overflowing
		items = list[(page-1)*limit : min(page*limit, len(list))]
	}
	return map[string]any{"total": len(list), "page": page, "total_pages": pages, "items": items}, nil
}
