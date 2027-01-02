package iptv

import (
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/elgatito/elementum/config"
)

const sample = "\ufeff#EXTM3U x-tvg-url=\"http://epg\"\r\n" +
	`#EXTINF:-1 tvg-id="a" tvg-logo="http://logo/a.png" group-title="News;World",One, the first` + "\r\n" +
	"#EXTVLCOPT:http-user-agent=Box/1\r\nhttp://tv.example/a.m3u8\r\n" +
	`#EXTINF:-1 tvg-chno="10" group-title="Films, HD",Ten` + "\nhttp://tv.example/live/user/pass/10|Referer=http%3A%2F%2Fr%2F\n" +
	"#EXTINF:-1,after ten\n#EXTGRP:News\nhttps://tv.example/b.ts\n" +
	"#EXTINF:-1,multicast\nudp://@239.0.0.1:1234\n"

func TestParse(t *testing.T) {
	got, err := parse([]byte(sample))
	if err != nil || len(got) != 3 {
		t.Fatalf("%v, %v", got, err)
	}
	a, b, c := got[0], got[1], got[2]
	if a.Number != 1 || a.Name != "One, the first" || a.Logo != "http://logo/a.png" || strings.Join(a.Groups, "|") != "News|World" || a.Stream != (Stream{URL: "http://tv.example/a.m3u8", UserAgent: "Box/1"}) {
		t.Errorf("first: %+v", a)
	}
	if b.Number != 10 || b.Groups[0] != "Films, HD" || b.Name != "Ten" || b.Stream != (Stream{URL: "http://tv.example/live/user/pass/10", Referer: "http://r/"}) {
		t.Errorf("second: %+v", b)
	}
	if c.Number != 11 || c.Groups[0] != "News" || c.Stream.UserAgent != "" {
		t.Errorf("third: %+v", c)
	}
	for text, want := range map[string]error{"<html>": errNoChannels, "#EXTM3U\n#EXT-X-TARGETDURATION:6\n#EXTINF:6,\na.ts": errOneStream} {
		if _, err := parse([]byte(text)); err != want {
			t.Errorf("%q: %v", text, err)
		}
	}
}

func TestAttributes(t *testing.T) {
	for text, want := range map[string]string{
		`-1 a="1" b-c="x, y",Name`:      `a=1|b-c=x, y|Name`,
		`-1 a="1",Name, the "2nd"`:      `a=1|Name, the "2nd"`,
		`-1,Name a="1" more`:            `a=1|Name  more`, // attributes after the name are no part of it
		`-1 группа="й" ="no" a="1",Имя`: `a=1|Имя`,
		`-1 a="not closed,Name`:         `Name`,
		`-1 a=""b="2"`:                  `a=|b=2|`,
		``:                              ``,
	} {
		var got []string
		name := attributes(text, func(k, v string) { got = append(got, k+"="+v) })
		if got := strings.Join(append(got, name), "|"); got != want {
			t.Errorf("%s: %q, want %q", text, got, want)
		}
	}
}

func TestSources(t *testing.T) {
	was := config.Get().ProfilePath
	config.Get().ProfilePath = t.TempDir()
	defer func() { config.Get().ProfilePath, sources = was, nil }()
	text, status := sample, http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		io.WriteString(w, text)
	}))
	defer srv.Close()

	p, err := Add(context.Background(), Source{Address: srv.URL + "/get?password=secret"}, "")
	if err != nil || p.Count() != 3 || strings.Contains(p.Name+p.Host(), "secret") {
		t.Fatalf("%+v, %v", p, err)
	}
	news := "News"
	if l := Channels("", &news, true); len(l) != 2 || l[0].Name != "after ten" {
		t.Errorf("group by name: %+v", l)
	}
	if g := Groups(p.ID); len(g) != 3 || g[0] != (Group{"News", 2}) {
		t.Errorf("groups: %+v", g)
	}

	status = http.StatusForbidden
	if p, _ = Refresh(context.Background(), p.ID); p.Error == "" || p.Count() != 3 {
		t.Errorf("a failed update must keep the channels: %+v", p)
	}
	status, text = http.StatusOK, "#EXTM3U\n#EXTINF:-1,New\nhttp://tv.example/n\n"
	if p, _ = Refresh(context.Background(), p.ID); p.Error != "" || p.Count() != 1 {
		t.Errorf("update: %+v", p)
	}

	sources = nil
	loadAll() // as after a restart
	if l := Sources(); len(l) != 1 || l[0].Count() != 1 || l[0].Address != p.Address {
		t.Fatalf("saved: %+v", l)
	}
	if err := Remove(p.ID); err != nil || len(Sources()) != 0 {
		t.Errorf("remove: %v", err)
	}
	if left, _ := filepath.Glob(filepath.Join(dir(), "*")); len(left) != 1 {
		t.Errorf("left: %v", left)
	}
}

