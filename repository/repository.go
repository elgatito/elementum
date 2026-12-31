package repository

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/elgatito/elementum/api/repository"
	"github.com/elgatito/elementum/proxy"
	"github.com/elgatito/elementum/util/ip"
	"github.com/elgatito/elementum/xbmc"

	"github.com/op/go-logging"
)

const (
	repositoryOrg  = "ElementumOrg"
	repositoryName = "repository.elementumorg"
)

var (
	log = logging.MustGetLogger("repository")
)

var servedClient = &http.Client{Timeout: 2 * time.Second}

// IsServed tells whether the repository add-on of Kodi answers yet.
func IsServed(h *xbmc.XBMCHost) bool {
	resp, err := servedClient.Get("http://" + ip.HostPort(h.Host, 65223) + "/addons.xml")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	return true
}

// CheckBurst ...
func CheckBurst(h *xbmc.XBMCHost, skipBurstSearch bool, addonIcon string) {
	if h == nil || !h.Ping() {
		return
	}

	// Check for enabled providers and Elementum Burst
	for _, addon := range h.GetAddons("xbmc.python.script", "executable", "all", []string{"name", "version", "enabled"}).Addons {
		if strings.HasPrefix(addon.ID, "script.elementum.") {
			if addon.Enabled {
				return
			}
		}
	}

	waitInstalled(h, repositoryName, 10)

	log.Info("Updating Kodi add-on repositories for Burst...")
	h.UpdateLocalAddons()
	h.UpdateAddonRepos()

	if !skipBurstSearch {
		log.Infof("Triggering Kodi to check for script.elementum.burst plugin")
		h.InstallAddon("script.elementum.burst")

		if waitInstalled(h, "script.elementum.burst", 30) {
			h.SetAddonEnabled("script.elementum.burst", true)
			h.Notify("Elementum", "LOCALIZE[30272]", addonIcon)
		} else {
			h.Dialog("Elementum", "LOCALIZE[30273]")
		}
	}
}

// waitInstalled gives Kodi some seconds to install an add-on and tells whether it did.
func waitInstalled(h *xbmc.XBMCHost, id string, seconds int) bool {
	for range seconds {
		if h.IsAddonInstalled(id) {
			return true
		}
		log.Infof("Waiting for %s to be installed", id)
		time.Sleep(time.Second)
	}
	return h.IsAddonInstalled(id)
}

func CheckRepository(h *xbmc.XBMCHost, skipRepositorySearch bool, profilePath string) bool {
	if h == nil || !h.Ping() || skipRepositorySearch {
		return false
	}

	if h.IsAddonInstalled(repositoryName) {
		if !h.IsAddonEnabled(repositoryName) {
			h.SetAddonEnabled(repositoryName, true)
		}
		return true
	}

	log.Info("Creating Elementum repository add-on...")
	if err := MakeElementumRepositoryAddon(profilePath); err != nil {
		log.Errorf("Unable to create repository add-on: %s", err)
		return false
	}

	h.UpdateLocalAddons()
	for _, addon := range h.GetAddons("xbmc.addon.repository", "unknown", "all", []string{"name", "version", "enabled"}).Addons {
		if addon.ID == repositoryName && addon.Enabled {
			log.Info("Found enabled Elementum repository add-on")
			return false
		}
	}
	log.Info("Elementum repository not installed, installing...")
	h.InstallAddon(repositoryName)
	waitInstalled(h, repositoryName, 10)
	time.Sleep(1 * time.Second)
	h.SetAddonEnabled(repositoryName, true)
	h.UpdateLocalAddons()
	h.UpdateAddonRepos()

	return true
}

// MakeElementumRepositoryAddon ...
func MakeElementumRepositoryAddon(profilePath string) error {
	addonPath := filepath.Clean(filepath.Join(profilePath, ".."))
	if err := os.MkdirAll(addonPath, 0777); err != nil {
		return err
	}

	release := repository.GetLatestRelease(repositoryOrg, repositoryName)
	if release == nil || len(release.Assets) == 0 {
		log.Errorf("Could not find release information for %s/%s", repositoryOrg, repositoryName)
		return errors.New("Cannot find repository release information")
	}

	asset := release.Assets[len(release.Assets)-1]
	if asset.BrowserDownloadURL == "" {
		return errors.New("Cannot find repository asset")
	}

	resp, err := proxy.GetAPIClient().Get(asset.BrowserDownloadURL)
	if err != nil || resp == nil {
		log.Errorf("Could not download zip file: %s", err)
		return err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		log.Errorf("Could not read zip file response: %s", err)
		return err
	}

	return unzip(body, addonPath)
}

func unzip(src []byte, dest string) error {
	r, err := zip.NewReader(bytes.NewReader(src), int64(len(src)))
	if err != nil {
		return err
	}

	log.Debugf("Extracting repository addon information to %s", dest)

	for _, f := range r.File {
		if err := extract(f, dest); err != nil {
			return err
		}
	}
	return nil
}

func extract(f *zip.File, dest string) error {
	path := filepath.Join(dest, f.Name)
	// Check for ZipSlip (Directory traversal)
	if !strings.HasPrefix(path, filepath.Clean(dest)+string(os.PathSeparator)) {
		return fmt.Errorf("illegal file path: %s", path)
	}
	if f.FileInfo().IsDir() {
		return os.MkdirAll(path, 0777)
	}

	rc, err := f.Open()
	if err != nil {
		return err
	}
	defer rc.Close()
	b, err := io.ReadAll(rc)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0777); err != nil {
		return err
	}
	return os.WriteFile(path, b, f.Mode())
}
