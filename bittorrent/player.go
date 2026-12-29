package bittorrent

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	lt "github.com/ElementumOrg/libtorrent-go"
	"github.com/anacrolix/missinggo/perf"
	"github.com/cespare/xxhash/v2"
	"github.com/dustin/go-humanize"
	"github.com/sanity-io/litter"

	"github.com/elgatito/elementum/broadcast"
	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/database"
	"github.com/elgatito/elementum/library/playcount"
	"github.com/elgatito/elementum/library/uid"
	"github.com/elgatito/elementum/opensubtitles"
	"github.com/elgatito/elementum/tmdb"
	"github.com/elgatito/elementum/tracker"
	"github.com/elgatito/elementum/tvdb"
	"github.com/elgatito/elementum/ui"
	"github.com/elgatito/elementum/upnext"
	"github.com/elgatito/elementum/util"
	"github.com/elgatito/elementum/util/event"
	"github.com/elgatito/elementum/util/ip"
	"github.com/elgatito/elementum/xbmc"
)

const (
	episodeMatchRegex       = `(?i)(^|\W|_|\w)(S0*%[1]d[x\W]?E?p?0*%[2]d|0*%[1]d[x\W]0*%[2]d|\W0*%[1]d\D{1,5}0*%[2]d)(\W|_|\D)`
	singleEpisodeMatchRegex = `(?i)(^|\W|_)(Ep?0*%[1]d|0*%[1]d)(\W|_)`
	rarMatchRegex           = `(?i).*\.rar$`
	skipFileRegex           = `(?i)(\.srt|\.dts|\.ac3)$`
)

var (
	errNoCandidates = fmt.Errorf("No candidates left")
	errNoXBMCHost   = fmt.Errorf("No xbmcHost was found")

	// ErrChooseFile is returned by Buffer in External mode when the file can't be chosen automatically.
	ErrChooseFile = errors.New("File must be chosen")

	// ErrCancelled is returned by Buffer when the user, or the client that asked for playback, gave up waiting.
	ErrCancelled = errors.New("User cancelled the buffering")

	errPlayerClosed   = errors.New("Player closed")
	errNotEnoughSpace = errors.New("Not enough space on download destination")
)

const cancelPollInterval = 500 * time.Millisecond

const (
	// ResumeEmpty ...
	ResumeEmpty = iota
	// ResumeYes ...
	ResumeYes
	// ResumeNo ...
	ResumeNo
	// ResumeNever is set by external add-ons (doresume=never) to skip the resume dialog and start from the beginning
	ResumeNever
)

// Player ...
type Player struct {
	s                    *Service
	t                    *Torrent
	p                    *PlayerParams
	xbmcHost             *xbmc.XBMCHost
	dialogProgress       ui.ProgressHandle
	overlayStatus        *xbmc.OverlayStatus
	kodiItem             *xbmc.PlayerItemInfo // Kodi's library item while it played our file, see ownFileStatus
	next                 NextEpisode
	scrobble             bool
	overlayStatusEnabled bool
	chosenFile           *File
	subtitlesFile        *File
	subtitlesLoaded      []string
	fileSize             int64
	fileName             string
	extracted            string
	hasChosenFile        bool
	isDownloading        bool
	notEnoughSpace       bool
	bufferEvents         *broadcast.Broadcaster
	asking               atomic.Bool // a question of the playback is open

	cancelled event.Event // see Cancel

	closer event.Event
	closed bool
	mu     sync.Mutex    // orders Close against addTorrent's SetTorrent in External mode
	queued chan struct{} // last External scrobble, so they reach the tracker in order
}

// PlayerParams ...
type PlayerParams struct {
	Playing           bool
	Paused            bool
	Seeked            bool
	WasPlaying        bool
	WasSeeked         bool
	DoneAudio         bool
	DoneSubtitles     bool
	Background        bool
	UpNextOff         bool
	KodiPosition      int
	WatchedProgress   float64
	WatchedTime       float64
	VideoDuration     float64
	URI               string
	OriginalIndex     int
	FileIndex         int
	NextOriginalIndex int
	NextFileIndex     int
	ResumeToken       string
	ResumeHash        string
	ResumePlayback    int
	TraktScrobbled    bool
	ContentType       string
	KodiID            int
	TMDBId            int
	ShowID            int
	Season            int
	Episode           int
	AbsoluteNumber    int
	Query             string
	FileMatch         string
	SkipFileDialog    bool
	MinSize           int64
	SizeAtStart       bool
	UpNextSent        bool
	External          bool   // API session: no Kodi host or dialogs, driven by UpdateExternal and Close
	UIClient          string // External: the ui client that plays, the only one asked
	UIDs              *uid.UniqueIDs
	Resume            *uid.Resume
	StoredResume      *uid.Resume
}

// ResumePoint returns the stored resume with a positive position, else the library or tracker resume.
func (p *PlayerParams) ResumePoint() *uid.Resume {
	if p.StoredResume != nil && p.StoredResume.Position > 0 {
		return p.StoredResume
	}
	if p.Resume != nil && p.Resume.Position > 0 {
		return p.Resume
	}
	return nil
}

// ResumePosition applies the configured rewind, or returns -1 when there is no resume point.
func (p *PlayerParams) ResumePosition() float64 {
	r := p.ResumePoint()
	if r == nil {
		return -1
	}
	position := r.Position
	if back := config.Get().PlayResumeBack; back > 0 {
		position = max(position-float64(back), 0)
	}
	return position
}

// NextEpisode ...
type NextEpisode struct {
	f *File

	started    bool
	done       bool
	bufferSize int64
}

// CandidateFile ...
type CandidateFile struct {
	Index       int
	Filename    string
	DisplayName string
	Path        string
	Size        int64
}

// NewPlayer ...
func NewPlayer(bts *Service, params PlayerParams, xbmcHost *xbmc.XBMCHost) *Player {
	params.Playing = true

	btp := &Player{
		s:        bts,
		p:        &params,
		xbmcHost: xbmcHost,

		overlayStatusEnabled: config.Get().EnableOverlayStatus,
		scrobble:             config.Get().Scrobble && params.TMDBId > 0 && tracker.Active() != nil,
		hasChosenFile:        false,
		fileSize:             0,
		fileName:             "",
		isDownloading:        false,
		notEnoughSpace:       false,
		bufferEvents:         broadcast.NewBroadcaster(),
		subtitlesLoaded:      []string{},
	}
	return btp
}

// host is who gets the questions of this playback.
func (btp *Player) host() ui.Host {
	if btp.p.UIClient != "" {
		return ui.ForClient(btp.p.UIClient)
	}
	return ui.For(btp.xbmcHost)
}

// Asking reports whether playback waits for the user's answer.
func (btp *Player) Asking() bool { return btp.asking.Load() }

// activeContext is done when the player closes or its buffering is cancelled.
func (btp *Player) activeContext() (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		select {
		case <-btp.closer.C():
			cancel()
		case <-btp.cancelled.C():
			cancel()
		case <-ctx.Done():
		}
	}()
	return ctx, cancel
}

// confirm asks a question that is withdrawn when the player closes or its buffering is cancelled.
func (btp *Player) confirm(q ui.Question) (yes, answered bool) {
	btp.asking.Store(true)
	defer btp.asking.Store(false)
	ctx, cancel := btp.activeContext()
	defer cancel()
	return btp.host().Confirm(ctx, q)
}

// GetTorrent ...
func (btp *Player) GetTorrent() *Torrent {
	return btp.t
}

// SetTorrent ...
func (btp *Player) SetTorrent(t *Torrent) {
	// Increase player counter only if this is a different torrent or it was not yet set.
	if btp.t == nil || btp.t != t {
		t.PlayerAttached.Add(1)
	}

	btp.t = t

	btp.t.IsBuffering.Store(false)
	btp.t.IsBufferingFinished.Store(false)
	btp.t.IsNextFile.Store(false)
	btp.t.HasNextFile.Store(false)

	btp.t.stopNextTimer()
}

