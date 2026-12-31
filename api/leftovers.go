package api

import (
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/dustin/go-humanize"
	"github.com/gin-gonic/gin"

	"github.com/elgatito/elementum/bittorrent"
	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/diskusage"
	"github.com/elgatito/elementum/ui"
	"github.com/elgatito/elementum/util/ip"
	"github.com/elgatito/elementum/xbmc"
)

// Leftovers lists entries in the download path that do not belong to any torrent in the session
func Leftovers(s *bittorrent.Service) gin.HandlerFunc {
	return func(ctx *gin.Context) {
		xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)
		items := xbmc.ListItems{}
		dir := path.Clean(ctx.DefaultQuery("path", "."))

		entries, err := leftovers(s, dir)
		if err != nil {
			log.Warningf("Could not list leftovers in %s: %s", dir, err)
		}

		for _, e := range entries {
			item := &xbmc.ListItem{
				Label: fmt.Sprintf("%s [%s]", e.Name, humanize.Bytes(e.Size)),
				ContextMenu: [][]string{
					{"LOCALIZE[30311]", fmt.Sprintf("RunPlugin(%s)", URLQuery(URLForXBMC("/cmd/leftovers/delete"), "path", e.Path))},
				},
			}
			if e.Dir {
				item.Path = URLQuery(URLForXBMC("/cmd/leftovers"), "path", e.Path)
			} else {
				item.Path = leftoverFileURL(xbmcHost, e.Path)
				item.IsPlayable = true
			}
			items = append(items, item)
		}

		ctx.JSON(200, xbmc.NewViewFor(ctx, "", items))
	}
}

// LeftoversDelete removes a leftover file or folder from the download path
func LeftoversDelete(s *bittorrent.Service) gin.HandlerFunc {
	return func(ctx *gin.Context) {
		xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)
		if xbmcHost == nil {
			return
		}

		rel, err := leftoverPath(s, ctx.Query("path"))
		if err != nil {
			ctx.String(400, err.Error())
			return
		}

		if !confirmOn(xbmcHost, ui.ConfirmTimed, fmt.Sprintf("LOCALIZE[30751];;%s", rel)) {
			ctx.String(200, "")
			return
		}

		if err := removeLeftover(s, rel); err != nil {
			log.Errorf("Could not remove %s: %s", rel, err)
			ui.ToastOn(ui.For(xbmcHost), err.Error())
		}

		xbmcHost.Refresh()
		ctx.String(200, "")
	}
}

// LeftoversWeb lists the leftovers in a folder for the Web UI, and for the download path itself also the storage.
func LeftoversWeb(s *bittorrent.Service) gin.HandlerFunc {
	return func(ctx *gin.Context) {
		dir := path.Clean(ctx.DefaultQuery("path", "."))
		items, err := leftovers(s, dir)
		if err != nil {
			log.Warningf("Could not list leftovers in %s: %s", dir, err)
			ctx.String(leftoverStatus(err), err.Error())
			return
		}
		out := gin.H{"items": items}
		if dir == "." {
			if disk, err := diskusage.DiskUsage(config.Get().DownloadPath); err == nil {
				out["disk"] = gin.H{"total": disk.All, "used": disk.Used, "free": disk.Free}
			}
			if total, unowned, err := downloadUsage(s); err == nil {
				out["downloads"], out["leftovers"] = total, unowned
			}
		}
		ctx.JSON(http.StatusOK, out)
	}
}

// LeftoversWebDelete removes a leftover for the Web UI, which has asked the user already.
func LeftoversWebDelete(s *bittorrent.Service) gin.HandlerFunc {
	return func(ctx *gin.Context) {
		rel := ctx.PostForm("path")
		if err := removeLeftover(s, rel); err != nil {
			log.Errorf("Could not remove %q: %s", rel, err)
			ctx.String(leftoverStatus(err), err.Error())
			return
		}
		ctx.Status(http.StatusNoContent)
	}
}

var (
	errNotLeftover     = errors.New("not a leftover")
	errTorrentsLoading = errors.New("torrents are still loading")
	errNoDownloadPath  = errors.New("download path is not set")
)

func leftoverStatus(err error) int {
	switch {
	case errors.Is(err, errNotLeftover):
		return http.StatusBadRequest
	case errors.Is(err, errNoDownloadPath):
		return http.StatusNotFound
	case errors.Is(err, errTorrentsLoading):
		return http.StatusServiceUnavailable
	}
	return http.StatusInternalServerError
}

// leftover is an entry in the download path that belongs to no torrent in the session.
type leftover struct {
	Name string `json:"name"`
	Path string `json:"path"` // in the download path
	Dir  bool   `json:"dir"`
	Size uint64 `json:"size"`
}

// leftovers lists the ones in a folder of the download path, by name.
func leftovers(s *bittorrent.Service, dir string) ([]leftover, error) {
	root, err := openDownloadRoot()
	if err != nil {
		return nil, err
	}
	defer root.Close()
	owned, err := ownedDownloadPaths(s)
	if err != nil {
		return nil, err
	}
	entries, err := fs.ReadDir(root.FS(), dir)
	if err != nil {
		return nil, err
	}
	out := []leftover{}
	for _, e := range entries {
		if rel := path.Join(dir, e.Name()); !owned[topComponent(rel)] {
			out = append(out, leftover{Name: e.Name(), Path: rel, Dir: e.IsDir(), Size: entrySize(root.FS(), rel)})
		}
	}
	return out, nil
}

