package database

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/asdine/storm/v3"
	"github.com/asdine/storm/v3/q"
)

func TestMigrateLibraryItems(t *testing.T) {
	db, err := storm.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	{
		// Old schema, same name to use the same bucket
		type LibraryItem struct {
			ID        int `storm:"id"`
			MediaType int `storm:"index"`
			State     int `storm:"index"`
			ShowID    int `storm:"index"`
		}
		for _, li := range []LibraryItem{{ID: 10, MediaType: 0, State: 0}, {ID: 20, MediaType: 1, State: 1, ShowID: 20}} {
			if err := db.Save(&li); err != nil {
				t.Fatal(err)
			}
		}
	}

	if err := migrateLibraryItems(db); err != nil {
		t.Fatal(err)
	}
	if err := migrateLibraryItems(db); err != nil {
		t.Fatal(err)
	}

	var li LibraryItem
	if err := db.One("Key", LibraryItemKey(0, 10), &li); err != nil || li.ID != 10 || li.State != 0 {
		t.Fatalf("migrated movie: %+v, %v", li, err)
	}

	// A show with the same TMDB ID as a movie must not overwrite it
	if err := db.Save(&LibraryItem{Key: LibraryItemKey(1, 10), ID: 10, MediaType: 1, State: 1, ShowID: 10}); err != nil {
		t.Fatal(err)
	}
	if n, _ := db.Select(q.Eq("ID", 10)).Count(&LibraryItem{}); n != 2 {
		t.Fatalf("expected movie and show with ID 10, got %d", n)
	}
	if n, _ := db.Select(q.Eq("ID", 20), q.Eq("MediaType", 1), q.Eq("State", 1)).Count(&LibraryItem{}); n != 1 {
		t.Fatalf("migrated show not found by ID, got %d", n)
	}

	// Rows of episodes go, the others stay
	if err := db.Save(&LibraryItem{Key: LibraryItemKey(episodeType, 30), ID: 30, MediaType: episodeType, State: 1, ShowID: 10}); err != nil {
		t.Fatal(err)
	}
	if err := migrateLibraryItems(db); err != nil {
		t.Fatal(err)
	}
	var left []LibraryItem
	if err := db.All(&left); err != nil || len(left) != 3 || db.One("Key", LibraryItemKey(episodeType, 30), &li) == nil {
		t.Fatalf("after the episodes are dropped: %+v, %v", left, err)
	}
}

// A pack is linked to all its episodes, and a torrent is forgotten when the last of them has got another one.
func TestAddTorrentLink(t *testing.T) {
	d := newStorm(t)
	pack, other := strings.Repeat("a", 40), strings.Repeat("b", 40)
	check := func(step string, links map[int]string, metadata map[string]string) {
		t.Helper()
		if n, _ := d.db.Count(&TorrentAssignItem{}); n != len(links) {
			t.Errorf("%s: %d links, want %d", step, n, len(links))
		}
		for id, hash := range links {
			var ti TorrentAssignItem
			if err := d.db.One("TmdbID", id, &ti); err != nil || ti.InfoHash != hash {
				t.Errorf("%s: %d is linked to %q, %v", step, id, ti.InfoHash, err)
			}
		}
		for _, hash := range []string{pack, other} {
			var tm TorrentAssignMetadata
			if d.db.One("InfoHash", hash, &tm); string(tm.Metadata) != metadata[hash] {
				t.Errorf("%s: metadata of %.1s is %q, want %q", step, hash, tm.Metadata, metadata[hash])
			}
		}
	}

	if err := d.UpdateBTItem(pack, 1, "episode", nil, "", 9, 1, 1); err != nil {
		t.Fatal(err)
	}
	d.AddTorrentLink(pack, []byte("p"), false, 1, 2, 0)
	d.AddTorrentLink(pack, []byte("new"), false, 1, 2)
	check("pack", map[int]string{1: pack, 2: pack}, map[string]string{pack: "p"})
	d.AddTorrentLink(pack, []byte("new"), true, 1)
	check("forced", map[int]string{1: pack, 2: pack}, map[string]string{pack: "new"})
	d.AddTorrentLink(other, []byte("o"), false, 1)
	check("one replaced", map[int]string{1: other, 2: pack}, map[string]string{pack: "new", other: "o"})
	if item := d.GetBTItem(pack); item == nil || item.ID != 0 || item.ShowID != 0 || item.Season != 1 {
		t.Errorf("the replaced torrent still is the one of the episode: %+v", item)
	}
	d.AddTorrentLink(other, []byte("o"), false, 1, 2, 3)
	check("all replaced", map[int]string{1: other, 2: other, 3: other}, map[string]string{other: "o"})
}
