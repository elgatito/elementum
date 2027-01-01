package bittorrent

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	lt "github.com/ElementumOrg/libtorrent-go"
	"github.com/RoaringBitmap/roaring/v2"
	"github.com/anacrolix/missinggo/perf"
	"github.com/anacrolix/sync"
	"github.com/dustin/go-humanize"
	"github.com/fatih/color"
	"github.com/valyala/bytebufferpool"
	"github.com/zeebo/bencode"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/database"
	"github.com/elgatito/elementum/tmdb"
	"github.com/elgatito/elementum/tvdb"
	"github.com/elgatito/elementum/ui"
	"github.com/elgatito/elementum/util"
	"github.com/elgatito/elementum/util/event"
	"github.com/elgatito/elementum/xbmc"
)

// Torrent ...
type Torrent struct {
	files             []*File
	th                lt.TorrentHandle
	ti                lt.TorrentInfo
	status            atomic.Pointer[TorrentStatus]
	playTitle         atomic.Pointer[playTitle]
	ms                lt.MemoryStorage
	fastResumeFile    string
	torrentFile       string // guarded by mu, see TorrentFile
	partsFile         string
	memoryStorageFile string
	fileStorageFile   string
	addedTime         time.Time
	DownloadStorage   int

	title          string
	infoHash       string
	readers        map[int64]*TorrentFSEntry
	lastPriorities []int // piece priorities set last
	trackers       sync.Map

	awaitingPieces   *roaring.Bitmap
	demandPieces     *roaring.Bitmap
	muAwaitingPieces *sync.RWMutex
	muDemandPieces   *sync.RWMutex

	muFiles     sync.RWMutex
	chosenFiles []*File        // see ChosenFiles
	movedFiles  map[int]string // paths of the files that are in the completed folder, by their index

	Service *Service

	BufferLength           int64
	BufferProgress         float64
	BufferProgressPrevious float64
	bufferStalled          int // seconds without a gain
	BufferPiecesLength     int64
	BufferPiecesProgress   map[int]float64
	MemorySize             int64

	IsMarkedToMove           atomic.Bool
	moveFailed               atomic.Bool
	playing                  atomic.Int32 // players whose file is playing, see IsPlaying
	IsPaused                 atomic.Bool
	IsBuffering              atomic.Bool
	IsBufferingFinished      event.Event
	IsSeeding                atomic.Bool
	IsRarArchive             atomic.Bool
	IsNextFile               atomic.Bool
	IsNeedFinishNotification atomic.Bool
	HasNextFile              atomic.Bool
	PlayerAttached           atomic.Int32

	DBItem *database.BTItem

	mu           *sync.Mutex
	muPrioritize sync.Mutex
	muBuffer     *sync.RWMutex // guards the Buffer* fields
	muReaders    *sync.Mutex
	muStatus     *sync.Mutex
	muHandle     *sync.RWMutex

	// Copied from torrent info on metadata, t.ti may only be used inside withHandle()
	pieceLength int64
	pieceCount  int
	totalSize   int64

	gotMetainfo    event.Event
	Closer         event.Event
	dropped        event.Event   // set after Drop, once the removal in the background is done
	bufferFinished chan struct{} // never closed, a late bufferTickerEvent may still send

	bufferTicker *time.Ticker
	nextTimer    *time.Timer
}

// NewTorrent ...
func NewTorrent(service *Service, handle lt.TorrentHandle, info lt.TorrentInfo, path string, downloadStorage int) *Torrent {
	log.Infof("Adding torrent with storage: %s", config.Storages[downloadStorage])

	ts := handle.Status()
	defer lt.DeleteTorrentStatus(ts)

	status := newTorrentStatus(ts)

	t := &Torrent{
		infoHash: status.InfoHash,

		Service:         service,
		files:           []*File{},
		th:              handle,
		ti:              info,
		torrentFile:     path,
		DownloadStorage: downloadStorage,

		readers: map[int64]*TorrentFSEntry{},

		awaitingPieces: roaring.NewBitmap(),
		demandPieces:   roaring.NewBitmap(),

		BufferPiecesProgress: map[int]float64{},
		BufferProgress:       -1,
		bufferFinished:       make(chan struct{}, 1),
		bufferTicker:         time.NewTicker(bufferTickInterval), // Buffer starts it
		nextTimer:            time.NewTimer(nextFileTimeout),

		mu:               &sync.Mutex{},
		muBuffer:         &sync.RWMutex{},
		muReaders:        &sync.Mutex{},
		muAwaitingPieces: &sync.RWMutex{},
		muDemandPieces:   &sync.RWMutex{},
		muStatus:         &sync.Mutex{},
		muHandle:         &sync.RWMutex{},
	}
	t.bufferTicker.Stop()
	t.status.Store(status)

	return t
}

func (t *Torrent) init() {
	// Run setters in MemoryStorage
	if t.IsMemoryStorage() {
		t.withHandle(func(th lt.TorrentHandle) {
			t.ms = th.GetMemoryStorage()
			t.ms.SetTorrentHandle(th)
		})

		if t.MemorySize < t.pieceLength*10 {
			t.AdjustMemorySize(t.pieceLength * 10)
		}
	}
}

// GotInfo ...
func (t *Torrent) GotInfo() <-chan struct{} {
	return t.gotMetainfo.C()
}

// Storage ...
func (t *Torrent) Storage() (storage lt.StorageInterface) {
	t.withHandle(func(th lt.TorrentHandle) {
		storage = th.GetStorageImpl()
	})
	return
}

// Watch ...
func (t *Torrent) Watch() {
	log.Debug("Starting watch events")

	updateMetadataTicker := time.NewTicker(5 * time.Minute)

	sc := t.Service.Closer.C()
	tc := t.Closer.C()

	defer func() {
		log.Debugf("Closing torrent tickers")

		t.bufferTicker.Stop()
		t.nextTimer.Stop()
		updateMetadataTicker.Stop()
	}()

	checks := 0
	for {
		select {
		case <-tc:
			log.Debug("Stopping watch events")
			return

		case <-sc:
			t.Closer.Set()
			return

		case <-t.bufferTicker.C:
			// The player waits for the last piece, so that is noticed sooner than the next line of the log
			if checks++; checks%bufferChecks == 0 || t.isBuffered() {
				go t.bufferTickerEvent()
			}

		case <-t.bufferFinished:
			go t.bufferFinishedEvent()

		case <-t.nextTimer.C:
			if t.IsNextFile.CompareAndSwap(true, false) && t.PlayerAttached.Load() <= 0 {
				go t.Service.RemoveTorrent(ui.For(nil), t, RemoveOptions{})
			}

		case <-updateMetadataTicker.C:
			if t.IsPlaying() && !t.IsSeeding.Load() {
				go t.UpdateTorrentMetadata()
			}
		}
	}
}

func (t *Torrent) startNextTimer() {
	t.IsNextFile.Store(true)

	t.nextTimer.Reset(nextFileTimeout)
	t.muDemandPieces.Lock()
	t.demandPieces.Clear()
	t.muDemandPieces.Unlock()
}

func (t *Torrent) stopNextTimer() {
	t.IsNextFile.Store(false)

	if t.nextTimer != nil {
		t.nextTimer.Stop()
	}
}

func (t *Torrent) bufferTickerEvent() {
	if t.Closer.IsSet() {
		return
	}

	defer perf.ScopeTimer()()

	t.muBuffer.RLock()
	hasPieces := len(t.BufferPiecesProgress) > 0
	t.muBuffer.RUnlock()

	if t.IsBuffering.Load() && hasPieces {
		// Making sure current progress is not less then previous
		thisProgress := t.GetBufferProgress()

		t.muBuffer.Lock()
		defer t.muBuffer.Unlock()

		piecesStatus := bytebufferpool.Get()
		defer bytebufferpool.Put(piecesStatus)

		piecesStatus.WriteString("[")
		piecesKeys := slices.Sorted(maps.Keys(t.BufferPiecesProgress))

		for _, k := range piecesKeys {
			if piecesStatus.Len() > 1 {
				piecesStatus.WriteString(", ")
			}

			piecesStatus.WriteString(fmt.Sprintf("%d:%d", k, int(t.BufferPiecesProgress[k]*100)))
		}

		if piecesStatus.Len() > 1 {
			piecesStatus.WriteString("]")
		}

		seeds, seedsTotal, peers, peersTotal := t.GetConnections()
		downSpeed, upSpeed := t.GetHumanizedSpeeds()
		log.Infof("Buffer. Pr: %d%%, Sp: %s / %s, Con: %d/%d + %d/%d, Pi: %s", int(thisProgress), downSpeed, upSpeed, seeds, seedsTotal, peers, peersTotal, piecesStatus.String())

		if thisProgress > t.BufferProgress {
			t.BufferProgress = thisProgress
		}

		if t.BufferProgress >= 100 {
			select {
			case t.bufferFinished <- struct{}{}:
			default: // the last tick told it already
			}
		} else {
			t.IsBufferingFinished.Clear()
			if t.BufferProgressPrevious >= t.BufferProgress {
				t.BufferProgress = t.BufferProgressPrevious
				if t.GetState() != StatusChecking {
					t.bufferStalled++
				}
			} else {
				t.BufferProgressPrevious = t.BufferProgress
				t.bufferStalled = 0
			}
		}

		stallLimit := bufferUrgeStall
		if t.BufferProgressPrevious <= 0 {
			stallLimit = bufferUrgeStart
		}
		// The preload of the next file must not outrank the pieces of the file that is playing
		if (thisProgress >= bufferUrgeProgress || t.bufferStalled >= stallLimit) && !t.IsPlaying() {
			t.urgeBuffer()
		}
	}
}

const (
	bufferTickInterval = time.Second // of bufferTickerEvent
	bufferChecks       = 4           // for each of them, see Watch
	// How long a torrent waits for the playback of its next file
	nextFileTimeout = 15 * time.Minute
	// How much ahead of a reader is downloaded before anything else, see PrioritizePieces
	readerWindow = 4 * 1024 * 1024

	// Almost everything is requested by then, and what is left waits for the slowest peers.
	bufferUrgeProgress = 90
	// Seconds without a gain, when many peers hold blocks and send nothing.
	bufferUrgeStall = 3
	// The same for a buffer still at 0%: peers need time to connect and unchoke.
	bufferUrgeStart = 10
)

// urgeBuffer sets a deadline on the missing buffer pieces, muBuffer must be locked.
// With strict_end_game_mode an idle peer takes over a block that a slow peer holds only when every wanted piece is
// already downloading, so one other wanted piece leaves the buffer just below 100% until the slow peer times out.
// A deadline lifts this restriction. It is not set from the start, as it also limits how much is requested from a peer.
func (t *Torrent) urgeBuffer() {
	t.withHandle(func(th lt.TorrentHandle) {
		for piece, progress := range t.BufferPiecesProgress {
			if progress < 1 {
				th.SetPieceDeadline(piece, 0)
			}
		}
	})
}

