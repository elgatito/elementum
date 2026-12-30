package bittorrent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	lt "github.com/ElementumOrg/libtorrent-go"
	"github.com/anacrolix/missinggo/perf"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/util"
	"github.com/elgatito/elementum/util/event"
)

const (
	piecesRefreshDuration = 350 * time.Millisecond
	// The same while a player waits for a piece: it gets the data that much sooner
	pieceWaitInterval = 100 * time.Millisecond
)

// TorrentFS ...
type TorrentFS struct {
	s      *Service
	isHead bool
	// ctx is done when the client of the request closes the connection
	ctx context.Context
}

// TorrentFSEntry ...
type TorrentFSEntry struct {
	http.File
	tfs *TorrentFS
	t   *Torrent
	f   *File

	totalLength int64
	pieceLength int
	numPieces   int

	removed event.Event

	id          int64
	readahead   atomic.Int64
	storageType int

	isActive atomic.Bool
	isHead   bool
}

// PieceRange ...
type PieceRange struct {
	Begin, End int
}

// NewTorrentFS ...
func NewTorrentFS(service *Service, r *http.Request) *TorrentFS {
	return &TorrentFS{
		s:      service,
		isHead: r.Method == "HEAD",
		ctx:    r.Context(),
	}
}

// Open ...
func (tfs *TorrentFS) Open(uname string) (http.File, error) {
	// URL always comes with "/" as the separator, but while we compare it to file storage path,
	// we should use OS specific separator in the path. URL comes already decoded.
	name := util.ReconstructFileURL(uname)

	log.Infof("Opening %s", name)

	t, f, path := tfs.s.FindFile(name[1:])
	if t == nil {
		return nil, fmt.Errorf("Could not open file: %s", name)
	}
	log.Noticef("%s belongs to torrent %s", name, t.Name())
	if t.IsMemoryStorage() {
		return NewTorrentFSEntry(nil, tfs, t, f, name)
	}

	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}

	// make sure we don't open a file that's locked, as it can happen
	// on BSD systems (darwin included)
	if err := unlockFile(file); err != nil {
		log.Errorf("Unable to unlock file because: %s", err)
	}
	if f == nil {
		return file, nil
	}
	return NewTorrentFSEntry(file, tfs, t, f, name)
}

// FindFile returns the torrent that a path of a /files URL belongs to, and where the file is on the disk.
// f is nil for a video unpacked from an archive: it is next to the archive, but is no file of the torrent.
func (s *Service) FindFile(name string) (t *Torrent, f *File, path string) {
	for _, t := range s.q.All() {
		for _, f := range t.files {
			if name == f.Path {
				return t, f, t.DiskPath(f)
			}
			if completedVolumeRe.MatchString(f.Name) && filepath.Dir(name) == filepath.Join(filepath.Dir(f.Path), extractedDir) {
				return t, nil, filepath.Join(filepath.Dir(t.DiskPath(f)), extractedDir, filepath.Base(name))
			}
		}
	}
	return nil, nil, ""
}

// lastReaderID makes IDs of readers: the clock gives the same one twice where it is coarse, like on Windows
var lastReaderID atomic.Int64

// NewTorrentFSEntry ...
func NewTorrentFSEntry(file http.File, tfs *TorrentFS, t *Torrent, f *File, name string) (*TorrentFSEntry, error) {
	if file == nil {
		t.withHandle(func(th lt.TorrentHandle) {
			file = NewMemoryFile(t, tfs, th.GetMemoryStorage(), f, name)
		})
		if file == nil {
			return nil, fmt.Errorf("Torrent is closed: %s", name)
		}
	}

	tf := &TorrentFSEntry{
		File: file,
		tfs:  tfs,
		t:    t,
		f:    f,

		totalLength: t.totalSize,
		pieceLength: int(t.pieceLength),
		numPieces:   t.pieceCount,
		storageType: t.DownloadStorage,
		id:          lastReaderID.Add(1),

		isHead: tfs.isHead,
	}
	tf.isActive.Store(true)

	t.muReaders.Lock()
	t.readers[tf.id] = tf
	t.muReaders.Unlock()

	t.ResetReaders()

	return tf, nil
}

