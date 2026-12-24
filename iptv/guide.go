package iptv

import (
	"bufio"
	"compress/gzip"
	"encoding/xml"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/net/html/charset"
)

// guideDays is how far ahead programmes are kept.
// shortcut: they are in memory, 200-300 MB for 3000 channels that have a guide with long texts; move them to the database if that is too much somewhere.
const guideDays = 3

// Programme is a part of a channel's schedule.
type Programme struct {
	Start, Stop time.Time
	Title, Text string
}

// guide has the programmes of the channels that are in the playlists.
type guide struct {
	programmes map[string][]Programme // by the guide's channel id, in lower case
	ids        map[string]string      // by plain name
}

// wanted is what the playlists' channels are called.
type wanted struct{ ids, names map[string]bool }

var (
	errNoGuide = errors.New("this is not a TV guide in XMLTV format")

	guidesMu   sync.Mutex // one reading at a time
	guidesRead atomic.Int64

	spaces = strings.NewReplacer(" ", "", "_", "", "\u00a0", "")
)

// plain makes names comparable: "Channel_One" and "channel one" are the same.
func plain(name string) string {
	return strings.ToLower(spaces.Replace(name))
}

func wantedChannels() wanted {
	w := wanted{map[string]bool{}, map[string]bool{}}
	for _, c := range Channels("", nil, false) {
		w.ids[c.guideID], w.names[plain(c.Name)], w.names[plain(c.guideName)] = true, true, true
	}
	delete(w.ids, "")
	delete(w.names, "")
	return w
}

// readGuides takes the programmes from the saved guides again, for playlists that changed and days that passed.
func readGuides() {
	guidesMu.Lock()
	defer guidesMu.Unlock()
	guidesRead.Store(time.Now().Unix())
	for _, p := range Sources() {
		if !p.Guide {
			continue
		}
		if err := p.parse(contentFile(p.ID)); err != nil {
			log.Warningf("Can't read the guide %s: %s", p.Name, err)
			continue
		}
		mu.Lock()
		// not when it was removed or updated meanwhile
		if i := slices.IndexFunc(sources, func(s Source) bool { return s.ID == p.ID && s.Updated.Equal(p.Updated) }); i >= 0 {
			sources[i].guide = p.guide
		}
		mu.Unlock()
	}
}

