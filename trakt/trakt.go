package trakt

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/elgatito/elementum/cache"
	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/tracker"
	"github.com/elgatito/elementum/ui"
	"github.com/elgatito/elementum/util/ident"
	"github.com/elgatito/elementum/util/reqapi"

	"github.com/goccy/go-json"
	"github.com/jmcvetta/napping"
	"github.com/op/go-logging"
	"golang.org/x/sync/errgroup"
)

const (
	// AuthURL is used for OAuth requests
	AuthURL = "https://auth.trakt.tv"
	// APIVersion ...
	APIVersion = "2"

	ListsPerPage = 150
)

var log = logging.MustGetLogger("trakt")

var (
	// Cookies ...
	Cookies = ""
	// UserAgent ...
	UserAgent = "Elementum/" + ident.GetVersion()
)

const (
	// ProgressSortWatched ...
	ProgressSortWatched = iota
	// ProgressSortShow ...
	ProgressSortShow
	// ProgressSortAiredNewer ...
	ProgressSortAiredNewer
	// ProgressSortAiredOlder ...
	ProgressSortAiredOlder
)

var (
	// ErrLocked reflects Trakt account locked status
	ErrLocked = errors.New("Account is locked")
)

func getPagination(headers http.Header) *Pagination {
	return &Pagination{
		ItemCount: getIntFromHeader(headers, "X-Pagination-Item-Count"),
		Limit:     getIntFromHeader(headers, "X-Pagination-Limit"),
		Page:      getIntFromHeader(headers, "X-Pagination-Page"),
		PageCount: getIntFromHeader(headers, "X-Pagination-Page-Count"),
	}
}

func getIntFromHeader(headers http.Header, key string) (res int) {
	if len(headers) > 0 {
		if itemCount, exists := headers[key]; exists {
			if itemCount != nil {
				res, _ = strconv.Atoi(itemCount[0])
				return res
			}
			return -1
		}
		return -1
	}

	return -1
}

func GetHeader() http.Header {
	return http.Header{
		"Content-type":      []string{"application/json"},
		"trakt-api-key":     []string{config.TraktAPIClientID},
		"trakt-api-version": []string{APIVersion},
		"User-Agent":        []string{UserAgent},
		"Cookie":            []string{Cookies},
	}
}

func GetAuthenticatedHeader() http.Header {
	return http.Header{
		"Content-type":      []string{"application/json"},
		"Authorization":     []string{fmt.Sprintf("Bearer %s", config.Get().TraktToken)},
		"trakt-api-key":     []string{config.TraktAPIClientID},
		"trakt-api-version": []string{APIVersion},
		"User-Agent":        []string{UserAgent},
		"Cookie":            []string{Cookies},
	}
}

func GetAvailableHeader() http.Header {
	if config.Get().TraktAuthorized {
		return GetAuthenticatedHeader()
	}
	return GetHeader()
}

// deviceFlow is the Trakt OAuth device-code protocol for tracker.RunDeviceAuth.
type deviceFlow struct{}

// authURL is a var for tests.
var authURL = AuthURL

func (deviceFlow) oauth(url, payload, description string, result any) (*reqapi.Request, error) {
	req := &reqapi.Request{
		API:         reqapi.TraktAPI,
		Method:      "POST",
		URL:         authURL + url,
		Header:      GetHeader(),
		Params:      napping.Params{}.AsUrlValues(),
		Payload:     bytes.NewBufferString(payload),
		Result:      result,
		Description: description,
	}
	return req, req.Do()
}

func toTracker(t *Token) *tracker.Token {
	return &tracker.Token{AccessToken: t.AccessToken, RefreshToken: t.RefreshToken, ExpiresIn: t.ExpiresIn}
}

func (f deviceFlow) RequestCode() (*tracker.DeviceCode, error) {
	var code *Code
	if _, err := f.oauth("/oauth/device/code", fmt.Sprintf(`{"client_id": %q}`, config.TraktAPIClientID), "oauth device code", &code); err != nil {
		return nil, err
	} else if code == nil {
		return nil, errors.New("no authorization code")
	}
	return (*tracker.DeviceCode)(code), nil
}