// GetConnections returns connected and overall number of peers
func (t *Torrent) GetConnections() (int, int, int, int) {
	if t.Closer.IsSet() {
		return 0, 0, 0, 0
	}

	ts := t.GetStatus()

	seeds := ts.NumSeeds
	seedsTotal := max(ts.ListSeeds, ts.NumComplete)

	peers := ts.NumPeers - ts.NumSeeds
	peersTotal := max(ts.ListPeers-ts.ListSeeds, ts.NumComplete+ts.NumIncomplete)

	return seeds, seedsTotal, peers, peersTotal
}

// GetSpeeds returns download and upload speeds
func (t *Torrent) GetSpeeds() (down, up int) {
	ts := t.GetStatus()
	return ts.DownloadPayloadRate, ts.UploadPayloadRate
}

// GetHumanizedSpeeds returns humanize download and upload speeds
func (t *Torrent) GetHumanizedSpeeds() (down, up string) {
	downInt, upInt := t.GetSpeeds()
	return humanize.Bytes(uint64(downInt)), humanize.Bytes(uint64(upInt))
}

// isBuffered reports whether the whole buffer is downloaded
func (t *Torrent) isBuffered() bool {
	t.muBuffer.RLock()
	defer t.muBuffer.RUnlock()

	for piece := range t.BufferPiecesProgress {
		if !t.hasPiece(piece) {
			return false
		}
	}
	return len(t.BufferPiecesProgress) > 0
}

func (t *Torrent) bufferFinishedEvent() {
	t.muBuffer.Lock()
	log.Infof("Buffer finished: %#v, %#v", t.IsBuffering.Load(), t.BufferPiecesProgress)

	t.BufferPiecesProgress = map[int]float64{}
	t.IsBuffering.Store(false)
	t.IsBufferingFinished.Set()

	t.muBuffer.Unlock()

	t.bufferTicker.Stop()
	t.Service.RestoreLimits()
}

// Buffer defines buffer pieces for downloading prior to sending file to Kodi.
// Kodi sends two requests, one for onecoming file read handler,
// another for a piece of file from the end (probably to get codec descriptors and so on)
// We set it as post-buffer and include in required buffer pieces array.
func (t *Torrent) Buffer(file *File, isStartup bool) {
	if file == nil || t.Closer.IsSet() {
		t.bufferFinishedEvent()
		return
	}

	defer perf.ScopeTimer()()

	t.bufferTicker.Reset(bufferTickInterval / bufferChecks)

	// Not more than the file, the pieces after it belong to other files
	startBufferSize := min(t.Service.GetBufferSize(), file.Size)
	endBufferSize := min(int64(config.Get().EndBufferSize), file.Size)
	preBufferStart, preBufferEnd, preBufferOffset, preBufferSize := t.getBufferSize(file.Offset, 0, startBufferSize)
	postBufferStart, postBufferEnd, postBufferOffset, postBufferSize := t.getBufferSize(file.Offset, file.Size-endBufferSize, endBufferSize)

	// TODO: Remove this piece of buffer adjustment?
	// if config.Get().AutoAdjustBufferSize && preBufferEnd-preBufferStart < 10 {
	// 	_, free := t.Service.GetMemoryStats()
	// 	autodetectStart := 10
	// 	// If this file is only a part of big torrent with big pieces -
	// 	// we don't need that much to buffer. As it will take a lot of time.
	// 	if t.pieceLength > 0 && file.Size/t.pieceLength <= 300 {
	// 		autodetectStart = 6
	// 	}

	// 	// Let's try to
	// 	var newBufferSize int64
	// 	for i := autodetectStart; i >= 4; i -= 2 {
	// 		mem := int64(i) * t.pieceLength

	// 		if mem < startBufferSize {
	// 			break
	// 		}
	// 		if free == 0 || !t.Service.IsMemoryStorage() || (mem*2)-startBufferSize < free {
	// 			newBufferSize = mem
	// 			break
	// 		}
	// 	}

	// 	if newBufferSize > 0 {
	// 		startBufferSize = newBufferSize
	// 		preBufferStart, preBufferEnd, preBufferOffset, preBufferSize = t.getBufferSize(file.Offset, 0, startBufferSize)
	// 		log.Infof("Adjusting buffer size to %s, to have at least %d pieces ready!", humanize.Bytes(uint64(startBufferSize)), preBufferEnd-preBufferStart+1)
	// 	}
	// }

	if t.IsMemoryStorage() {
		// Try to increase memory size to at most 25 pieces to have more comfortable playback.
		// Also check for free memory to avoid spending too much!
		if config.Get().AutoAdjustMemorySize {
			_, free := t.Service.GetMemoryStats()

			var newMemorySize int64
			for i := 25; i >= 10; i -= 5 {
				mem := int64(i) * t.pieceLength

				if mem < t.MemorySize || free == 0 {
					break
				}
				if (mem-t.MemorySize)*2 < free {
					newMemorySize = mem
					break
				}
			}

			if newMemorySize > 0 {
				t.AdjustMemorySize(newMemorySize)
			}
		}

		// Increase memory size if buffer does not fit there
		if preBufferSize+postBufferSize > t.MemorySize {
			t.MemorySize = preBufferSize + postBufferSize + (1 * t.pieceLength)
			log.Infof("Adjusting memory size to %s, to fit all buffer!", humanize.Bytes(uint64(t.MemorySize)))
			t.withHandle(func(lt.TorrentHandle) {
				t.ms.SetMemorySize(withPlayedBuffer(t.MemorySize))
			})
		}
	}

	t.muBuffer.Lock()
	t.IsBuffering.Store(true)
	t.IsBufferingFinished.Clear()
	t.BufferProgress = 0
	t.BufferProgressPrevious = 0
	t.bufferStalled = 0
	t.BufferLength = preBufferSize + postBufferSize

	// Another file may have been buffered in advance
	t.BufferPiecesProgress = map[int]float64{}
	for i := preBufferStart; i <= preBufferEnd; i++ {
		t.BufferPiecesProgress[i] = 0
	}
	for i := postBufferStart; i <= postBufferEnd; i++ {
		t.BufferPiecesProgress[i] = 0
	}

	t.BufferPiecesLength = 0
	for range t.BufferPiecesProgress {
		t.BufferPiecesLength += t.pieceLength
	}

	t.muBuffer.Unlock()

	log.Infof("Setting buffer for file: %s (%s / %s). Desired: %s. Pieces: %#v-%#v + %#v-%#v, PieceLength: %s, Pre: %s, Post: %s, WithOffset: %#v / %#v (%#v)",
		file.Path, humanize.Bytes(uint64(file.Size)), humanize.Bytes(uint64(t.totalSize)),
		humanize.Bytes(uint64(t.Service.GetBufferSize())),
		preBufferStart, preBufferEnd, postBufferStart, postBufferEnd,
		humanize.Bytes(uint64(t.pieceLength)), humanize.Bytes(uint64(preBufferSize)), humanize.Bytes(uint64(postBufferSize)),
		preBufferOffset, postBufferOffset, file.Offset)

	t.Service.SetBufferingLimits()

	t.muBuffer.Lock()
	defer t.muBuffer.Unlock()

	if t.Closer.IsSet() {
		return
	}

	// Properly set the pieces priority vector
	curPiece := 0

	t.muDemandPieces.Lock()
	t.demandPieces.Clear()
	t.withHandle(func(th lt.TorrentHandle) {
		if isStartup {
			piecesPriorities := th.GetPiecePriorities()
			defer lt.DeleteStdVectorDownloadPriority(piecesPriorities)

			for curPiece = preBufferStart; curPiece <= preBufferEnd; curPiece++ { // get this part
				piecesPriorities.Set(curPiece, 7)
			}
			for curPiece = postBufferStart; curPiece <= postBufferEnd; curPiece++ { // get this part
				piecesPriorities.Set(curPiece, 7)
			}
			th.PrioritizePieces(piecesPriorities)
		} else {
			for curPiece = preBufferStart; curPiece <= preBufferEnd; curPiece++ { // get this part
				t.demandPieces.AddInt(curPiece)
				th.PiecePriority(curPiece, 3)
			}
			for curPiece = postBufferStart; curPiece <= postBufferEnd; curPiece++ { // get this part
				t.demandPieces.AddInt(curPiece)
				th.PiecePriority(curPiece, 3)
			}
		}
	})
	t.muDemandPieces.Unlock()
	t.ResetReaders() // they leave memory for these pieces

	// Using libtorrent hack to pause and resume the torrent
	if config.Get().UseLibtorrentPauseResume && isStartup {
		t.Pause()
		t.Resume()
	}

	t.withHandle(func(th lt.TorrentHandle) {
		// Force reannounce for trackers
		th.ForceReannounce()
		if !config.Get().DisableDHT {
			th.ForceDhtAnnounce()
		}

		// As long as file storage has many enabled pieces, we make sure buffer pieces are sent immediately.
		// The file that is playing goes before the next one.
		if !t.IsMemoryStorage() && !t.IsPlaying() {
			for curPiece = preBufferStart; curPiece <= preBufferEnd; curPiece++ { // get this part
				th.SetPieceDeadline(curPiece, 0)
			}
			for curPiece = postBufferStart; curPiece <= postBufferEnd; curPiece++ { // get this part
				th.SetPieceDeadline(curPiece, 0)
			}
		}
	})
}

// AdjustMemorySize ...
func (t *Torrent) AdjustMemorySize(ms int64) {
	if t.ms == nil || t.ms.Swigcptr() == 0 {
		return
	}

	defer perf.ScopeTimer()()

	t.MemorySize = ms
	log.Infof("Adjusting memory size to %s!", humanize.Bytes(uint64(t.MemorySize)))
	t.withHandle(func(lt.TorrentHandle) {
		t.ms.SetMemorySize(withPlayedBuffer(t.MemorySize))
	})
}

// withPlayedBuffer adds to the memory size the extra memory that keeps already played pieces,
// so the readahead keeps all of the memory size for the pieces ahead of the reader.
func withPlayedBuffer(memorySize int64) int64 {
	return memorySize + memorySize*int64(config.Get().MemoryPlayedBuffer)/100
}

// playedBufferPieces returns how many already played pieces each reader keeps in memory
func (t *Torrent) playedBufferPieces() int {
	if !t.IsMemoryStorage() || t.pieceLength <= 0 {
		return 0
	}

	return int((withPlayedBuffer(t.MemorySize) - t.MemorySize) / t.pieceLength)
}

func (t *Torrent) getBufferSize(fileOffset int64, off, length int64) (startPiece, endPiece int, offset, size int64) {
	if off < 0 {
		off = 0
	}

	offsetStart := fileOffset + off
	startPiece = int(offsetStart / t.pieceLength)
	pieceOffset := offsetStart % t.pieceLength
	offset = offsetStart - pieceOffset

	endPiece = min(int((offsetStart+length-1)/t.pieceLength), t.pieceCount-1) // the one with the last byte

	size = int64(endPiece-startPiece+1) * t.pieceLength

	// Calculated offset is more than we have in torrent, so correcting the size
	if t.totalSize != 0 && offset+size >= t.totalSize {
		size = t.totalSize - offset
	}

	offset -= fileOffset
	if offset < 0 {
		offset = 0
	}
	return
}