func (btp *Player) addTorrent() error {
	if btp.t == nil {
		storage := config.Get().DownloadStorage
		if btp.p.Background {
			storage = config.StorageFile
		}

		cancel := btp.cancelled.C()
		if btp.p.External {
			cancel = btp.closer.C()
		}

		torrent, err := btp.s.AddTorrent(btp.xbmcHost, AddOptions{URI: btp.p.URI, Paused: false, DownloadStorage: storage, FirstTime: true, AddedTime: time.Now(),
			Cancel: cancel, Cancelable: !btp.p.Background && !btp.p.External})
		if err != nil {
			log.Errorf("Error adding torrent to player: %s", err)
			return err
		}

		btp.mu.Lock()
		if btp.p.External && btp.closed {
			btp.mu.Unlock()
			// Close found no torrent to release, so drop it here unless another player took it meanwhile.
			// A duplicate add returns a new wrapper of an already queued torrent, which isn't ours to remove.
			if btp.s.GetTorrentByHash(torrent.InfoHash()) == torrent && torrent.PlayerAttached.Load() == 0 {
				btp.s.RemoveTorrent(ui.For(nil), torrent, RemoveOptions{})
			}
			return errPlayerClosed
		}
		btp.SetTorrent(torrent)
		btp.mu.Unlock()
	}
	if btp.t == nil || btp.t.th == nil {
		return fmt.Errorf("Unable to add torrent with URI %s", btp.p.URI)
	}

	go btp.consumeAlerts()

	log.Infof("Downloading %s", btp.t.Name())

	return nil
}

func (btp *Player) resumeTorrent() error {
	if btp.t == nil || btp.t.th == nil {
		return fmt.Errorf("Unable to resume torrent with index %s", btp.p.ResumeHash)
	}

	go btp.consumeAlerts()

	log.Infof("Resuming %s", btp.t.Name())

	btp.t.Resume()

	return nil
}

// PlayURL ...
func (btp *Player) PlayURL() string {
	path := ""
	if btp.chosenFile != nil {
		path = btp.chosenFile.Path
	}
	if btp.t.IsRarArchive.Load() {
		extractedPath := filepath.Join(filepath.Dir(path), "extracted", btp.extracted)
		return util.EncodeFileURL(extractedPath)
	}
	return util.EncodeFileURL(path)
}

// Buffer ...
func (btp *Player) Buffer() error {
	// Without Kodi only External mode can run, the Kodi player loop would dereference the nil host.
	if btp.xbmcHost == nil && !btp.p.External {
		return errNoXBMCHost
	}

	if btp.p.ResumeHash != "" {
		if btp.p.External && btp.closer.IsSet() {
			return errPlayerClosed // Close already released the reused torrent
		}
		if err := btp.resumeTorrent(); err != nil {
			log.Errorf("Error resuming torrent: %s", err)
			return err
		}
	} else {
		if err := btp.addTorrent(); err != nil {
			log.Errorf("Error adding torrent: %s", err)
			return err
		}
	}

	if btp.p.Background {
		log.Info("Skipping buffering for background download")
		btp.t.IsBuffering.Store(false)
		btp.t.IsBufferingFinished.Store(true)
		btp.t.IsNeedFinishNotification.Store(true)
	} else {
		btp.t.IsBuffering.Store(true)
	}

	buffered, done := btp.bufferEvents.Listen()
	defer close(done)

	// Metadata is already there, so the file is chosen before deciding whether the buffer dialog is needed
	if err := btp.processMetadata(); err != nil {
		return err
	}

	// A file fully on disk is buffered instantly, the dialog would only flash.
	// RAR archives still need the dialog for the unpacking progress.
	isDownloaded := !btp.t.IsMemoryStorage() && !btp.t.IsRarArchive.Load() && btp.t.hasFile(btp.chosenFile)
	if isDownloaded {
		log.Info("Chosen file is already downloaded, skipping buffer dialog")
	}

	if !btp.t.IsBufferingFinished.Load() && btp.xbmcHost != nil && !isDownloaded {
		btp.dialogProgress = ui.For(btp.xbmcHost).Progress(ui.Progress{Title: "Elementum"})
		defer btp.dialogProgress.Close()

		stop := make(chan struct{})
		defer close(stop) // before the dialog closes
		go watchCanceled(btp.dialogProgress, stop, btp.Cancel)
	}

	// The dialog is already open and these ask Kodi and the tracker, so cancelling does not wait for them
	var overlay *xbmc.OverlayStatus
	prepared := make(chan struct{})
	go func() {
		defer close(prepared)
		if btp.xbmcHost != nil {
			overlay = btp.xbmcHost.NewOverlayStatus()
		}
		btp.GetIdent()
	}()
	select {
	case <-prepared:
		btp.overlayStatus = overlay
	case <-btp.cancelled.C():
		btp.t.ResetBuffering()
		go func() {
			<-prepared
			if overlay != nil {
				overlay.Close()
			}
		}()
		return ErrCancelled
	}

	go btp.waitCheckAvailableSpace()
	go btp.playerLoop()

	go btp.s.AttachPlayer(btp)

	if err := <-buffered; err != nil {
		return err.(error)
	} else if !btp.HasChosenFile() {
		return errors.New("File not chosen")
	}

	// If needed select more files for download
	if config.Get().DownloadFileStrategy != DownloadFilePlaying && !btp.t.IsMemoryStorage() {
		go btp.t.SelectDownloadFiles(btp)
	}

	return nil
}

func (btp *Player) waitCheckAvailableSpace() {
	if btp.t.IsMemoryStorage() {
		return
	}

	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()

	<-ticker.C
	if btp.hasChosenFile {
		if !btp.s.checkAvailableSpace(btp.xbmcHost, btp.t) {
			btp.bufferEvents.Broadcast(errNotEnoughSpace)
			btp.notEnoughSpace = true
		}

		return
	}
}

func (btp *Player) processMetadata() error {
	defer perf.ScopeTimer()()

	var err error
	btp.chosenFile, btp.p.FileIndex, err = btp.t.ChooseFile(btp, btp.host())
	if err != nil {
		return err
	}

	btp.p.ResumeToken = strconv.FormatUint(xxhash.Sum64String(btp.t.InfoHash()+btp.chosenFile.Path), 10)
	btp.hasChosenFile = true
	btp.fileSize = btp.chosenFile.Size
	btp.fileName = btp.chosenFile.Name
	btp.subtitlesFile = btp.findSubtitlesFile()

	log.Infof("Chosen file: %s", btp.fileName)
	log.Infof("Saving torrent to database")

	// Before the resume question: Close deletes the data of a torrent without chosen files, without asking.
	files := []string{}
	if btp.chosenFile != nil {
		btp.t.DownloadFileWithPriority(btp.chosenFile, 2)
		files = append(files, btp.chosenFile.Path)
	}
	if btp.subtitlesFile != nil {
		btp.t.DownloadFileWithPriority(btp.subtitlesFile, 2)
		files = append(files, btp.subtitlesFile.Path)
	}

	// Handling resume logic
	btp.FetchStoredResume()
	if btp.p.External {
		btp.GetIdent() // nobody else asks about the library's or the tracker's resume point
	}

	resume := btp.p.ResumePoint()

	// Respect doresume=never and manual position from external add-ons.
	// doresume=false is not trusted: Kodi passes resume:false on every plain play click, so we still ask.
	if btp.p.ResumePlayback == ResumeNever {
		log.Infof("Resume dialog suppressed via URL parameter for: %s", btp.fileName)
		btp.p.ResumePlayback = ResumeNo
	} else if btp.p.KodiPosition > 0 {
		btp.p.ResumePlayback = ResumeYes
		log.Infof("Forcing playback position to %d seconds for: %s", btp.p.KodiPosition, btp.fileName)
	} else if resume != nil && !btp.p.Background && config.Get().PlayResumeAction != 0 {
		// Standard Elementum resume dialog
		resumeIt := config.Get().SilentStreamStart || btp.p.ResumePlayback == ResumeYes || config.Get().PlayResumeAction == 2
		if !resumeIt {
			yes, answered := btp.confirm(ui.Question{
				Title: "Elementum", Message: fmt.Sprintf("LOCALIZE[30535];;%s", resume.ToString()), Style: ui.ConfirmFocused, Default: true})
			resumeIt = !answered || yes
			if btp.closer.IsSet() {
				return errPlayerClosed
			}
		}
		if !resumeIt {
			log.Infof("Resetting stored resume for: %s", btp.fileName)
			if !btp.p.External { // it may be the library's own; ResumeNo is enough
				resume.Reset()
				btp.SaveStoredResume()
			}
			btp.p.ResumePlayback = ResumeNo
		} else {
			btp.p.ResumePlayback = ResumeYes
		}
	}

	if btp.cancelled.IsSet() {
		btp.t.ResetBuffering()
		return ErrCancelled
	}

	infoHash := btp.t.InfoHash()
	database.GetStorm().UpdateBTItem(infoHash, btp.p.TMDBId, btp.p.ContentType, files, btp.p.Query, btp.p.ShowID, btp.p.Season, btp.p.Episode)
	btp.t.DBItem = database.GetStorm().GetBTItem(infoHash)

	meta := btp.t.UpdateMetadataTitle(btp.t.Title(), btp.t.GetMetadata())
	go database.GetStorm().AddTorrentHistory(btp.t.InfoHash(), btp.t.Title(), meta)
	go database.GetStorm().AddTorrentLink(strconv.Itoa(btp.p.TMDBId), btp.t.InfoHash(), meta, true)

	if btp.t.IsRarArchive.Load() {
		// Just disable sequential download for RAR archives
		log.Info("Disabling sequential download")
		btp.t.withHandle(func(th lt.TorrentHandle) {
			th.UnsetFlags(lt.GetTorrentFlagsSequentialDownload())
		})
		return nil
	}

	// For non-memory storage prioritize current files
	if !btp.t.IsMemoryStorage() {
		btp.t.withHandle(func(th lt.TorrentHandle) {
			filePriorities := th.GetFilePriorities()
			defer lt.DeleteStdVectorDownloadPriority(filePriorities)

			if btp.chosenFile != nil {
				filePriorities.Set(btp.chosenFile.Index, 4)
			}
			if btp.subtitlesFile != nil {
				filePriorities.Set(btp.subtitlesFile.Index, 4)
			}

			th.PrioritizeFiles(filePriorities)
		})
		btp.t.SaveDBFiles()
	}

	log.Info("Setting piece priorities")

	if !btp.p.Background {
		go btp.t.Buffer(btp.chosenFile, btp.p.ResumeHash == "")
	}

	return nil
}

