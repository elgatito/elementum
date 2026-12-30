package iptv

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/op/go-logging"
	bolt "go.etcd.io/bbolt"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/proxy"
	"github.com/elgatito/elementum/util"
	"github.com/elgatito/elementum/util/ident"
)

const (
	refreshEvery = 6 * time.Hour
	guideEvery   = 12 * time.Hour
	retryEvery   = 30 * time.Minute
	// MaxSize limits a playlist: the biggest ones, of providers with films, have tens of megabytes.
	MaxSize  = 64 << 20
	maxGuide = 512 << 20
)

// Source is a playlist or a TV guide the user added. Its content is kept next to the list, in a file named by its id.
type Source struct {
	ID      string
	Guide   bool // an XMLTV guide, else an M3U playlist
	Name    string
	Address string // http(s), a file on this computer, or "" for an uploaded one, which never updates
	Updated time.Time
	Error   string // of the last update; the content is then that of the one before

	tried    time.Time
	channels []Channel // of a playlist
}

var (
	log = logging.MustGetLogger("iptv")

	// ErrNotFound is returned for an unknown playlist.
	ErrNotFound = errors.New("no such playlist or guide")

	mu      sync.Mutex
	sources []Source
	matched = map[string]int{} // guide -> how many channels it has programmes for; a new map after each change of sources
	load    = sync.OnceFunc(loadAll)
)

func dir() string                  { return filepath.Join(config.Get().ProfilePath, "iptv") }
func contentFile(id string) string { return filepath.Join(dir(), id) }

func loadAll() {
	mu.Lock()
	defer mu.Unlock()
	matched = map[string]int{}
	data, err := os.ReadFile(filepath.Join(dir(), "sources.json"))
	if err != nil {
		return // none yet
	}
	if err := json.Unmarshal(data, &sources); err != nil {
		log.Errorf("Can't read the list of playlists: %s", err)
		return
	}
	for i := range sources {
		p, file := &sources[i], contentFile(sources[i].ID)
		if !p.Guide {
			p.parsePlaylist(file)
		} else if err := readGuide(file, func(*bolt.Cursor, *bolt.Bucket) {}); err != nil {
			log.Warningf("Can't read the guide %s, it will be updated: %s", p.Name, err)
			p.Updated = time.Time{}
		}
	}
}

// save writes the list, which can hold the providers' logins; mu is held.
func save(list []Source) error {
	data, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir(), 0700); err != nil {
		return err
	}
	return util.ReplaceFile(filepath.Join(dir(), "sources.json"), data, 0600, true)
}

// Sources returns the sources and guides in the order they were added.
func Sources() []Source {
	load()
	mu.Lock()
	defer mu.Unlock()
	return slices.Clone(sources)
}

// Count is the number of channels: of a playlist, or of the ones a guide has programmes for.
func (p Source) Count() int {
	if !p.Guide {
		return len(p.channels)
	}
	load()
	mu.Lock()
	list, known := slices.Clone(sources), matched // of the same moment
	n, ok := known[p.ID]
	mu.Unlock()
	if ok {
		return n
	}
	readGuides([]Source{p}, func(programmes *bolt.Cursor, names *bolt.Bucket) {
		for _, s := range list {
			for i := range s.channels {
				if findChannel(&s.channels[i], programmes, names) != nil {
					n++
				}
			}
		}
	})
	mu.Lock()
	defer mu.Unlock()
	known[p.ID] = n // nobody reads it if the sources have changed meanwhile
	return n
}

func isURL(source string) bool {
	u, err := url.Parse(source)
	return err == nil && isHTTP(u)
}