func TestDue(t *testing.T) {
	now := time.Now()
	file := filepath.Join(t.TempDir(), "a.m3u")
	os.WriteFile(file, []byte(sample), 0600)
	for name, c := range map[string]struct {
		p    Source
		want bool
	}{
		"fresh":        {Source{Address: "http://a/b", Updated: now.Add(-time.Hour)}, false},
		"old":          {Source{Address: "http://a/b", Updated: now.Add(-7 * time.Hour)}, true},
		"just tried":   {Source{Address: "http://a/b", Updated: now.Add(-7 * time.Hour), tried: now}, false},
		"uploaded":     {Source{Updated: now.Add(-7 * time.Hour)}, false},
		"changed file": {Source{Address: file, Updated: now.Add(-time.Hour)}, true},
		"guide":        {Source{Guide: true, Address: "http://a/b", Updated: now.Add(-7 * time.Hour)}, false},
		"same file":    {Source{Address: file, Updated: now.Add(time.Hour)}, false},
	} {
		if due(c.p, now) != c.want {
			t.Error(name)
		}
	}
}

func TestRelay(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.UserAgent() != "Box/1" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		switch r.URL.Path {
		case "/start":
			http.Redirect(w, r, "/hls/list.m3u8", http.StatusFound)
		case "/hls/list.m3u8":
			w.Header().Set("Content-Type", "text/plain")
			io.WriteString(w, "#EXTM3U\n#EXT-X-KEY:METHOD=AES-128,URI=\"key.php?a=1\",IV=0x1\n#EXTINF:6,\nseg/1.ts?token=secret\n")
		case "/hls/seg/1.ts":
			http.ServeContent(w, r, "", time.Time{}, strings.NewReader("G123456789"))
		}
	}))
	defer srv.Close()
	get := func(link, byteRange string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		if byteRange != "" {
			r.Header.Set("Range", byteRange)
		}
		w := httptest.NewRecorder()
		token, _, _ := strings.Cut(link, "/")
		if !Relay(w, r, token) {
			t.Fatalf("refused %s", link)
		}
		return w
	}
	first := Stream{URL: srv.URL + "/start", UserAgent: "Box/1"}
	w := get(first.Link(), "")
	lines := strings.Split(w.Body.String(), "\n")
	if w.Header().Get("Content-Type") != hlsType || len(lines) < 4 || strings.Contains(w.Body.String(), "secret") {
		t.Fatalf("%v %s", w.Header(), w.Body)
	}
	if !strings.Contains(lines[1], `URI="../`) || !strings.HasSuffix(lines[1], `/live.php",IV=0x1`) || !strings.HasSuffix(lines[3], "/live.ts") {
		t.Errorf("links: %s", w.Body)
	}
	if again := get(first.Link(), "").Body.String(); again != w.Body.String() {
		t.Error("the links changed when the list was read again")
	}
	seg := strings.TrimPrefix(lines[3], "../")
	if w := get(seg, "bytes=0-3"); w.Code != http.StatusPartialContent || w.Body.String() != "G123" || w.Header().Get("Content-Type") != "video/mp2t" {
		t.Errorf("part: %d %v %q", w.Code, w.Header(), w.Body)
	}
	if w := get(Stream{URL: srv.URL + "/start"}.Link(), ""); w.Code != http.StatusForbidden {
		t.Errorf("without its header: %d", w.Code)
	}
	for _, token := range []string{"", "abc", "A" + seg[1:strings.Index(seg, "/")], strings.Repeat("A", 80)} {
		if token != seg[:strings.Index(seg, "/")] && Relay(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil), token) {
			t.Errorf("accepted %q", token)
		}
	}
}

