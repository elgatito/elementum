package jsonapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/elgatito/elementum/bittorrent"
	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/providers"
	"github.com/elgatito/elementum/providers/burst"
	"github.com/elgatito/elementum/ui"
	"github.com/elgatito/elementum/xbmc"
)

func TestToStream(t *testing.T) {
	for name, tc := range map[string]struct {
		in   bittorrent.TorrentFile
		want Stream
	}{
		"all fields": {
			in: bittorrent.TorrentFile{
				URI: "magnet:?xt=urn:btih:dd8255ecdc7ca55fb0bbf81323d87062db1f6d1c", InfoHash: "dd8255ecdc7ca55fb0bbf81323d87062db1f6d1c",
				Name: "The.Matrix.1999.1080p.BluRay.x264", Provider: "[COLOR FFF14E13]YTS[/COLOR], [B]1337x[/B]",
				SizeParsed: 2147483648, Seeds: 120, Peers: 30, Multi: true, Language: "en",
				Resolution: bittorrent.Resolution1080p, RipType: bittorrent.RipBluRay,
				VideoCodec: bittorrent.CodecH264, AudioCodec: bittorrent.CodecDTSHDMA,
			},
			want: Stream{
				Uri: "magnet:?xt=urn:btih:dd8255ecdc7ca55fb0bbf81323d87062db1f6d1c", InfoHash: ptr("dd8255ecdc7ca55fb0bbf81323d87062db1f6d1c"),
				Name: "The.Matrix.1999.1080p.BluRay.x264", Provider: "YTS, 1337x",
				SizeBytes: ptr(int64(2147483648)), Seeds: 120, Peers: 30, MultiProvider: true, Language: ptr("en"),
				Resolution: ptr(StreamResolutionN1080p), Rip: ptr(StreamRipBluRay),
				Codec: ptr(StreamCodecH264), Audio: ptr(StreamAudioDTSHDMA),
			},
		},
		"unknowns are null": {
			in:   bittorrent.TorrentFile{URI: "/tmp/x.torrent", Name: "x", Provider: "P"},
			want: Stream{Uri: "/tmp/x.torrent", Name: "x", Provider: "P"},
		},
		"shared Kodi markup": {
			in:   bittorrent.TorrentFile{Provider: "[LIGHT][UPPERCASE]YTS[/UPPERCASE][/LIGHT][CR][I]P[/I] [keep]"},
			want: Stream{Provider: "YTS\nP [keep]"},
		},
		"out of range and wrong-kind codes are null": {
			in:   bittorrent.TorrentFile{Resolution: 99, RipType: -1, VideoCodec: bittorrent.CodecAAC, AudioCodec: bittorrent.CodecH265},
			want: Stream{},
		},
		"lowest table entries": {
			in:   bittorrent.TorrentFile{Resolution: bittorrent.Resolution240p, RipType: bittorrent.RipCam, VideoCodec: bittorrent.CodecXVid, AudioCodec: bittorrent.CodecMp3},
			want: Stream{Resolution: ptr(StreamResolutionN240p), Rip: ptr(StreamRipCamRip), Codec: ptr(StreamCodecXvid), Audio: ptr(StreamAudioMP3)},
		},
	} {
		t.Run(name, func(t *testing.T) {
			if got := toStream(&tc.in); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got  %s\nwant %s", jsonString(got), jsonString(tc.want))
			}
		})
	}
}

// Every table entry Elementum can produce must be a valid spec value.
func TestStreamTablesMatchSpec(t *testing.T) {
	for i := 1; i < len(bittorrent.Resolutions); i++ {
		if label[StreamResolution](bittorrent.Resolutions, i) == nil {
			t.Errorf("resolution %q not in spec", bittorrent.Resolutions[i])
		}
	}
	for i := 1; i < len(bittorrent.Rips); i++ {
		if label[StreamRip](bittorrent.Rips, i) == nil {
			t.Errorf("rip %q not in spec", bittorrent.Rips[i])
		}
	}
	for i := bittorrent.CodecXVid; i <= bittorrent.CodecH265; i++ {
		if label[StreamCodec](bittorrent.Codecs, i) == nil {
			t.Errorf("codec %q not in spec", bittorrent.Codecs[i])
		}
	}
	for i := bittorrent.CodecMp3; i <= bittorrent.CodecDTSHDMA; i++ {
		if label[StreamAudio](bittorrent.Codecs, i) == nil {
			t.Errorf("audio %q not in spec", bittorrent.Codecs[i])
		}
	}
}

