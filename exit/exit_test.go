package exit

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// A request that never ends, as of a paused video, must not keep the shared library from stopping.
func TestExitWithOpenRequest(t *testing.T) {
	started := make(chan struct{})
	ended := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
		close(ended)
	}))
	defer srv.Close()
	go http.Get(srv.URL)
	<-started

	defer func(s *http.Server, shared bool, d time.Duration) { Server, IsShared, shutdownTimeout = s, shared, d }(Server, IsShared, shutdownTimeout)
	Server, IsShared, shutdownTimeout = srv.Config, true, 50*time.Millisecond
	done := make(chan struct{})
	go func() { Exit(ExitCodeRestart); close(done) }()
	for name, c := range map[string]chan struct{}{"exit": done, "request": ended} {
		select {
		case <-c:
		case <-time.After(5 * time.Second):
			t.Fatalf("%s did not end", name)
		}
	}
	if Code != ExitCodeRestart {
		t.Errorf("code %d", Code)
	}
}