// PrioritizePiece gives deadlines to piece, which a reader has waited for since waited ago, and to the two pieces after it.
// It is called again while the reader waits: libtorrent drops the deadline of a piece set to priority 0, which
// PrioritizePieces and memory storage do, so the awaited piece gets its deadline every time.
func (t *Torrent) PrioritizePiece(piece int, waited time.Duration) {
	t.muAwaitingPieces.Lock()
	defer t.muAwaitingPieces.Unlock()

	// The next file is buffered while this one plays
	if (t.IsBuffering.Load() && !t.IsPlaying()) || t.th == nil || t.Closer.IsSet() {
		return
	}

	defer perf.ScopeTimer()()

	for i := piece; i < min(piece+3, t.pieceCount); i++ {
		if (i != piece && t.awaitingPieces.ContainsInt(i)) || t.hasPiece(i) {
			continue
		}

		t.awaitingPieces.AddInt(i)

		t.withHandle(func(th lt.TorrentHandle) {
			th.SetPieceDeadline(i, pieceDeadline(piece, i, waited))
		})
	}
}

// pieceDeadline is the deadline, in milliseconds from now, of piece i when a reader has waited for piece since waited ago:
// the awaited piece was due when the wait started and each following one 100 ms later.
// Setting it again later keeps the same moment, so the awaited piece stays ahead of the ones after it.
func pieceDeadline(piece, i int, waited time.Duration) int {
	return (i-piece)*100 - int(waited.Milliseconds())
}

// ClearDeadlines ...
func (t *Torrent) ClearDeadlines() {
	t.muAwaitingPieces.Lock()
	t.awaitingPieces.Clear()
	t.muAwaitingPieces.Unlock()

	t.withHandle(func(th lt.TorrentHandle) {
		th.ClearPieceDeadlines()
	})
}

// PrioritizePieces ...
func (t *Torrent) PrioritizePieces() {
	// The ticker and every seek call it, and the last call must win
	t.muPrioritize.Lock()
	defer t.muPrioritize.Unlock()

	t.muDemandPieces.RLock()
	defer t.muDemandPieces.RUnlock()

	if (t.IsBuffering.Load() && t.demandPieces.IsEmpty()) || t.IsSeeding.Load() || !t.followsReaders() || t.th == nil || t.Closer.IsSet() {
		return
	}

	defer perf.ScopeTimer()()

	downSpeed, upSpeed := t.GetHumanizedSpeeds()
	seeds, seedsTotal, peers, peersTotal := t.GetConnections()
	log.Debugf("Prioritizing pieces: %v%% / %s / %s, Con: %d/%d + %d/%d", int(t.GetProgress()), downSpeed, upSpeed, seeds, seedsTotal, peers, peersTotal)

	t.muReaders.Lock()

	readerProgress := map[int]float64{}
	readerPieces := make([]int, t.pieceCount)

	// File storage downloads sequentially, where libtorrent looks only at the top priority: without it, everything missing
	// before the reader's position, like what a seek skipped, is downloaded first.
	topPieces, demandPriority := 0, 3
	if !t.IsMemoryStorage() && t.pieceLength > 0 {
		topPieces, demandPriority = max(int(readerWindow/t.pieceLength), 3), 7
	}

	i := t.demandPieces.Iterator()
	for i.HasNext() {
		idx := int(i.Next())
		readerPieces[idx] = demandPriority
		readerProgress[idx] = 0
	}

	t.muAwaitingPieces.RLock()
	for _, r := range t.readers {
		pr := r.ReaderPiecesRange()
		log.Debugf("Reader range: %+v", pr)

		for curPiece := pr.Begin; curPiece <= pr.End; curPiece++ {
			priority := 2
			switch pos := curPiece - pr.Begin; {
			case pos < topPieces, t.awaitingPieces.ContainsInt(curPiece):
				priority = 7
			case pos <= 0:
				priority = 6
			case pos <= 2:
				priority = 5
			case pos <= 5:
				priority = 4
			case pos <= 9:
				priority = 3
			}
			// Another reader can need the same piece sooner
			readerPieces[curPiece] = max(readerPieces[curPiece], priority)
			readerProgress[curPiece] = 0
		}
	}
	t.muAwaitingPieces.RUnlock()

	// Give the pieces that readers have just played the lowest priority, so memory storage
	// does not drop them first and a short seek back does not download them again.
	if playedPieces := t.playedBufferPieces(); playedPieces > 0 {
		playingReaders := make([]*TorrentFSEntry, 0, len(t.readers))
		for _, r := range t.readers {
			if !r.IsHead() {
				playingReaders = append(playingReaders, r)
			}
		}

		for _, r := range playingReaders {
			pr := r.ReaderPiecesRange()
			for curPiece := max(pr.Begin-playedPieces/len(playingReaders), 0); curPiece < pr.Begin; curPiece++ {
				if readerPieces[curPiece] == 0 && t.hasPiece(curPiece) {
					readerPieces[curPiece] = 1
				}
			}
		}
	}
	t.muReaders.Unlock()

	// Update progress for piece completion
	t.piecesProgress(readerProgress)

	piecesStatus := bytebufferpool.Get()
	defer bytebufferpool.Put(piecesStatus)

	piecesStatus.WriteString("[")
	piecesKeys := []int{}
	for k, p := range readerPieces {
		if p > 0 {
			piecesKeys = append(piecesKeys, k)
		}
	}

	for i, k := range piecesKeys {
		// Should print only prioritized pieces
		if readerPieces[k] > 1 {
			progress := int(readerProgress[k] * 100)
			comma := ""
			if i > 1 && piecesKeys[i] > piecesKeys[i-1]+1 {
				piecesStatus.WriteString("]\n[")
			} else if piecesStatus.Len() > 1 {
				comma = ", "
			}

			if progress >= 100 {
				piecesStatus.WriteString(color.GreenString("%s%d:%d:%d", comma, k, readerPieces[k], progress))
			} else if progress > 0 {
				piecesStatus.WriteString(color.YellowString("%s%d:%d:%d", comma, k, readerPieces[k], progress))
			} else {
				piecesStatus.WriteString(color.RedString("%s%d:%d:%d", comma, k, readerPieces[k], progress))
			}
		}
	}

	if piecesStatus.Len() > 1 {
		piecesStatus.WriteString("]")
		log.Debugf("Priorities: %s", piecesStatus.String())
	}

	if t.Closer.IsSet() {
		return
	}

	if t.IsMemoryStorage() && t.ms != nil {
		readerVector := lt.NewStdVectorInt()
		defer lt.DeleteStdVectorInt(readerVector)
		for _, piece := range piecesKeys {
			readerVector.Add(piece)
		}
		t.withHandle(func(lt.TorrentHandle) {
			t.ms.UpdateReaderPieces(readerVector)
		})
	}

	if !t.IsMemoryStorage() {
		for _, f := range t.ChosenFiles() {
			for i := f.PieceStart; i <= f.PieceEnd; i++ {
				if len(readerPieces) > i && readerPieces[i] == 0 {
					readerPieces[i] = 1
				}
			}
		}
	}

	if slices.Equal(readerPieces, t.lastPriorities) {
		log.Debugf("Skipping prioritization due to stale priorities")
		return
	} else if t.Closer.IsSet() {
		return
	}

	piecesPriorities := lt.NewStdVectorDownloadPriority()
	defer lt.DeleteStdVectorDownloadPriority(piecesPriorities)
	for _, priority := range readerPieces {
		piecesPriorities.Add(priority)
	}

	t.withHandle(func(th lt.TorrentHandle) {
		th.PrioritizePieces(piecesPriorities)
		t.lastPriorities = readerPieces
	})
}

// GetAddedTime ...
func (t *Torrent) GetAddedTime() time.Time {
	return t.addedTime
}

// GetState ...
func (t *Torrent) GetState() int {
	return t.GetStatus().State
}

// GetSmartState ...
func (t *Torrent) GetSmartState() int {
	defer perf.ScopeTimer()()

	if t.th == nil || t.th.Swigcptr() == 0 {
		return StatusQueued
	}

	torrentStatus := t.GetStatus()

	progress := torrentStatus.Progress * 100
	state := torrentStatus.State

	if t.Service.IsPaused() {
		return StatusPaused
	} else if torrentStatus.Paused && state != StatusFinished && state != StatusFinding {
		if progress == 100 {
			return StatusFinished
		}

		return StatusPaused
	} else if !torrentStatus.Paused && (state == StatusFinished || progress == 100) {
		if progress < 100 {
			return StatusDownloading
		}
	} else if state != StatusQueued && t.IsBuffering.Load() {
		return StatusBuffering
	}
	if t.IsBuffering.Load() {
		return StatusBuffering
	}

	return state
}

// GetBufferProgress ...
func (t *Torrent) GetBufferProgress() float64 {
	defer perf.ScopeTimer()()

	t.muBuffer.Lock()
	defer t.muBuffer.Unlock()

	if len(t.BufferPiecesProgress) > 0 {
		totalProgress := float64(0)
		t.piecesProgress(t.BufferPiecesProgress)
		for _, v := range t.BufferPiecesProgress {
			totalProgress += v
		}
		t.BufferProgress = 100 * totalProgress / float64(len(t.BufferPiecesProgress))
	}

	if t.BufferProgress > 100 {
		return 100
	}

	return t.BufferProgress
}

func (t *Torrent) piecesProgress(pieces map[int]float64) {
	if t.Closer.IsSet() || t.th == nil || t.th.Swigcptr() == 0 {
		return
	}

	defer perf.ScopeTimer()()

	completed := 0
	t.muAwaitingPieces.Lock()
	for piece := range pieces {
		if !t.hasPiece(piece) {
			if pieces[piece] == 1 {
				pieces[piece] = 0 // memory storage has dropped it
			}
			continue
		}
		completed++
		pieces[piece] = 1.0

		if t.awaitingPieces.ContainsInt(piece) {
			t.awaitingPieces.Remove(uint32(piece))
		}
	}
	t.muAwaitingPieces.Unlock()

	if completed == len(pieces) {
		return
	}

	queue := lt.NewStdVectorPartialPieceInfo()
	defer lt.DeleteStdVectorPartialPieceInfo(queue)

	if !t.withHandle(func(th lt.TorrentHandle) { th.GetDownloadQueue(queue) }) {
		return
	}

	blockSize := t.GetStatus().BlockSize
	queueSize := queue.Size()
	for i := 0; i < int(queueSize); i++ {
		ppi := queue.Get(i)
		pieceIndex := ppi.GetPieceIndex()
		if v, exists := pieces[pieceIndex]; exists && v != 1.0 {
			// We don't count parts of Blocks, since they are 16Kb usually,
			// 	just to avoid having memory leaks
			// Those being written are in libtorrent's cache
			totalBlockDownloaded := (ppi.GetFinished() + ppi.GetWriting()) * blockSize
			totalBlockSize := ppi.GetBlocksInPiece() * blockSize
			pieces[pieceIndex] = float64(totalBlockDownloaded) / float64(totalBlockSize)

			// ppi.GetBlockSize()
			// blocks := ppi.Blocks()
			// totalBlocks := ppi.GetBlocksInPiece()
			// totalBlockDownloaded := uint(0)
			// totalBlockSize := uint(0)
			// for j := 0; j < totalBlocks; j++ {
			// 	block := blocks.Getitem(j)
			// 	totalBlockDownloaded += block.GetBytesProgress()
			// 	totalBlockSize += block.GetBlockSize()
			// }
			// lt.DeleteBlockInfoList(blocks)
			// pieces[pieceIndex] = float64(totalBlockDownloaded) / float64(totalBlockSize)
		}
	}
}

