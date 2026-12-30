package broadcast

import (
	"runtime"
	"testing"
	"time"
)

func TestBroadcaster(t *testing.T) {
	b := New[int]()
	first, firstDone := b.Listen()
	second, secondDone := b.Listen()
	defer close(secondDone)

	receive := func(name string, c <-chan int, want int) {
		t.Helper()
		select {
		case got, ok := <-c:
			if !ok || got != want {
				t.Errorf("%s got %d, %v, want %d", name, got, ok, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s got nothing, want %d", name, want)
		}
	}
	b.Broadcast(1)
	receive("first", first, 1)
	receive("second", second, 1)

	// A listener that stopped does not hold up the others
	close(firstDone)
	b.Broadcast(2)
	b.Broadcast(3)
	receive("second", second, 2)
	receive("second", second, 3)
}

// A listener that stops without reading must not leave a goroutine that waits for it.
func TestStoppedListenersLeaveNothing(t *testing.T) {
	b := New[int]()
	before := runtime.NumGoroutine()
	for i := range 50 {
		_, done := b.Listen()
		b.Broadcast(i)
		close(done)
	}
	for range 100 {
		if runtime.NumGoroutine() <= before {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Errorf("%d goroutines left", runtime.NumGoroutine()-before)
}