// Add stores a playlist or a guide from its address, or from text when it was uploaded. Nothing is stored when it can't be read.
func Add(ctx context.Context, p Source, text string) (Source, error) {
	load()
	p.ID, p.Updated = util.RandomString(16), time.Now()
	tmp, err := p.fetch(ctx, text)
	if err != nil {
		return p, err
	}
	defer os.Remove(tmp)
	if err := p.parse(tmp); err != nil {
		return p, err
	}
	if p.Name == "" {
		p.Name = cmp.Or(p.Host(), "IPTV")
	}
	mu.Lock()
	defer mu.Unlock()
	if err := replace(tmp, p.ID); err != nil {
		return p, err
	}
	list := append(slices.Clone(sources), p)
	if err := save(list); err != nil {
		return p, err
	}
	sources, matched = list, map[string]int{}
	return p, nil
}

// fetch saves the content to a temporary file; a guide can be too big for the memory.
func (p Source) fetch(ctx context.Context, text string) (string, error) {
	in, limit := io.Reader(strings.NewReader(text)), int64(MaxSize)
	if text == "" {
		wait := time.Minute
		if p.Guide {
			limit, wait = maxGuide, 5*time.Minute
		}
		ctx, cancel := context.WithTimeout(ctx, wait)
		defer cancel()
		r, err := read(ctx, p.Address)
		if err != nil {
			return "", err
		}
		defer r.Close()
		in = r
	}
	if err := os.MkdirAll(dir(), 0700); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(dir(), "*.tmp") // readable by the user only: it can hold the provider's login
	if err != nil {
		return "", err
	}
	n, err := io.Copy(f, io.LimitReader(in, limit+1))
	if err == nil && n > limit {
		err = errors.New("it is too big")
	}
	if err = cmp.Or(err, f.Close()); err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

// parse reads the fetched file. A guide's becomes its database.
func (p *Source) parse(file string) error {
	if p.Guide {
		db := file + ".db"
		defer os.Remove(db)
		if err := convertGuide(file, db, time.Now()); err != nil {
			return err
		}
		return os.Rename(db, file)
	}
	return p.parsePlaylist(file)
}

func (p *Source) parsePlaylist(file string) error {
	data, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	channels, err := parse(data)
	if err == nil {
		p.channels = channels
	}
	return err
}

// Host tells the source without the login an address can hold: its host, or the file's name.
func (p Source) Host() string {
	if u, err := url.Parse(p.Address); err == nil && isHTTP(u) {
		return u.Host
	}
	if p.Address == "" {
		return ""
	}
	return filepath.Base(p.Address)
}

// Remove deletes a playlist.
func Remove(id string) error {
	load()
	mu.Lock()
	defer mu.Unlock()
	i := slices.IndexFunc(sources, func(p Source) bool { return p.ID == id })
	if i < 0 {
		return ErrNotFound
	}
	list := slices.Delete(slices.Clone(sources), i, i+1)
	if err := save(list); err != nil {
		return err
	}
	sources, matched = list, map[string]int{}
	guideFiles.Lock()
	defer guideFiles.Unlock()
	os.Remove(contentFile(id))
	return nil
}

func replace(tmp, id string) error {
	guideFiles.Lock()
	defer guideFiles.Unlock()
	return os.Rename(tmp, contentFile(id))
}

// Refresh reads a playlist or a guide again. After a failure the old content stays, and the source tells the error.
func Refresh(ctx context.Context, id string) (Source, error) {
	list := Sources()
	i := slices.IndexFunc(list, func(p Source) bool { return p.ID == id })
	if i < 0 {
		return Source{}, ErrNotFound
	}
	fresh := list[i]
	if fresh.Address == "" {
		return fresh, nil
	}
	fresh.tried = time.Now()
	tmp, err := fresh.fetch(ctx, "")
	if err == nil {
		defer os.Remove(tmp)
		err = fresh.parse(tmp)
	}

	mu.Lock()
	defer mu.Unlock()
	i = slices.IndexFunc(sources, func(p Source) bool { return p.ID == id })
	if i < 0 {
		return Source{}, ErrNotFound // removed meanwhile
	}
	if err == nil {
		err = replace(tmp, id)
	}
	p := &sources[i]
	if err != nil {
		log.Warningf("Can't update %s: %s", p.Name, err)
		p.tried, p.Error = fresh.tried, err.Error()
	} else {
		fresh.Updated, fresh.Error = fresh.tried, ""
		*p, matched = fresh, map[string]int{}
	}
	if err := save(sources); err != nil {
		log.Errorf("Can't save the list of playlists: %s", err)
	}
	return *p, nil
}

// due tells whether the playlist should be read again: an address by its age, a file when it changed.
func due(p Source, now time.Time) bool {
	switch {
	case p.Address == "" || now.Sub(p.tried) < retryEvery:
		return false
	case isURL(p.Address) && p.Guide:
		return p.Error != "" || now.Sub(p.Updated) >= guideEvery
	case isURL(p.Address):
		return p.Error != "" || now.Sub(p.Updated) >= refreshEvery
	}
	st, err := os.Stat(p.Address)
	return err == nil && st.ModTime().After(p.Updated)
}

// RefreshHandler updates the sources until Elementum exits.
func RefreshHandler() {
	for {
		for _, p := range Sources() {
			if due(p, time.Now()) {
				Refresh(context.Background(), p.ID)
			}
		}
		time.Sleep(10 * time.Minute)
	}
}

// read opens a source. Its errors don't tell the address, which can hold a login.
func read(ctx context.Context, address string) (io.ReadCloser, error) {
	if !isURL(address) {
		// A device or a pipe could be endless.
		if st, err := os.Stat(address); err != nil || !st.Mode().IsRegular() {
			return nil, fmt.Errorf("no such file on the computer Elementum runs on: %s", filepath.Base(address))
		}
		return os.Open(address)
	}
	resp, err := request(ctx, Stream{URL: address}, "")
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("the server answered %s", resp.Status)
	}
	return resp.Body, nil
}

