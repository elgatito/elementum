package bittorrent

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	lt "github.com/ElementumOrg/libtorrent-go"
	"github.com/dustin/go-humanize"
	"github.com/zeebo/bencode"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/database"
	"github.com/elgatito/elementum/diskusage"
	"github.com/elgatito/elementum/library"
	"github.com/elgatito/elementum/tmdb"
	"github.com/elgatito/elementum/util"
)

var (
	completedVideoRe   = regexp.MustCompile(`(?i)\.(mkv|mp4|avi|mov|m4v|wmv|ts|m2ts)$`)
	completedSampleRe  = regexp.MustCompile(`(?i)\bsample\b`)
	completedEpisodeRe = regexp.MustCompile(`(?i)S(\d{1,2})[ ._-]?E(\d{1,3})|\b(\d{1,2})x(\d{2,3})\b`)
	completedVolumeRe  = regexp.MustCompile(`(?i)\.(rar|r\d{2})$`)
)

// EpisodeFromFileName parses a file name like "Show.Name.S01E02.mkv" or "Show Name 1x02.mkv"
// into show name, before the episode marker, and season/episode numbers.
func EpisodeFromFileName(fileName string) (show string, season, episode int, ok bool) {
	m := completedEpisodeRe.FindStringSubmatch(fileName)
	if m == nil {
		return "", 0, 0, false
	}
	season, _ = strconv.Atoi(m[1] + m[3])
	episode, _ = strconv.Atoi(m[2] + m[4])
	show = strings.Trim(strings.NewReplacer(".", " ", "_", " ").Replace(fileName[:strings.Index(fileName, m[0])]), " -[(")
	return show, season, episode, true
}

// completedFileNames maps torrent file paths to Kodi-style names, like library .strm files use:
// "Title (Year).ext" for a movie, "Show (Year) S01E02.ext" for episodes.
// Files named after a renamed video (subtitles, nfo) follow it, ambiguous files keep their names.
func completedFileNames(files []string, name string, isMovie bool, season, episode int) map[string]string {
	videos := []string{}
	for _, f := range files {
		if completedVideoRe.MatchString(f) && !completedSampleRe.MatchString(filepath.Base(f)) {
			videos = append(videos, f)
		}
	}

	stems := map[string]string{}
	used := map[string]int{}
	for _, v := range videos {
		stem := ""
		if isMovie {
			if len(videos) == 1 {
				stem = name
			}
		} else if _, s, e, ok := EpisodeFromFileName(filepath.Base(v)); ok {
			stem = fmt.Sprintf("%s S%02dE%02d", name, s, e)
		} else if len(videos) == 1 && episode > 0 {
			stem = fmt.Sprintf("%s S%02dE%02d", name, season, episode)
		}
		if stem != "" {
			stems[v] = stem
			used[stem]++
		}
	}

	names := map[string]string{}
	oldStems := map[string]string{}
	for v, stem := range stems {
		// Same episode in several files (e.g. different qualities) would overwrite each other
		if used[stem] > 1 {
			continue
		}
		names[v] = stem + filepath.Ext(v)
		oldStems[strings.TrimSuffix(filepath.Base(v), filepath.Ext(v))] = stem
	}

	for _, f := range files {
		if _, ok := names[f]; ok {
			continue
		}
		base := filepath.Base(f)
		for old, stem := range oldStems {
			if strings.HasPrefix(base, old+".") {
				names[f] = stem + base[len(old):]
				break
			}
		}
	}

	return names
}

// errMoveLater means that a torrent can't be moved right now, and that this is no failure
var errMoveLater = errors.New("Torrent can't be moved yet")

// fileMove is a file on its way to the completed folder.
type fileMove struct {
	index    int    // in the torrent, -1 for a video unpacked from its archive
	name     string // path in the torrent, which the new name is made from
	src, dst string
}

// part is where the file is copied to first, so dst never holds a part of it
func (m *fileMove) part() string { return m.dst + ".part" }

