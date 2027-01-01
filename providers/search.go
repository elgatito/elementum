package providers

import (
	"cmp"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/anacrolix/sync"
	"github.com/op/go-logging"

	"github.com/elgatito/elementum/bittorrent"
	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/tmdb"
	"github.com/elgatito/elementum/ui"
	"github.com/elgatito/elementum/util"
	"github.com/elgatito/elementum/xbmc"
)

const (
	// SortMovies ...
	SortMovies = iota
	// SortShows ...
	SortShows
)

const (
	// SortBySeeders ...
	SortBySeeders = iota
	// SortByResolution ...
	SortByResolution
	// SortBalanced ...
	SortBalanced
	// SortBySize ...
	SortBySize
)

const (
	// Sort1080p720p480p ...
	Sort1080p720p480p = iota
	// Sort720p1080p480p ...
	Sort720p1080p480p
	// Sort720p480p1080p ...
	Sort720p480p1080p
	// Sort480p720p1080p ...
	Sort480p720p1080p
)

var (
	trackerTimeout = 6000 * time.Millisecond
	log            = logging.MustGetLogger("linkssearch")
)

// Search ...
func Search(xbmcHost *xbmc.XBMCHost, searchers []Searcher, query string) []*bittorrent.TorrentFile {
	return searchAll(xbmcHost, searchers, SortMovies, false, func(s Searcher) []*bittorrent.TorrentFile {
		return s.SearchLinks(query)
	})
}

// SearchMovie ...
func SearchMovie(xbmcHost *xbmc.XBMCHost, searchers []MovieSearcher, movie *tmdb.Movie) []*bittorrent.TorrentFile {
	return searchAll(xbmcHost, searchers, SortMovies, false, func(s MovieSearcher) []*bittorrent.TorrentFile {
		return s.SearchMovieLinks(movie)
	})
}

// SearchMovieSilent ...
func SearchMovieSilent(xbmcHost *xbmc.XBMCHost, searchers []MovieSearcher, movie *tmdb.Movie, withAuth bool) []*bittorrent.TorrentFile {
	return searchAll(xbmcHost, searchers, SortMovies, true, func(s MovieSearcher) []*bittorrent.TorrentFile {
		return s.SearchMovieLinksSilent(movie, withAuth)
	})
}

// SearchSeason ...
func SearchSeason(xbmcHost *xbmc.XBMCHost, searchers []SeasonSearcher, show *tmdb.Show, season *tmdb.Season) []*bittorrent.TorrentFile {
	return searchAll(xbmcHost, searchers, SortShows, false, func(s SeasonSearcher) []*bittorrent.TorrentFile {
		return s.SearchSeasonLinks(show, season)
	})
}

// SearchEpisode ...
func SearchEpisode(xbmcHost *xbmc.XBMCHost, searchers []EpisodeSearcher, show *tmdb.Show, season *tmdb.Season, episode *tmdb.Episode) []*bittorrent.TorrentFile {
	return searchAll(xbmcHost, searchers, SortShows, false, func(s EpisodeSearcher) []*bittorrent.TorrentFile {
		return s.SearchEpisodeLinks(show, season, episode)
	})
}

// SearchEpisodeSilent is SearchEpisode without Kodi dialogs, in Elementum and in the providers.
func SearchEpisodeSilent(xbmcHost *xbmc.XBMCHost, searchers []EpisodeSearcher, show *tmdb.Show, season *tmdb.Season, episode *tmdb.Episode, withAuth bool) []*bittorrent.TorrentFile {
	return searchAll(xbmcHost, searchers, SortShows, true, func(s EpisodeSearcher) []*bittorrent.TorrentFile {
		return s.SearchEpisodeLinksSilent(show, season, episode, withAuth)
	})
}

