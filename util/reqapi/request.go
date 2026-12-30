package reqapi

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/anacrolix/missinggo/perf"
	"github.com/dustin/go-humanize"
	"github.com/goccy/go-json"
	"github.com/jmcvetta/napping"

	"github.com/elgatito/elementum/cache"
	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/util"
	"github.com/elgatito/elementum/util/trace"
)

//go:generate go tool msgp -o msgp.go -io=false -tests=false
//msgp:tag json
//msgp:limit maps:1000
//msgp:ignore Request

type Request struct {
	trace.Tracer
	API *API

	Method      string
	URL         string
	Params      url.Values  `msg:"-"`
	Header      http.Header `msg:"-"`
	Payload     *bytes.Buffer
	Description string

	Retry        int
	RetryBackoff time.Duration

	ResponseError      error
	ResponseStatus     string
	ResponseStatusCode int
	ResponseHeader     http.Header
	ResponseBody       *bytes.Buffer
	ResponseSize       uint64
	ResponseIgnore     []int

	Result any
	// Fetched can change the Result after it was decoded from JSON, before it is cached.
	Fetched func(result any)

	Cache            bool
	CacheExpire      time.Duration
	CacheForceExpire bool
	CacheKey         string
	// CacheStale keeps the entry this long after CacheExpire, for requests with AllowStale.
	CacheStale time.Duration
	// AllowStale returns an entry kept by CacheStale at once and refreshes it in the background.
	AllowStale   bool
	cachePending bool
	stale        bool

	locker          util.Unlocker
	originalPayload []byte
}

type CacheEntry struct {
	Header map[string][]string `json:"header"`
	Body   []byte              `json:"body"`
	// Result is msgpack-encoded Result, stored instead of Body when Result type has generated bindings
	Result     []byte `json:"result"`
	Status     string `json:"status"`
	StatusCode int    `json:"statuscode"`
	// FreshUntil is when the entry expires (Unix time) if it is kept longer than that, else 0
	FreshUntil int64 `json:"freshuntil"`
}

func (r *Request) Prepare() (err error) {
	r.URL = r.API.GetURL(r.URL)

	if r.Method == "" {
		if r.Payload != nil {
			r.Method = "POST"
		} else {
			r.Method = "GET"
		}
	}

	if r.Header == nil {
		r.Header = http.Header{}
	}

	return nil
}

func (r *Request) requestKey() string {
	return r.API.CacheKey(r.URL, r.Params)
}

// CacheKey is the cache key of a request. It has no API key: TMDB's is another one after a restart, which would
// make the cache useless.
func (api *API) CacheKey(address string, params url.Values) string {
	params = maps.Clone(params)
	params.Del("api_key")
	query, _ := url.QueryUnescape(params.Encode())
	return fmt.Sprintf("%sreqapi.%s?%s", api.Ident, address, query)
}

func (r *Request) Lock() error {
	r.locker = locker.Lock(r.requestKey())
	return nil
}

func (r *Request) Unlock() error {
	if r.locker != nil { // nil when Do returned before locking
		r.locker.Unlock()
	}
	return nil
}

func (r *Request) CacheRead() error {
	if r.CacheKey == "" {
		r.CacheKey = r.requestKey()
	}

	if r.CacheForceExpire {
		return errors.New("cache read forced")
	}

	cacheStore := cache.NewDBStore()
	data, err := cacheStore.GetBytes(r.CacheKey)
	r.Stage("CacheReadBytes")
	if err != nil {
		return err
	}

	return r.readCache(data)
}

// readCache applies cached entry, any error means entry is unusable and request should be made
func (r *Request) readCache(data []byte) error {
	c, err := r.UnmarshalCache(bytes.NewBuffer(data))
	r.Stage("CacheReadUnmarshalCache")
	if err != nil {
		return err
	}
	stale := c.FreshUntil > 0 && c.FreshUntil < time.Now().Unix()
	if stale && !r.AllowStale {
		return errors.New("cache entry is expired")
	}
	r.stale = stale
	r.ApplyCache(c)

	if c.Result != nil {
		_, err = cache.UnmarshalMsg(c.Result, r.Result)
	} else {
		err = r.Unmarshal(bytes.NewBuffer(c.Body))
	}
	r.Stage("CacheReadUnmarshal")

	return err
}

var refreshing sync.Map // cache keys being refreshed in the background

// refreshPause is the time between two background refreshes of an API: a list can have hundreds of expired
// entries, and the requests somebody waits for need their share of its rate limit.
const refreshPause = 200 * time.Millisecond