// moveIfFinished starts moving the files of a downloaded torrent to the completed folder. The torrent stays and seeds from there.
// One torrent is moved at a time: copies to another disk would only slow each other down. The others wait for a later call.
func (s *Service) moveIfFinished(t *Torrent) {
	if !s.config.CompletedMove || t.IsMemoryStorage() {
		return
	}
	if ts := t.FreshStatus(); !ts.IsFinished || ts.State == int(lt.TorrentStatusCheckingFiles) ||
		(t.moveFailed.Load() && !t.IsMarkedToMove.Load()) || t.moveBlocked() != nil {
		return
	}
	if len(t.filesToMove()) == 0 {
		t.IsMarkedToMove.Store(false)
		return
	}
	item := database.GetStorm().GetBTItem(t.InfoHash())
	if item == nil || item.Type == "" {
		return // not known yet whether it is a movie or a show, it can be assigned later
	}
	if !s.moving.CompareAndSwap(false, true) {
		return
	}

	s.wg.Add(1) // the caller is counted too, so nobody waits for zero yet
	go func() {
		defer s.wg.Done()
		defer s.moving.Store(false)

		err := s.moveCompleted(t, item)
		if errors.Is(err, errMoveLater) {
			return
		}
		t.IsMarkedToMove.Store(false)
		if err != nil {
			// Not tried again before a restart or a change of the settings, unless the user asks for it
			t.moveFailed.Store(true)
			log.Errorf("Could not move %s to the completed folder: %s", t.Name(), err)
		}
	}()
}

// moveBlocked returns errMoveLater while somebody plays or reads the torrent, or when it is closed
func (t *Torrent) moveBlocked() error {
	if t.PlayerAttached.Load() > 0 || t.HasReaders() || t.Closer.IsSet() || t.Service.Closer.IsSet() {
		return errMoveLater
	}
	return nil
}

// isMovedAndIdle reports whether all files are in the completed folder and nobody uses the torrent
func (t *Torrent) isMovedAndIdle() bool {
	return t.FreshStatus().IsFinished && t.hasMovedFiles() && len(t.filesToMove()) == 0 && t.moveBlocked() == nil
}

// moveCompleted moves the downloaded files of a torrent. Copies to another disk are made while it seeds, it is paused only to
// switch to the new files. Until then nothing is changed: a torrent that can't be moved goes on seeding from where it is.
func (s *Service) moveCompleted(t *Torrent, item *database.BTItem) error {
	completedPath := s.config.CompletedShowsPath
	if item.Type == movieType {
		completedPath = s.config.CompletedMoviesPath
	}
	if err := util.IsWritablePath(completedPath); err != nil {
		return err
	}
	dstPath, mediaName := completedDestination(item, completedPath)
	if err := os.MkdirAll(dstPath, 0755); err != nil {
		return err
	}

	moves := t.filesToMove()
	s.setTargets(moves, item, dstPath, mediaName)

	log.Infof("Moving torrent '%s' to %s", t.Name(), dstPath)
	copied := !sameDisk(t.GetStatus().SavePath, dstPath)
	if copied {
		if err := checkMoveSpace(dstPath, moves); err != nil {
			return err
		}
		if err := t.flushFiles(); err != nil { // the last blocks may be in libtorrent's cache only
			return err
		}
		for _, m := range moves {
			defer os.Remove(m.part()) // gone already after a successful move
			if err := t.copyWithRetry(m.src, m.part()); err != nil {
				return err
			}
		}
	}
	err := t.switchFiles(moves, copied)
	// The new paths are kept in the resume data, without it the files would be downloaded again after a restart.
	// shortcut: they are lost if Elementum is killed right here, keep them in the database too if that ever matters.
	t.withHandle(func(th lt.TorrentHandle) { th.SaveResumeData(lt.WrappedTorrentHandleFlushDiskCache) })
	return err
}

// filesToMove returns the downloaded files that are not in the completed folder yet. Of an archive the unpacked video is moved,
// the archive itself stays and goes on seeding.
func (t *Torrent) filesToMove() (moves []*fileMove) {
	seen := map[string]bool{} // folders of archives
	for _, f := range t.files {
		path := t.DiskPath(f)
		if completedVolumeRe.MatchString(f.Name) {
			dir := filepath.Join(filepath.Dir(path), extractedDir)
			if seen[dir] {
				continue
			}
			seen[dir] = true
			if name := extractedFile(dir); name != "" {
				moves = append(moves, &fileMove{index: -1, name: filepath.Join(filepath.Dir(f.Path), extractedDir, name), src: filepath.Join(dir, name)})
			}
			continue
		}
		if t.isMoved(f) || !t.hasFile(f) {
			continue
		}
		if _, err := os.Stat(path); err == nil {
			moves = append(moves, &fileMove{index: f.Index, name: f.Path, src: path})
		}
	}
	return
}

