package repository

import (
	"crypto/md5"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/anacrolix/missinggo/perf"
	"github.com/gin-gonic/gin"
	"github.com/goccy/go-json"
	"github.com/op/go-logging"
	"golang.org/x/sync/errgroup"

	"github.com/elgatito/elementum/proxy"
	"github.com/elgatito/elementum/xbmc"
)

// ReleaseAsset is a file of a GitHub release.
type ReleaseAsset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
}

// Release is what Elementum reads of a GitHub release.
type Release struct {
	TagName     string         `json:"tag_name"`
	Body        string         `json:"body"`
	PublishedAt time.Time      `json:"published_at"`
	Assets      []ReleaseAsset `json:"assets"`
}

const releaseChangelog = "[B]%s[/B] - %s\n%s\n\n"

var (
	// The published files of the add-ons, by "user/repository". The second address is for when the first one is down.
	contentURLs = []string{"https://elementum.surge.sh/packages/", "https://elementumorg.github.io/packages/"}
	githubAPI   = "https://api.github.com/repos/"
	githubFiles = "https://raw.githubusercontent.com/%s/HEAD/%s"

	addons = []string{"elgatito/plugin.video.elementum", "elgatito/script.elementum.burst", "elgatito/context.elementum", "ElementumOrg/service.lt2http"}

	addonZipRE       = regexp.MustCompile(`[\w]+\.[\w]+(\.[\w]+)?-\d+\.\d+\.\d+(-[\w]+\.?\d+)?\.zip`)
	addonChangelogRE = regexp.MustCompile(`changelog.*\.txt`)
	log              = logging.MustGetLogger("repository")

	errNotFound = errors.New("not found")
)

func get(url string) ([]byte, error) {
	resp, err := proxy.GetAPIClient().Get(url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		return io.ReadAll(resp.Body)
	case http.StatusNotFound:
		return nil, fmt.Errorf("%s: %w", url, errNotFound)
	}
	return nil, fmt.Errorf("%s: %s", url, resp.Status)
}

func getJSON(url string, out any) error {
	b, err := get(url)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

// GetLatestRelease returns nil when GitHub does not tell it.
func GetLatestRelease(user string, repository string) *Release {
	defer perf.ScopeTimer()()

	var release Release
	if err := getJSON(githubAPI+user+"/"+repository+"/releases/latest", &release); err != nil {
		log.Warningf("Could not get the latest release: %s", err)
		return nil
	}
	return &release
}

// getAddon reads the published addon.xml of an add-on, nil when there is none.
func getAddon(repository string) (*xbmc.Addon, error) {
	var b []byte
	var err error
	for _, base := range contentURLs {
		if b, err = get(base + repository + "/addon.xml"); err == nil {
			break
		}
	}
	if errors.Is(err, errNotFound) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	addon := &xbmc.Addon{}
	return addon, xml.Unmarshal(b, addon)
}

// getAddons fails when an add-on can't be read now: without it Kodi would take the add-on for a removed one.
func getAddons() (*xbmc.AddonList, error) {
	defer perf.ScopeTimer()()

	found := make([]*xbmc.Addon, len(addons))
	var g errgroup.Group
	for i, repository := range addons {
		g.Go(func() (err error) {
			found[i], err = getAddon(repository)
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}

	list := &xbmc.AddonList{}
	for _, addon := range found {
		if addon != nil {
			list.Addons = append(list.Addons, *addon)
		}
	}
	return list, nil
}

// GetAddonsXML ...
func GetAddonsXML(ctx *gin.Context) {
	addons, err := getAddons()
	if err != nil {
		ctx.AbortWithError(http.StatusBadGateway, err)
		return
	}
	ctx.XML(http.StatusOK, addons)
}

// GetAddonsXMLChecksum ...
func GetAddonsXMLChecksum(ctx *gin.Context) {
	addons, err := getAddons()
	if err != nil {
		ctx.AbortWithError(http.StatusBadGateway, err)
		return
	}
	for _, a := range addons.Addons {
		log.Infof("Last available release of %s: v%s", a.ID, a.Version)
	}
	hasher := md5.New()
	xml.NewEncoder(hasher).Encode(addons)
	ctx.String(http.StatusOK, hex.EncodeToString(hasher.Sum(nil)))
}

// GetAddonFiles ...
func GetAddonFiles(ctx *gin.Context) {
	user := ctx.Params.ByName("user")
	repository := ctx.Params.ByName("repository")
	file := ctx.Params.ByName("filepath")[1:] // strip the leading "/"
	if repository == "service.lt2http" {
		user = "ElementumOrg"
	}

	switch {
	case file == "addons.xml":
		GetAddonsXML(ctx)
	case file == "addons.xml.md5":
		GetAddonsXMLChecksum(ctx)
	case path.Ext(file) == ".png", path.Ext(file) == ".jpg":
		ctx.Redirect(http.StatusFound, fmt.Sprintf(githubFiles, user+"/"+repository, file))
	case addonZipRE.MatchString(file):
		addonZip(ctx, user, repository)
	case addonChangelogRE.MatchString(file):
		addonChangelog(ctx, user, repository)
	default:
		ctx.AbortWithError(http.StatusNotFound, errors.New(file))
	}
}

// GetAddonFilesHead ...
func GetAddonFilesHead(ctx *gin.Context) {
	ctx.String(http.StatusOK, "")
}

// addonZip sends Kodi to the zip of its platform in the latest release, or to the one of all platforms.
func addonZip(ctx *gin.Context, user string, repository string) {
	defer perf.ScopeTimer()()

	release := GetLatestRelease(user, repository)
	if release == nil {
		ctx.AbortWithStatus(http.StatusBadGateway)
		return
	}
	platform := ""
	if xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx); xbmcHost != nil {
		p := xbmcHost.GetPlatform()
		platform = p.OS + "_" + p.Arch
	}
	asset := releaseZip(release, platform)
	if asset == "" {
		ctx.AbortWithError(http.StatusNotFound, fmt.Errorf("release %s of %s has no zip for %s", release.TagName, repository, platform))
		return
	}
	log.Infof("Using release asset for %s: %s", platform, asset)
	ctx.Redirect(http.StatusFound, asset)
}

func releaseZip(release *Release, platform string) (allPlatforms string) {
	for _, asset := range release.Assets {
		if platform != "" && strings.HasSuffix(asset.Name, platform+".zip") {
			return asset.BrowserDownloadURL
		}
		if addonZipRE.MatchString(asset.Name) {
			allPlatforms = asset.BrowserDownloadURL
		}
	}
	return allPlatforms
}

func addonChangelog(ctx *gin.Context, user string, repository string) {
	log.Infof("Fetching add-on changelog for %s...", repository)
	var releases []Release
	if err := getJSON(githubAPI+user+"/"+repository+"/releases", &releases); err != nil {
		ctx.AbortWithError(http.StatusBadGateway, err)
		return
	}

	changelog := repository + " changelog\n======\n\n"
	for _, release := range releases {
		changelog += fmt.Sprintf(releaseChangelog, release.TagName, release.PublishedAt.Format("Jan 2 2006"), release.Body)
	}
	ctx.String(http.StatusOK, changelog)
}
