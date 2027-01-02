package bittorrent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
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

	pieceLength int

	removed event.Event

	id          int64
	readahead   atomic.Int64
	storageType int

	isActive atomic.Bool
	isHead   bool

	written int // the number after the last piece that isReady found on the disk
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

// videoTypes are set explicitly: Go's MIME table lacks most video types and sniffing calls Matroska "video/webm".
var videoTypes = map[string]string{
	".mkv": "video/x-matroska", ".mp4": "video/mp4", ".m4v": "video/x-m4v", ".avi": "video/x-msvideo",
	".webm": "video/webm", ".ts": "video/mp2t", ".m2ts": "video/mp2t", ".mov": "video/quicktime",
	".wmv": "video/x-ms-wmv", ".mpg": "video/mpeg", ".mpeg": "video/mpeg", ".flv": "video/x-flv",
}

func isVideo(f *File) bool { return videoTypes[strings.ToLower(filepath.Ext(f.Name))] != "" }

// FileServer serves files to a player. It names the type of a file by its extension: http.FileServer reads the start of the
// file for a type it does not know, so each seek and HEAD request waited until memory storage had the first piece again.
func FileServer(fs http.FileSystem) http.Handler {
	files := http.FileServer(fs)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ext := strings.ToLower(path.Ext(r.URL.Path))
		if ct := videoTypes[ext]; ct != "" {
			w.Header().Set("Content-Type", ct)
		} else if !util.IsSubtitlesExt(ext) && mime.TypeByExtension(ext) == "" {
			w.Header().Set("Content-Type", "application/octet-stream")
		}
		w.Header().Set("Connection", "close")
		files.ServeHTTP(w, r)
	})
}

// Open ...
func (tfs *TorrentFS) Open(uname string) (http.File, error) {
	// URL always comes with "/" as the separator, but while we compare it to file storage path,
	// we should use OS specific separator in the path. URL comes already decoded.
	name := util.ReconstructFileURL(uname)

	log.Infof("Opening %s", name)

	t, f, path := tfs.s.FindFile(name[1:])
	if t == nil {
		return nil, fmt.Errorf("Could not open file: %s: %w", name, os.ErrNotExist)
	}
	log.Noticef("%s belongs to torrent %s", name, t.Name())
	if t.IsMemoryStorage() {
		return NewTorrentFSEntry(nil, tfs, t, f, name)
	}

	// What an archive had is not checked by libtorrent: a folder would be listed, and a link can lead anywhere
	if f == nil {
		if st, err := os.Lstat(path); err != nil || !st.Mode().IsRegular() {
			return nil, fmt.Errorf("Not a file: %s: %w", name, os.ErrNotExist)
		}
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

		pieceLength: int(t.pieceLength),
		storageType: t.DownloadStorage,
		id:          lastReaderID.Add(1),

		isHead: tfs.isHead,
	}
	tf.isActive.Store(true)

	t.muReaders.Lock()
	t.readers[tf.id] = tf
	t.muReaders.Unlock()

	// From now on the reader tells what is needed of a file that was buffered in advance. Else memory storage would
	// download its first and last pieces again and again while it plays.
	if !t.IsBuffering.Load() {
		t.muDemandPieces.Lock()
		t.demandPieces.RemoveRange(uint64(f.PieceStart), uint64(f.PieceEnd)+1)
		t.muDemandPieces.Unlock()
	}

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
			// Files of one TorrentFS are read together: the film and its audio track
			if r.id == tf.id || r.tfs == tf.tfs {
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

// isReady reports whether the piece can be read. libtorrent has a piece as soon as its hash is right, while the last blocks
// are still on their way to the disk: a slow one has zeros in their place until then.
func (tf *TorrentFSEntry) isReady(piece int) bool {
	if !tf.t.hasPiece(piece) {
		return false
	}
	if tf.storageType != config.StorageMemory && tf.written != piece+1 {
		isWritten := false
		tf.t.withHandle(func(th lt.TorrentHandle) { isWritten = th.HavePiece(piece) })
		if !isWritten {
			return false
		}
		tf.written = piece + 1
	}
	return true
}

func (tf *TorrentFSEntry) waitForPiece(piece int) error {
	if tf.isReady(piece) {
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

	for !tf.isReady(piece) {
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

// ReaderPiecesRange returns the first and the last piece of the readahead. At the end of the file the last one can be before
// the first one, as nothing more is needed.
func (tf *TorrentFSEntry) ReaderPiecesRange() PieceRange {
	pos, _ := tf.Pos()
	return tf.t.byteRegionPieces(tf.f.Offset+pos, tf.Readahead())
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