func (btp *Player) statusStrings(progress float64, status *TorrentStatus) (string, string, string) {
	defer perf.ScopeTimer()()

	if status == nil || btp.t.Closer.IsSet() {
		return "", "", ""
	}
	if progress < 0 {
		progress = 0
	}

	statusCode := btp.t.GetSmartState()
	statusName := StatusStrings[statusCode]
	line1 := fmt.Sprintf("%s (%.2f%%)", statusName, progress)

	// Adding buffer size to progress window
	if btp.t.IsBuffering.Load() {
		query := btp.t.BufferLength
		done := int64(float64(progress/100) * float64(query))

		line1 = fmt.Sprintf("%s (%.2f%%) | (%s / %s)", statusName, progress, humanize.Bytes(uint64(done)), humanize.Bytes(uint64(query)))
	} else if btp.t.IsMemoryStorage() {
		// For memory storage show also memory size near percents.
		line1 = fmt.Sprintf("%s (%.2f%% / %s)", statusName, progress, humanize.Bytes(uint64(btp.t.MemorySize)))
	}

	// File size
	var totalSize int64
	if btp.t.gotMetainfo.IsSet() {
		if btp.fileSize > 0 && !btp.t.IsRarArchive.Load() {
			totalSize = btp.fileSize
		} else {
			totalSize = btp.t.totalSize
		}
		line1 += " - " + humanize.Bytes(uint64(totalSize))
	}

	// Bitrate
	if btp.t.IsPlaying.Load() && btp.p.VideoDuration > 0 {
		bps := uint64(totalSize) / uint64(btp.p.VideoDuration)
		line1 += fmt.Sprintf(" - LOCALIZE[30640] ~ %s (%.2f MBit)", humanize.Bytes(bps), float64(bps*8)/1000000)
	}

	seeds, seedsTotal, peers, peersTotal := btp.t.GetConnections()
	line2 := fmt.Sprintf("D:%.0fkB/s U:%.0fkB/s S:%d/%d P:%d/%d",
		float64(status.DownloadPayloadRate)/1024,
		float64(status.UploadPayloadRate)/1024,
		seeds, seedsTotal, peers, peersTotal,
	)
	line3 := btp.t.Name()
	if btp.fileName != "" && !btp.t.IsRarArchive.Load() {
		line3 = btp.fileName
	}
	return line1, line2, line3
}

// HasChosenFile ...
func (btp *Player) HasChosenFile() bool {
	return btp.hasChosenFile && btp.chosenFile != nil
}

func (btp *Player) findSubtitlesFile() *File {
	extension := filepath.Ext(btp.fileName)
	chosenName := btp.fileName[0 : len(btp.fileName)-len(extension)]
	srtFileName := chosenName + ".srt"

	files := btp.t.files

	var lastMatched *File
	countMatched := 0

	for _, file := range files {
		fileName := file.Path
		if strings.HasSuffix(fileName, srtFileName) {
			return file
		} else if util.HasSubtitlesExt(fileName) {
			lastMatched = file
			countMatched++
		}
	}

	if countMatched == 1 {
		return lastMatched
	}

	return nil
}

// ChosenFile returns the file chosen by Buffer, nil before that.
func (btp *Player) ChosenFile() *File {
	return btp.chosenFile
}

// UpdateExternal takes the playback state from an API client in External mode, in place of Kodi's player
// polling: it stores the resume point and scrobbles start and pause like the Kodi player loop.
func (btp *Player) UpdateExternal(position, duration float64, paused bool) {
	// Close takes the same lock before it lets the end of playback run, which reads and resets what
	// is written here: a report that comes for a closed player is dropped, one in flight finishes first.
	btp.mu.Lock()
	defer btp.mu.Unlock()
	if btp.closed {
		return
	}
	btp.p.WatchedTime, btp.p.VideoDuration = position, duration
	if duration > 0 {
		btp.p.WatchedProgress = position / duration * 100
	}
	var action tracker.ScrobbleAction
	if !btp.p.TraktScrobbled || (!paused && btp.p.Paused) {
		action = tracker.ScrobbleStart
	} else if paused && !btp.p.Paused {
		action = tracker.ScrobblePause
	}
	if item, percent := btp.scrobbleItem(); btp.scrobble && action != "" && item != nil {
		btp.p.TraktScrobbled = action == tracker.ScrobbleStart || btp.p.TraktScrobbled
		// The item is copied here, so the goroutine reads no Player state; each one waits for the one before.
		prev, done := btp.queued, make(chan struct{})
		btp.queued = done
		go func() {
			if prev != nil {
				<-prev
			}
			tracker.Scrobble(action, item, percent)
			close(done)
		}()
	}
	btp.p.Paused = paused
	btp.SaveStoredResume()
}

// IsClosed returns whether player is in closing stage
func (btp *Player) IsClosed() bool {
	return btp.closed
}

// Close ...
func (btp *Player) Close() {
	// Prevent double-closing
	btp.mu.Lock()
	if btp.closed {
		btp.mu.Unlock()
		return
	}

	btp.closed = true
	btp.closer.Set()
	btp.mu.Unlock()

	// Torrent was not initialized so just close and return
	if btp.t == nil {
		return
	}

	// Cleanup autoloaded subtitles
	if len(btp.subtitlesLoaded) > 0 && config.Get().OSDBAutoLoadDelete {
		for _, f := range btp.subtitlesLoaded {
			if _, err := os.Stat(f); err == nil {
				log.Infof("Deleting saved subtitles file at %s", f)
				defer os.Remove(f)
			}
		}
	}

	defer func() {
		go btp.s.DetachPlayer(btp)
		go btp.s.PlayerStop()
	}()

	if btp.t.HasNextFile.Load() && btp.IsWatched() {
		log.Infof("Leaving torrent '%s' awaiting for next file playback", btp.t.Name())
		btp.t.startNextTimer()
		return
	}

	// Remove torrent only if this torrent is not needed for background download or other players are using it.
	if !btp.p.Background && btp.t.PlayerAttached.Load() <= 1 {
		// If there is no chosen file - we stop the torrent and remove everything
		btp.s.RemoveTorrent(btp.host(), btp.t, RemoveOptions{ForceDelete: btp.notEnoughSpace, IsWatched: btp.IsWatched()})
	}
}

// Cancel makes a Buffer that still waits return ErrCancelled at once, whatever libtorrent and Kodi are doing.
func (btp *Player) Cancel() {
	if btp.cancelled.Set() {
		log.Info("Buffering is cancelled")
		btp.bufferEvents.Broadcast(ErrCancelled)
	}
}

// watchCanceled calls cancel when the user cancels the dialog. It runs in its own goroutine, so neither libtorrent
// nor a slow dialog update delays it. Close stop before the dialog: a closed one counts as canceled.
func watchCanceled(dialog ui.ProgressHandle, stop <-chan struct{}, cancel func()) {
	ticker := time.NewTicker(cancelPollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			if !dialog.Canceled() {
				continue
			}
			select {
			case <-stop: // closed while the dialog was asked
			default:
				cancel()
			}
			return
		}
	}
}