// searchAll runs search on every searcher concurrently and resolves the merged links.
func searchAll[S any](xbmcHost *xbmc.XBMCHost, searchers []S, sortType int, isSilent bool, search func(S) []*bittorrent.TorrentFile) []*bittorrent.TorrentFile {
	torrentsChan := make(chan *bittorrent.TorrentFile)
	go func() {
		wg := sync.WaitGroup{}
		for _, searcher := range searchers {
			wg.Add(1)
			go func(searcher S) {
				defer wg.Done()
				defer util.LogPanic("A provider failed")
				for _, torrent := range search(searcher) {
					torrentsChan <- torrent
				}
			}(searcher)
		}
		wg.Wait()
		close(torrentsChan)
	}()

	return processLinks(xbmcHost, torrentsChan, sortType, isSilent)
}

func processLinks(xbmcHost *xbmc.XBMCHost, torrentsChan chan *bittorrent.TorrentFile, sortType int, isSilent bool) []*bittorrent.TorrentFile {
	torrentsMap := map[string]*bittorrent.TorrentFile{}

	torrents := make([]*bittorrent.TorrentFile, 0)

	log.Info("Resolving torrent files...")
	var progress atomic.Int32
	progressTotal := 1
	progressUpdate := make(chan string)

	wg := sync.WaitGroup{}
	for torrent := range torrentsChan {
		wg.Add(1)
		if !strings.HasPrefix(torrent.URI, "magnet") {
			progressTotal++
		}
		torrents = append(torrents, torrent)
		go func(torrent *bittorrent.TorrentFile) {
			defer wg.Done()

			if torrent.IsMagnet() {
				torrent.Resolve()
				return
			}

			// Resolves a copy: after the timeout it still runs, while the torrent is already used below
			resolved := make(chan *bittorrent.TorrentFile, 1)
			go func(t bittorrent.TorrentFile) {
				defer close(resolved)
				defer util.LogPanic("Could not read a torrent file")
				if err := t.Resolve(); err != nil {
					log.Warningf("Resolve failed for %s : %s", t.URI, err.Error())
					return
				}
				resolved <- &t
			}(*torrent)

			select {
			case <-time.After(trackerTimeout * 2):
			case t := <-resolved:
				if t != nil {
					*torrent = *t
				}
			}
			progress.Add(1)
			progressUpdate <- "LOCALIZE[30117]"
		}(torrent)
	}

	var dialogProgressBG ui.ProgressHandle
	if !isSilent && xbmcHost != nil {
		dialogProgressBG = ui.For(xbmcHost).Progress(ui.Progress{Title: "Elementum", Message: "LOCALIZE[30117]", Background: true})
	}
	// Drain until closed so resolvers never block on send; the dialog is optional.
	readerDone := make(chan struct{})
	go func(dialog ui.ProgressHandle) {
		defer close(readerDone)
		for msg := range progressUpdate {
			if dialog != nil {
				dialog.Update(int(progress.Load())*100/progressTotal, "Elementum", msg)
			}
		}
	}(dialogProgressBG)

	wg.Wait()
	// All senders are done, so closing is safe; wait for the reader before touching the dialog.
	close(progressUpdate)
	<-readerDone

	if dialogProgressBG != nil {
		dialogProgressBG.Update(100, "Elementum", "LOCALIZE[30117]")
	}

	for _, torrent := range torrents {
		if torrent.InfoHash == "" {
			continue
		}

		torrentKey := torrent.InfoHash
		if torrent.IsPrivate {
			torrentKey = torrent.InfoHash + "-" + torrent.Provider
		}

		if existingTorrent, exists := torrentsMap[torrentKey]; exists {
			// Collect all trackers
			for _, trackerURL := range torrent.Trackers {
				if !slices.Contains(existingTorrent.Trackers, trackerURL) {
					existingTorrent.Trackers = append(existingTorrent.Trackers, trackerURL)
				}
			}

			existingTorrent.Provider += ", " + torrent.Provider
			if torrent.Resolution > existingTorrent.Resolution {
				existingTorrent.Name = torrent.Name
				existingTorrent.Resolution = torrent.Resolution
			}
			if torrent.VideoCodec > existingTorrent.VideoCodec {
				existingTorrent.VideoCodec = torrent.VideoCodec
			}
			if torrent.AudioCodec > existingTorrent.AudioCodec {
				existingTorrent.AudioCodec = torrent.AudioCodec
			}
			if torrent.RipType > existingTorrent.RipType {
				existingTorrent.RipType = torrent.RipType
			}
			if torrent.SceneRating > existingTorrent.SceneRating {
				existingTorrent.SceneRating = torrent.SceneRating
			}
			if existingTorrent.Title == "" && torrent.Title != "" {
				existingTorrent.Title = torrent.Title
			}
			if existingTorrent.IsMagnet() && !torrent.IsMagnet() {
				existingTorrent.URI = torrent.URI
			}
			if existingTorrent.Seeds < torrent.Seeds {
				existingTorrent.Seeds = torrent.Seeds
				existingTorrent.Peers = torrent.Peers
			}

			existingTorrent.Multi = true
		} else {
			torrentsMap[torrentKey] = torrent
		}
	}

	torrents = make([]*bittorrent.TorrentFile, 0, len(torrentsMap))
	for _, torrent := range torrentsMap {
		// A file that is not downloaded yet has a http address, it gets its trackers when it is added
		if err := torrent.UpdateTorrentTrackers(); err != nil && !strings.HasPrefix(torrent.URI, "http") {
			log.Warningf("Can't update the trackers of %s: %s", torrent.Name, err)
		}
		torrents = append(torrents, torrent)
	}
	// Torrents that are equal for the sorting below stay in this order, else each search would show another one
	slices.SortFunc(torrents, func(a, b *bittorrent.TorrentFile) int {
		return cmp.Or(cmp.Compare(b.Seeds, a.Seeds), cmp.Compare(b.SizeParsed, a.SizeParsed), cmp.Compare(a.InfoHash, b.InfoHash), cmp.Compare(a.Provider, b.Provider))
	})

	log.Infof("Received %d unique links.", len(torrents))

	if len(torrents) == 0 {
		if !isSilent && dialogProgressBG != nil {
			dialogProgressBG.Close()
		}
		return torrents
	}

	if !isSilent && dialogProgressBG != nil {
		dialogProgressBG.Close()
		dialogProgressBG = nil
	}

	// Sorting resulting list of torrents
	conf := config.Get()
	sortMode := conf.SortingModeMovies
	resolutionPreference := conf.ResolutionPreferenceMovies

	if sortType == SortShows {
		sortMode = conf.SortingModeShows
		resolutionPreference = conf.ResolutionPreferenceShows
	}

	byResolution := map[int]lessFunc{
		Sort1080p720p480p: func(c1, c2 *bittorrent.TorrentFile) bool { return c1.Resolution > c2.Resolution },
		Sort480p720p1080p: func(c1, c2 *bittorrent.TorrentFile) bool { return c1.Resolution < c2.Resolution },
		Sort720p1080p480p: func(c1, c2 *bittorrent.TorrentFile) bool { return Resolution720p1080p(c1) < Resolution720p1080p(c2) },
		Sort720p480p1080p: func(c1, c2 *bittorrent.TorrentFile) bool { return Resolution720p480p(c1) < Resolution720p480p(c2) },
	}[resolutionPreference]
	seeds := func(c1, c2 *bittorrent.TorrentFile) bool { return c1.Seeds > c2.Seeds }
	balanced := func(c1, c2 *bittorrent.TorrentFile) bool { return float64(c1.Seeds) > Balanced(c2) }

	switch {
	case sortMode == SortBySize:
		slices.SortStableFunc(torrents, func(a, b *bittorrent.TorrentFile) int {
			return cmp.Compare(b.SizeParsed, a.SizeParsed)
		})
	case sortMode == SortBySeeders || byResolution == nil:
		// Sorted by seeds above
	case sortMode == SortBalanced:
		SortBy(balanced, byResolution).Sort(torrents)
	default:
		SortBy(byResolution, seeds).Sort(torrents)
	}

	// log.Info("Sorted torrent candidates.")
	// for _, torrent := range torrents {
	// 	log.Infof("S:%d P:%d %s - %s - %s", torrent.Seeds, torrent.Peers, torrent.Name, torrent.Provider, torrent.URI)
	// }

	return torrents
}