// GetProgress ...
func (t *Torrent) GetProgress() float64 {
	if t == nil || t.Closer.IsSet() {
		return 0
	}

	defer perf.ScopeTimer()()

	return t.GetRealProgress()
}

// GetRealProgress returns progress of downloading in libtorrent.
// Should be taken in mind that for memory storage it's a progress of downloading currently active pieces,
// not the whole torrent.
func (t *Torrent) GetRealProgress() float64 {
	return t.GetStatus().Progress * 100
}

// DownloadFiles sets priority 1 to list of files
func (t *Torrent) DownloadFiles(files []*File) {
	t.withHandle(func(th lt.TorrentHandle) {
		filePriorities := th.GetFilePriorities()
		defer lt.DeleteStdVectorDownloadPriority(filePriorities)

		for _, f := range files {
			log.Debugf("Choosing file for download: %s", f.Path)

			f.Selected = true
			filePriorities.Set(f.Index, 1)
		}

		th.PrioritizeFiles(filePriorities)
	})
}

// UndownloadFiles sets priority 0 to list of files
func (t *Torrent) UndownloadFiles(files []*File) {
	t.withHandle(func(th lt.TorrentHandle) {
		filePriorities := th.GetFilePriorities()
		defer lt.DeleteStdVectorDownloadPriority(filePriorities)

		for _, f := range files {
			log.Debugf("UnChoosing file for download: %s", f.Path)

			f.Selected = false
			filePriorities.Set(f.Index, 0)
		}

		th.PrioritizeFiles(filePriorities)
	})
}

// DownloadAllFiles ...
func (t *Torrent) DownloadAllFiles() {
	t.DownloadFiles(t.files)
}

// UnDownloadAllFiles ...
func (t *Torrent) UnDownloadAllFiles() {
	t.UndownloadFiles(t.files)
}

// ChosenFiles returns the files selected for download. The slice is replaced on a change, never modified.
func (t *Torrent) ChosenFiles() []*File {
	t.muFiles.RLock()
	defer t.muFiles.RUnlock()

	return t.chosenFiles
}

// SyncSelectedFiles iterates through torrent files and choosing selected files
func (t *Torrent) SyncSelectedFiles() []string {
	chosen := []*File{}
	selected := []string{}
	for _, f := range t.files {
		if f.Selected {
			selected = append(selected, f.Path)
			chosen = append(chosen, f)
		}
	}

	t.muFiles.Lock()
	t.chosenFiles = chosen
	t.muFiles.Unlock()

	return selected
}

// SaveDBFiles ...
func (t *Torrent) SaveDBFiles() {
	selected := t.SyncSelectedFiles()

	database.GetStorm().UpdateBTItemFiles(t.infoHash, selected)
	t.FetchDBItem()
}

// DownloadFileWithPriority ...
func (t *Torrent) DownloadFileWithPriority(addFile *File, priority int) {
	addFile.Selected = true

	t.muFiles.Lock()
	if !slices.ContainsFunc(t.chosenFiles, func(f *File) bool { return f.Index == addFile.Index }) {
		t.chosenFiles = append(slices.Clone(t.chosenFiles), addFile)
	}
	t.muFiles.Unlock()

	if t.IsMemoryStorage() {
		return
	}

	log.Debugf("Choosing file for download with priority %d: %s", priority, addFile.Path)
	t.prioritizeFile(addFile, priority)
}

// SelectTrack downloads a separate track of the video that plays, and waits for its start: file storage has no file before that.
func (t *Torrent) SelectTrack(ctx context.Context, f *File) error {
	if !f.Selected {
		t.DownloadFileWithPriority(f, 4)
		if !t.IsMemoryStorage() {
			t.SaveDBFiles()
		}
		t.Resume() // a seeding limit may have paused it while it plays
	}

	piece := t.byteRegionPieces(f.Offset, 1).Begin
	there := func() bool {
		if !t.hasPiece(piece) || t.IsMemoryStorage() {
			return t.hasPiece(piece)
		}
		_, err := os.Stat(t.DiskPath(f))
		return err == nil
	}
	for start := time.Now(); !there(); {
		t.PrioritizePiece(piece, time.Since(start))
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.Closer.C():
			return os.ErrClosed
		case <-time.After(pieceWaitInterval):
		}
	}
	return nil
}

// prioritizeFile sets the priority of a file and waits until it is in effect. libtorrent does that in the background, and
// then replaces the priorities of all pieces: those of the buffer would be lost if they were set before.
func (t *Torrent) prioritizeFile(f *File, priority int) {
	t.withHandle(func(th lt.TorrentHandle) { th.FilePriority(f.Index, priority) })

	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		isSet := false
		if !t.withHandle(func(th lt.TorrentHandle) { isSet = th.FilePriority(f.Index).(int) == priority }) || isSet {
			return
		}
	}
	log.Warningf("Priority of %s is still not set", f.Path)
}

// DownloadFile ...
func (t *Torrent) DownloadFile(addFile *File) {
	t.DownloadFileWithPriority(addFile, 1)
}

// UnDownloadFile ...
func (t *Torrent) UnDownloadFile(addFile *File) {
	addFile.Selected = false

	log.Debugf("UnChoosing file for download: %s", addFile.Path)
	// Not chosen file can still be downloading, see DownloadingFiles
	t.muFiles.Lock()
	t.chosenFiles = slices.DeleteFunc(slices.Clone(t.chosenFiles), func(f *File) bool { return f.Index == addFile.Index })
	t.muFiles.Unlock()

	if t.IsMemoryStorage() {
		return
	}

	t.prioritizeFile(addFile, 0)
}

// DownloadingFiles returns files libtorrent is set to download. These can be more than ChosenFiles,
// because fastresume data of a torrent added again restores its file priorities.
func (t *Torrent) DownloadingFiles() (files []*File) {
	t.withHandle(func(th lt.TorrentHandle) {
		filePriorities := th.GetFilePriorities()
		defer lt.DeleteStdVectorDownloadPriority(filePriorities)

		for _, f := range t.files {
			if filePriorities.Get(f.Index) > 0 {
				files = append(files, f)
			}
		}
	})
	return
}

// TorrentFile returns the magnet or the path of the .torrent file the torrent was added with, later the path it is saved at
func (t *Torrent) TorrentFile() string {
	t.mu.Lock()
	defer t.mu.Unlock()

	return t.torrentFile
}

// InfoHash ...
func (t *Torrent) InfoHash() string {
	return t.infoHash
}

// Name ...
func (t *Torrent) Name() string {
	return t.GetStatus().Name
}

// Title returns name of a torrent, or, if present, how it looked in plugin that found it.
func (t *Torrent) Title() string {
	if t.title != "" {
		return t.title
	}

	if oldTorrent, _, err := t.savedTorrent(); err == nil && oldTorrent.Title != "" {
		t.title = oldTorrent.Title
		return t.title
	}

	b := t.GetMetadata()
	if len(b) == 0 {
		return t.Name()
	}

	var torrentFile *TorrentFileRaw
	if errDec := bencode.DecodeBytes(b, &torrentFile); errDec != nil || torrentFile == nil || torrentFile.Title == "" {
		return t.Name()
	}

	t.title = torrentFile.Title
	return t.title
}

// GetSelectedSize returns size of all chosen files
func (t *Torrent) GetSelectedSize() int64 {
	var res int64
	for _, f := range t.ChosenFiles() {
		res += int64(f.Size)
	}
	return res
}

// Length ...
func (t *Torrent) Length() int64 {
	if t.Closer.IsSet() || !t.gotMetainfo.IsSet() {
		return 0
	}

	return t.totalSize
}

// Drop ...
func (t *Torrent) Drop(removeFiles, removeData bool) {
	defer perf.ScopeTimer()()

	t.Closer.Set()
	log.Infof("Dropping torrent: %s", t.Name())

	t.muReaders.Lock()
	for _, r := range t.readers {
		r.removed.Set()
	}
	t.muReaders.Unlock()

	dropStarted := time.Now()
	t.Service.dropping.Store(t.InfoHash(), t)

	// Removing in background to avoid blocking UI
	go func() {
		// Initiating memory release after torrent is removed
		if t.IsMemoryStorage() {
			defer util.FreeMemoryGC()
		}
		// Runs after the deferred removal of files below
		defer func() {
			t.Service.dropping.CompareAndDelete(t.InfoHash(), t)
			t.dropped.Set()
		}()

		var toRemove uint64
		if removeData && t.hasMovedFiles() {
			// libtorrent would delete the moved files too, but those belong to the user's library now
			defer t.removeUnmovedFiles()
			log.Info("Removing the torrent, its files in the completed folder are kept ...")
		} else if removeData && !t.IsMemoryStorage() {
			toRemove = lt.WrappedSessionHandleDeleteFiles
			log.Info("Removing the torrent and deleting files after playing ...")
		} else {
			log.Info("Removing the torrent without deleting files after playing ...")
		}

		// Wait for running libtorrent calls, Closer is already set, so no new calls would start
		t.muHandle.Lock()
		var err error
		t.Service.withSession(func(session lt.SessionHandle) {
			err = session.RemoveTorrent(t.th, toRemove)
		})
		t.muHandle.Unlock()
		if err != nil {
			log.Errorf("Could not remove torrent: %s", err)
		}

		if removeFiles {
			// Delete torrent file if it is located in temporary path
			torrentFile := t.TorrentFile()
			if len(torrentFile) > 0 && strings.HasPrefix(torrentFile, config.Get().TemporaryPath) {
				// Skip a file re-written after drop started (e.g. /history replay for Up Next), it belongs to the new playback
				if i, err := os.Stat(torrentFile); err == nil && !i.IsDir() && i.ModTime().Before(dropStarted) {
					log.Infof("Deleting torrent file at %s", torrentFile)
					defer os.Remove(torrentFile)
				}
			}

			// Delete InfoHash torrent file
			infoHash := t.InfoHash()
			savedFilePath := filepath.Join(config.Get().TorrentsPath, fmt.Sprintf("%s.torrent", infoHash))
			if _, err := os.Stat(savedFilePath); err == nil {
				log.Infof("Deleting saved torrent file at %s", savedFilePath)
				defer os.Remove(savedFilePath)
			}
		}

		// Keep .fastresume and .parts while data stays on disk, so the torrent can be resumed later without re-hashing
		if removeData || t.IsMemoryStorage() {
			// Removing .fastresume file
			if _, err := os.Stat(t.fastResumeFile); err == nil {
				log.Infof("Deleting fast resume data at %s", t.fastResumeFile)
				defer os.Remove(t.fastResumeFile)
			}

			// Removing .parts file
			if _, err := os.Stat(t.partsFile); err == nil {
				log.Infof("Deleting parts file at %s", t.partsFile)
				defer os.Remove(t.partsFile)
			}
		}

		if removeFiles || t.IsMemoryStorage() {
			// Removing .memory/.file file
			if _, err := os.Stat(t.memoryStorageFile); err == nil {
				log.Infof("Deleting storage type file at %s", t.memoryStorageFile)
				defer os.Remove(t.memoryStorageFile)
			}
			if _, err := os.Stat(t.fileStorageFile); err == nil {
				log.Infof("Deleting storage type file at %s", t.fileStorageFile)
				defer os.Remove(t.fileStorageFile)
			}
		}

		log.Infof("Removed %s from database", t.Name())
	}()
}

