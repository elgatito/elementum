package bittorrent

import (
	"testing"
	"time"
)

func TestBufferWatch(t *testing.T) {
	start := time.Now()
	at := func(s int) time.Time { return start.Add(time.Duration(s) * time.Second) }

	var w bufferWatch
	for _, c := range []struct {
		name             string
		sec              int
		progress         float64
		urge, reannounce bool
	}{
		{"peers are connecting", 0, 0, false, false},
		{"still connecting", 9, 0, false, false},
		{"nobody sends", 10, 0, true, false},
		{"filling", 11, 40, false, false},
		{"a short pause", 13, 40, false, false},
		{"stopped", 14, 40, true, false},
		{"a dropped piece is no gain", 15, 30, true, false},
		{"filling again", 16, 60, false, false},
		{"almost full", 17, 99.98, true, false},
		{"almost full and stuck", 46, 99.98, true, false},
		{"stuck for long", 47, 99.98, true, true},
		{"not every second", 48, 99.98, true, false},
		{"and again", 77, 99.98, true, true},
	} {
		if urge, reannounce := w.update(c.progress, at(c.sec)); urge != c.urge || reannounce != c.reannounce {
			t.Errorf("%s: urge %v, reannounce %v, want %v, %v", c.name, urge, reannounce, c.urge, c.reannounce)
		}
	}
}

// hungDialog is a dialog of a Kodi that shows the Cancel button, but does not answer updates.
type hungDialog struct{ release chan struct{} }

func (d hungDialog) Update(int, string, string) { <-d.release }
func (d hungDialog) Canceled() bool             { return true }
func (d hungDialog) Close()                     {}

func TestCancelDoesNotWaitForDialogUpdate(t *testing.T) {
	d := hungDialog{make(chan struct{})}
	defer close(d.release)
	go d.Update(0, "", "")

	stop := make(chan struct{})
	defer close(stop)
	select {
	case <-watchCanceled(d, stop):
	case <-time.After(5 * time.Second):
		t.Fatal("cancel is not seen while an update hangs")
	}
}

// Buffer closes its dialog when it finishes, and a closed dialog reports itself as canceled.
func TestFinishedDialogIsNotCanceled(t *testing.T) {
	stop := make(chan struct{})
	canceled := watchCanceled(hungDialog{}, stop)
	close(stop)
	select {
	case <-canceled:
		t.Fatal("a finished dialog is reported as canceled")
	case <-time.After(2 * cancelPollInterval):
	}
}