// Close ...
func (tf *TorrentFSEntry) Close() error {
	defer perf.ScopeTimer()()

	log.Info("Closing file...")
	tf.removed.Set()

	if tf.tfs.s != nil && !tf.t.Closer.IsSet() && !tf.tfs.s.Closer.IsSet() {
		tf.t.muReaders.Lock()
		delete(tf.t.readers, tf.id)
		tf.t.muReaders.Unlock()

		defer tf.t.ResetReaders()
	}
	return tf.File.Close()
}

// Read ...
func (tf *TorrentFSEntry) Read(data []byte) (n int, err error) {
	defer perf.ScopeTimer()()
	tf.SetActive(true)

	currentOffset, err := tf.File.Seek(0, io.SeekCurrent)
	if err != nil {
		log.Infof("Seek failed with error: %s", err)
		return 0, err
	}

	// The next piece belongs to another file, which may never be downloaded
	if currentOffset >= tf.f.Size {
		return 0, io.EOF
	}
	left := int(min(int64(len(data)), tf.f.Size-currentOffset))
	pos := 0
	piece, pieceOffset := tf.pieceFromOffset(currentOffset)

	for left > 0 && err == nil {
		size := left

		if err = tf.waitForPiece(piece); err != nil {
			log.Infof("Wait failed for piece %d: %s", piece, err)
			continue
		}

		if pieceOffset+size > tf.pieceLength {
			size = tf.pieceLength - pieceOffset
		}

		b := data[pos : pos+size]
		n1 := 0

		if tf.storageType == config.StorageMemory {
			n1, err = tf.File.(*MemoryFile).ReadPiece(b, piece, pieceOffset)
		} else {
			n1, err = tf.File.Read(b)
		}

		if err != nil {
			if err == io.ErrShortBuffer {
				log.Debugf("Retrying to fetch piece: %d", piece)
				time.Sleep(500 * time.Millisecond)
				err = tf.tfs.ctx.Err() // ends the retries when the client has gone
				continue
			}
			log.Infof("Read failed for piece %d: %s", piece, err)
			return
		} else if n1 > 0 {
			n += n1
			left -= n1
			pos += n1

			currentOffset += int64(n1)
			piece, pieceOffset = tf.pieceFromOffset(currentOffset)
			// if n1 < len(data) {
			// 	log.Debugf("Move slice: n1=%d, req=%d, current=%d, piece=%d, offset=%d", n1, len(b), currentOffset, piece, pieceOffset)
			// }
		} else {
			return
		}
	}

	return
}

// Seek ...
func (tf *TorrentFSEntry) Seek(offset int64, whence int) (int64, error) {
	defer perf.ScopeTimer()()
	tf.SetActive(true)

	seekingOffset := offset

	switch whence {
	case io.SeekStart:
		toUpdate := false
		tf.t.muReaders.Lock()
		for _, r := range tf.t.readers {
			if r.id == tf.id {
				continue
			}

			toUpdate = r.SetActive(false) || toUpdate
		}
		tf.t.muReaders.Unlock()

		if toUpdate {
			tf.t.ResetReaders()
		}
	case io.SeekCurrent:
		currentOffset, err := tf.File.Seek(0, io.SeekCurrent)
		if err != nil {
			return currentOffset, err
		}
		seekingOffset += currentOffset
	case io.SeekEnd:
		seekingOffset = tf.f.Size - offset
	}

	log.Infof("Seeking at %d... with %d", seekingOffset, whence)
	ret, err := tf.File.Seek(offset, whence)

	// Reader ranges come from the readers' positions, so pieces are prioritized once this one has moved
	if whence == io.SeekStart && err == nil {
		tf.t.PrioritizePieces()
	}

	return ret, err
}