// leftoverPath checks that a path is a leftover's and cleans it.
func leftoverPath(s *bittorrent.Service, name string) (string, error) {
	owned, err := ownedDownloadPaths(s)
	if err != nil {
		return "", err
	}
	return unownedPath(owned, name)
}

func unownedPath(owned map[string]bool, name string) (string, error) {
	rel := path.Clean(filepath.ToSlash(name))
	if rel == "." || !fs.ValidPath(rel) || owned[topComponent(rel)] {
		return "", errNotLeftover
	}
	return rel, nil
}

func removeLeftover(s *bittorrent.Service, name string) error {
	rel, err := leftoverPath(s, name) // again after Kodi's question: a torrent may have taken it meanwhile
	if err != nil {
		return err
	}
	root, err := openDownloadRoot()
	if err != nil {
		return err
	}
	defer root.Close()
	log.Infof("Removing leftover %s from download path", rel)
	return root.RemoveAll(rel)
}

// LeftoversFile serves a file from the download path, so Kodi can play it even when it runs on another machine
func LeftoversFile(ctx *gin.Context) {
	root, err := openDownloadRoot()
	if err != nil {
		ctx.String(404, err.Error())
		return
	}
	defer root.Close()

	// A downloaded page must not run as one of Elementum's own
	ctx.Header("Content-Security-Policy", "sandbox")
	ctx.Header("X-Content-Type-Options", "nosniff")
	ctx.FileFromFS(ctx.Param("path"), http.FS(root.FS()))
}

func leftoverFileURL(xbmcHost *xbmc.XBMCHost, rel string) string {
	return kodiFileURL(xbmcHost, "cmd/leftovers/files", rel)
}

// kodiFileURL is the address of a file on our HTTP server, that Kodi itself opens.
func kodiFileURL(xbmcHost *xbmc.XBMCHost, elem ...string) string {
	u, err := url.Parse(ip.GetHTTPHost(xbmcHost))
	if err != nil {
		return ""
	}
	u = u.JoinPath(elem...)
	// Requests of Kodi go through Auth middleware too, Kodi redacts credentials in its log
	if config.Args.LocalLogin != "" || config.Args.LocalPassword != "" {
		u.User = url.UserPassword(config.Args.LocalLogin, config.Args.LocalPassword)
	}
	return u.String()
}

// openDownloadRoot confines all access to the download path, rejecting "..", absolute paths and escaping symlinks
func openDownloadRoot() (*os.Root, error) {
	dir := config.Get().DownloadPath
	if dir == "" || dir == "." {
		return nil, errNoDownloadPath
	}
	return os.OpenRoot(dir)
}

// ownedDownloadPaths returns top-level names in the download path used by torrents in the session, or by Elementum
// itself. It fails until the saved torrents are loaded: before that every download looks like a leftover.
func ownedDownloadPaths(s *bittorrent.Service) (map[string]bool, error) {
	if !s.TorrentsLoaded() {
		return nil, errTorrentsLoading
	}
	owned := elementumDirs(config.Get())
	for _, t := range s.GetTorrents() {
		if t == nil {
			continue
		}
		// The last three are there when the torrent files are kept in the download path
		for _, name := range []string{".%s.parts", "%s.torrent", "%s.fastresume", ".%s.file"} {
			owned[fmt.Sprintf(name, t.InfoHash())] = true
		}
		// Torrent without metadata has no files yet, but its name is still reserved
		if name := t.Name(); name != "" {
			owned[topComponent(name)] = true
		}
		for _, f := range t.GetFiles() {
			owned[topComponent(f.Path)] = true
		}
	}
	return owned, nil
}

// elementumDirs returns the top-level names in the download path that hold other folders of Elementum.
func elementumDirs(c *config.Configuration) map[string]bool {
	dirs := []string{c.TorrentsPath, c.LibraryPath, c.JellyfinLibraryPath, c.CompletedMoviesPath, c.CompletedShowsPath, config.LogFile.Path(), config.LogFile.CrashPath()}
	if c.Info != nil {
		dirs = append(dirs, c.Info.Profile, c.Info.TempPath)
	}
	owned := map[string]bool{}
	for _, dir := range dirs {
		if rel, err := filepath.Rel(c.DownloadPath, dir); dir != "" && err == nil && rel != "." && filepath.IsLocal(rel) {
			owned[topComponent(rel)] = true
		}
	}
	return owned
}

func topComponent(p string) string {
	top, _, _ := strings.Cut(filepath.ToSlash(p), "/")
	return top
}

func entrySize(fsys fs.FS, name string) (size uint64) {
	fs.WalkDir(fsys, name, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if info, err := d.Info(); err == nil {
				size += uint64(diskusage.SizeOnDisk(info))
			}
		}
		return nil
	})
	return
}