// bufferDialog updates the dialog until buffering ends. It does not watch the Cancel button, see watchCanceled:
// an update can take long, and cancelling must not wait for it.
func (btp *Player) bufferDialog() {
	oneSecond := time.NewTicker(1 * time.Second)
	defer oneSecond.Stop()

	for {
		if finished, err := btp.updateBufferDialog(); finished {
			return
		} else if err != nil {
			log.Warningf("Got error from buffer dialog update: %s", err)
		}

		select {
		case <-btp.cancelled.C():
			btp.t.ResetBuffering()
			return
		case <-btp.closer.C():
			// External mode has no dialog, so Close is its only way to cancel buffering
			btp.Cancel()
			btp.t.ResetBuffering()
			return
		case <-oneSecond.C:
			if btp.notEnoughSpace {
				btp.bufferEvents.Broadcast(errNotEnoughSpace)
				btp.t.ResetBuffering()
				return
			}
		}
	}
}

func (btp *Player) updateBufferDialog() (bool, error) {
	if btp.closer.IsSet() {
		log.Debugf("Player is set to closing, disabling Buffer update")
		return false, nil
	}

	if (btp.dialogProgress == nil || btp.cancelled.IsSet()) && !btp.t.IsBufferingFinished.Load() {
		log.Debugf("Dialog not yet available")
		return false, nil
	}

	defer perf.ScopeTimer()()

	// Handle "Checking" state for resumed downloads
	if btp.t.GetState() == StatusChecking || btp.t.IsRarArchive.Load() {
		progress := btp.t.GetBufferProgress()
		line1, line2, line3 := btp.statusStrings(progress, btp.t.GetStatus())
		if btp.dialogProgress != nil {
			btp.dialogProgress.Update(int(progress), line1, line2+"\n"+line3)
		}

		if btp.t.IsRarArchive.Load() && progress >= 100 {
			if btp.chosenFile == nil {
				btp.setRateLimiting(true)
				btp.bufferEvents.Signal()
				return false, fmt.Errorf("File not chosen")
			}

			archivePath := filepath.Join(btp.s.config.DownloadPath, btp.chosenFile.Path)
			destPath := filepath.Join(btp.s.config.DownloadPath, filepath.Dir(btp.chosenFile.Path), "extracted")

			if _, err := os.Stat(destPath); err == nil {
				btp.findExtracted(destPath)
				btp.setRateLimiting(true)
				btp.bufferEvents.Signal()
				return false, fmt.Errorf("File already exists")
			}
			os.MkdirAll(destPath, 0755)

			cmdName := "unrar"
			cmdArgs := []string{"e", archivePath, destPath}
			if btp.xbmcHost != nil && btp.xbmcHost.GetPlatform().OS == "windows" { // nil in API sessions
				cmdName = "unrar.exe"
			}
			// Unpacking takes long, so cancelling or closing the player ends it
			ctx, cancel := btp.activeContext()
			defer cancel()
			cmd := exec.CommandContext(ctx, cmdName, cmdArgs...)

			cmdReader, err := cmd.StdoutPipe()
			if err != nil {
				log.Error(err)
				btp.bufferEvents.Broadcast(err)
				ui.ToastOn(ui.For(btp.xbmcHost), "LOCALIZE[30304]")
				return false, err
			}

			scanner := bufio.NewScanner(cmdReader)
			go func() {
				for scanner.Scan() {
					log.Infof("unrar | %s", scanner.Text())
				}
			}()

			err = cmd.Start()
			if err != nil {
				log.Error(err)
				btp.bufferEvents.Broadcast(err)
				ui.ToastOn(ui.For(btp.xbmcHost), "LOCALIZE[30305]")
				return false, err
			}

			err = cmd.Wait()
			if ctx.Err() != nil {
				if err != nil {
					// The next playback would take a partly unpacked file for a complete one
					os.RemoveAll(destPath)
				}
				return false, nil
			}
			if err != nil {
				log.Error(err)
				btp.bufferEvents.Broadcast(err)
				ui.ToastOn(ui.For(btp.xbmcHost), "LOCALIZE[30306]")
				return false, err
			}

			btp.findExtracted(destPath)
			btp.setRateLimiting(true)
			btp.bufferEvents.Signal()
			return true, nil
		}
	} else {
		line1, line2, line3 := btp.statusStrings(btp.t.BufferProgress, btp.t.GetStatus())
		if btp.dialogProgress != nil {
			btp.dialogProgress.Update(int(btp.t.BufferProgress), line1, line2+"\n"+line3)
		}
		if !btp.t.IsBuffering.Load() && btp.t.HasMetadata() && btp.t.GetState() != StatusChecking {
			btp.bufferEvents.Signal()
			btp.setRateLimiting(true)
			return true, nil
		}
	}

	return false, nil
}

func (btp *Player) findExtracted(destPath string) {
	files, err := os.ReadDir(destPath)
	if err != nil {
		log.Error(err)
		btp.bufferEvents.Broadcast(err)
		ui.ToastOn(ui.For(btp.xbmcHost), "LOCALIZE[30307]")
		return
	}
	if len(files) == 1 {
		log.Info("Extracted", files[0].Name())
		btp.extracted = files[0].Name()
	} else {
		for _, file := range files {
			fileName := file.Name()
			re := regexp.MustCompile(`(?i).*\.(mkv|mp4|mov|avi)`)
			if re.MatchString(fileName) {
				log.Info("Extracted", fileName)
				btp.extracted = fileName
				break
			}
		}
	}
}

// updateWatchTimes is called after confirming ownership. Kodi can advance
// the playlist during the RPC, so verify ownership again before committing.
func (btp *Player) updateWatchTimes() fileStatus {
	sample, status := readWatchSample(btp.xbmcHost.GetWatchTimes, btp.ownFileStatus)
	if status == fileCurrent {
		btp.p.WatchedTime = sample.position
		btp.p.VideoDuration = sample.duration
		btp.p.WatchedProgress = sample.position / sample.duration * 100
	} else if status == fileChanged {
		log.Debugf("Playback changed during sample, retaining %.2f%%", btp.p.WatchedProgress)
	}
	return status
}

func (btp *Player) ownFileStatus() fileStatus {
	active, err := btp.xbmcHost.PlayerPlayingStatus()
	if err != nil {
		return fileUnknown
	}
	if !active {
		return fileChanged
	}
	playing := btp.xbmcHost.PlayerGetPlayingFile()
	if playing == "" {
		return fileUnknown
	}
	if isFileURL(playing, btp.PlayURL()) {
		if btp.kodiItem == nil {
			btp.kodiItem = btp.playingKodiItem()
		}
		return fileCurrent
	}
	// A library update of the playing item (e.g. VideoLibrary.SetMovieDetails from the tracker sync)
	// makes Kodi report the item's library path instead of our URL, but the item keeps its database id.
	if btp.kodiItem != nil && btp.kodiItem.Info.ID > 0 {
		item := btp.playingKodiItem()
		if item == nil {
			return fileUnknown
		}
		if sameKodiItem(item, btp.kodiItem) {
			return fileCurrent
		}
	}
	return fileChanged
}

func (btp *Player) playingKodiItem() *xbmc.PlayerItemInfo {
	return btp.xbmcHost.PlayerGetItem(btp.xbmcHost.PlayerGetActive())
}

func sameKodiItem(a, b *xbmc.PlayerItemInfo) bool {
	return a != nil && b != nil && a.Info == b.Info
}

// isFileURL reports whether Kodi's playing URL points to the given encoded /files/ path.
func isFileURL(playing, filePath string) bool {
	return strings.HasSuffix(unescapePath(playing), "/files/"+unescapePath(filePath))
}

func unescapePath(s string) string {
	if u, err := url.PathUnescape(s); err == nil {
		return u
	}
	return s
}

func (btp *Player) playerLoop() {
	defer btp.Close()

	log.Info("Buffer loop")

	buffered, bufferDone := btp.bufferEvents.Listen()
	defer close(bufferDone)

	// Cancelled before this loop listened, so it would never hear of it
	if btp.cancelled.IsSet() {
		btp.t.ResetBuffering()
		return
	}

	go btp.bufferDialog()

	if err := <-buffered; err != nil {
		log.Errorf("Error buffering: %#v", err)
		return
	}

	if btp.p.External {
		// Playback is driven by the API: UpdateExternal reports progress, Close ends it.
		btp.p.Playing = true
		btp.t.IsPlaying.Store(true)
		<-btp.closer.C()
		btp.t.IsPlaying.Store(false)
	} else if !btp.kodiPlayback() {
		return
	}
	btp.playbackEnded()
}