func (f deviceFlow) PollToken(code *tracker.DeviceCode) (*tracker.Token, error) {
	var token *Token
	req, _ := f.oauth("/oauth/device/token", fmt.Sprintf(`{"code": %q, "client_id": %q, "client_secret": %q}`, code.DeviceCode, config.TraktAPIClientID, config.TraktAPIClientSecret), "oauth device token", &token)
	switch req.ResponseStatusCode {
	case 200:
		if token == nil {
			return nil, errors.New("empty token")
		}
		return toTracker(token), nil
	case 404:
		return nil, errors.New("Invalid device code")
	case 409:
		return nil, errors.New("Code already used")
	case 410:
		return nil, errors.New("Code expired")
	case 418:
		return nil, errors.New("Code denied")
	case 429:
		return nil, tracker.ErrSlowDown
	}
	return nil, tracker.ErrAuthPending // 400 and transient errors: keep polling
}

func (f deviceFlow) RefreshToken(refreshToken string) (*tracker.Token, error) {
	var token *Token
	req, err := f.oauth("/oauth/token", fmt.Sprintf(`{"refresh_token": %q, "client_id": %q, "client_secret": %q, "redirect_uri": "urn:ietf:wg:oauth:2.0:oob", "grant_type": "refresh_token"}`, refreshToken, config.TraktAPIClientID, config.TraktAPIClientSecret), "oauth token", &token)
	if req.ResponseStatusCode == 400 || req.ResponseStatusCode == 401 {
		return nil, errors.New("Trakt refresh_token is invalid, please, re-authorize Trakt")
	} else if err != nil {
		return nil, err
	} else if token == nil {
		return nil, errors.New("Token not refreshed for Trakt authorization, please, re-authorize Trakt")
	}
	return toTracker(token), nil
}

func (f deviceFlow) Revoke(accessToken string) error {
	_, err := f.oauth("/oauth/revoke", fmt.Sprintf(`{"token": %q, "client_id": %q, "client_secret": %q}`, accessToken, config.TraktAPIClientID, config.TraktAPIClientSecret), "oauth revoke", nil)
	return err
}

func (deviceFlow) Username(accessToken string) (string, error) {
	user := &UserSettings{}
	header := GetHeader()
	header.Set("Authorization", "Bearer "+accessToken)
	req := reqapi.Request{
		API:         reqapi.TraktAPI,
		URL:         "users/settings",
		Header:      header,
		Params:      napping.Params{}.AsUrlValues(),
		Result:      &user,
		Description: "user settings",
	}
	if err := req.Do(); err != nil {
		return "", err
	}
	if user == nil || strings.TrimSpace(user.User.Ids.Slug) == "" {
		return "", errors.New("empty user settings")
	}
	return user.User.Ids.Slug, nil
}

// Authorized ...
func Authorized() error {
	if config.Get().TraktToken == "" {
		return NewProvider().Authorize()
	}
	return nil
}

// PaginatedRequest reads all pages of a list of the account, without empty entries, and caches them together until expire or a refresh.
func PaginatedRequest[T any](endPoint string, params napping.Params, refresh bool, expire time.Duration) ([]*T, error) {
	cacheStore := cache.NewDBStore()
	paramsEncoded, _ := url.QueryUnescape(params.AsUrlValues().Encode())
	cacheKey := fmt.Sprintf(cache.TraktPaginatedRequestKey, endPoint, paramsEncoded)

	if refresh {
		// Callers ask for it once per change: nobody may get the old list while the new one is on its way, or after that failed
		cacheStore.Delete(cacheKey)
	} else {
		var ret []*T
		if err := cacheStore.Get(cacheKey, &ret); err == nil {
			return ret, nil
		}
	}

	ret, err := allPages(func(page int) (items []*T, headers http.Header, err error) {
		pageParams := maps.Clone(params)
		pageParams["page"] = strconv.Itoa(page)
		headers, err = request(endPoint, pageParams, refresh, false, 0, &items)
		// The other pages have to be of the size Trakt chose
		if limit := getPagination(headers).Limit; page == 1 && limit > 0 {
			params["limit"] = strconv.Itoa(limit)
		}
		return items, headers, err
	})
	if err != nil {
		return nil, err
	}
	log.Debugf("%d items of %s retrieved from Trakt", len(ret), endPoint)

	defer cacheStore.Set(cacheKey, &ret, expire)
	return ret, nil
}