func TestToStreamsEmptyIsArray(t *testing.T) {
	if s := jsonString(toStreams(nil)); s != "[]" {
		t.Errorf("got %s", s)
	}
}

// Unit tests have no Kodi host and the search cache is off, so these stop before any TMDB or provider call.
func TestStreamErrors(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	Register(r, nil)
	// Kodi add-ons only: with no Kodi there is nothing to search with, and the test stays off the network.
	old := config.Get().ProvidersSource
	config.Get().ProvidersSource = providers.SourceKodi
	t.Cleanup(func() { config.Get().ProvidersSource = old })

	for path, want := range map[string]int{
		"/api/movies/0/streams":                        http.StatusBadRequest,
		"/api/shows/1/seasons/-1/episodes/1/streams":   http.StatusBadRequest,
		"/api/shows/1/seasons/1/episodes/0/streams":    http.StatusBadRequest,
		"/api/movies/603/streams":                      http.StatusBadGateway,
		"/api/shows/1399/seasons/0/episodes/1/streams": http.StatusBadGateway,
		"/api/shows/1399/seasons/1/episodes/1/streams": http.StatusBadGateway,
		"/api/shows/1399/seasons/x/episodes/1/streams": http.StatusBadRequest,
	} {
		t.Run(path, func(t *testing.T) {
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
			var e Error
			if err := json.Unmarshal(w.Body.Bytes(), &e); err != nil || w.Code != want {
				t.Fatalf("status %d, want %d: %s", w.Code, want, w.Body)
			}
			code := ErrorCodeBadRequest
			if want == http.StatusBadGateway {
				code = ErrorCodeProvidersUnavailable
			}
			if e.Error.Code != code || e.Error.Message == "" {
				t.Errorf("error %+v, want code %s", e.Error, code)
			}
		})
	}
}

func jsonString(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// The first search from a client offers it the Burst add-on's settings, and a No is remembered.
func TestSearchOffersBurstImport(t *testing.T) {
	conf := config.Get()
	oldInfo, oldSource := conf.Info, conf.ProvidersSource
	root := t.TempDir()
	conf.Info, conf.ProvidersSource = &xbmc.AddonInfo{Profile: filepath.Join(root, "plugin.video.elementum")}, providers.SourceBuiltin
	t.Cleanup(func() { conf.Info, conf.ProvidersSource = oldInfo, oldSource })
	burstXML := providers.BurstSettingsPath()
	if err := errors.Join(os.MkdirAll(providers.ProvidersDir(), 0o755), os.MkdirAll(filepath.Dir(burstXML), 0o755),
		os.WriteFile(burstXML, []byte(`<settings><setting id="a">b</setting></settings>`), 0o644)); err != nil {
		t.Fatal(err)
	}

	client := "searching-tab"
	ui.Default.PollWeb(context.Background(), client, nil, 0)
	searched := func() bool {
		ran := false
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodGet, "/", nil)
		streams(c, &client, "burst-import-test", func(*xbmc.XBMCHost, string) ([]*bittorrent.TorrentFile, *failure) {
			ran = true
			return nil, nil
		})
		return ran
	}
	done := make(chan bool, 1)
	go func() { done <- searched() }()
	ev := ui.Default.PollWeb(context.Background(), client, nil, 5*time.Second)
	if len(ev) != 1 || ev[0].Kind != ui.KindConfirm {
		t.Fatalf("not asked: %+v", ev)
	}
	ui.Default.Answer(ev[0].ID, ui.Answer{Cancel: true})
	if !<-done || burst.CanImportBurst(providers.ProvidersDir(), burstXML) {
		t.Fatal("the search did not run, or the answer was not kept")
	}
	if !searched() { // would wait for an answer if asked again
		t.Fatal("no second search")
	}
}