// kodiPlayback waits for Kodi to start playing the file and follows it until it stops.
// It returns false when playback never started.
func (btp *Player) kodiPlayback() bool {
	log.Info("Waiting for playback...")
	oneSecond := time.NewTicker(1 * time.Second)
	defer oneSecond.Stop()
	playbackTimeout := time.Duration(config.Get().BufferTimeout) * time.Second
	lastActive := time.Now()
	externalReported := false

	for !btp.p.Background && btp.xbmcHost != nil && btp.ownFileStatus() != fileCurrent {
		// External players (e.g. "Play using" on Android) are invisible to Kodi, so open readers count as playback
		if btp.t.HasReaders() {
			lastActive = time.Now()
			if !externalReported {
				externalReported = true
				log.Infof("File is being read before Kodi reports playback (external player?), keeping torrent while readers are active")
			}
		} else if time.Since(lastActive) > playbackTimeout {
			log.Warningf("Playback was unable to start after %d seconds. Aborting...", config.Get().BufferTimeout)
			btp.bufferEvents.Broadcast(errors.New("Playback was unable to start before timeout"))
			return false
		}
		<-oneSecond.C
	}

	log.Info("Playback loop")
	overlayStatusActive := false
	playing := true

	if btp.p.Background || btp.xbmcHost == nil || btp.updateWatchTimes() == fileChanged {
		return false
	}
	btp.findNextFile()

	log.Infof("Got playback: %fs / %fs", btp.p.WatchedTime, btp.p.VideoDuration)
	if btp.scrobble {
		btp.scrobbleTracker(tracker.ScrobbleStart)
		btp.p.TraktScrobbled = true
	}

	btp.t.IsPlaying.Store(true)

	lastActive = time.Now()
playbackLoop:
	for {
		<-oneSecond.C
		if btp.p.Background || btp.xbmcHost == nil {
			break playbackLoop
		}
		status := btp.ownFileStatus()
		if status == fileCurrent {
			lastActive = time.Now()
			status = btp.updateWatchTimes()
		}
		switch status {
		case fileUnknown:
			if time.Since(lastActive) > playbackTimeout {
				log.Warningf("Unable to confirm Kodi playback for %s", playbackTimeout)
				break playbackLoop
			}
			continue
		case fileChanged:
			break playbackLoop
		}

		// Trigger UpNext notification if Player is done with initialization
		if btp.p.VideoDuration > 0 && !btp.p.UpNextSent {
			go btp.processUpNextPayload()
		}

		if btp.p.Seeked {
			btp.p.Seeked = false
			if btp.scrobble {
				go btp.scrobbleTracker(tracker.ScrobbleStart)
			}
		} else {
			// Overlay is also shown while Kodi's info screen or OSD is open, not only on pause
			state := btp.xbmcHost.InfoBooleans("Player.Paused", "Player.ShowInfo", "Window.IsVisible(videoosd)")
			paused := state["Player.Paused"]

			if btp.overlayStatusEnabled && btp.p.Playing && (paused || state["Player.ShowInfo"] || state["Window.IsVisible(videoosd)"]) {
				progress := btp.t.GetProgress()
				line1, line2, line3 := btp.statusStrings(progress, btp.t.GetStatus())
				btp.overlayStatus.Update(int(progress), line1, line2, line3)
				if !overlayStatusActive {
					btp.overlayStatus.Show()
					overlayStatusActive = true
				}
			} else if overlayStatusActive {
				btp.overlayStatus.Hide()
				overlayStatusActive = false
			}

			if paused && playing {
				playing = false
				if btp.scrobble {
					go btp.scrobbleTracker(tracker.ScrobblePause)
				}
			} else if !paused && !playing {
				playing = true
				if btp.scrobble {
					go btp.scrobbleTracker(tracker.ScrobbleStart)
				}
			}
		}

		if btp.next.f != nil && !btp.next.started && btp.isReadyForNextFile() {
			btp.startNextFile()
		}
	}

	btp.t.IsPlaying.Store(false)
	return true
}

// playbackEnded stores the resume point, updates the watched state and sends the last scrobble.
func (btp *Player) playbackEnded() {
	log.Info("Stopped playback")
	btp.SaveStoredResume()
	btp.setRateLimiting(false)
	go func() {
		if btp.queued != nil {
			<-btp.queued // External: the final scrobble goes after the queued ones
		}
		btp.GetIdent()
		btp.UpdateWatched()
		if btp.scrobble {
			if btp.IsWatched() {
				btp.scrobbleTracker(tracker.ScrobbleStop)
			} else {
				btp.scrobbleTracker(tracker.ScrobblePause)
			}
		}

		btp.p.Playing = false
		btp.p.Paused = false
		btp.p.Seeked = false
		btp.p.WasPlaying = true
		btp.p.WatchedTime = 0
		btp.p.VideoDuration = 0
		btp.p.WatchedProgress = 0
	}()

	if btp.overlayStatus != nil {
		btp.overlayStatus.Close()
	}
}

func (btp *Player) isReadyForNextFile() bool {
	if btp.t.IsMemoryStorage() {
		ra := btp.t.GetReadaheadSize()
		sum := btp.t.ReadersReadaheadSum()

		btp.t.muAwaitingPieces.RLock()
		defer btp.t.muAwaitingPieces.RUnlock()

		return ra > 0 && sum > 0 && ra > sum+btp.next.bufferSize && btp.t.awaitingPieces.IsEmpty() && btp.t.GetRealProgress() > 90
	}

	return btp.IsWatched()
}

// Params returns Params for external use
func (btp *Player) Params() *PlayerParams {
	return btp.p
}

// UpdateWatched is updating watched progress is Kodi
func (btp *Player) UpdateWatched() {
	log.Debugf("Updating Watched state: %s", litter.Sdump(btp.p))

	if btp.p.WatchedProgress == 0 || btp.chosenFile == nil {
		return
	}

	log.Infof("Currently at %f%%, KodiID: %d", btp.p.WatchedProgress, btp.p.KodiID)

	// Update Watched state for current file
	SetWatchedFile(btp.chosenFile.Path, btp.chosenFile.Size, btp.IsWatched())

	if btp.IsWatched() {
		var watched *tracker.WatchedItem

		// TODO: Make use of Playcount, possibly increment when Watched, use old value if in progress
		if btp.p.ContentType == movieType {
			watched = &tracker.WatchedItem{Item: tracker.Item{Type: tracker.MovieType, IDs: tracker.IDs{TMDB: btp.p.TMDBId}}}
			if btp.p.KodiID != 0 && btp.xbmcHost != nil {
				btp.xbmcHost.SetMovieWatched(btp.p.KodiID, 1, 0, 0)
			}
		} else if btp.p.ContentType == episodeType {
			watched = &tracker.WatchedItem{Item: tracker.Item{
				Type:        tracker.EpisodeType,
				IDs:         tracker.IDs{TMDB: btp.p.ShowID},
				Season:      btp.p.Season,
				Episode:     btp.p.Episode,
				EpisodeTMDB: btp.p.TMDBId,
			}}
			if btp.p.KodiID != 0 && btp.xbmcHost != nil {
				btp.xbmcHost.SetEpisodeWatched(btp.p.KodiID, 1, 0, 0)
			}
		}

		if watched != nil && !btp.p.TraktScrobbled {
			log.Debugf("Setting tracker watched for: %#v", watched)
			go tracker.SetWatched([]*tracker.WatchedItem{watched}, true)
		}
	} else if btp.p.WatchedTime > 180 {
		if btp.p.Resume != nil {
			log.Debugf("Updating player resume from: %#v", btp.p.Resume)
			btp.p.Resume.Position = btp.p.WatchedTime
			btp.p.Resume.Total = btp.p.VideoDuration
		}

		if btp.xbmcHost != nil {
			if btp.p.ContentType == movieType {
				btp.xbmcHost.SetMovieProgress(btp.p.KodiID, int(btp.p.WatchedTime), int(btp.p.VideoDuration))
			} else if btp.p.ContentType == episodeType {
				btp.xbmcHost.SetEpisodeProgress(btp.p.KodiID, int(btp.p.WatchedTime), int(btp.p.VideoDuration))
			}
		}
	}
	if btp.xbmcHost != nil {
		btp.xbmcHost.RefreshAfterPlayback()
	}
}

// IsWatched ...
func (btp *Player) IsWatched() bool {
	return btp.p.WatchedProgress > float64(config.Get().PlaybackPercent)
}

