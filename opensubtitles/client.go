package opensubtitles

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/proxy"
	"github.com/elgatito/elementum/tmdb"
	"github.com/elgatito/elementum/ui"
	"github.com/elgatito/elementum/util"
	"github.com/elgatito/elementum/util/ident"
	"github.com/elgatito/elementum/util/reqapi"
	"github.com/elgatito/elementum/xbmc"

	"github.com/goccy/go-json"
	"github.com/jmcvetta/napping"
	"github.com/op/go-logging"
	"golang.org/x/sync/errgroup"
)

const (
	apiKey = "HFMI55SCsDzByox4ZY8CVBLuxMSYvzCZ"

	maxSubtitles = 64 << 20 // subtitles made of pictures have some megabytes
)

var (
	log = logging.MustGetLogger("opensubtitles")

	userAgent = "Elementum " + ident.GetVersion()

	ErrNoUser = errors.New("no OpenSubtitles username provided")
	ErrNoPass = errors.New("no OpenSubtitles password provided")
)

func GetHeader() http.Header {
	return http.Header{
		"Accept":       []string{"*/*"},
		"Content-type": []string{"application/json"},
		"Api-Key":      []string{apiKey},
		"User-Agent":   []string{userAgent},
	}
}

func GetAvailableHeader() http.Header {
	headers := GetHeader()

	if token := config.Get().OSDBToken; token != "" && config.Get().OSDBUser != "" && config.Get().OSDBPass != "" {
		headers.Add("Authorization", fmt.Sprintf("Bearer %s", config.Get().OSDBToken))
	}

	return headers
}

func Authorize() error {
	user := config.Get().OSDBUser
	pass := config.Get().OSDBPass

	if user == "" {
		return ErrNoUser
	} else if pass == "" {
		return ErrNoPass
	}

	payload := LoginPayload{
		Username: user,
		Password: pass,
	}
	b, _ := json.Marshal(payload)

	resp := LoginResponse{}
	req := &reqapi.Request{
		API:         reqapi.OpenSubtitlesAPI,
		Method:      "POST",
		URL:         "login",
		Header:      GetHeader(),
		Params:      napping.Params{}.AsUrlValues(),
		Payload:     bytes.NewBuffer(b),
		Description: "Login",

		Result: &resp,
	}

	if err := req.Do(); err != nil {
		log.Warningf("Error logging into OpenSubtitles: %s", err)
		return err
	}

	saveToken(resp.Token)
	return nil
}

func saveToken(token string) {
	expiry := time.Now().UTC().Add(time.Hour * 24).Unix()
	config.NotWhileReloading(func() {
		config.Update(func(c *config.Configuration) { c.OSDBToken, c.OSDBTokenExpiry = token, expiry })
		config.SetSetting("opensubtitles_token", token)
		config.SetSetting("opensubtitles_token_expiry", strconv.Itoa(int(expiry)))
	})
}

func optionalLogin() error {
	if config.Get().OSDBUser == "" && config.Get().OSDBPass == "" {
		return nil
	}

	return ensureLogin()
}

func ensureLogin() error {
	// Validate existing login expiry
	if config.Get().OSDBToken != "" && config.Get().OSDBTokenExpiry > 0 {
		if config.Get().OSDBTokenExpiry > util.NowInt64() {
			return nil
		}
	}

	err := Authorize()
	if err != nil {
		log.Errorf("Could not authorize on Opensubtitles: %s", err)
		ui.Toast(err.Error())
	}

	return err
}

func payloadToParams(payload SearchPayload, page int) napping.Params {
	params := napping.Params{
		"query":     payload.Query,
		"moviehash": payload.Hash,
		"imdb_id":   payload.IMDBId,
		"tmdb_id":   payload.TMDBId,
		"year":      strconv.Itoa(payload.Year),

		"season_number":  strconv.Itoa(payload.Season),
		"episode_number": strconv.Itoa(payload.Episode),

		"languages": payload.Languages,
		"page":      strconv.Itoa(page),
	}

	// Remove map items that has default values. API does not like having empty params.
	for k, v := range params {
		if v == "" || v == "0" {
			delete(params, k)
		}
	}

	return params
}

