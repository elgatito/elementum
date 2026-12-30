// Package broadcast sends values to any number of listeners through linked channels, see
// http://rogpeppe.wordpress.com/2009/12/01/concurrent-idioms-1-broadcasting-values-in-go-with-linked-channels/
package broadcast

import (
	"sync"
)

type message[T any] struct {
	value T
	next  chan message[T]
}

// Broadcaster sends every value to all its listeners, in order and without dropping any: what a slow listener
// has not read yet stays in memory.
type Broadcaster[T any] struct {
	mu   sync.Mutex
	last chan message[T]
}

// New creates a Broadcaster.
func New[T any]() *Broadcaster[T] {
	return &Broadcaster[T]{last: make(chan message[T], 1)}
}

// Broadcast sends v to all current listeners.
func (b *Broadcaster[T]) Broadcast(v T) {
	b.mu.Lock()
	defer b.mu.Unlock()

	next := make(chan message[T], 1)
	b.last <- message[T]{v, next}
	b.last = next
}

// Listen returns a channel with the values sent from now on. It is closed together with the broadcaster.
// Close done to stop listening, else the values are kept for this listener forever.
func (b *Broadcaster[T]) Listen() (values <-chan T, done chan<- struct{}) {
	b.mu.Lock()
	last := b.last
	b.mu.Unlock()

	out, stop := make(chan T), make(chan struct{})
	go func() {
		defer close(out)
		for {
			select {
			case <-stop:
				return
			case msg, ok := <-last:
				if !ok {
					return
				}
				last <- msg // for the other listeners
				last = msg.next
				select {
				case out <- msg.value:
				case <-stop:
					return
				}
			}
		}
	}()
	return out, stop
}

// Close ends all listeners. Nothing can be sent after it.
func (b *Broadcaster[T]) Close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	close(b.last)
}