func (btp *Player) smartMatch(choices []*CandidateFile) {
	if !config.Get().SmartEpisodeMatch {
		return
	}

	b := btp.t.GetMetadata()
	show := tmdb.GetShow(btp.p.ShowID, config.Get().Language)
	if show == nil {
		return
	}

	var tvdbShow *tvdb.Show
	// If show is Anime, we will need Tvdb Show entry for getting absolute numbers for episodes
	if show.IsAnime() {
		tvdbID := util.StrInterfaceToInt(show.ExternalIDs.TVDBID)
		tvdbShow, _ = tvdb.GetShow(tvdbID, config.Get().Language)
	}

	hash := btp.t.InfoHash()

	for _, season := range show.Seasons {
		if season == nil || season.EpisodeCount == 0 {
			continue
		}
		tmdbSeason := tmdb.GetSeason(btp.p.ShowID, season.Season, config.Get().Language, len(show.Seasons), true)
		if tmdbSeason == nil {
			continue
		}

		episodes := tmdbSeason.Episodes

		for _, episode := range episodes {
			if episode == nil {
				continue
			}

			index, found := MatchEpisodeFilename(season.Season, episode.EpisodeNumber, show.CountRealSeasons() == 1, btp.p.Season, show, episode, tvdbShow, choices)
			if index >= 0 && found == 1 {
				database.GetStorm().AddTorrentLink(strconv.Itoa(episode.ID), hash, b, false)
			}
		}
	}
}

// GetIdent tries to find playing item in Kodi library
func (btp *Player) GetIdent() {
	if btp.p.TMDBId == 0 || btp.p.KodiID != 0 || btp.p.ContentType == "search" {
		return
	}

	defer perf.ScopeTimer()()

	if btp.p.ContentType == movieType {
		movie, _ := uid.GetMovieByTMDB(btp.p.TMDBId)
		if movie != nil {
			btp.p.KodiID = movie.UIDs.Kodi
			btp.p.Resume = movie.Resume
			btp.p.UIDs = movie.UIDs
		}
	} else if btp.p.ContentType == episodeType && btp.p.Episode > 0 {
		show, _ := uid.GetShowByTMDB(btp.p.ShowID)
		if show != nil {
			episode := show.GetEpisode(btp.p.Season, btp.p.Episode)
			if episode != nil {
				btp.p.KodiID = episode.UIDs.Kodi
				btp.p.Resume = episode.Resume
				btp.p.UIDs = episode.UIDs
			}
		}
	}

	// Items outside of Kodi library can be resumed from tracker playback progress
	if btp.p.KodiID == 0 && config.Get().TraktSyncPlaybackProgress {
		if btp.p.ContentType == movieType {
			runtime := 0
			if m := tmdb.GetMovie(btp.p.TMDBId, config.Get().Language); m != nil {
				runtime = m.Runtime * 60
			}
			btp.p.Resume = uid.MovieResumeOrTracker(btp.p.Resume, btp.p.TMDBId, runtime)
		} else if btp.p.ContentType == episodeType && btp.p.Episode > 0 {
			runtime := 0
			if e := tmdb.GetEpisode(btp.p.ShowID, btp.p.Season, btp.p.Episode, config.Get().Language); e != nil {
				runtime = e.Runtime * 60
			}
			btp.p.Resume = uid.EpisodeResumeOrTracker(btp.p.Resume, btp.p.ShowID, btp.p.Season, btp.p.Episode, runtime)
		}
	}

	if btp.p.KodiID == 0 {
		log.Debugf("Can't find %s for these parameters: %+v", btp.p.ContentType, btp.p)
	}
}

func (btp *Player) setRateLimiting(enable bool) {
	if btp.s.config.LimitAfterBuffering {
		btp.s.applySettings(func(settings lt.SettingsPack) {
			if enable {
				if btp.s.config.DownloadRateLimit > 0 {
					log.Infof("Buffer filled, rate limiting download to %s", humanize.Bytes(uint64(btp.s.config.DownloadRateLimit)))
					settings.SetInt("download_rate_limit", btp.s.config.DownloadRateLimit)
				}
				if btp.s.config.UploadRateLimit > 0 {
					log.Infof("Buffer filled, rate limiting upload to %s", humanize.Bytes(uint64(btp.s.config.UploadRateLimit)))
					settings.SetInt("upload_rate_limit", btp.s.config.UploadRateLimit)
				}
			} else {
				log.Info("Resetting rate limiting")
				settings.SetInt("download_rate_limit", 0)
				settings.SetInt("upload_rate_limit", 0)
			}
		})
	}
}

func (btp *Player) consumeAlerts() {
	log.Debugf("Consuming alerts")
	alerts, alertsDone := btp.s.Alerts()
	pc := btp.closer.C()

	defer close(alertsDone)

	for {
		select {
		case <-pc:
			log.Debugf("Stopping player alerts")
			return

		case alert, ok := <-alerts:
			if !ok { // was the alerts channel closed?
				return
			}

			switch alert.Type {
			case lt.StateChangedAlertAlertType:
				if btp.t != nil && alert.InfoHash == btp.t.InfoHash() && alert.State == int(lt.TorrentStatusDownloading) {
					btp.isDownloading = true
				}
			}
		}
	}
}

func (btp *Player) startNextFile() {
	if !btp.t.HasNextFile.Load() || !btp.next.done || btp.next.f == nil || btp.t.IsBuffering.Load() || btp.next.started {
		return
	}

	btp.next.started = true
	go btp.t.Buffer(btp.next.f, false)
}

func (btp *Player) findNextFile() {
	if btp.next.done || !config.Get().SmartEpisodeStart {
		return
	}

	// Set mark to avoid more than once
	btp.next.done = true

	if btp.p.ShowID != 0 {
		// Searching if we have next episode in the torrent
		if btp.next.f == nil {
			btp.next.f = btp.t.GetNextEpisodeFile(btp.p.Season, btp.p.Episode+1)
		}
		if btp.next.f == nil && btp.p.AbsoluteNumber > 0 {
			btp.next.f = btp.t.GetNextSingleEpisodeFile(btp.p.AbsoluteNumber + 1)
		}
		if btp.next.f == nil {
			btp.next.f = btp.t.GetNextSingleEpisodeFile(btp.p.Episode + 1)
		}
		if btp.next.f == nil {
			// If next episode not matched, try to find first episode of next season
			btp.next.f = btp.t.GetNextEpisodeFile(btp.p.Season+1, 1)
		}
	} else if btp.p.ContentType == movieType {
		return
	} else {
		// Selecting next file from available choices as the next file
		if candidates, _, err := btp.t.GetCandidateFiles(btp); err == nil {
			if btp.p.NextFileIndex > -1 && btp.p.NextFileIndex < len(candidates) {
				btp.next.f = btp.t.files[candidates[btp.p.NextFileIndex].Index]
			} else if btp.p.NextOriginalIndex > -1 && btp.p.NextOriginalIndex < len(btp.t.files) {
				for _, f := range btp.t.files {
					if f.Index == btp.p.NextOriginalIndex {
						btp.next.f = f
						break
					}
				}
			} else if btp.p.FileIndex+1 < len(candidates) {
				btp.next.f = btp.t.files[candidates[btp.p.FileIndex+1].Index]
			} else {
				log.Debugf("No files available for next playback. Current: %d, Candidates: %d", btp.p.FileIndex, len(candidates))
			}
		}
	}

	if btp.next.f == nil {
		btp.t.HasNextFile.Store(false)
		return
	}

	btp.t.HasNextFile.Store(true)

	startBufferSize := btp.s.GetBufferSize()
	_, _, _, preBufferSize := btp.t.getBufferSize(btp.next.f.Offset, 0, startBufferSize)
	_, _, _, postBufferSize := btp.t.getBufferSize(btp.next.f.Offset, btp.next.f.Size-int64(config.Get().EndBufferSize), int64(config.Get().EndBufferSize))

	btp.next.bufferSize = preBufferSize + postBufferSize

	log.Infof("Next file prepared: %#v", btp.next.f.Path)
}

// InitAudio ...
func (btp *Player) InitAudio() {
	if btp.p.DoneAudio || btp.chosenFile == nil {
		return
	}

	filePath := btp.chosenFile.Path
	extension := filepath.Ext(filePath)

	if !util.IsAudioExt(extension) {
		_, f := filepath.Split(filePath)
		currentPath := f[0 : len(f)-len(extension)]
		collected := []string{}

		for _, f := range btp.t.files {
			if strings.Contains(f.Path, currentPath) && util.HasAudioExt(f.Path) {
				collected = append(collected, ip.GetHTTPHost(btp.xbmcHost)+"/files/"+util.EncodeFileURL(f.Path))
			}
		}

		if len(collected) > 0 && btp.xbmcHost != nil {
			log.Debugf("Adding player audio tracks: %#v", collected)
			btp.xbmcHost.PlayerSetSubtitles(collected)
		}
	}

	btp.p.DoneAudio = true
}