func TestGuide(t *testing.T) {
	was := config.Get().ProfilePath
	config.Get().ProfilePath = t.TempDir()
	defer func() { config.Get().ProfilePath, sources = was, nil }()
	ctx := context.Background()
	m3u := "#EXTM3U\n#EXTINF:-1 tvg-id=\"One.TV\",Первый\nhttp://a/1\n#EXTINF:-1 tvg-id=\"one.tv\" tvg-shift=\"2\",Later\nhttp://a/2\n#EXTINF:-1,Channel_Two\nhttp://a/3\n#EXTINF:-1,None\nhttp://a/4\n"
	if _, err := Add(ctx, Source{Name: "list"}, m3u); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Hour)
	at := func(h int) string { return now.Add(time.Duration(h) * time.Hour).UTC().Format("20060102150405 +0000") }
	show := func(ch string, from int, stop, title string) string {
		return `<programme start="` + at(from) + `"` + stop + ` channel="` + ch + `"><title>` + title + `</title><title lang="en">other</title><desc>About &amp; more</desc></programme>`
	}
	text := `<?xml version="1.0" encoding="UTF-8"?><!DOCTYPE tv SYSTEM "xmltv.dtd"><tv><channel id="one.tv"><display-name>1</display-name></channel><channel id="2"><display-name>Two</display-name><display-name>channel two</display-name></channel>` +
		show("one.tv", 1, "", "B") + show("one.tv", 0, "", "A") + show("one.tv", 5, ` stop="`+at(6)+`"`, "C") + show("one.tv", 100, ` stop="`+at(101)+`"`, "far") + show("one.tv", -90, ` stop="`+at(-89)+`"`, "past") +
		show("2", 0, ` stop="`+at(3)+`"`, "X") + show("3", 0, ` stop="`+at(3)+`"`, "nobody's") + `</tv>`
	var zipped strings.Builder
	z := gzip.NewWriter(&zipped)
	io.WriteString(z, text)
	z.Close()
	file := filepath.Join(t.TempDir(), "guide.xml.gz")
	os.WriteFile(file, []byte(zipped.String()), 0600)
	g, err := Add(ctx, Source{Guide: true, Address: file}, "")
	if err != nil || g.Count() != 3 {
		t.Fatalf("%+v, %v", g, err)
	}

	titles := func(n int, from, to time.Duration) string {
		var out []string
		for _, p := range Schedules(Sources(), Channels("", nil, false)[n:n+1], now.Add(from), now.Add(to))[0] {
			out = append(out, p.Title)
		}
		return strings.Join(out, " ")
	}
	for _, c := range []struct {
		n        int
		from, to time.Duration
		want     string
	}{
		{0, 30 * time.Minute, 0, "A B"},              // now and next
		{0, time.Hour, 0, "B C"},                     // exactly at the change
		{0, 90 * time.Minute, 10 * time.Hour, "B C"}, //
		{1, 150 * time.Minute, 0, "A B"},             // shifted by two hours
		{2, time.Hour, 0, "X"},                       // by name
		{2, 4 * time.Hour, 5 * time.Hour, ""},        // after the last one
		{0, 99 * time.Hour, 0, "far"},                // days ahead
		{0, -80 * time.Hour, 0, "A B"},               // the past is not kept
		{3, 0, time.Hour, ""},                        // not in the guide
	} {
		if got := titles(c.n, c.from, c.to); got != c.want {
			t.Errorf("channel %d at %s: %q, want %q", c.n, c.from, got, c.want)
		}
	}
	if p := Schedules(Sources(), Channels("", nil, false)[:1], now, now)[0][0]; !p.Stop.Equal(now.Add(time.Hour)) || p.Text != "About & more" {
		t.Errorf("first: %+v", p)
	}
	for _, bad := range []string{m3u, "<html><body>login</body></html>"} {
		if _, err := Add(ctx, Source{Guide: true}, bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}

	// A restart, and a playlist that comes after its guide.
	sources = nil
	loadAll()
	if got := titles(0, 30*time.Minute, 0); got != "A B" {
		t.Errorf("after a restart: %q", got)
	}
	Add(ctx, Source{Name: "more"}, "#EXTM3U\n#EXTINF:-1 tvg-id=\"3\",Three\nhttp://a/5\n")
	if left, _ := filepath.Glob(filepath.Join(dir(), "*.*")); len(left) != 1 { // only sources.json
		t.Errorf("left: %v", left)
	}
	if got := titles(1, 0, 0); got != "nobody's" { // number 1 of the second list
		t.Errorf("new playlist: %q", got)
	}
	if n := Sources()[1].Count(); n != 4 {
		t.Errorf("the guide has programmes for %d channels, want 4: the new playlist's too", n)
	}
}