// Pause ...
func (t *Torrent) Pause() {
	if t.Closer.IsSet() {
		return
	}

	log.Infof("Pausing torrent: %s", t.InfoHash())

	t.withHandle(func(th lt.TorrentHandle) {
		th.UnsetFlags(lt.GetTorrentFlagsAutoManaged())
		th.Pause()
	})

	t.IsPaused.Store(true)
}

// Resume ...
func (t *Torrent) Resume() {
	if t.Closer.IsSet() {
		return
	}

	log.Infof("Resuming torrent: %s", t.InfoHash())

	t.withHandle(func(th lt.TorrentHandle) {
		th.SetFlags(lt.GetTorrentFlagsAutoManaged())
		th.Resume()
	})

	t.IsPaused.Store(false)
}

// ForceRecheck re-checks torrent's data
func (t *Torrent) ForceRecheck() {
	log.Infof("Re-checking torrent: %s", t.InfoHash())

	t.withHandle(func(th lt.TorrentHandle) {
		th.ForceRecheck()
	})
}

// GetDBItem ...
func (t *Torrent) GetDBItem() *database.BTItem {
	return t.DBItem
}

// FetchDBItem ...
func (t *Torrent) FetchDBItem() *database.BTItem {
	t.DBItem = database.GetStorm().GetBTItem(t.infoHash)
	return t.DBItem
}

// SaveMetainfo ...
func (t *Torrent) SaveMetainfo(path string) (string, error) {
	defer perf.ScopeTimer()()

	// Not saving torrent for memory storage
	if t.IsMemoryStorage() {
		return path, fmt.Errorf("Torrent uses memory storage")
	}
	if t.th == nil {
		return path, fmt.Errorf("Torrent is not available")
	}
	if _, err := os.Stat(path); err != nil {
		return path, fmt.Errorf("Directory %s does not exist", path)
	}

	durable := path != config.Get().Info.TempPath
	path = filepath.Join(path, t.InfoHash()+".torrent")
	// If .torrent file is already created - do not modify it, to avoid breaking the sorting.
	// An empty one is what a power cut can leave.
	if st, err := os.Stat(path); err == nil && st.Size() > 0 {
		return path, nil
	}

	out, err := t.UpdateDatabaseMetadata(t.GetMetadata())
	if len(out) == 0 {
		return path, fmt.Errorf("Torrent has no metadata to save: %v", err)
	}

	return path, util.ReplaceFile(path, out, 0644, durable)
}

// GetReadaheadSize returns how much all readers together can download ahead
func (t *Torrent) GetReadaheadSize() int64 {
	if !t.IsMemoryStorage() {
		return 50 * 1024 * 1024
	}

	t.muDemandPieces.RLock()
	defer t.muDemandPieces.RUnlock()

	// What does not fit in memory would push out something else that is needed
	return t.MemorySize - (int64(t.demandPieces.GetCardinality())+2)*t.pieceLength
}

// ResetReaders ...
func (t *Torrent) ResetReaders() {
	perReaderSize := t.GetReadaheadSize() // before the lock: PrioritizePieces takes both locks in the other order

	t.muReaders.Lock()
	defer t.muReaders.Unlock()

	if len(t.readers) == 0 {
		return
	}

	countActive := float64(0)
	countIdle := float64(0)
	countHead := float64(0)
	for _, r := range t.readers {
		if r.IsHead() {
			countHead++
		} else if r.IsActive() {
			countActive++
		} else {
			countIdle++
		}
	}

	sizeActive := int64(0)
	sizeIdle := int64(0)
	sizeHead := int64(t.pieceLength)

	if countIdle > 1 {
		countIdle = 2
	}
	if countActive > 1 {
		countActive = 2
	}
	if countHead > 1 {
		countHead = 2
	}

	if countIdle > 0 {
		sizeIdle = int64(float64(perReaderSize) * 0.33)
		if countActive > 0 {
			sizeActive = perReaderSize - sizeIdle
		}
	} else if countActive > 0 {
		sizeActive = int64(float64(perReaderSize) / countActive)
	}

	if countActive == 0 && countIdle == 0 && countHead == 0 {
		return
	}

	// A film and its separate audio track are read together, and the track needs far less ahead: they share by their size
	files, bytes := map[*File]int64{}, int64(0)
	for _, r := range t.readers {
		if r.IsActive() && !r.IsHead() {
			if files[r.f] == 0 {
				bytes += r.f.Size
			}
			files[r.f]++
		}
	}

	for _, r := range t.readers {
		size := sizeActive
		if r.IsHead() {
			size = sizeHead
		} else if !r.IsActive() {
			size = sizeIdle
		} else if len(files) > 1 && bytes > 0 {
			share := float64(r.f.Size) / float64(bytes) / float64(min(files[r.f], 2))
			size = max(int64(float64(perReaderSize-sizeIdle)*share), 2*t.pieceLength)
		}

		if r.readahead.Swap(size) != size {
			log.Infof("Setting readahead for reader %d as %s", r.id, humanize.Bytes(uint64(size)))
		}
	}
}

// IsPlaying reports whether a player plays a file of the torrent. When one episode follows another, the player of the next one can
// start before the last one has noticed its end, so they are counted.
func (t *Torrent) IsPlaying() bool {
	return t.playing.Load() > 0
}

// followsReaders reports whether pieces are prioritized for the readers. An external player reads a file without
// Kodi knowing that it plays.
func (t *Torrent) followsReaders() bool {
	return t.IsPlaying() || t.IsNextFile.Load() || (t.PlayerAttached.Load() > 0 && t.HasReaders())
}

// HasReaders reports whether any HTTP reader has the torrent's files open
func (t *Torrent) HasReaders() bool {
	t.muReaders.Lock()
	defer t.muReaders.Unlock()

	return len(t.readers) > 0
}

// ReadersReadaheadSum ...
func (t *Torrent) ReadersReadaheadSum() int64 {
	t.muReaders.Lock()
	defer t.muReaders.Unlock()

	if len(t.readers) == 0 {
		return 0
	}

	res := int64(0)
	for _, r := range t.readers {
		res += r.Readahead()
	}

	return res
}

// GetMetadata returns the torrent file, nil for a magnet that has no metadata yet.
func (t *Torrent) GetMetadata() []byte {
	defer perf.ScopeTimer()()

	var res []byte
	t.withHandle(func(lt.TorrentHandle) {
		if t.ti.Swigcptr() == 0 { // not a nil t.ti: a null pointer of libtorrent, which would crash
			return
		}

		torrentFile := lt.NewCreateTorrent(t.ti)
		defer lt.DeleteCreateTorrent(torrentFile)

		torrentContent := torrentFile.Generate()
		defer lt.DeleteEntry(torrentContent)

		res = []byte(lt.Bencode(torrentContent))
	})
	return res
}

// MakeFiles must be called inside withHandle()
func (t *Torrent) MakeFiles() {
	numFiles := t.ti.NumFiles()
	files := t.ti.Files()
	t.files = []*File{}
	moved := map[int]string{}

	for i := range numFiles {
		pr := t.GetFilePieces(files, i)
		path := files.FilePath(i)
		if files.FileAbsolutePath(i) {
			moved[i] = path
			path = t.ti.OrigFiles().FilePath(i)
		}

		t.files = append(t.files, &File{
			Index:      i,
			Name:       filepath.Base(path),
			Size:       files.FileSize(i),
			Offset:     files.FileOffset(i),
			Path:       path,
			PieceStart: pr.Begin,
			PieceEnd:   pr.End,
		})
	}

	t.muFiles.Lock()
	t.movedFiles = moved
	t.muFiles.Unlock()
}

// DiskPath returns where a file is: in the save path, or in the completed folder once it was moved
func (t *Torrent) DiskPath(f *File) string {
	savePath := t.GetStatus().SavePath

	t.muFiles.RLock()
	defer t.muFiles.RUnlock()
	if path := t.movedFiles[f.Index]; path != "" {
		return path
	}
	return filepath.Join(savePath, f.Path)
}

func (t *Torrent) isMoved(f *File) bool {
	t.muFiles.RLock()
	defer t.muFiles.RUnlock()

	return t.movedFiles[f.Index] != ""
}

func (t *Torrent) hasMovedFiles() bool {
	t.muFiles.RLock()
	defer t.muFiles.RUnlock()

	return len(t.movedFiles) > 0
}

// GetFileByPath ...
func (t *Torrent) GetFileByPath(q string) *File {
	for _, f := range t.files {
		if f.Path == q {
			return f
		}
	}

	return nil
}

// GetFileByIndex ...
func (t *Torrent) GetFileByIndex(q int) *File {
	for _, f := range t.files {
		if f.Index == q {
			return f
		}
	}

	return nil
}

func (t *Torrent) hasPiece(idx int) bool {
	t.UpdateStatus(piecesRefreshDuration)

	st := t.GetStatus()
	return st.State <= int(lt.TorrentStatusSeeding) && st.Pieces.GetBit(idx)
}

// hasFile reports whether all pieces of the file are downloaded
func (t *Torrent) hasFile(f *File) bool {
	if f == nil {
		return false
	}

	t.UpdateStatus(piecesRefreshDuration)

	st := t.GetStatus()
	if st.State > int(lt.TorrentStatusSeeding) {
		return false
	}
	for i := f.PieceStart; i <= f.PieceEnd; i++ {
		if !st.Pieces.GetBit(i) {
			return false
		}
	}
	return true
}