// searchWorkers is how many pages are asked for at once.
const searchWorkers = 4

// SearchSubtitles returns what it found also with an error, when only some of the requests failed.
func SearchSubtitles(payloads []SearchPayload) (results []SearchResponseData, err error) {
	if err := optionalLogin(); err != nil {
		return nil, err
	}

	for _, payload := range payloads {
		log.Debugf("Searching subtitles with payload: %+v", payload)

		first, err := searchPage(payload, 1)
		if err != nil {
			return results, err
		}
		results = append(results, first.Data...)

		pages := make([]*SearchResponse, max(first.TotalPages-1, 0))
		g, ctx := errgroup.WithContext(context.Background())
		g.SetLimit(searchWorkers)
		for i := range pages {
			g.Go(func() (err error) {
				if ctx.Err() == nil { // else one has failed, most likely the limit of requests is reached
					pages[i], err = searchPage(payload, i+2)
				}
				return err
			})
		}
		err = g.Wait()
		for _, page := range pages {
			if page != nil {
				results = append(results, page.Data...)
			}
		}
		if err != nil {
			return results, err
		}
	}

	return results, nil
}

func searchPage(payload SearchPayload, page int) (*SearchResponse, error) {
	resp := &SearchResponse{}
	req := &reqapi.Request{
		API:         reqapi.OpenSubtitlesAPI,
		Method:      "GET",
		URL:         "subtitles",
		Header:      GetAvailableHeader(),
		Params:      payloadToParams(payload, page).AsUrlValues(),
		Description: "Search Subtitles",

		Result: resp,
	}

	if err := req.Do(); err != nil {
		log.Warningf("Error searching for subtitles: %s", err)
		checkError(req)
		return nil, err
	}
	return resp, nil
}

func DownloadSubtitles(id string) (resp DownloadResponse, err error) {
	if err = optionalLogin(); err != nil {
		return
	}

	req := &reqapi.Request{
		API:         reqapi.OpenSubtitlesAPI,
		Method:      "POST",
		URL:         "download",
		Header:      GetAvailableHeader(),
		Payload:     bytes.NewBufferString(fmt.Sprintf(`{ "file_id": %s }`, id)),
		Description: "Download Subtitles",

		Result: &resp,
	}

	if err = req.Do(); err != nil {
		log.Warningf("Error downloading subtitles: %s", err)
		checkError(req)
	}

	return
}

func DoSearch(payloads []SearchPayload, preferredLanguage string) ([]SearchResponseData, error) {
	results, err := SearchSubtitles(payloads)
	if err != nil && len(results) == 0 {
		return nil, err
	}

	if preferredLanguage != "" {
		slices.SortStableFunc(results, func(a, b SearchResponseData) int {
			pa, pb := strings.ToLower(a.Attributes.Language) == preferredLanguage, strings.ToLower(b.Attributes.Language) == preferredLanguage
			switch {
			case pa == pb:
				return 0
			case pa:
				return -1
			}
			return 1
		})
	}

	return results, nil
}

func checkError(req *reqapi.Request) {
	if req.ResponseStatusCode == http.StatusUnauthorized && config.Get().OSDBToken != "" {
		saveToken("") // it is not valid any more: the next request logs in again
	}
	if req.ResponseStatusCode == 406 {
		resp := &DownloadErrorResponse{}
		req.Result = resp
		if err := req.Unmarshal(req.ResponseBody); err == nil {
			ui.Toast(fmt.Sprintf("LOCALIZE[30702]: %s", resp.Message))
		} else {
			ui.Toast("LOCALIZE[30702]")
		}
	}
}