// refresh makes the request again in the background, to replace the stale entry that was returned.
func (r *Request) refresh() {
	key := r.CacheKey
	if _, running := refreshing.LoadOrStore(key, true); running {
		return
	}
	// A copy without AllowStale: the caller owns r and its Result.
	fresh := &Request{
		API: r.API, Method: r.Method, URL: r.URL, Params: maps.Clone(r.Params), Header: r.Header.Clone(),
		Description: r.Description, ResponseIgnore: r.ResponseIgnore,
		Cache: true, CacheKey: key, CacheExpire: r.CacheExpire, CacheStale: r.CacheStale, Fetched: r.Fetched,
	}
	if r.Result != nil {
		fresh.Result = reflect.New(reflect.TypeOf(r.Result).Elem()).Interface()
	}
	go func() {
		defer refreshing.Delete(key)
		defer locker.Lock("refresh." + string(fresh.API.Ident)).Unlock() // one at a time
		defer time.Sleep(refreshPause)
		if err := fresh.Do(); err != nil {
			log.Warningf("Could not refresh cached %s: %s", fresh.Description, err)
		}
	}()
}

// cached reads the result from cache, ok is false when the request has to be made.
func (r *Request) cached() (ok bool, err error) {
	if r.CacheRead() != nil {
		return false, nil
	}
	if r.stale {
		r.refresh()
	}
	// Restore request's error for 404 responses
	if r.ResponseStatusCode == 404 {
		r.Error(util.ErrNotFound)
		return true, util.ErrNotFound
	}
	return true, nil
}

func (r *Request) Do() (err error) {
	defer perf.ScopeTimer()()

	r.Create()
	defer func() {
		// We should also cache 404 requests to avoid making them again, at least for cache period
		if r.Cache && r.cachePending && (err == nil || err == util.ErrNotFound) {
			// Marshal before returning, as caller can modify Result after Do()
			data, errMarshal := r.MarshalCache()
			r.Stage("CacheWriteMarshal")
			r.Error(errMarshal)
			r.LogStatus()
			// The goroutine must not touch r: callers may reuse or read it once Do() returns.
			key, expire, locker := r.CacheKey, r.cacheExpire(), r.locker
			if r.keepsStale() {
				expire += r.CacheStale
			}
			go func() {
				defer locker.Unlock()
				if errMarshal != nil {
					return
				}
				if werr := cache.NewDBStore().SetBytes(key, data, expire); werr != nil {
					log.Warningf("Cache write failed for %s: %s", key, werr)
				}
			}()
		} else {
			if err != nil && r.Cache && r.CacheForceExpire && r.CacheKey != "" {
				// The caller knows that the entry is outdated, but does not tell again
				cache.NewDBStore().Delete(r.CacheKey)
			}
			r.Error(err)
			r.Unlock()
			r.LogStatus()
		}
	}()

	if r.API == nil {
		err = errors.New("API not defined")
		return
	}

	// Do internal preparations
	if err = r.Prepare(); err != nil {
		return
	}

	// Not under the lock: the background refresh of this entry holds it while it waits for the network.
	if r.Cache && r.AllowStale {
		if ok, err := r.cached(); ok {
			return err
		}
	}

	// Lock execution for same requests.
	// If cache for this request is enabled -
	// 		it will be unlocked only after cache is written.
	r.Lock()

	if r.Cache {
		// Try to read result from cache
		if ok, err := r.cached(); ok {
			return err
		}
		r.Stage("CacheRead")
		r.cachePending = true
	}

	req := &napping.Request{
		Url:                 r.URL,
		Method:              r.Method,
		Params:              &r.Params,
		Header:              &r.Header,
		CaptureResponseBody: true,
	}

	// Apply body payload to request
	if r.Payload != nil {
		// Save payload for optional logging
		r.originalPayload = r.Payload.Bytes()
		req.RawPayload = true
	}

	var resp *napping.Response

	// Run request with rate limiter
	r.API.RateLimiter.Call(func() error {
		r.Stage("Request")

		for {
			// The error of the previous attempt would make us ignore, and cache as empty, the response of this one
			r.ResponseError = nil
			// Each attempt needs its own buffer, as sending empties it
			if req.RawPayload {
				r.Payload = bytes.NewBuffer(r.originalPayload)
				req.Payload = r.Payload
			}
			resp, err = r.API.GetSession(r.URL).Send(req)

			r.ApplyResponse(resp)

			if err != nil {
				log.Errorf("Failed to make request to %s for %s with %+v: %s", r.URL, r.Description, r.Params, err)
				return err
			} else if len(r.ResponseIgnore) > 0 && slices.Contains(r.ResponseIgnore, r.ResponseStatusCode) {
				log.Debugf("Ignoring status code %d as the one allowed for this request (%v)", r.ResponseStatusCode, r.ResponseIgnore)
				return err
			} else if r.ResponseStatusCode == 429 {
				log.Warningf("Rate limit exceeded getting %s with %+v on %s, cooling down...", r.Description, r.Params, r.URL)
				r.API.RateLimiter.CoolDown(r.ResponseHeader)
				err = util.ErrExceeded
				r.Error(err)
				return err
			} else if r.ResponseStatusCode == 404 {
				log.Errorf("Bad status getting %s with %+v on %s: %d/%s", r.Description, r.Params, r.URL, r.ResponseStatusCode, r.ResponseStatus)
				err = util.ErrNotFound
				r.Error(err)
				return err
			} else if r.ResponseStatusCode == 403 && r.API.forbidden.Add(1) <= maxForbiddenRetries {
				log.Warningf("Not authorized to get %s with %+v on %s, retrying ...", r.Description, r.Params, r.URL)
				continue
			} else if r.ResponseStatusCode < 200 || r.ResponseStatusCode >= 300 {
				log.Errorf("Bad status getting %s with %+v on %s: %d/%s", r.Description, r.Params, r.URL, r.ResponseStatusCode, r.ResponseStatus)
				err = errors.New(r.ResponseStatus)
				if r.ResponseStatusCode == 401 {
					err = util.ErrUnauthorized
				}
				if resp != nil && resp.ResponseBody != nil {
					log.Debugf("Response body: %s", resp.ResponseBody.String())
				}
				r.Error(err)
				return err
			}

			break
		}

		return nil
	})

	r.Stage("Response")

	if resp != nil && resp.ResponseBody != nil && r.ResponseError == nil {
		r.Size(uint64(resp.ResponseBody.Len()))

		// Parse response into ResponseBody or unmarshalled Result
		err = r.Unmarshal(resp.ResponseBody)
		r.Stage("Unmarshal")
	}

	r.Complete()
	return
}