func (t *Torrent) onMetadataReceived() {
	if t.Service.Closer.IsSet() || t.Closer.IsSet() {
		return
	}

	defer t.gotMetainfo.Set()

	if !t.withHandle(func(th lt.TorrentHandle) {
		t.ti = th.TorrentFile()

		t.pieceLength = int64(t.ti.PieceLength())
		t.pieceCount = int(t.ti.NumPieces())
		t.totalSize = t.ti.TotalSize()

		t.MakeFiles()
	}) {
		return
	}
	// Name comes from status, refresh it to have the name from metadata
	t.UpdateStatus(0)

	// Reset fastResumeFile
	infoHash := t.InfoHash()
	t.fastResumeFile = filepath.Join(t.Service.config.TorrentsPath, fmt.Sprintf("%s.fastresume", infoHash))
	t.partsFile = filepath.Join(t.Service.config.DownloadPath, fmt.Sprintf(".%s.parts", infoHash))
	t.memoryStorageFile = filepath.Join(t.Service.config.TorrentsPath, fmt.Sprintf(".%s.memory", infoHash))
	t.fileStorageFile = filepath.Join(t.Service.config.TorrentsPath, fmt.Sprintf(".%s.file", infoHash))

	go func() {
		marker := t.fileStorageFile
		if t.IsMemoryStorage() {
			marker = t.memoryStorageFile
		}
		if !util.FileExists(marker) {
			os.WriteFile(marker, nil, 0644)
		}

		// After metadata is fetched for a torrent, we should
		// save it to torrent file for re-adding after program restart.
		t.UpdateTorrentMetadata()

		old := t.TorrentFile()
		p, err := t.SaveMetainfo(t.Service.config.TorrentsPath)
		if err == nil {
			// Removing .torrent file
			if i, err := os.Stat(old); err == nil && !i.IsDir() && old != p && strings.Contains(old, t.Service.config.TorrentsPath) {
				log.Infof("Deleting old torrent file at %s", old)
				os.Remove(old)
			}

			t.mu.Lock()
			t.torrentFile = p
			t.mu.Unlock()
		}

		if old != p { // else it is a saved one that is loaded at the start
			t.SaveMetainfo(config.Get().Info.TempPath)
		}
	}()
}

// HasMetadata ...
func (t *Torrent) HasMetadata() bool {
	return t.gotMetainfo.IsSet() || t.GetStatus().HasMetadata
}

// WaitForMetadata waits for getting torrent information or cancels if torrent is closed
func (t *Torrent) WaitForMetadata(host ui.Host, infoHash string) (err error) {
	return t.waitForMetadata(host, infoHash, nil, false)
}

// waitForMetadata returns ErrCancelled once cancel is closed or, when cancelable, the user cancels the dialog.
func (t *Torrent) waitForMetadata(host ui.Host, infoHash string, cancel <-chan struct{}, cancelable bool) (err error) {
	sc := t.Service.Closer.C()
	tc := t.Closer.C()
	mc := t.GotInfo()
	to := time.NewTicker(time.Duration(config.Get().MagnetResolveTimeout) * time.Second)
	defer to.Stop()

	log.Infof("Waiting for information fetched for torrent: %s", infoHash)
	dialog := host.Progress(ui.Progress{Title: "Elementum", Message: "LOCALIZE[30583]", Background: !cancelable})
	defer dialog.Close()

	stop := make(chan struct{})
	defer close(stop) // before the dialog closes
	canceled := make(chan struct{})
	go watchCanceled(dialog, stop, func() { close(canceled) })

	for {
		select {
		case <-to.C:
			err = fmt.Errorf("Expired timeout for resolving magnet link for %d seconds", config.Get().MagnetResolveTimeout)
			log.Error(err)
			return err

		case <-cancel:
			log.Infof("Cancelled waiting for torrent metadata: %s", infoHash)
			return ErrCancelled

		case <-canceled:
			log.Infof("User cancelled waiting for torrent metadata: %s", infoHash)
			return ErrCancelled

		case <-sc:
			log.Warningf("Cancelling waiting for torrent metadata due to service closing: %s", infoHash)
			return

		case <-tc:
			log.Warningf("Cancelling waiting for torrent metadata due to torrent closing: %s", infoHash)
			return

		case <-mc:
			log.Infof("Information fetched for torrent: %s", infoHash)
			return

		}
	}
}

// GetPaused ...
func (t *Torrent) GetPaused() bool {
	return t.GetStatus().Paused
}

// GetNextEpisodeFile ...
func (t *Torrent) GetNextEpisodeFile(season, episode int) *File {
	re := regexp.MustCompile(fmt.Sprintf(episodeMatchRegex, season, episode))
	episodeRE := regexp.MustCompile(fmt.Sprintf(singleEpisodeMatchRegex, episode))
	skip := regexp.MustCompile(skipFileRegex + "|" + audioFileRegex)
	// An SxxEyy name wins over a season folder, as in MatchEpisodeFilename; subtitles and audio tracks are no episode.
	for _, match := range []func(*File) bool{
		func(f *File) bool { return re.MatchString(f.Name) },
		func(f *File) bool { return matchSeasonFolderEpisode(f.Path, season, episodeRE) },
	} {
		for _, choice := range t.files {
			if !skip.MatchString(choice.Name) && match(choice) {
				return choice
			}
		}
	}

	return nil
}

// GetNextSingleEpisodeFile ...
func (t *Torrent) GetNextSingleEpisodeFile(episode int) *File {
	lastMatched, foundMatches := 0, 0

	re := regexp.MustCompile(fmt.Sprintf(singleEpisodeMatchRegex, episode))
	skip := regexp.MustCompile(skipFileRegex + "|" + audioFileRegex)
	for index, choice := range t.files {
		if !skip.MatchString(choice.Name) && re.MatchString(choice.Name) {
			lastMatched = index
			foundMatches++
		}
	}

	if foundMatches == 1 {
		return t.files[lastMatched]
	}

	return nil
}

// HasAvailableFiles ...
func (t *Torrent) HasAvailableFiles() bool {
	// Keeping it simple? If not all files are chosen - then true?
	return len(t.ChosenFiles()) < len(t.files)
}

// GetFilePieces ...
func (t *Torrent) GetFilePieces(files lt.FileStorage, idx int) PieceRange {
	return t.byteRegionPieces(files.FileOffset(idx), files.FileSize(idx))
}

func (t *Torrent) byteRegionPieces(off, size int64) (pr PieceRange) {
	if t.pieceLength <= 0 {
		return
	}

	pr.Begin = min(int(off/t.pieceLength), t.pieceCount)
	pr.End = min(int((off+size-1)/t.pieceLength), t.pieceCount-1)

	return
}

// GetFiles returns all files of a torrent
func (t *Torrent) GetFiles() []*File {
	return t.files
}

// GetCandidateFileForIndex returns CandidateFile for specific int index
func (t *Torrent) GetCandidateFileForIndex(idx int) *CandidateFile {
	if idx < 0 {
		return nil
	}

	if candidates, _, err := t.GetCandidateFiles(nil); err == nil {
		if len(candidates) <= idx {
			return nil
		}

		return candidates[idx]
	}

	return nil
}

// GetCandidateFiles returns all the files for selecting by user
func (t *Torrent) GetCandidateFiles(btp *Player) ([]*CandidateFile, int, error) {
	biggestFile := 0
	maxSize := int64(0)
	files := t.files
	isBluRay := false

	// Define the minimum file size limit.
	// Hierarchy: 1. Manual request override, 2. Smart show calculation, 3. Global config.
	minSize := config.Get().MinCandidateSize

	if btp != nil && btp.p.MinSize >= 0 {
		// Apply manual override from the request parameter (URL)
		minSize = btp.p.MinSize
		log.Infof("Overriding min_size to %d bytes via request parameter", minSize)
	} else if btp != nil && btp.p.ShowID != 0 {
		// Fallback to smart calculation for TV shows based on runtime
		if s := tmdb.GetShow(btp.p.ShowID, config.Get().Language); s != nil {
			runtime := 30
			if len(s.EpisodeRunTime) > 0 {
				for _, r := range s.EpisodeRunTime {
					if r < runtime {
						runtime = r
					}
				}
			}

			minSize = config.Get().MinCandidateShowSize * int64(runtime)
		}
	}

	var candidateFiles []int

	reRar := regexp.MustCompile(rarMatchRegex)
	reSkip := regexp.MustCompile(skipFileRegex)
	// Audio next to a video is a track of it. Without a video it is what the torrent is about, like an album
	reAudio := regexp.MustCompile(audioFileRegex)
	hasVideo := slices.ContainsFunc(files, isVideo)
	for i, f := range files {
		if hasVideo && reAudio.MatchString(f.Name) {
			continue
		}
		size := f.Size
		if size > maxSize {
			maxSize = size
			biggestFile = i
		}

		fileName := filepath.Base(f.Path)
		if reSkip.MatchString(fileName) {
			continue
		}
		if size > minSize {
			candidateFiles = append(candidateFiles, i)
		}
		if strings.Contains(f.Path, "BDMV/STREAM/") {
			isBluRay = true
			continue
		}

		if reRar.MatchString(fileName) && size > 10*1024*1024 {
			t.IsRarArchive.Store(true)
			if btp == nil {
				return nil, -1, errors.New("RAR archive detected and download was cancelled")
			}
			// API sessions can't play from an archive, so there is nothing to ask.
			yes := false
			if !btp.p.External {
				yes, _ = ui.For(btp.xbmcHost).Confirm(context.Background(), ui.Question{Title: "Elementum", Message: "LOCALIZE[30303]", Style: ui.ConfirmTimed})
			}
			if !yes {
				btp.notEnoughSpace = true
				return nil, -1, errors.New("RAR archive detected and download was cancelled")
			}
		}
	}

	if isBluRay {
		candidateFiles = []int{}
		dirs := map[string]int{}

		for i, f := range files {
			if idx := strings.Index(f.Path, "BDMV/STREAM/"); idx != -1 {
				dir := f.Path[0 : idx-1]
				if _, ok := dirs[dir]; !ok {
					dirs[dir] = i
				} else if files[dirs[dir]].Size < files[i].Size {
					dirs[dir] = i
				}
			}
		}

		choices := make([]*CandidateFile, 0, len(candidateFiles))
		for dir, index := range dirs {
			choices = append(choices, &CandidateFile{
				Index:       index,
				Filename:    dir,
				DisplayName: dir,
				Path:        dir,
			})
		}

		TrimChoices(choices)

		return choices, biggestFile, nil
	}

	if len(candidateFiles) > 1 {
		log.Infof("There are %d candidate files", len(candidateFiles))
		choices := make([]*CandidateFile, 0, len(candidateFiles))
		for _, index := range candidateFiles {
			fileName := filepath.Base(files[index].Path)
			choices = append(choices, &CandidateFile{
				Index:       index,
				Filename:    fileName,
				DisplayName: files[index].Path,
				Path:        files[index].Path,
				Size:        files[index].Size,
			})
		}

		TrimChoices(choices)

		return choices, biggestFile, nil
	}

	return nil, biggestFile, nil
}