// setTargets decides where the files go: under a new name, if they get one and it is free, else under their own.
// That is never the path of an existing file: folders of a torrent are moved into one, so names can repeat even within it.
func (s *Service) setTargets(moves []*fileMove, item *database.BTItem, dstPath, mediaName string) {
	newNames := map[string]string{}
	if s.config.CompletedRename && mediaName != "" {
		names := []string{}
		for _, m := range moves {
			names = append(names, m.name)
		}
		newNames = completedFileNames(names, mediaName, item.Type == movieType, item.Season, item.Episode)
	}

	planned := map[string]bool{}
	for _, m := range moves {
		// An archive is unpacked again for another playback, that video replaces the one from before
		isFree := func(path string) bool {
			return !planned[path] && (!util.FileExists(path) || (m.index < 0 && fileSize(path) == fileSize(m.src)))
		}

		name := filepath.Base(m.name)
		m.dst = filepath.Join(dstPath, name)
		if newName := newNames[m.name]; newName != "" && isFree(filepath.Join(dstPath, newName)) {
			m.dst = filepath.Join(dstPath, newName)
		}
		ext := filepath.Ext(name)
		for i := 2; !isFree(m.dst); i++ {
			m.dst = filepath.Join(dstPath, fmt.Sprintf("%s (%d)%s", strings.TrimSuffix(name, ext), i, ext))
		}
		planned[m.dst] = true
	}
}

// switchFiles puts the files to their new paths and makes libtorrent use them. The torrent is paused meanwhile, so that
// nothing opens the files.
func (t *Torrent) switchFiles(moves []*fileMove, copied bool) error {
	t.UpdateStatus(0)
	if !t.GetPaused() {
		t.Pause()
		defer t.Resume()
	}
	if err := t.flushFiles(); err != nil {
		return err
	}
	if err := t.moveBlocked(); err != nil {
		return err
	}

	failed := 0
	moved := []*fileMove{} // files of the torrent, without those unpacked from archives
	for _, m := range moves {
		from := m.src
		if copied {
			from = m.part()
		}
		if err := t.moveFile(m, from); err != nil {
			log.Error(err)
			failed++
			continue
		}
		log.Warningf("%s moved to %s", m.name, m.dst)
		if m.index >= 0 {
			moved = append(moved, m)
		}
	}
	t.removeEmptyFolders(moves)

	// With the files in their new places already, this changes only what libtorrent knows. Resume data asked for before all
	// alerts are there can have the old paths, libtorrent finishes its jobs in any order.
	if err := t.askLibtorrent(func(th lt.TorrentHandle) {
		for _, m := range moved {
			th.RenameFile(m.index, m.dst)
		}
	}, len(moved), lt.FileRenamedAlertAlertType, lt.FileRenameFailedAlertAlertType); err != nil {
		log.Warningf("Not sure that libtorrent uses the moved files of %s: %s", t.Name(), err)
	}
	if failed > 0 {
		return fmt.Errorf("%d of %d files stay where they are", failed, len(moves))
	}
	return nil
}

// moveFile puts a file to its new path. Who asks for its path meanwhile waits for the new one.
func (t *Torrent) moveFile(m *fileMove, from string) error {
	t.muFiles.Lock()
	defer t.muFiles.Unlock()

	if err := os.Rename(from, m.dst); err != nil {
		return err
	}
	if from != m.src {
		os.Remove(m.src)
	}
	if m.index >= 0 {
		t.movedFiles[m.index] = m.dst
	}
	return nil
}