// DoDownload saves subtitles as a file and returns their name and its path.
func DoDownload(id string) (name, file string, err error) {
	downloadResp, err := DownloadSubtitles(id)
	if err != nil {
		return "", "", err
	}

	resp, err := proxy.GetAPIClient().Get(downloadResp.Link)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", "", fmt.Errorf("Subtitles are not available: %s", resp.Status)
	}

	subtitlesPath := filepath.Join(config.Get().DownloadPath, "Subtitles")
	if config.Get().DownloadPath == "." {
		subtitlesPath = filepath.Join(config.Get().TemporaryPath, "Subtitles")
	}
	if errMk := os.MkdirAll(subtitlesPath, 0755); errMk != nil {
		return "", "", fmt.Errorf("Unable to create Subtitles folder %q: %w", subtitlesPath, errMk)
	}

	// The name comes from the server: only its last part, so that it stays in the folder
	outPath := filepath.Join(subtitlesPath, filepath.Base(filepath.FromSlash(downloadResp.FileName)))
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxSubtitles+1))
	if err == nil && len(b) > maxSubtitles {
		err = errors.New("The subtitles are too big")
	}
	if err != nil {
		return "", "", err
	}

	return downloadResp.FileName, outPath, util.ReplaceFile(outPath, b, 0644, false)
}

// GetPayloads ...
func GetPayloads(xbmcHost *xbmc.XBMCHost, searchString string, languages []string, preferredLanguage string, showID int, playingFile string) ([]SearchPayload, string) {
	log.Debugf("GetPayloads: %s; %#v; %s; %s", searchString, languages, preferredLanguage, playingFile)

	// First of all, we get Subtitles language settings from Kodi
	// (there is a separate setting for that) in Player settings.
	if !config.Get().OSDBAutoLanguage && config.Get().OSDBLanguage != "" {
		languages, preferredLanguage = []string{config.Get().OSDBLanguage}, ""
	}

	// If there is preferred language - we should use it
	if preferredLanguage != "" && preferredLanguage != "Unknown" && !slices.Contains(languages, preferredLanguage) {
		languages = append([]string{preferredLanguage}, languages...)
		preferredLanguage = strings.ToLower(preferredLanguage)
	} else {
		preferredLanguage = ""
	}

	labels := xbmcHost.InfoLabels(
		"VideoPlayer.Title",
		"VideoPlayer.OriginalTitle",
		"VideoPlayer.Year",
		"VideoPlayer.TVShowTitle",
		"VideoPlayer.Season",
		"VideoPlayer.Episode",
		"VideoPlayer.IMDBNumber",
	)
	log.Debugf("Fetched VideoPlayer labels: %#v", labels)

	for i, lang := range languages {
		if lang == "Portuguese (Brazil)" {
			languages[i] = "pt-br"
		} else if len(lang) == 5 && lang[2] == '-' { // a code of OpenSubtitles, Kodi has none with a region
			languages[i] = strings.ToLower(lang)
		} else {
			languages[i] = xbmcHost.ConvertLanguage(lang, xbmc.Iso639_1)
		}
	}

	payloads := []SearchPayload{}
	if searchString != "" {
		payloads = append(payloads, SearchPayload{
			Query:     searchString,
			Languages: strings.Join(languages, ","),
		})
	} else if labels != nil {
		// If player ListItem has IMDBNumber specified - we try to get TMDB item from it.
		// If not - we can use localized show/movie name - which is not always found on OSDB.
		if strings.HasPrefix(labels["VideoPlayer.IMDBNumber"], "tt") {
			if labels["VideoPlayer.TVShowTitle"] != "" {
				r := tmdb.Find(labels["VideoPlayer.IMDBNumber"], "imdb_id")
				if r != nil && len(r.TVResults) > 0 {
					labels["VideoPlayer.TVShowTitle"] = r.TVResults[0].OriginalName
				}
			} else {
				r := tmdb.Find(labels["VideoPlayer.IMDBNumber"], "imdb_id")
				if r != nil && len(r.MovieResults) > 0 {
					labels["VideoPlayer.OriginalTitle"] = r.MovieResults[0].OriginalTitle
				}
			}
		}

		var err error
		if showID != 0 {
			err = appendEpisodePayloads(showID, labels, &payloads)
		} else {
			err = appendMoviePayloads(labels, &payloads)
		}

		if err != nil {
			if !strings.HasPrefix(playingFile, "http://") && !strings.HasPrefix(playingFile, "https://") {
				appendLocalFilePayloads(playingFile, &payloads)
			} else {
				appendRemoteFilePayloads(playingFile, &payloads)
			}
		}
	}

	for i, payload := range payloads {
		payload.Languages = strings.Join(languages, ",")
		payloads[i] = payload
	}

	return payloads, xbmcHost.ConvertLanguage(preferredLanguage, xbmc.Iso639_1)
}