// SelectDownloadFiles selects files for download, according to setting
func (t *Torrent) SelectDownloadFiles(btp *Player) {
	strategy := config.Get().DownloadFileStrategy

	if strategy == DownloadFilePlaying || t.IsMemoryStorage() {
		return
	}

	files := t.files
	choices, _, err := t.GetCandidateFiles(btp)
	if err != nil || choices == nil {
		return
	}

	var toDownload []*File

	if strategy == DownloadFileSeason {
		if btp == nil || btp.p.Season <= 0 {
			return
		}

		show := tmdb.GetShow(btp.p.ShowID, config.Get().Language)
		if show == nil {
			return
		}

		var tvdbShow *tvdb.Show
		// If show is Anime, we will need Tvdb Show entry for getting absolute numbers for episodes
		if show.IsAnime() {
			tvdbShow, _ = tvdb.GetShow(show.ExternalIDs.TVDB(), config.Get().Language)
		}

		for _, season := range show.Seasons {
			if season == nil || season.EpisodeCount == 0 || season.Season != btp.p.Season {
				continue
			}
			tmdbSeason := tmdb.GetSeason(btp.p.ShowID, season.Season, config.Get().Language, false)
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
					toDownload = append(toDownload, files[choices[index].Index])
				}
			}
		}
	} else if strategy == DownloadFileAll {
		toDownload = files
	}

	if len(toDownload) == 0 {
		return
	}

	// Check in advance, so playback is not broken by running out of space on extra files later
	var extraSize int64
	for _, f := range toDownload {
		if !f.Selected {
			extraSize += f.Size
		}
	}
	sizeLeft, availableSpace, err := t.Service.getSpaceStatus(t)
	if err != nil {
		log.Warningf("Not selecting more files for download: %s", err)
		return
	} else if availableSpace < sizeLeft+extraSize {
		log.Errorf("Not selecting more files for download, unsufficient free space on %s. Has %d, needs %d.", config.Get().DownloadPath, availableSpace, sizeLeft+extraSize)
		if btp != nil {
			ui.ToastOn(ui.For(btp.xbmcHost), "LOCALIZE[30207]")
		}
		return
	}

	t.DownloadFiles(toDownload)
	t.SaveDBFiles()
}

// ChooseFileFor finds the file of a movie or an episode, and never asks. It attaches no player: that would reset the state of
// one that plays the torrent now.
func (t *Torrent) ChooseFileFor(id int, item database.BTItem) (*File, error) {
	f, _, err := t.ChooseFile(&Player{s: t.Service, t: t, p: &PlayerParams{
		External: true, ContentType: item.Type, TMDBId: id, ShowID: item.ShowID, Season: item.Season, Episode: item.Episode,
		OriginalIndex: -1, FileIndex: -1, MinSize: -1,
	}}, ui.For(nil))
	return f, err
}

// ChooseFile opens file selector if not provided with Player, otherwise tries to detect what to open.
func (t *Torrent) ChooseFile(btp *Player, host ui.Host) (*File, int, error) {
	// Checking if we need to open specific file from torrent file.
	if btp != nil && btp.p.OriginalIndex >= 0 {
		for _, f := range t.files {
			if f.Index == btp.p.OriginalIndex {
				return f, 0, nil
			}
		}
	}

	files := t.files
	choices, biggestFile, err := t.GetCandidateFiles(btp)
	if err != nil {
		return nil, -1, err
	}

	// Automatic file selection via regex match
	if btp != nil && btp.p.FileMatch != "" && btp.p.FileIndex < 0 {
		re, err := regexp.Compile("(?i)" + btp.p.FileMatch)
		if err == nil {
			for i, choice := range choices {
				if re.MatchString(choice.Filename) || re.MatchString(choice.Path) {
					log.Infof("File found via regex match ('%s'): %s", btp.p.FileMatch, choice.Path)
					return files[choice.Index], i, nil
				}
			}
			log.Infof("No file matches the provided regex: %s", btp.p.FileMatch)
		} else {
			log.Errorf("Invalid regex provided in file_match: %s", err)
		}
	}

	if len(choices) > 1 {
		// Adding sizes to file names with optional position control
		if btp != nil {
			for _, c := range choices {
				sizeLabel := "[COLOR lightyellow][" + humanize.Bytes(uint64(files[c.Index].Size)) + "][/COLOR]"

				if btp.p.SizeAtStart {
					// Prepend size label to the display name for better visibility in long names
					c.DisplayName = sizeLabel + " " + c.DisplayName
				} else if btp.p.Episode == 0 {
					// Default legacy behavior: append size only for movies
					c.DisplayName += " " + sizeLabel
				}
			}
		}

		if btp != nil && btp.p.Season > 0 && btp.p.FileIndex < 0 {
			// In episode search we are using smart-match to store found episodes
			//   in the torrent history table
			go btp.smartMatch(choices)

			lastMatched, foundMatches := MatchEpisodeFilename(btp.p.Season, btp.p.Episode, false, btp.p.Season, nil, nil, nil, choices)

			if foundMatches == 1 {
				return files[choices[lastMatched].Index], lastMatched, nil
			}

			if s := tmdb.GetShow(btp.p.ShowID, config.Get().Language); s != nil && s.IsAnime() {
				season := tmdb.GetSeason(btp.p.ShowID, btp.p.Season, config.Get().Language, false)
				if season != nil && season.HasEpisode(btp.p.Episode) {
					an, _ := s.ShowInfo(season.GetEpisode(btp.p.Episode))
					if an != 0 {
						btp.p.AbsoluteNumber = an

						re := regexp.MustCompile(fmt.Sprintf(singleEpisodeMatchRegex, btp.p.AbsoluteNumber))
						for index, choice := range choices {
							if re.MatchString(choice.Filename) {
								lastMatched = index
								foundMatches++
							}
						}

						if foundMatches == 1 {
							if btp == nil {
								t.DownloadFile(files[choices[lastMatched].Index])
								t.SaveDBFiles()
							}
							return files[choices[lastMatched].Index], lastMatched, nil
						}
					}
				}
			}
		}

		// Returning exact file if it is requested
		if btp != nil && btp.p.FileIndex >= 0 && btp.p.FileIndex < len(choices) {
			return files[choices[btp.p.FileIndex].Index], btp.p.FileIndex, nil
		}

		// API sessions let their client pick from GetCandidateFiles
		if btp != nil && btp.p.External {
			return nil, -1, ErrChooseFile
		}

		// External callers may explicitly disable the manual file picker.
		// Automatic selection above still has priority and existing behavior
		// remains unchanged unless this option is requested.
		if btp != nil && btp.p.SkipFileDialog {
			ui.ToastOn(host, "No matching file was found in this torrent.")
			return nil, -1, fmt.Errorf("automatic file selection failed and file dialog is disabled")
		}

		searchTitle := ""
		if btp != nil {
			if btp.p.AbsoluteNumber > 0 {
				searchTitle += fmt.Sprintf("E%d", btp.p.AbsoluteNumber)
			}
			if btp.p.Episode > 0 {
				if searchTitle != "" {
					searchTitle += " | "
				}
				searchTitle += fmt.Sprintf("S%dE%d", btp.p.Season, btp.p.Episode)
			} else if btp.p.ContentType == movieType { // a search by text has an id that TMDB does not know
				if m := tmdb.GetMovie(btp.p.TMDBId, config.Get().Language); m != nil {
					searchTitle += m.GetTitle()
				}
			}
		}

		items := make([]string, 0, len(choices))
		for _, choice := range choices {
			items = append(items, choice.DisplayName)
		}

		idx, answered := host.Select(context.Background(), ui.Question{Title: "LOCALIZE[30560];;" + searchTitle, Options: items})
		choice := -1
		if answered && len(idx) > 0 {
			choice = idx[0]
		}
		log.Debugf("Choice selected: %d", choice)
		if choice >= 0 {
			if btp == nil {
				t.DownloadFile(files[choices[choice].Index])
				t.SaveDBFiles()
			}

			return files[choices[choice].Index], choice, nil
		}
		return nil, -1, fmt.Errorf("User cancelled")
	} else if len(choices) == 1 {
		if btp == nil {
			t.DownloadFile(files[choices[0].Index])
			t.SaveDBFiles()
		}

		return files[choices[0].Index], 0, nil
	}

	// If there no proper candidates - just open the biggest file
	if btp == nil {
		t.DownloadFile(files[biggestFile])
		t.SaveDBFiles()
	}

	if len(files) == 0 {
		return nil, -1, fmt.Errorf("files list is empty")
	}

	return files[biggestFile], -1, nil
}

// playTitle is a readable name for the play URL, remembered together with the DBItem it was built from
type playTitle struct {
	item  *database.BTItem
	title string
}

// getPlayTitle returns movie/episode name for the play URL, fetching TMDB only once per DBItem,
// so listing many torrents does not reload (or refetch, once cache expired) whole movies/shows.
func (t *Torrent) getPlayTitle() string {
	item := t.DBItem
	if pt := t.playTitle.Load(); pt != nil && pt.item == item {
		return pt.title
	}

	title := ""
	if item.Type == movieType {
		if movie := tmdb.GetMovie(item.ID, config.Get().Language); movie != nil {
			title = fmt.Sprintf("%s (%d)", movie.OriginalTitle, movie.Year())
		}
	} else if show := tmdb.GetShow(item.ShowID, config.Get().Language); show != nil {
		title = fmt.Sprintf("%s S%02dE%02d", show.OriginalName, item.Season, item.Episode)
	}

	// Failed lookups are not remembered, so they are retried next time
	if title != "" {
		t.playTitle.Store(&playTitle{item: item, title: title})
	}
	return title
}

// GetPlayURL returns url ready for Kodi
func (t *Torrent) GetPlayURL(fileIndex string) string {
	var (
		tmdbID      string
		show        string
		season      string
		episode     string
		query       string
		contentType string
	)

	toBeAdded := ""
	if t.DBItem != nil && t.DBItem.Type != "" {
		contentType = t.DBItem.Type
		if contentType == movieType {
			tmdbID = strconv.Itoa(t.DBItem.ID)
			toBeAdded = t.getPlayTitle()
		} else if contentType == showType || contentType == episodeType {
			show = strconv.Itoa(t.DBItem.ShowID)
			season = strconv.Itoa(t.DBItem.Season)
			episode = strconv.Itoa(t.DBItem.Episode)
			toBeAdded = t.getPlayTitle()
		} else if contentType == searchType {
			tmdbID = strconv.Itoa(t.DBItem.ID)
			query = t.DBItem.Query
			toBeAdded = t.DBItem.Query
		}
	}

	return util.URLQuery(fmt.Sprintf(config.URLForXBMC("/play")+"/%s", url.PathEscape(toBeAdded)),
		"resume", t.InfoHash(),
		"type", contentType,
		"index", fileIndex,
		"tmdb", tmdbID,
		"show", show,
		"season", season,
		"episode", episode,
		"query", query)
}

