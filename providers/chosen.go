package providers

import (
	"context"
	"fmt"
	"slices"
	"strconv"

	"github.com/anacrolix/missinggo/perf"

	"github.com/elgatito/elementum/bittorrent"
	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/database"
	"github.com/elgatito/elementum/ui"
)

// InTorrentsMap asks to reuse the torrent chosen earlier for tmdbID; a declined torrent is also dropped from the search cache under cacheKey.
// A question that ends with ctx counts as neither.
func InTorrentsMap(ctx context.Context, host ui.Host, tmdbID, cacheKey string) *bittorrent.TorrentFile {
	if !config.Get().UseCacheSelection || tmdbID == "" {
		return nil
	}

	defer perf.ScopeTimer()()

	tmdbInt, _ := strconv.Atoi(tmdbID)
	var ti database.TorrentAssignItem
	var tm database.TorrentAssignMetadata
	if err := database.GetStormDB().One("TmdbID", tmdbInt, &ti); err != nil {
		return nil
	}
	if err := database.GetStormDB().One("InfoHash", ti.InfoHash, &tm); err != nil || len(tm.Metadata) == 0 {
		return nil
	}

	torrent := &bittorrent.TorrentFile{}
	if tm.Metadata[0] == '{' {
		torrent.UnmarshalJSON(tm.Metadata)
	} else {
		torrent.LoadFromBytes(tm.Metadata)
	}

	if len(torrent.URI) > 0 {
		if config.Get().SilentStreamStart {
			return torrent
		}
		// Unanswered counts as declined.
		if yes, _ := host.Confirm(ctx, ui.Question{Title: "Elementum", Message: fmt.Sprintf("LOCALIZE[30260];;[B]%s[/B]", torrent.Title), Style: ui.ConfirmFocused, Default: true}); yes {
			return torrent
		}
		if ctx.Err() != nil {
			return nil
		}
	}

	database.GetStormDB().DeleteStruct(&ti)
	database.GetStorm().CleanupTorrentLink(ti.InfoHash)

	// Otherwise auto-play picks the declined (often dead) torrent from cached results again
	if cached, err := GetCachedTorrents(cacheKey); err == nil && len(cached) > 0 {
		kept := slices.DeleteFunc(cached, func(t *bittorrent.TorrentFile) bool { return t.InfoHash == ti.InfoHash })
		if len(kept) != len(cached) {
			SetCachedTorrents(cacheKey, kept)
		}
	}

	return nil
}