func (tf *TorrentFSEntry) waitForPiece(piece int) error {
	if tf.t.hasPiece(piece) {
		return nil
	}

	defer perf.ScopeTimer()()
	log.Warningf("Waiting for piece %d", piece)
	now := time.Now()
	defer func() {
		log.Warningf("Waiting for piece %d finished in %s", piece, time.Since(now))
		tf.t.muAwaitingPieces.Lock()
		tf.t.awaitingPieces.Remove(uint32(piece))
		tf.t.muAwaitingPieces.Unlock()
	}()

	tf.t.PrioritizePiece(piece, 0)

	pieceRefreshTicker := time.NewTicker(pieceWaitInterval)
	defer pieceRefreshTicker.Stop()

	removed := tf.removed.C()

	for !tf.t.hasPiece(piece) {
		select {
		case <-removed:
			log.Warningf("Unable to wait for piece %d as file was closed", piece)
			return errors.New("File was closed")
		case <-tf.t.Closer.C():
			log.Warningf("Unable to wait for piece %d as torrent was removed", piece)
			return errors.New("Torrent was removed")
		case <-tf.tfs.ctx.Done():
			log.Warningf("Unable to wait for piece %d as the client closed the connection", piece)
			return tf.tfs.ctx.Err()
		case <-pieceRefreshTicker.C:
			tf.t.UpdateStatus(pieceWaitInterval / 2)
			tf.t.PrioritizePiece(piece, time.Since(now))
		}
	}

	return nil
}

func (tf *TorrentFSEntry) pieceFromOffset(offset int64) (int, int) {
	if tf.pieceLength == 0 {
		return 0, 0
	}

	piece := (tf.f.Offset + offset) / int64(tf.pieceLength)
	pieceOffset := (tf.f.Offset + offset) % int64(tf.pieceLength)

	if int(piece) > tf.t.pieceCount {
		piece = int64(tf.t.pieceCount)
	}

	return int(piece), int(pieceOffset)
}

// ReaderPiecesRange ...
func (tf *TorrentFSEntry) ReaderPiecesRange() (ret PieceRange) {
	pos, _ := tf.Pos()
	ra := tf.Readahead()

	return tf.byteRegionPieces(tf.torrentOffset(pos), ra)
}

// Readahead returns current reader readahead
func (tf *TorrentFSEntry) Readahead() int64 {
	ra := max(tf.readahead.Load(),
		// Needs to be at least 1, because [x, x) means we don't want
		// anything.
		1)
	pos, _ := tf.Pos()
	if tf.f.Size > 0 && ra > tf.f.Size-pos {
		ra = tf.f.Size - pos
	}
	return ra
}

// Pos returns current file position
func (tf *TorrentFSEntry) Pos() (int64, error) {
	return tf.File.Seek(0, io.SeekCurrent)
}

func (tf *TorrentFSEntry) torrentOffset(readerPos int64) int64 {
	return tf.f.Offset + readerPos
}

// Returns the range of pieces [begin, end) that contains the extent of bytes.
func (tf *TorrentFSEntry) byteRegionPieces(off, size int64) (pr PieceRange) {
	if off >= tf.totalLength {
		return
	}
	if off < 0 {
		size += off
		off = 0
	}
	if size <= 0 {
		return
	}

	pl := int64(tf.pieceLength)
	pr.Begin = max(0, int(off/pl))
	pr.End = min(tf.numPieces-1, int((off+size-1)/pl))

	return
}

// IsHead ...
func (tf *TorrentFSEntry) IsHead() bool {
	return tf.isHead
}

// IsActive ...
func (tf *TorrentFSEntry) IsActive() bool {
	return tf.isActive.Load()
}

// SetActive reports whether this changed it
func (tf *TorrentFSEntry) SetActive(is bool) bool {
	return tf.isActive.Swap(is) != is
}