func appendLocalFilePayloads(playingFile string, payloads *[]SearchPayload) error {
	file, err := os.Open(playingFile)
	if err != nil {
		log.Debug(err)
		return err
	}
	defer file.Close()

	hashPayload := SearchPayload{}
	if h, err := HashFile(file); err == nil {
		hashPayload.Hash = h
	}
	hashPayload.Query = strings.ReplaceAll(filepath.Base(playingFile), filepath.Ext(playingFile), "")
	if hashPayload.Query != "" {
		*payloads = append(*payloads, hashPayload)
		return nil
	}

	return fmt.Errorf("Cannot collect local information")
}

func appendRemoteFilePayloads(playingFile string, payloads *[]SearchPayload) error {
	u, err := url.Parse(playingFile)
	if u == nil {
		return err
	}

	f := path.Base(u.Path)
	q := strings.ReplaceAll(filepath.Base(f), filepath.Ext(f), "")

	if q != "" {
		*payloads = append(*payloads, SearchPayload{Query: q})
		return nil
	}

	return fmt.Errorf("Cannot collect local information")
}

func appendMoviePayloads(labels map[string]string, payloads *[]SearchPayload) error {
	title := labels["VideoPlayer.OriginalTitle"]
	if title == "" {
		title = labels["VideoPlayer.Title"]
	}
	imdb := strings.TrimPrefix(labels["VideoPlayer.IMDBNumber"], "tt")

	if title != "" {
		year, _ := strconv.Atoi(labels["VideoPlayer.Year"])

		*payloads = append(*payloads, SearchPayload{
			Type: "movie",

			Query:  fmt.Sprintf("%s %d", title, year),
			Year:   year,
			IMDBId: imdb,
		})
		return nil
	}

	return fmt.Errorf("Cannot collect movie information")
}

func appendEpisodePayloads(showID int, labels map[string]string, payloads *[]SearchPayload) error {
	season := -1
	if labels["VideoPlayer.Season"] != "" {
		if s, err := strconv.Atoi(labels["VideoPlayer.Season"]); err == nil {
			season = s
		}
	}
	episode := -1
	if labels["VideoPlayer.Episode"] != "" {
		if e, err := strconv.Atoi(labels["VideoPlayer.Episode"]); err == nil {
			episode = e
		}
	}

	if season >= 0 && episode > 0 {
		title := labels["VideoPlayer.TVShowTitle"]
		if showID != 0 {
			// Trying to get Original name of the show, otherwise we will likely fail to find anything.
			show := tmdb.GetShow(showID, config.Get().Language)
			if show != nil {
				title = show.OriginalName
			}
		}

		searchString := fmt.Sprintf("%s S%02dE%02d", title, season, episode)
		*payloads = append(*payloads, SearchPayload{
			Type: "episode",

			Query:   searchString,
			Season:  season,
			Episode: episode,
		})
		return nil
	}

	return fmt.Errorf("Cannot collect episode information")
}