// InitSubtitles ...
func (btp *Player) InitSubtitles() {
	if btp.p.DoneSubtitles {
		return
	}

	if config.Get().OSDBIncludedEnabled && (!config.Get().OSDBIncludedSkipExists || len(btp.xbmcHost.PlayerGetSubtitles()) == 0) {
		btp.SetSubtitles()
	}

	if config.Get().OSDBAutoLoad && (!config.Get().OSDBAutoLoadSkipExists || len(btp.xbmcHost.PlayerGetSubtitles()) == 0) {
		btp.DownloadSubtitles()
	}

	btp.p.DoneSubtitles = true
}

// DownloadSubtitles ...
func (btp *Player) DownloadSubtitles() {
	payloads, preferredLanguage := opensubtitles.GetPayloads(btp.xbmcHost, "", []string{"English"}, btp.xbmcHost.SettingsGetSettingValue("locale.subtitlelanguage"), btp.p.ShowID, btp.xbmcHost.PlayerGetPlayingFile())
	results, err := opensubtitles.DoSearch(payloads, preferredLanguage)
	if err != nil || results == nil {
		return
	}

	btp.subtitlesLoaded = []string{}
	for i, sub := range results {
		if i+1 > config.Get().OSDBAutoLoadCount {
			break
		}

		if len(sub.Attributes.Files) == 0 {
			continue
		}

		subFile := sub.Attributes.Files[0]
		_, _, path, err := opensubtitles.DoDownload(strconv.Itoa(subFile.FileID))
		if err != nil {
			continue
		}

		btp.subtitlesLoaded = append(btp.subtitlesLoaded, path)
	}

	if len(btp.subtitlesLoaded) > 0 {
		log.Infof("Setting subtitles to Kodi Player: %+v", btp.subtitlesLoaded)

		slices.Sort(btp.subtitlesLoaded)
		slices.Reverse(btp.subtitlesLoaded)
		btp.xbmcHost.PlayerSetSubtitles(btp.subtitlesLoaded)
	}
}

// SetSubtitles ...
func (btp *Player) SetSubtitles() {
	if btp.chosenFile == nil {
		return
	}

	filePath := btp.chosenFile.Path
	extension := filepath.Ext(filePath)

	if !util.IsSubtitlesExt(extension) {
		// Let's search for all files that have same beginning and .srt extension
		// It is possible to have items like 'movie.french.srt'
		_, f := filepath.Split(filePath)
		currentPath := f[0 : len(f)-len(extension)]
		collected := []string{}

		for _, f := range btp.t.files {
			if strings.Contains(f.Path, currentPath) && util.HasSubtitlesExt(f.Path) {
				collected = append(collected, ip.GetHTTPHost(btp.xbmcHost)+"/files/"+util.EncodeFileURL(f.Path))
			}
		}

		if len(collected) > 0 && btp.xbmcHost != nil {
			log.Debugf("Adding player subtitles: %#v", collected)
			btp.xbmcHost.PlayerSetSubtitles(collected)
		}
	}
}

// FetchStoredResume ...
func (btp *Player) FetchStoredResume() {
	key := "stored.resume." + btp.p.ResumeToken
	if btp.p.StoredResume == nil {
		btp.p.StoredResume = &uid.Resume{}
	}

	database.GetCache().GetCachedObject(database.CommonBucket, key, btp.p.StoredResume)
	if k := btp.tmdbResumeKey(); k != "" && btp.p.StoredResume.Position == 0 {
		database.GetCache().GetCachedObject(database.CommonBucket, k, btp.p.StoredResume)
	}
}

// TMDBResumeKey is the stored-resume key of a movie, or of a show's episode, by TMDB id. API sessions keep it
// next to the per-file key, so a client can find a resume point without knowing the torrent.
func TMDBResumeKey(episode bool, id, season, ep int) string {
	if episode {
		return fmt.Sprintf("stored.resume.tmdb.s%d_%d_%d", id, season, ep)
	}
	return fmt.Sprintf("stored.resume.tmdb.m%d", id)
}

// tmdbResumeKey is the player's TMDBResumeKey, "" outside External mode (Kodi keeps only the per-file key).
func (btp *Player) tmdbResumeKey() string {
	switch {
	case !btp.p.External:
		return ""
	case btp.p.ContentType == episodeType && btp.p.ShowID != 0:
		return TMDBResumeKey(true, btp.p.ShowID, btp.p.Season, btp.p.Episode)
	case btp.p.ContentType == movieType && btp.p.TMDBId != 0:
		return TMDBResumeKey(false, btp.p.TMDBId, 0, 0)
	}
	return ""
}

// SaveStoredResume ...
func (btp *Player) SaveStoredResume() {
	key := "stored.resume." + btp.p.ResumeToken

	if btp.p.StoredResume == nil {
		btp.p.StoredResume = &uid.Resume{}
	}

	btp.p.StoredResume.Total = btp.p.VideoDuration
	btp.p.StoredResume.Position = btp.p.WatchedTime

	if btp.p.StoredResume.Total == 0 || btp.p.StoredResume.Position == 0 {
		return
	} else if btp.IsWatched() || btp.p.StoredResume.Position < 180 {
		database.GetCache().Delete(database.CommonBucket, key)
		if k := btp.tmdbResumeKey(); k != "" {
			database.GetCache().Delete(database.CommonBucket, k)
		}
	} else {
		database.GetCache().SetCachedObject(database.CommonBucket, storedResumeExpiration, key, btp.p.StoredResume)
		if k := btp.tmdbResumeKey(); k != "" {
			database.GetCache().SetCachedObject(database.CommonBucket, storedResumeExpiration, k, btp.p.StoredResume)
		}
	}
}

func (btp *Player) processUpNextPayload() {
	btp.p.UpNextSent = true

	// Skip sending UpNext notifications if explicitly disabled via URL parameter
	if btp.p.UpNextOff {
		log.Infof("UpNext notifications disabled by URL parameter")
		return
	}

	var err error
	var payload upnext.Payload

	if btp.p.ShowID != 0 {
		payload, err = btp.processUpNextShow()
	} else if btp.p.ContentType == movieType {
		return
	} else {
		payload, err = btp.processUpNextQuery()
	}

	if payload.PlayURL == "" || err == errNoCandidates {
		return
	} else if err != nil {
		log.Warningf("Could not prepare UpNext payload: %s", err)
	}

	if btp.xbmcHost != nil {
		btp.xbmcHost.UpNextNotify(xbmc.Args{payload})
	}
}

func (btp *Player) processUpNextShow() (upnext.Payload, error) {
	res := upnext.Payload{}

	show, season, episode, err := tmdb.GetShowSeasonEpisode(btp.p.ShowID, btp.p.Season, btp.p.Episode, config.Get().Language)
	if err != nil {
		log.Warningf("Cannot prepare current UpNext item: %s", err)
		return res, err
	}
	res.CurrentEpisode = btp.processUpNextEpisode(show, season, episode)

	show, season, episode, err = getNextShowSeasonEpisode(btp.p.ShowID, btp.p.Season, btp.p.Episode)
	if err != nil || show == nil || episode == nil {
		log.Warningf("Cannot prepare next UpNext item: %s", err)
		return res, err
	}
	res.NextEpisode = btp.processUpNextEpisode(show, season, episode)

	res.PlayURL = contextPlayURL(
		URLForXBMC("/show/%d/season/%d/episode/%d/",
			show.ID,
			episode.SeasonNumber,
			episode.EpisodeNumber,
		)+"%s/%s?silent=true",
		fmt.Sprintf("%s S%02dE%02d", show.OriginalName, episode.SeasonNumber, episode.EpisodeNumber),
		false,
	)

	return res, nil
}

func (btp *Player) processUpNextQuery() (upnext.Payload, error) {
	res := upnext.Payload{}

	currentFile, _, errCurrent := btp.processUpNextFile(btp.p.FileIndex)
	if errCurrent != nil {
		log.Warningf("Cannot prepare current UpNext item: %s", errCurrent)
		return res, errCurrent
	}

	nextFile, nextIndex, errNext := btp.processUpNextFile(btp.p.FileIndex + 1)
	if errNext != nil {
		log.Warningf("Cannot prepare next UpNext item: %s", errNext)
		return res, errNext
	}

	showTitle := btp.p.Query
	if showTitle == "" {
		showTitle = btp.t.Name()
	}

	res.CurrentEpisode = upnext.Episode{
		Title:     currentFile,
		ShowTitle: showTitle,
		EpisodeID: removeTrailingMinus(strconv.Itoa(int(xxhash.Sum64String(currentFile)))),
		TVShowID:  removeTrailingMinus(strconv.Itoa(int(xxhash.Sum64String(showTitle)))),
	}
	res.NextEpisode = upnext.Episode{
		Title:     nextFile,
		ShowTitle: showTitle,
		EpisodeID: removeTrailingMinus(strconv.Itoa(int(xxhash.Sum64String(nextFile)))),
		TVShowID:  removeTrailingMinus(strconv.Itoa(int(xxhash.Sum64String(showTitle)))),
	}

	if btp.p.Query != "" {
		res.PlayURL = URLQuery(URLForXBMC("/search"), "q", btp.p.Query, "index", strconv.Itoa(nextIndex), "silent", "true")
	} else {
		res.PlayURL = URLQuery(URLForXBMC("/history"), "infohash", btp.t.InfoHash(), "index", strconv.Itoa(nextIndex), "silent", "true")
	}

	return res, nil
}