// request asks for a stream the way its playlist says.
func request(ctx context.Context, s Stream, byteRange string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.URL, nil)
	if err != nil {
		return nil, errors.New("invalid address")
	}
	req.Header.Set("User-Agent", cmp.Or(s.UserAgent, "Elementum/"+ident.GetCleanVersion()))
	if s.Referer != "" {
		req.Header.Set("Referer", s.Referer)
	}
	if byteRange != "" {
		req.Header.Set("Range", byteRange)
	}
	resp, err := proxy.GetClient().Do(req)
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err // without the address
	}
	return resp, err
}

// Group is a group of channels.
type Group struct {
	Name  string // "" for the channels without one
	Count int
}

// Groups lists the groups of a playlist (of all when id is ""), in the playlist's order.
func Groups(id string) []Group {
	var out []Group
	at := map[string]int{}
	for _, c := range Channels(id, nil, false) {
		names := c.Groups
		if len(names) == 0 {
			names = []string{""}
		}
		for _, g := range names {
			i, ok := at[g]
			if !ok {
				i = len(out)
				at[g] = i
				out = append(out, Group{Name: g})
			}
			out[i].Count++
		}
	}
	return out
}

// Channels lists the channels of a playlist (of all when id is "") and group (of all when nil), by number or by name.
func Channels(id string, group *string, byName bool) []*Channel {
	list, n := Sources(), 0
	for _, p := range list {
		n += len(p.channels)
	}
	out := make([]*Channel, 0, n)
	for _, p := range list {
		if id != "" && p.ID != id {
			continue
		}
		for i := range p.channels {
			if c := &p.channels[i]; group == nil || slices.Contains(c.Groups, *group) || (*group == "" && len(c.Groups) == 0) {
				out = append(out, c)
			}
		}
	}
	if !byName {
		slices.SortStableFunc(out, func(a, b *Channel) int { return a.Number - b.Number })
		return out
	}
	names := make(map[*Channel]string, len(out))
	for _, c := range out {
		names[c] = strings.ToLower(c.Name)
	}
	slices.SortStableFunc(out, func(a, b *Channel) int { return strings.Compare(names[a], names[b]) })
	return out
}
