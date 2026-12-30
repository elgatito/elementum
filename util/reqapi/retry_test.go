package reqapi

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/elgatito/elementum/util"
)

// A retry must send the same body as the first attempt, and its response must be used.
func TestRetryKeepsPayload(t *testing.T) {
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(b))
		switch len(bodies) {
		case 1:
			w.WriteHeader(http.StatusForbidden)
		case 2:
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
		default:
			w.Write([]byte(`{"added":1}`))
		}
	}))
	defer srv.Close()

	var result struct{ Added int }
	req := &Request{
		API:     &API{RateLimiter: util.NewRateLimiter(10, 10*time.Millisecond, 1)},
		Method:  "POST",
		URL:     srv.URL,
		Params:  url.Values{},
		Payload: bytes.NewBufferString(`{"movies":[1]}`),
		Result:  &result,
	}
	if err := req.Do(); err != nil {
		t.Fatal(err)
	}
	for i, b := range bodies {
		if b != `{"movies":[1]}` {
			t.Errorf("attempt %d sent %q", i+1, b)
		}
	}
	if result.Added != 1 {
		t.Error("the response of the last attempt was not read")
	}
	if len(bodies) != 3 {
		t.Errorf("got %d attempts, want 3", len(bodies))
	}
}

// TMDB's key is random for each start, cached responses must survive that.
func TestCacheKeyHasNoAPIKey(t *testing.T) {
	key := func(apiKey string) string {
		return TMDBAPI.CacheKey("https://host/movie/1", url.Values{"api_key": {apiKey}, "language": {"en"}})
	}
	if key("a") != key("b") {
		t.Errorf("keys differ: %s and %s", key("a"), key("b"))
	}
	params := url.Values{"api_key": {"a"}}
	TMDBAPI.CacheKey("", params)
	if params.Get("api_key") != "a" {
		t.Error("the request lost its key")
	}
}
