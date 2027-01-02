package iptv

import (
	"bufio"
	"bytes"
	"cmp"
	"compress/gzip"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	bolt "go.etcd.io/bbolt"
	"golang.org/x/net/html/charset"

	"github.com/elgatito/elementum/database"
)

// Programme is a part of a channel's schedule.
type Programme struct {
	Start, Stop time.Time
	Title, Text string
}

// guideFill is how full the pages of a guide are. Nothing is added later, and half full ones make a file of twice the size.
const guideFill = 0.9

// A guide is kept on disk, as a database that is open only while a request reads it: they have hundreds of thousands
// of programmes, and most of the time nobody watches TV.
var (
	programmesBucket = []byte("programmes") // channel id + 0 + start -> stop, title + 0 + text; the times are unix seconds
	namesBucket      = []byte("names")      // plain name of a channel -> its id

	errNoGuide      = errors.New("this is not a TV guide in XMLTV format")
	errGuideDamaged = errors.New("the guide is damaged or incomplete")

	// guideFiles is held while a guide's file is read, and exclusively while it is replaced: Windows can't replace an open file.
	guideFiles sync.RWMutex

	spaces = strings.NewReplacer(" ", "", "_", "", "\u00a0", "")
)

// plain makes names comparable: "Channel_One" and "channel one" are the same.
func plain(name string) string {
	return strings.ToLower(spaces.Replace(name))
}

func programmeKey(id string, start int64) []byte {
	return binary.BigEndian.AppendUint64(append([]byte(id), 0), uint64(start))
}

