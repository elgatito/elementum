package bittorrent

import (
	"time"

	"github.com/elgatito/elementum/ui"
)

const (
	// Almost everything is requested by then, and what is left waits for the slowest peers.
	bufferUrgeProgress = 90
	// A buffer that was filling and stopped.
	bufferUrgeStall = 3 * time.Second
	// A buffer that has not started: peers need time to connect and unchoke.
	bufferUrgeStart = 10 * time.Second
	// How often a stalled buffer asks trackers and DHT for more peers.
	bufferReannounceInterval = 30 * time.Second

	cancelPollInterval = 500 * time.Millisecond
)

// bufferWatch finds a buffer that needs a push: one that is almost full or stopped filling.
type bufferWatch struct {
	best        float64
	since       time.Time // of the last gain
	reannounced time.Time
}

// update records the latest progress. urge asks to make the missing pieces time critical, reannounce to look for more peers.
func (w *bufferWatch) update(progress float64, now time.Time) (urge, reannounce bool) {
	if w.since.IsZero() || progress > w.best {
		w.best, w.since, w.reannounced = progress, now, now
	}

	limit := bufferUrgeStall
	if w.best <= 0 {
		limit = bufferUrgeStart
	}
	urge = progress >= bufferUrgeProgress || now.Sub(w.since) >= limit

	if now.Sub(w.reannounced) >= bufferReannounceInterval {
		w.reannounced = now
		reannounce = true
	}
	return
}

// watchCanceled returns a channel that is closed when the user cancels the dialog. It polls in its own goroutine,
// so neither libtorrent nor a slow dialog update delays it. Close stop before the dialog: a closed one counts as canceled.
func watchCanceled(dialog ui.ProgressHandle, stop <-chan struct{}) <-chan struct{} {
	canceled := make(chan struct{})
	go func() {
		ticker := time.NewTicker(cancelPollInterval)
		defer ticker.Stop()

		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				if !dialog.Canceled() {
					continue
				}
				select {
				case <-stop:
				default:
					close(canceled)
				}
				return
			}
		}
	}()
	return canceled
}