func (btp *Player) processUpNextEpisode(show *tmdb.Show, season *tmdb.Season, episode *tmdb.Episode) upnext.Episode {
	if show == nil || episode == nil {
		return upnext.Episode{}
	}

	li := episode.ToListItem(show, season)
	if li.Art == nil {
		return upnext.Episode{}
	}

	runtime := episode.Runtime * 60
	if runtime == 0 && len(show.EpisodeRunTime) > 0 {
		runtime = show.EpisodeRunTime[len(show.EpisodeRunTime)-1] * 60
	}

	return upnext.Episode{
		EpisodeID:  strconv.Itoa(episode.ID),
		TVShowID:   strconv.Itoa(show.ID),
		Title:      episode.GetName(show),
		Season:     strconv.Itoa(episode.SeasonNumber),
		Episode:    strconv.Itoa(episode.EpisodeNumber),
		ShowTitle:  show.GetName(),
		Plot:       episode.Overview,
		Playcount:  playcount.GetWatchedEpisodeByTMDB(show.ID, episode.SeasonNumber, episode.EpisodeNumber).Int(),
		Rating:     int(episode.VoteAverage),
		FirstAired: episode.AirDate,
		Runtime:    runtime,

		Art: upnext.Art{
			Thumb:           li.Art.Thumbnail,
			TVShowClearArt:  li.Art.ClearArt,
			TVShowClearLogo: li.Art.ClearLogo,
			TVShowFanart:    li.Art.FanArt,
			TVShowLandscape: li.Art.Landscape,
			TVShowPoster:    li.Art.TvShowPoster,
		},
	}
}

func (btp *Player) processUpNextFile(index int) (string, int, error) {
	if index < 0 {
		return "", -1, errNoCandidates
	}

	if candidates, _, err := btp.t.GetCandidateFiles(btp); err == nil {
		if len(candidates) <= index {
			return "", -1, errNoCandidates
		}

		return candidates[index].Filename, index, nil
	}

	return "", -1, fmt.Errorf("Not able to find candidate file")
}

func contextPlayURL(f string, title string, forced bool) string {
	action := "links"
	if strings.Contains(f, "movie") && config.Get().ChooseStreamAutoMovie {
		action = "play"
	} else if strings.Contains(f, "show") && config.Get().ChooseStreamAutoShow {
		action = "play"
	} else if strings.Contains(f, "search") && config.Get().ChooseStreamAutoSearch {
		action = "play"
	}

	if forced {
		action = "force" + action
	}

	return fmt.Sprintf(f, action, url.PathEscape(title))
}

func getNextShowSeasonEpisode(showID, seasonNumber, episodeNumber int) (*tmdb.Show, *tmdb.Season, *tmdb.Episode, error) {
	show := tmdb.GetShow(showID, config.Get().Language)
	if show == nil {
		return nil, nil, nil, errors.New("Unable to find show")
	}

	season := tmdb.GetSeason(showID, seasonNumber, config.Get().Language, len(show.Seasons), true)
	if season == nil {
		return nil, nil, nil, errors.New("Unable to find season")
	}

	episodeNumber++
	if !season.HasEpisode(episodeNumber) {
		return tmdb.GetShowSeasonEpisode(showID, seasonNumber+1, 1, config.Get().Language)
	}

	return show, season, season.GetEpisode(episodeNumber), nil
}

// TrimChoices clears redundant folder names from files list and sorts remaining records.
func TrimChoices(choices []*CandidateFile) {
	// We are trying to see whether all files belong to the same directory.
	// If yes - we can remove that directory from printed files list
	sep := string(os.PathSeparator)
	for d := range strings.SplitSeq(choices[0].DisplayName, sep) {
		ret := true
		for _, c := range choices {
			if !strings.HasPrefix(c.DisplayName, d+sep) {
				ret = false
				break
			}
		}

		if ret {
			for _, c := range choices {
				c.DisplayName = strings.Replace(c.DisplayName, d+sep, "", 1)
			}
		} else {
			break
		}
	}

	slices.SortFunc(choices, func(a, b *CandidateFile) int {
		return cmp.Compare(a.DisplayName, b.DisplayName)
	})

	if !config.Get().ShowFilesWatched {
		return
	}

	anyWatched := false
	watched := make([]bool, len(choices))
	for i, c := range choices {
		watched[i] = IsWatchedFile(c.Path, c.Size)
		if watched[i] {
			anyWatched = true
		}
	}

	if anyWatched {
		for i, c := range choices {
			if watched[i] {
				c.DisplayName = " [COLOR green][B]+[/B][/COLOR] | " + c.DisplayName
			} else {
				c.DisplayName = " [COLOR green] [/COLOR] | " + c.DisplayName
			}
		}
	}
}

// MatchEpisodeFilename matches season and episode in the filename to get ocurrence
func MatchEpisodeFilename(s, e int, isSingleSeason bool, activeSeason int, show *tmdb.Show, episode *tmdb.Episode, tvdbShow *tvdb.Show, choices []*CandidateFile) (index, found int) {
	index = -1

	re := regexp.MustCompile(fmt.Sprintf(episodeMatchRegex, s, e))
	for i, choice := range choices {
		if re.MatchString(choice.Filename) {
			index = i
			found++
		}
	}

	// A season folder can distinguish identical episode numbers across seasons.
	if found == 0 {
		re := regexp.MustCompile(fmt.Sprintf(singleEpisodeMatchRegex, e))
		index, found = countSeasonFolderMatches(choices, s, re)
	}

	if isSingleSeason && found == 0 {
		re := regexp.MustCompile(fmt.Sprintf(singleEpisodeMatchRegex, e))
		for i, choice := range choices {
			if re.MatchString(choice.Filename) {
				index = i
				found++
			}
		}
	}

	if found == 0 && show != nil && episode != nil && show.IsAnime() {
		if an, _ := show.ShowInfoWithTVDBShow(episode, tvdbShow); an != 0 {
			re := regexp.MustCompile(fmt.Sprintf(singleEpisodeMatchRegex, an))
			for i, choice := range choices {
				if re.MatchString(choice.Filename) {
					index = i
					found++
				}
			}
		}
	}

	if found == 0 && activeSeason == s {
		re := regexp.MustCompile(fmt.Sprintf(singleEpisodeMatchRegex, e))
		for i, choice := range choices {
			if re.MatchString(choice.Filename) {
				index = i
				found++
			}
		}
	}

	return
}

func removeTrailingMinus(in string) string {
	if strings.HasPrefix(in, "-") {
		return in[1:]
	}

	return in
}

func (btp *Player) GetXBMCHost() *xbmc.XBMCHost {
	return btp.xbmcHost
}

// scrobbleTracker reports playback progress of the current item to the active tracker.
func (btp *Player) scrobbleTracker(action tracker.ScrobbleAction) {
	if item, percent := btp.scrobbleItem(); item != nil {
		tracker.Scrobble(action, item, percent)
	}
}

// scrobbleItem returns the tracker item and watched percent to scrobble, nil when there is nothing to report.
func (btp *Player) scrobbleItem() (*tracker.Item, float64) {
	if btp.p.VideoDuration < 1 {
		return nil, 0
	}

	item := &tracker.Item{Type: tracker.MovieType, IDs: tracker.IDs{TMDB: btp.p.TMDBId}}
	if btp.p.ContentType == episodeType {
		item = &tracker.Item{Type: tracker.EpisodeType, IDs: tracker.IDs{TMDB: btp.p.ShowID}, Season: btp.p.Season, Episode: btp.p.Episode, EpisodeTMDB: btp.p.TMDBId}
	} else if btp.p.ContentType != movieType {
		return nil, 0
	}

	return item, btp.p.WatchedTime / btp.p.VideoDuration * 100
}