// convertGuide turns an XMLTV file, also a gzipped one, into a guide's database. It goes piece by piece: unpacked they
// have hundreds of megabytes. Programmes of the past are left out.
func convertGuide(file, out string, now time.Time) (err error) {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	in := bufio.NewReaderSize(f, 1<<20)
	var r io.Reader = in
	if magic, _ := in.Peek(2); string(magic) == "\x1f\x8b" {
		if r, err = gzip.NewReader(in); err != nil {
			return err
		}
	}
	d := xml.NewDecoder(io.LimitReader(r, 4<<30)) // a small file can unpack to an endless one
	d.CharsetReader = charset.NewReaderLabel
	d.Strict = false

	db, err := bolt.Open(out, 0600, &bolt.Options{NoSync: true, NoGrowSync: true, NoFreelistSync: true, FreelistType: bolt.FreelistMapType})
	if err != nil {
		return err
	}
	defer func() { err = cmp.Or(err, db.Close()) }()
	tx, err := db.Begin(true)
	if err != nil {
		return err
	}
	defer func() { tx.Rollback() }() // does nothing after a commit
	programmes, err := tx.CreateBucket(programmesBucket)
	if err != nil {
		return err
	}
	programmes.FillPercent = guideFill
	type name struct{ name, id string }
	var names []name
	known, pending, first := false, 0, now.AddDate(0, 0, -1)
	for {
		token, err := d.Token()
		if err == io.EOF {
			break
		} else if err != nil {
			if !known {
				return errNoGuide
			}
			return errGuideDamaged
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
			if d.DecodeElement(&c, &el) != nil {
				return errGuideDamaged
			}
			for _, n := range c.Names {
				if n = plain(strings.TrimSpace(n)); n != "" {
					names = append(names, name{n, strings.ToLower(attr(el, "id"))})
				}
			}
		case "programme":
			start, ok := xmltvTime(attr(el, "start"))
			if !ok || start.Before(first) {
				if d.Skip() != nil {
					return errGuideDamaged
				}
				continue
			}
			var p struct {
				Titles []string `xml:"title"`
				Texts  []string `xml:"desc"`
			}
			if d.DecodeElement(&p, &el) != nil {
				return errGuideDamaged
			}
			if len(p.Titles) == 0 {
				continue
			}
			value := make([]byte, 8, 256)
			if stop, ok := xmltvTime(attr(el, "stop")); ok { // it may be missing
				binary.BigEndian.PutUint64(value, uint64(stop.Unix()))
			}
			value = append(append(value, strings.TrimSpace(p.Titles[0])...), 0)
			if len(p.Texts) > 0 {
				value = append(value, shorten(strings.TrimSpace(p.Texts[0]), 1000)...)
			}
			if err := programmes.Put(programmeKey(strings.ToLower(attr(el, "channel")), start.Unix()), value); err != nil {
				return err
			}
			if pending++; pending == 10000 { // what isn't committed is in memory
				pending = 0
				if err := tx.Commit(); err != nil {
					return err
				}
				if tx, err = db.Begin(true); err != nil {
					return err
				}
				programmes = tx.Bucket(programmesBucket)
				programmes.FillPercent = guideFill
			}
		}
	}
	if !known {
		return errNoGuide
	}
	byName, err := tx.CreateBucket(namesBucket)
	if err != nil {
		return err
	}
	c := programmes.Cursor()
	for _, n := range names { // several channels can have one name: the first with programmes is taken
		if k, _ := c.Seek(append([]byte(n.id), 0)); bytes.HasPrefix(k, append([]byte(n.id), 0)) && byName.Get([]byte(n.name)) == nil {
			if err := byName.Put([]byte(n.name), []byte(n.id)); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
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

// readGuides calls f with each guide, in the order they were added. One that can't be read is left out.
func readGuides(sources []Source, f func(programmes *bolt.Cursor, names *bolt.Bucket)) {
	for _, s := range sources {
		if !s.Guide {
			continue
		}
		if err := readGuide(contentFile(s.ID), f); err != nil {
			log.Warningf("Can't read the guide %s: %s", s.Name, err)
		}
	}
}

func readGuide(file string, f func(programmes *bolt.Cursor, names *bolt.Bucket)) error {
	guideFiles.RLock()
	defer guideFiles.RUnlock()
	if _, err := os.Stat(file); err != nil {
		return err // Open would make a new one
	}
	// After a power cut a part of the file can be missing
	return database.Guard(func() error {
		db, err := bolt.Open(file, 0600, &bolt.Options{ReadOnly: true, Timeout: 5 * time.Second})
		if err != nil {
			return err
		}
		defer db.Close()
		return db.View(func(tx *bolt.Tx) error {
			p, n := tx.Bucket(programmesBucket), tx.Bucket(namesBucket)
			if p == nil || n == nil {
				return errGuideDamaged
			}
			f(p.Cursor(), n)
			return nil
		})
	})
}

// findChannel returns what the keys of a channel's programmes begin with, or nil when the guide has none.
func findChannel(c *Channel, programmes *bolt.Cursor, names *bolt.Bucket) []byte {
	ids := []string{c.guideID}
	for _, name := range []string{c.guideName, c.Name} {
		if name = plain(name); name != "" {
			ids = append(ids, string(names.Get([]byte(name))))
		}
	}
	for _, id := range ids {
		if id == "" {
			continue
		}
		prefix := append([]byte(id), 0)
		if k, _ := programmes.Seek(prefix); bytes.HasPrefix(k, prefix) {
			return prefix
		}
	}
	return nil
}

// Schedules tells what the channels show from one time to another, and at least what is on at the first and what is
// next. The first guide that knows a channel is taken.
func Schedules(sources []Source, channels []*Channel, from, to time.Time) [][]Programme {
	out := make([][]Programme, len(channels))
	readGuides(sources, func(programmes *bolt.Cursor, names *bolt.Bucket) {
		for i, c := range channels {
			if len(out[i]) == 0 {
				if prefix := findChannel(c, programmes, names); prefix != nil {
					out[i] = schedule(programmes, prefix, c.shift, from, to)
				}
			}
		}
	})
	return out
}

func schedule(c *bolt.Cursor, prefix []byte, shift time.Duration, from, to time.Time) (out []Programme) {
	from, to = from.Add(-shift), to.Add(-shift)
	start := func(k []byte) time.Time {
		return time.Unix(int64(binary.BigEndian.Uint64(k[len(prefix):])), 0)
	}
	valid := func(k []byte) bool { return bytes.HasPrefix(k, prefix) && len(k) == len(prefix)+8 }

	// The programme that is on at `from` is the one before the first that starts later.
	id := string(prefix[:len(prefix)-1])
	c.Seek(programmeKey(id, from.Unix()+1))
	k, v := c.Prev()
	if !valid(k) {
		k, v = c.Seek(prefix)
	}
	for valid(k) {
		p := Programme{Start: start(k), Stop: time.Unix(int64(binary.BigEndian.Uint64(v)), 0)}
		title, text, _ := bytes.Cut(v[8:], []byte{0})
		p.Title, p.Text = string(title), string(text)
		k, v = c.Next()
		if valid(k) && (p.Stop.Unix() == 0 || p.Stop.After(start(k))) {
			p.Stop = start(k) // unknown, or they overlap
		}
		if !p.Stop.After(from) || !p.Stop.After(p.Start) {
			continue
		}
		if len(out) >= 2 && !p.Start.Before(to) {
			break
		}
		p.Start, p.Stop = p.Start.Add(shift), p.Stop.Add(shift)
		out = append(out, p)
	}
	return out
}