// removeUnmovedFiles deletes the files of a removed torrent, except those in the completed folder
func (t *Torrent) removeUnmovedFiles() {
	files := []*fileMove{}
	for _, f := range t.files {
		if t.isMoved(f) {
			continue
		}
		path := t.DiskPath(f)
		files = append(files, &fileMove{index: f.Index, name: f.Path, src: path})
		// Windows does not delete a file until libtorrent has closed it
		for range 50 {
			if err := os.Remove(path); err == nil || os.IsNotExist(err) {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	t.removeEmptyFolders(files)
}

// missingMovedFile returns a file that was moved to the completed folder, by the resume data, and is not there now
func missingMovedFile(resumeData []byte) string {
	var data struct {
		MappedFiles []string `bencode:"mapped_files"`
	}
	if err := bencode.DecodeBytes(resumeData, &data); err != nil {
		return ""
	}
	for _, path := range data.MappedFiles {
		if filepath.IsAbs(path) && !util.FileExists(path) {
			return path
		}
	}
	return ""
}

// flushFiles waits until libtorrent has written its cache of the torrent and closed the files
func (t *Torrent) flushFiles() error {
	return t.askLibtorrent(func(th lt.TorrentHandle) { th.FlushCache() }, 1, lt.CacheFlushedAlertAlertType)
}

// askLibtorrent asks for something that is done in the background, and waits for the given number of alerts about it
func (t *Torrent) askLibtorrent(ask func(th lt.TorrentHandle), count int, alertTypes ...int) error {
	alerts, done := t.Service.Alerts()
	defer close(done)

	if !t.withHandle(ask) {
		return errMoveLater
	}

	timeout := time.NewTimer(flushFilesTimeout)
	defer timeout.Stop()
	for count > 0 {
		select {
		case alert, ok := <-alerts:
			if !ok { // the service is closing
				return errMoveLater
			}
			if slices.Contains(alertTypes, alert.Type) && alert.InfoHash == t.InfoHash() {
				count--
			}
		case <-timeout.C:
			return fmt.Errorf("libtorrent is still busy with the files after %s", flushFilesTimeout)
		}
	}
	return nil
}

// sameDisk reports whether a file can be renamed from one folder into the other, which works only within a disk
func sameDisk(from, to string) bool {
	probe, err := os.CreateTemp(from, ".elementum-move")
	if err != nil {
		return false
	}
	probe.Close()
	defer os.Remove(probe.Name())

	moved := filepath.Join(to, filepath.Base(probe.Name()))
	defer os.Remove(moved)
	return os.Rename(probe.Name(), moved) == nil
}

// checkMoveSpace returns an error if there is no space for copies of the files
func checkMoveSpace(dstPath string, moves []*fileMove) error {
	disk, err := diskusage.DiskUsage(dstPath)
	if err != nil {
		log.Warningf("Could not get the free space of %s: %s", dstPath, err)
		return nil
	}
	var size int64
	for _, m := range moves {
		size += fileSize(m.src)
	}
	if disk.Free < size {
		return fmt.Errorf("Not enough space in %s: it has %s, needs %s", dstPath, humanize.Bytes(uint64(disk.Free)), humanize.Bytes(uint64(size)))
	}
	return nil
}

// fileSize returns -1 for a file that can't be read
func fileSize(path string) int64 {
	info, err := os.Stat(path)
	if err != nil {
		return -1
	}
	return info.Size()
}

// completedDestination returns the folder for moved files, named like library folders,
// and the media name used for it (empty if TMDB item is unknown)
func completedDestination(item *database.BTItem, basePath string) (dstPath, mediaName string) {
	if item.Type == movieType {
		if item.ID > 0 {
			if movie := tmdb.GetMovie(item.ID, config.Get().Language); movie != nil {
				mediaName = library.GetMoviePathTitle(movie)
				return filepath.Join(basePath, mediaName), mediaName
			}
		}
	} else if item.ShowID > 0 {
		if show := tmdb.GetShow(item.ShowID, config.Get().Language); show != nil {
			mediaName = library.GetShowPathTitle(show)
			season := fmt.Sprintf("Season %d", item.Season)
			if item.Season == 0 {
				season = "Specials"
			}
			return filepath.Join(basePath, mediaName, season), mediaName
		}
	}
	return basePath, ""
}

// extractedFile returns the name of the video unpacked from an archive into the folder, or empty string if there is none
func extractedFile(dir string) string {
	files, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	for _, file := range files {
		if len(files) == 1 || completedVideoRe.MatchString(file.Name()) {
			return file.Name()
		}
	}
	return ""
}

// copyWithRetry retries transient failures (e.g. NAS hiccup), and ends when somebody starts to play the torrent
func (t *Torrent) copyWithRetry(src, dst string) error {
	log.Infof("Copying file %s to %s", src, dst)
	for attempt := 1; ; attempt++ {
		err := util.CopyFile(src, dst, t.moveBlocked)
		if err == nil || errors.Is(err, errMoveLater) || attempt == moveAttempts {
			return err
		}
		log.Warningf("Copying %s failed: %s. Retrying in %s (attempt %d of %d)", src, err, moveRetryDelay, attempt+1, moveAttempts)
		select {
		case <-t.Service.Closer.C():
		case <-time.After(moveRetryDelay):
		}
	}
}

// removeEmptyFolders removes what moved files leave behind. Other torrents can use the same folders, so only empty ones go.
func (t *Torrent) removeEmptyFolders(moves []*fileMove) {
	savePath := t.GetStatus().SavePath
	for _, m := range moves {
		dir := filepath.Dir(m.name)
		if m.index < 0 && util.FileExists(m.dst) && !util.FileExists(m.src) {
			os.RemoveAll(filepath.Join(savePath, dir)) // made by Elementum, the rest of it came with the video
			dir = filepath.Dir(dir)
		}
		for ; dir != "."; dir = filepath.Dir(dir) {
			if os.Remove(filepath.Join(savePath, dir)) != nil {
				break
			}
		}
	}
}
