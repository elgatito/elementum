package bittorrent

import (
	"strconv"
	"sync"
	"testing"

	"github.com/elgatito/elementum/database"
)

func TestQueueConcurrentAccess(t *testing.T) {
	q := NewQueue(nil)
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(2)
		go func(i int) {
			defer wg.Done()
			tr := &Torrent{infoHash: strconv.Itoa(i)}
			q.Add(tr)
			q.Delete(tr)
		}(i)
		go func() {
			defer wg.Done()
			seen := map[string]bool{}
			for _, tr := range q.All() {
				if seen[tr.InfoHash()] {
					t.Errorf("duplicate torrent %s in snapshot", tr.InfoHash())
				}
				seen[tr.InfoHash()] = true
			}
		}()
	}
	wg.Wait()

	if n := len(q.All()); n != 0 {
		t.Fatalf("expected empty queue, got %d", n)
	}
}

// Playback takes a negative ID for none, and the torrent of a search was not found again by its ID.
func TestSearchID(t *testing.T) {
	s := &Service{}
	s.q = NewQueue(s)
	tor := &Torrent{DBItem: &database.BTItem{}}
	s.q.torrents = append(s.q.torrents, tor)
	for i := range 1000 {
		tor.DBItem.Query = strconv.Itoa(i)
		id := SearchID(tor.DBItem.Query)
		if n, err := strconv.Atoi(id); err != nil || n < 0 || s.HasTorrentByFakeID(id) != tor {
			t.Fatalf("%q: %s", tor.DBItem.Query, id)
		}
	}
}