// TorrentInfo writes torrent status to io.Writer
func (t *Torrent) TorrentInfo(xbmcHost *xbmc.XBMCHost, w io.Writer, showTrackers, showPieces bool) {
	if t.Closer.IsSet() {
		return
	}

	defer perf.ScopeTimer()()

	t.UpdateStatus(0)
	st := t.GetStatus()

	// Torrent info is empty until metadata is received
	var numPieces, pieceLength int
	var totalSize int64
	if t.gotMetainfo.IsSet() {
		numPieces, pieceLength, totalSize = t.pieceCount, int(t.pieceLength), t.totalSize
	}

	fmt.Fprintf(w, "    Name:               %s \n", st.Name)
	fmt.Fprintf(w, "    Title:              %s \n", t.Title())
	fmt.Fprintf(w, "    Infohash:           %s \n", st.InfoHash)
	fmt.Fprintf(w, "    Status:             %s \n", ui.Translate(ui.LanguageOf(xbmcHost), StatusStrings[st.State]))
	fmt.Fprintf(w, "    Piece size:         %d \n", numPieces)
	fmt.Fprintf(w, "    Piece length:       %s \n", humanize.Bytes(uint64(pieceLength)))
	fmt.Fprint(w, "\n")
	fmt.Fprint(w, "    Speed:\n")
	fmt.Fprintf(w, "        Download:   %s/s \n", humanize.Bytes(uint64(st.DownloadRate)))
	fmt.Fprintf(w, "        Upload:     %s/s \n", humanize.Bytes(uint64(st.UploadRate)))
	fmt.Fprint(w, "\n")
	fmt.Fprint(w, "    Size:\n")
	fmt.Fprintf(w, "        Total:                  %v \n", humanize.Bytes(uint64(totalSize)))
	fmt.Fprintf(w, "        Done:                   %v (%.2f%%) \n", humanize.Bytes(uint64(st.TotalDone)), 100*(float64(st.TotalDone)/float64(totalSize)))
	fmt.Fprintf(w, "        Selected:               %v (%.2f%%) \n", humanize.Bytes(uint64(t.GetSelectedSize())), 100*(float64(st.TotalDone)/float64(t.GetSelectedSize())))
	fmt.Fprintf(w, "        Wanted:                 %v \n", humanize.Bytes(uint64(st.TotalWanted)))
	fmt.Fprintf(w, "        Wanted done:            %v (%.2f%%) \n", humanize.Bytes(uint64(st.TotalWantedDone)), 100*(float64(st.TotalWantedDone)/float64(st.TotalWanted)))
	fmt.Fprint(w, "\n")
	fmt.Fprint(w, "    Connections:\n")
	fmt.Fprintf(w, "        Connections:            %d \n", st.NumConnections)
	fmt.Fprintf(w, "        Connected seeds:        %d \n", st.NumSeeds)
	fmt.Fprintf(w, "        Connected peers:        %d \n", st.NumPeers)
	fmt.Fprintf(w, "        NumComplete:            %d \n", st.NumComplete)
	fmt.Fprintf(w, "        NumIncomplete:          %d \n", st.NumIncomplete)
	fmt.Fprintf(w, "        ListSeeds:              %d \n", st.ListSeeds)
	fmt.Fprintf(w, "        ListPeers:              %d \n", st.ListPeers)

	fmt.Fprint(w, "    Flags:\n")
	fmt.Fprintf(w, "        paused: %v \n", st.Paused)
	fmt.Fprintf(w, "        auto_managed: %v \n", st.AutoManaged)
	fmt.Fprintf(w, "        sequential_download: %v \n", st.SequentialDownload)
	fmt.Fprintf(w, "        need_save_resume: %v \n", st.NeedSaveResume)
	fmt.Fprintf(w, "        is_seeding: %v \n", st.IsSeeding)
	fmt.Fprintf(w, "        is_finished: %v \n", st.IsFinished)
	fmt.Fprintf(w, "        has_metadata: %v \n", st.HasMetadata)
	fmt.Fprintf(w, "        has_incoming: %v \n", st.HasIncoming)
	fmt.Fprintf(w, "        moving_storage: %v \n", st.MovingStorage)
	fmt.Fprintf(w, "        announcing_to_trackers: %v \n", st.AnnouncingToTrackers)
	fmt.Fprintf(w, "        announcing_to_lsd: %v \n", st.AnnouncingToLsd)
	fmt.Fprintf(w, "        announcing_to_dht: %v \n", st.AnnouncingToDht)
	fmt.Fprint(w, "\n")

	fmt.Fprint(w, "    Files (Priority):\n")
	t.withHandle(func(th lt.TorrentHandle) {
		filePriorities := th.GetFilePriorities()
		defer lt.DeleteStdVectorDownloadPriority(filePriorities)

		// Sorts a copy: t.files is read by others at the same time, and candidates are chosen by its order
		files := slices.Clone(t.files)
		slices.SortFunc(files, func(a, b *File) int { return cmp.Compare(a.Path, b.Path) })
		for _, f := range files {
			if pr := filePriorities.Get(f.Index); pr > 0 {
				fmt.Fprintf(w, "        %s (%s): %d \n", f.Path, humanize.Bytes(uint64(f.Size)), pr)
			} else {
				fmt.Fprintf(w, "        %s (%s): - \n", f.Path, humanize.Bytes(uint64(f.Size)))
			}
		}
	})

	fmt.Fprint(w, "\n")

	if showTrackers {
		fmt.Fprint(w, "    Libtorrent Trackers:\n")

		// Lines start with tracker url, so sorting lines sorts trackers by name
		lines := []string{}
		t.withHandle(func(th lt.TorrentHandle) {
			trackers := th.Trackers()
			defer lt.DeleteStdVectorAnnounceEntry(trackers)
			trackersSize := trackers.Size()
			for i := 0; i < int(trackersSize); i++ {
				tracker := trackers.Get(i)
				// The state is per endpoint (listen interface): show the best of them
				seeds, peers, updating, working, message := -1, -1, false, false, ""
				endpoints := tracker.GetEndpoints()
				for j := 0; j < int(endpoints.Size()); j++ {
					endpoint := endpoints.Get(j)
					seeds = max(seeds, endpoint.GetScrapeComplete())
					peers = max(peers, endpoint.GetScrapeIncomplete())
					updating = updating || endpoint.GetUpdating()
					working = working || endpoint.IsWorking()
					if message == "" {
						message = endpoint.GetMessage()
					}
				}
				lines = append(lines, fmt.Sprintf("        %-60s: %-3s seeds, %-3s peers, updating: %-5v, is_working: %-5v, message: %s\n",
					tracker.GetUrl(), peerNumToString(seeds), peerNumToString(peers), updating, working, message))
			}
		})
		slices.Sort(lines)
		fmt.Fprint(w, strings.Join(lines, ""))

		fmt.Fprint(w, "\n")
		fmt.Fprint(w, "    Invernal Trackers:\n")

		lines = lines[:0]
		t.trackers.Range(func(t, p any) bool {
			lines = append(lines, fmt.Sprintf("        %-60s: %-3d peers\n", t, p))
			return true
		})
		slices.Sort(lines)
		fmt.Fprint(w, strings.Join(lines, ""))
		fmt.Fprint(w, "\n")
	}

	if t.Closer.IsSet() {
		return
	}

	if showPieces {
		var priorities []int
		t.withHandle(func(th lt.TorrentHandle) {
			piecesPriorities := th.GetPiecePriorities()
			defer lt.DeleteStdVectorDownloadPriority(piecesPriorities)

			for i := 0; i < int(piecesPriorities.Size()); i++ {
				priorities = append(priorities, piecesPriorities.Get(i))
			}
		})

		piecesStatus := bytebufferpool.Get()
		piecesStatus.Reset()
		piecesStatus.WriteString("        ")
		for i := 0; i < t.pieceCount; i++ {
			if st.Pieces.GetBit(i) {
				piecesStatus.WriteString("+")
			} else if i >= len(priorities) || priorities[i] == 0 {
				piecesStatus.WriteString("-")
			} else {
				piecesStatus.WriteString(strconv.Itoa(priorities[i]))
			}

			if i > 0 && (i+1)%100 == 0 {
				piecesStatus.WriteString("\n        ")
			}
		}
		fmt.Fprint(w, "    Pieces:\n")
		fmt.Fprint(w, piecesStatus.String())
		bytebufferpool.Put(piecesStatus)
		fmt.Fprint(w, "\n")
	}
}

// IsMemoryStorage is a shortcut for checking whether we run memory storage
func (t *Torrent) IsMemoryStorage() bool {
	return t.DownloadStorage == config.StorageMemory
}

// AlertFinished sends notification to user that this torrent is successfully downloaded
func (t *Torrent) AlertFinished() {
	if t.IsMemoryStorage() || t.GetProgress() < 100 || !t.IsNeedFinishNotification.CompareAndSwap(true, false) {
		return
	}

	ui.Toast("LOCALIZE[30618];;" + t.Name())
}

// UpdateTorrentMetadata updates metadata for specific TMDB id
func (t *Torrent) UpdateTorrentMetadata() error {
	defer perf.ScopeTimer()()

	old, saved, err := t.savedTorrent()
	if err != nil {
		return err
	}
	if out := t.UpdateMetadataTitle(old.Title, t.GetMetadata()); len(out) > 0 && !sameTorrentFile(saved, out) {
		database.GetStorm().UpdateTorrentMetadata(t.InfoHash(), out)
	}
	return nil
}

// sameTorrentFile compares two torrent files without their dates: libtorrent sets the current one if there is none.
func sameTorrentFile(a, b []byte) bool {
	var files [2]map[string]bencode.RawMessage
	for i, in := range [][]byte{a, b} {
		if err := bencode.DecodeBytes(in, &files[i]); err != nil {
			return false
		}
		delete(files[i], "creation date")
	}
	return maps.EqualFunc(files[0], files[1], func(x, y bencode.RawMessage) bool { return bytes.Equal(x, y) })
}

// UpdateMetadataTitle ...
func (t *Torrent) UpdateMetadataTitle(title string, in []byte) []byte {
	defer perf.ScopeTimer()()

	if title == "" {
		return in
	}
	out, err := editTorrent(in, map[string]any{"title": title})
	if err != nil {
		return in
	}

	return out
}

// UpdateDatabaseMetadata in decoding torrent bencoded,
// adding proper Title and then returning encoded bencoded.
func (t *Torrent) UpdateDatabaseMetadata(in []byte) ([]byte, error) {
	defer perf.ScopeTimer()()

	log.Debugf("Updating torrent metadata in the database for InfoHash=%s", t.InfoHash())

	oldTorrent, _, err := t.savedTorrent()
	if err != nil {
		return in, err
	}

	out := t.UpdateMetadataTitle(oldTorrent.Title, in)
	return out, nil
}

// savedTorrent reads the torrent from the database, and gives its file too
func (t *Torrent) savedTorrent() (*TorrentFile, []byte, error) {
	defer perf.ScopeTimer()()

	var tm database.TorrentAssignMetadata
	if err := database.GetStormDB().One("InfoHash", t.InfoHash(), &tm); err != nil {
		return nil, nil, err
	}

	oldTorrent := TorrentFromMetadata(tm.Metadata)
	if oldTorrent == nil {
		return nil, nil, errors.New("no torrent in the database")
	}

	return oldTorrent, tm.Metadata, nil
}

// ResetBuffering resets all fields related to buffering
func (t *Torrent) ResetBuffering() {
	t.muBuffer.Lock()
	defer t.muBuffer.Unlock()

	t.bufferTicker.Stop()
	t.IsBuffering.Store(false)
	t.IsBufferingFinished.Clear()
	t.BufferLength = 0
	t.BufferProgress = 0
	t.BufferProgressPrevious = 0
	t.bufferStalled = 0
	t.BufferPiecesLength = 0

	t.BufferPiecesProgress = map[int]float64{}
	t.BufferProgress = -1
}

func peerNumToString(num int) string {
	if num <= 0 {
		return "-"
	}

	return strconv.Itoa(num)
}
