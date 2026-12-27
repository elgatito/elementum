package bittorrent

import (
	"testing"
	"time"
)

func TestCancelReachesEveryListenerOnce(t *testing.T) {
	p := NewPlayer(nil, PlayerParams{}, nil)
	buffer, done := p.bufferEvents.Listen()
	defer close(done)
	loop, loopDone := p.bufferEvents.Listen()
	defer close(loopDone)

	p.Cancel()
	p.Cancel()

	for _, c := range []<-chan any{buffer, loop} {
		select {
		case err := <-c:
			if err != ErrCancelled {
				t.Fatalf("got %v, want ErrCancelled", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("cancel did not reach a listener")
		}
		select {
		case err := <-c:
			t.Fatalf("a second cancel was sent: %v", err)
		case <-time.After(50 * time.Millisecond):
		}
	}
}
