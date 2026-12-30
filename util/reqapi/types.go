package reqapi

import (
	"sync/atomic"

	"github.com/elgatito/elementum/cache"
	"github.com/elgatito/elementum/util"
)

type APIIdent string

const (
	TMDBIdent          APIIdent = cache.TMDBKey
	TraktIdent         APIIdent = cache.TraktKey
	SimklIdent         APIIdent = cache.SimklKey
	MDBListIdent       APIIdent = cache.MDBListKey
	ScrobIdent         APIIdent = cache.ScrobKey
	FanArtIdent        APIIdent = cache.FanartKey
	OpenSubtitlesIdent APIIdent = cache.OpensubtitlesKey
)

// maxForbiddenRetries is for all requests of an API since the start
const maxForbiddenRetries = 3

type API struct {
	Ident       APIIdent
	RateLimiter *util.RateLimiter
	Endpoint    string

	forbidden atomic.Int32 // responses with 403 since the start
}
