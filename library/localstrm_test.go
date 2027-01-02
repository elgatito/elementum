package library

import (
	"testing"

	"github.com/elgatito/elementum/config"
)

func TestLocalStrmOfNetworkPath(t *testing.T) {
	defer func(s map[string]string) { config.LibrarySubstitutions = s }(config.LibrarySubstitutions)

	const file = "smb://nas/library/Movies/A (2020)/A (2020).strm"
	config.LibrarySubstitutions = map[string]string{}
	if got := localStrm(file); got != "" {
		t.Errorf("without a substitution: got %s", got)
	}
	config.LibrarySubstitutions = map[string]string{"smb://nas/library": "/data/library"}
	if got, want := localStrm(file), "/data/library/Movies/A (2020)/A (2020).strm"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
