// Package iptv keeps the user's IPTV playlists and relays their channels.
package iptv

import (
	"bytes"
	"errors"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Channel is one entry of a playlist.
type Channel struct {
	Number int
	Name   string
	Logo   string
	Groups []string // empty for a channel without a group
	Stream Stream

	// How a guide names the channel, and by how much its times differ.
	guideID, guideName string
	shift              time.Duration
}

// Stream is an address with the headers its server wants.
type Stream struct {
	URL       string `json:"u"`
	UserAgent string `json:"a,omitempty"`
	Referer   string `json:"r,omitempty"`
}

var (
	attrRe = regexp.MustCompile(`([\w-]+)="([^"]*)"`)

	errNoChannels = errors.New("no channels found: it is not an M3U playlist, or it has no http(s) channels")
	errOneStream  = errors.New("this is the address of one stream, not of a playlist")
)

// parse reads an M3U playlist. Channels that are not http(s) are left out: the relay can't play them.
func parse(data []byte) ([]Channel, error) {
	if bytes.Contains(data, []byte("#EXT-X-TARGETDURATION")) || bytes.Contains(data, []byte("#EXT-X-STREAM-INF")) {
		return nil, errOneStream
	}
	var out []Channel
	var cur Channel
	number := 0
	for line := range strings.Lines(strings.TrimPrefix(strings.ToValidUTF8(string(data), "?"), "\ufeff")) {
		line = strings.TrimSpace(line)
		key, value, _ := strings.Cut(line, ":")
		switch {
		case line == "":
		case key == "#EXTINF":
			cur = Channel{}
			for _, m := range attrRe.FindAllStringSubmatch(value, -1) {
				v := strings.TrimSpace(m[2])
				switch strings.ToLower(m[1]) {
				case "tvg-chno", "channel-number":
					cur.Number, _ = strconv.Atoi(v)
				case "tvg-logo":
					cur.Logo = v
				case "tvg-id":
					cur.guideID = strings.ToLower(v)
				case "tvg-name":
					cur.Name, cur.guideName = v, v
				case "tvg-shift":
					h, _ := strconv.ParseFloat(v, 64)
					cur.shift = time.Duration(h * float64(time.Hour))
				case "group-title":
					cur.Groups = groups(v)
				}
			}
			if _, name, _ := strings.Cut(attrRe.ReplaceAllString(value, ""), ","); strings.TrimSpace(name) != "" {
				cur.Name = strings.TrimSpace(name)
			}
		case key == "#EXTGRP" && len(cur.Groups) == 0:
			cur.Groups = groups(value)
		case key == "#EXTVLCOPT":
			switch opt, v, _ := strings.Cut(value, "="); opt {
			case "http-user-agent":
				cur.Stream.UserAgent = v
			case "http-referrer":
				cur.Stream.Referer = v
			}
		case strings.HasPrefix(line, "#"):
		default:
			// Kodi's way to give headers: url|User-Agent=...&Referer=...
			address, headers, _ := strings.Cut(line, "|")
			if q, err := url.ParseQuery(headers); err == nil {
				for k := range q {
					switch strings.ToLower(k) {
					case "user-agent":
						cur.Stream.UserAgent = q.Get(k)
					case "referer":
						cur.Stream.Referer = q.Get(k)
					}
				}
			}
			// Like Kodi's IPTV client: a channel without a number follows the one before it.
			if cur.Number <= 0 {
				cur.Number = number + 1
			}
			number = cur.Number
			if u, err := url.Parse(address); err == nil && isHTTP(u) {
				cur.Stream.URL = address
				if cur.Name == "" {
					cur.Name = path.Base(u.Path)
				}
				out = append(out, cur)
			}
			cur = Channel{}
		}
	}
	if len(out) == 0 {
		return nil, errNoChannels
	}
	return out, nil
}

func groups(s string) (out []string) {
	for g := range strings.SplitSeq(s, ";") {
		if g = strings.TrimSpace(g); g != "" {
			out = append(out, g)
		}
	}
	return
}

func isHTTP(u *url.URL) bool { return (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" }