// parseGuide reads an XMLTV file, also a gzipped one, piece by piece: they have hundreds of megabytes.
func parseGuide(file string, want wanted, now time.Time) (*guide, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	in := bufio.NewReaderSize(f, 1<<20)
	var r io.Reader = in
	if magic, _ := in.Peek(2); string(magic) == "\x1f\x8b" {
		if r, err = gzip.NewReader(in); err != nil {
			return nil, err
		}
	}
	d := xml.NewDecoder(io.LimitReader(r, 4<<30)) // a small file can unpack to an endless one
	d.CharsetReader = charset.NewReaderLabel
	d.Strict = false

	g := &guide{map[string][]Programme{}, map[string]string{}}
	keep, known := map[string]bool{}, false
	for {
		token, err := d.Token()
		if err == io.EOF {
			break
		} else if err != nil {
			if !known {
				return nil, errNoGuide
			}
			return nil, errors.New("the guide is damaged or incomplete")
		}
		el, ok := token.(xml.StartElement)
		if !ok {
			continue
		}
		switch el.Name.Local {
		case "tv":
			known = true
		case "channel":
			var c struct {
				Names []string `xml:"display-name"`
			}
			id := strings.ToLower(attr(el, "id"))
			if err := d.DecodeElement(&c, &el); err != nil {
				return nil, errors.New("the guide is damaged or incomplete")
			}
			keep[id] = keep[id] || want.ids[id]
			for _, n := range c.Names {
				if n = plain(strings.TrimSpace(n)); want.names[n] {
					keep[id] = true
					if _, ok := g.ids[n]; !ok {
						g.ids[n] = id
					}
				}
			}
		case "programme":
			id := strings.ToLower(attr(el, "channel"))
			start, ok := xmltvTime(attr(el, "start"))
			stop, _ := xmltvTime(attr(el, "stop")) // optional
			if !ok || !(keep[id] || want.ids[id]) || start.After(now.AddDate(0, 0, guideDays)) || start.Before(now.AddDate(0, 0, -1)) {
				if err := d.Skip(); err != nil {
					return nil, errors.New("the guide is damaged or incomplete")
				}
				continue
			}
			var p struct {
				Titles []string `xml:"title"`
				Texts  []string `xml:"desc"`
			}
			if err := d.DecodeElement(&p, &el); err != nil {
				return nil, errors.New("the guide is damaged or incomplete")
			}
			if len(p.Titles) > 0 {
				text := ""
				if len(p.Texts) > 0 {
					text = shorten(strings.TrimSpace(p.Texts[0]), 300)
				}
				g.programmes[id] = append(g.programmes[id], Programme{start, stop, strings.TrimSpace(p.Titles[0]), text})
			}
		}
	}
	if !known {
		return nil, errNoGuide
	}
	for id, list := range g.programmes {
		slices.SortStableFunc(list, func(a, b Programme) int { return a.Start.Compare(b.Start) })
		out := list[:0]
		for i, p := range list {
			if i+1 < len(list) && (p.Stop.IsZero() || p.Stop.After(list[i+1].Start)) {
				p.Stop = list[i+1].Start // unknown, or they overlap
			}
			if p.Stop.After(p.Start) { // also drops the first of two at the same time
				out = append(out, p)
			}
		}
		g.programmes[id] = slices.Clip(out)
	}
	return g, nil
}

func attr(el xml.StartElement, name string) string {
	for _, a := range el.Attr {
		if a.Name.Local == name {
			return a.Value
		}
	}
	return ""
}

// xmltvTime reads "20261224183000 +0100"; seconds, minutes and the zone (then UTC) may be missing.
func xmltvTime(s string) (time.Time, bool) {
	digits, zone, _ := strings.Cut(strings.TrimSpace(s), " ")
	if len(digits) < 8 || len(digits) > 14 {
		return time.Time{}, false
	}
	digits += "000000"[len(digits)-8:]
	if zone = strings.TrimSpace(zone); zone == "" || zone == "UTC" || zone == "GMT" || zone == "Z" {
		zone = "+0000"
	}
	t, err := time.Parse("20060102150405 -0700", digits+" "+zone)
	return t, err == nil
}

func shorten(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// find returns the whole schedule of a channel, without its shift.
func (g *guide) find(c Channel) []Programme {
	if g == nil {
		return nil // not read yet
	}
	if list := g.programmes[c.guideID]; c.guideID != "" && len(list) > 0 {
		return list
	}
	for _, name := range []string{c.guideName, c.Name} {
		if id, ok := g.ids[plain(name)]; ok && len(g.programmes[id]) > 0 {
			return g.programmes[id]
		}
	}
	return nil
}

// Schedule tells what a channel shows from one time to another, and at least what is on at the first and what is next.
// The first guide that knows the channel is taken.
func Schedule(sources []Source, c Channel, from, to time.Time) []Programme {
	for _, s := range sources {
		list := s.guide.find(c)
		if len(list) == 0 {
			continue
		}
		i, _ := slices.BinarySearchFunc(list, from.Add(-c.shift), func(p Programme, t time.Time) int {
			if p.Stop.After(t) {
				return 1
			}
			return -1
		})
		var out []Programme
		for _, p := range list[i:] {
			p.Start, p.Stop = p.Start.Add(c.shift), p.Stop.Add(c.shift)
			if len(out) >= 2 && !p.Start.Before(to) {
				break
			}
			out = append(out, p)
		}
		return out
	}
	return nil
}