func TestXmltvTime(t *testing.T) {
	for in, want := range map[string]string{"20261224183000 +0100": "2026-12-24T17:30:00Z", "202612241830": "2026-12-24T18:30:00Z", "20261224": "2026-12-24T00:00:00Z", "x": "", "2026122418300099": ""} {
		got := ""
		if at, ok := xmltvTime(in); ok {
			got = at.UTC().Format(time.RFC3339)
		}
		if got != want {
			t.Errorf("%s: %s", in, got)
		}
	}
}

func TestDamagedGuide(t *testing.T) {
	was := config.Get().ProfilePath
	config.Get().ProfilePath = t.TempDir()
	defer func() { config.Get().ProfilePath, sources = was, nil }()
	g, err := Add(context.Background(), Source{Guide: true, Name: "g"}, "<tv></tv>")
	if err != nil {
		t.Fatal(err)
	}
	good, _ := os.ReadFile(contentFile(g.ID))
	for name, damaged := range map[string][]byte{
		"no database":          []byte("<tv>not a database</tv>"),
		"cut by a power loss":  good[:2*os.Getpagesize()],
		"zeros after the loss": append(slices.Clone(good[:2*os.Getpagesize()]), make([]byte, len(good)-2*os.Getpagesize())...),
	} {
		os.WriteFile(contentFile(g.ID), damaged, 0600)
		sources = nil
		loadAll()
		if s := Sources(); len(s) != 1 || !s[0].Updated.IsZero() || s[0].Count() != 0 {
			t.Errorf("%s: %+v", name, s)
		}
	}
}

// A player that takes nothing must not keep the provider's stream open.
func TestRelayStall(t *testing.T) {
	was := stallTimeout
	stallTimeout = 200 * time.Millisecond
	defer func() { stallTimeout = was }()
	closed := make(chan struct{})
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(closed)
		for data := make([]byte, 64<<10); r.Context().Err() == nil; {
			if _, err := w.Write(data); err != nil {
				return
			}
		}
	}))
	defer provider.Close()
	token, _, _ := strings.Cut(Stream{URL: provider.URL}.Link(), "/")
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { Relay(w, r, token) }))
	defer relay.Close()
	resp, err := http.Get(relay.URL) // the body is never read
	if err != nil {
		t.Fatal(err)
	}
	defer relay.CloseClientConnections()
	defer resp.Body.Close()
	select {
	case <-closed:
	case <-time.After(10 * time.Second):
		t.Error("the provider's stream is still open")
	}
}