func (r *Request) UnmarshalCache(b *bytes.Buffer) (*CacheEntry, error) {
	c := &CacheEntry{}
	if _, err := c.UnmarshalMsg(b.Bytes()); err != nil {
		return nil, err
	}

	return c, nil
}

func (r *Request) Unmarshal(b *bytes.Buffer) error {
	// if we unmarshal cached "not found" response into Result - then Result will be an empty struct, not nil, which will break many checks
	if r.Result != nil && r.ResponseStatusCode != 404 {
		err := json.Unmarshal(b.Bytes(), r.Result)
		if err == nil && r.Fetched != nil {
			r.Fetched(r.Result)
		}
		return err
	} else {
		r.ResponseBody = b
	}

	return nil
}

func (r *Request) cacheExpire() time.Duration {
	return cmp.Or(r.CacheExpire, cache.CacheExpireMedium)
}

// keepsStale is false for "not found": it must not hide an item that was added since.
func (r *Request) keepsStale() bool {
	return r.CacheStale > 0 && r.ResponseStatusCode != 404
}

func (r *Request) MarshalCache() ([]byte, error) {
	c := CacheEntry{
		Status:     r.ResponseStatus,
		StatusCode: r.ResponseStatusCode,
		Header:     r.ResponseHeader,
	}
	if r.keepsStale() {
		c.FreshUntil = time.Now().Add(r.cacheExpire()).Unix()
	}

	if r.ResponseStatusCode != 404 && cache.HasMsgp(r.Result) {
		b, err := cache.MarshalMsg(nil, r.Result)
		if err != nil {
			return nil, err
		}
		c.Result = b
	} else if r.ResponseBody != nil {
		c.Body = r.ResponseBody.Bytes()
	}
	return c.MarshalMsg(nil)
}

func (r *Request) Marshal() ([]byte, error) {
	if r.Result != nil {
		return json.Marshal(r.Result)
	} else if r.ResponseBody != nil {
		return r.ResponseBody.Bytes(), nil
	}

	return nil, errors.New("No data available")
}

func (r *Request) ApplyResponse(resp *napping.Response) {
	if resp == nil {
		return
	}

	// napping reads and closes the response body in its session.
	httpResp := resp.HttpResponse() //nolint:bodyclose // closed by napping
	r.ResponseStatusCode = resp.Status()
	r.ResponseStatus = httpResp.Status
	r.ResponseHeader = httpResp.Header
	r.ResponseBody = resp.ResponseBody
	r.Size(uint64(resp.ResponseBody.Len()))
}

func (r *Request) ApplyCache(c *CacheEntry) {
	if c == nil {
		return
	}

	r.ResponseStatusCode = c.StatusCode
	r.ResponseStatus = c.Status
	r.ResponseHeader = c.Header
	r.ResponseBody = bytes.NewBuffer(c.Body)
	r.Size(uint64(len(c.Body)))
}

func (r *Request) String() string {
	if r.IsComplete() {
		r.Complete()
	}

	params, _ := url.QueryUnescape(r.Params.Encode())
	return fmt.Sprintf(`Trace for request: %s
               URL: %s %s
            Params: %s
            Header: %+v
           Payload: %s
%s

             Error: %#v
              Size: %s
            Status: %s
        StatusCode: %d
   Response Header: %+v
	`, r.Description, r.Method, r.URL,
		params, r.Header, string(r.originalPayload), r.Tracer.String(),
		r.ResponseError, humanize.Bytes(r.ResponseSize), r.ResponseStatus, r.ResponseStatusCode, r.ResponseHeader)
}

func (r *Request) Reset() {
	r.Tracer.Reset()

	r.ResponseSize = 0
	r.ResponseBody = nil
	r.ResponseError = nil
}

func (r *Request) Size(size uint64) {
	r.ResponseSize = size
}

func (r *Request) Error(err error) {
	if err != nil {
		r.ResponseError = err
	}
}

func (r *Request) LogStatus() {
	if config.Args.EnableRequestTracing {
		log.Debugf(r.String())
	}
}