// maxParallelPages limits the memory for answers of up to a megabyte each.
const maxParallelPages = 4

// allPages reads the first page of a list, which tells how many there are, then the others at the same time.
// Empty entries are left out.
func allPages[T any](read func(page int) ([]*T, http.Header, error)) ([]*T, error) {
	first, headers, err := read(1)
	if err != nil {
		return nil, err
	}
	pages := make([][]*T, max(getPagination(headers).PageCount, 1))
	pages[0] = first

	var g errgroup.Group
	g.SetLimit(maxParallelPages)
	for i := 1; i < len(pages); i++ {
		g.Go(func() (err error) {
			pages[i], _, err = read(i + 1)
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	return slices.DeleteFunc(slices.Concat(pages...), func(i *T) bool { return i == nil }), nil
}

// Request reads something of the account into ret.
func Request(endPoint string, params napping.Params, refresh, cached bool, expire time.Duration, ret any) error {
	_, err := request(endPoint, params, refresh, cached, expire, ret)
	return err
}

func request(endPoint string, params napping.Params, refresh, cached bool, expire time.Duration, ret any) (http.Header, error) {
	if err := Authorized(); err != nil {
		return nil, err
	}
	req := reqapi.Request{
		API:    reqapi.TraktAPI,
		URL:    endPoint,
		Header: GetAuthenticatedHeader(),
		Params: params.AsUrlValues(),
		Result: ret,

		Cache:            cached,
		CacheExpire:      expire,
		CacheForceExpire: refresh,
	}
	err := req.Do()
	return req.ResponseHeader, err
}

// post sends a change of the account to Trakt. ignore has the error statuses that are fine.
func post(endPoint string, body, result any, ignore ...int) error {
	if err := Authorized(); err != nil {
		return err
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req := &reqapi.Request{
		API:            reqapi.TraktAPI,
		Method:         "POST",
		URL:            endPoint,
		Header:         GetAuthenticatedHeader(),
		Params:         napping.Params{}.AsUrlValues(),
		Payload:        bytes.NewBuffer(payload),
		Result:         result,
		Description:    endPoint,
		ResponseIgnore: ignore,
	}
	return req.Do()
}

// GetLastActivities ...
func GetLastActivities() (ret *UserActivities, err error) {
	if err := Authorized(); err != nil {
		return nil, fmt.Errorf("Not authorized")
	}

	req := &reqapi.Request{
		API:         reqapi.TraktAPI,
		URL:         "sync/last_activities",
		Header:      GetAuthenticatedHeader(),
		Params:      napping.Params{}.AsUrlValues(),
		Result:      &ret,
		Description: "Last Activities",
	}

	if err = req.Do(); err != nil && req.ResponseStatusCode != 423 {
		return nil, err
	} else if req.ResponseStatusCode == 423 {
		return nil, ErrLocked
	}

	if !config.Get().TraktAuthorized {
		config.Update(func(c *config.Configuration) { c.TraktAuthorized = c.TraktToken != "" }) // empty: signed out meanwhile
	}

	return
}

// NotifyLocked ...
func NotifyLocked() {
	cacheStore := cache.NewDBStore()
	checked := false
	if err := cacheStore.Get(cache.TraktLockedAccountKey, &checked); err == nil {
		return
	}

	cacheStore.Set(cache.TraktLockedAccountKey, checked, cache.TraktLockedAccountExpire)

	ui.Background().Confirm(context.Background(), ui.Question{Title: "LOCALIZE[30616]", Message: "LOCALIZE[30617]", Style: ui.ConfirmPlain})
}
