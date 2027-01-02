package bittorrent

import (
	"bytes"
	"compress/gzip"
	"crypto/sha1"
	"encoding/base32"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/anacrolix/sync"
	"github.com/dustin/go-humanize"
	"github.com/goccy/go-json"
	"github.com/op/go-logging"
	"github.com/zeebo/bencode"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/proxy"
	"github.com/elgatito/elementum/util"
	"github.com/elgatito/elementum/xbmc"
)

// tag is what a word in the name of a torrent tells about it.
type tag struct {
	value int
	re    *regexp.Regexp
}

// word matches a lower-case name with the pattern after a separator. What follows does not count: "x264-GROUP", "dvdrip".
func word(pattern string) *regexp.Regexp { return regexp.MustCompile(`\W(?:` + pattern + `)`) }

var torrentFileLog = logging.MustGetLogger("torrentFile")
var cachedInfoHash sync.Map

// TorrentFile represents a physical torrent file
type TorrentFile struct {
	URI        string   `json:"uri"`
	InfoHash   string   `json:"info_hash"`
	Title      string   `json:"title"`
	Name       string   `json:"name"`
	Trackers   []string `json:"trackers"`
	Size       string   `json:"size"`
	SizeParsed uint64   `jsin:"-"`
	Seeds      int64    `json:"seeds"`
	Peers      int64    `json:"peers"`
	IsPrivate  bool     `json:"is_private"`
	Provider   string   `json:"provider"`
	Icon       string   `json:"icon"`
	Multi      bool

	Resolution  int    `json:"resolution"`
	VideoCodec  int    `json:"video_codec"`
	AudioCodec  int    `json:"audio_codec"`
	Language    string `json:"language"`
	RipType     int    `json:"rip_type"`
	SceneRating int    `json:"scene_rating"`

	hasResolved bool
}

// Used to avoid infinite recursion in UnmarshalJSON
type torrent TorrentFile

// TorrentFileRaw is what Elementum reads of a .torrent. To change one use editTorrent, which keeps its other fields.
// Sites write other types than they should, the decoder would refuse the whole file for one of them.
type TorrentFileRaw struct {
	Title        any                `bencode:"title"`
	Announce     any                `bencode:"announce"`
	AnnounceList any                `bencode:"announce-list"`
	Info         bencode.RawMessage `bencode:"info"`
}

// stringsIn returns the strings of a decoded value: of a list, of lists in it, or the value itself.
func stringsIn(value any) (found []string) {
	switch value := value.(type) {
	case string:
		found = append(found, value)
	case []any:
		for _, v := range value {
			found = append(found, stringsIn(v)...)
		}
	}
	return found
}

// editTorrent sets fields of a .torrent and keeps the others as they are: the info its hash is made of, web seeds.
func editTorrent(in []byte, fields map[string]any) ([]byte, error) {
	file := map[string]bencode.RawMessage{}
	if err := bencode.DecodeBytes(in, &file); err != nil {
		return nil, err
	}
	for name, value := range fields {
		b, err := bencode.EncodeBytes(value)
		if err != nil {
			return nil, err
		}
		file[name] = b
	}
	return bencode.EncodeBytes(file)
}

const (
	// ResolutionUnknown ...
	ResolutionUnknown = iota
	// Resolution240p ...
	Resolution240p
	// Resolution480p ...
	Resolution480p
	// Resolution720p ...
	Resolution720p
	// Resolution1080p ...
	Resolution1080p
	// Resolution2K ...
	Resolution2K
	// Resolution4k ...
	Resolution4k
)

var (
	// [pр] actually contains "p" from latin and "р" from cyrillic, which looks the same, but it's not.
	// The first one found counts: a number in the name goes before what the release type tells.
	resolutionTags = []tag{
		{Resolution240p, word(`240[pр]`)},
		{Resolution480p, word(`480[pр]`)},
		{Resolution720p, word(`720[pр]|1280x720`)},
		{Resolution1080p, word(`1080[piр]|1920x1080`)},
		{Resolution2K, word(`1440[pр]`)},
		{Resolution4k, word(`4k|2160[pр]|uhd`)},

		{Resolution240p, word(`vhs-?rip`)},
		{Resolution480p, word(`tv-?rip|sat-?rip|iptv-?rip|xvid|dvd|hdtv|web-(dl)?rip`)},
		{Resolution720p, word(`hd720p?|hd-?rip|b[rd]rip`)},
		{Resolution1080p, word(`hd1080p?|fullhd|fhd|blu\W*ray|bd\W*remux`)},
		{Resolution2K, word(`2k`)},
		{Resolution4k, word(`hd4k`)},
	}
	// Resolutions ...
	Resolutions = []string{"", "240p", "480p", "720p", "1080p", "2K", "4K"}
	// Colors ...
	Colors = []string{"", "FFFC3401", "FFA56F01", "FF539A02", "FF0166FC", "FFF15052", "FF6BB9EC"}
	// Size regexp
	sizeMatcher = regexp.MustCompile(`^\s*([\d\.\,]+)\s*`)
)

const (
	// RipUnknown ...
	RipUnknown = iota
	// RipCam ...
	RipCam
	// RipTS ...
	RipTS
	// RipTC ...
	RipTC
	// RipScr ...
	RipScr
	// RipDVDScr ...
	RipDVDScr
	// RipDVD ...
	RipDVD
	// RipHDTV ...
	RipHDTV
	// RipWeb ...
	RipWeb
	// RipBluRay ...
	RipBluRay
)

var (
	ripTags = []tag{
		{RipBluRay, word(`bluray|b[rd]\W*rip|bdremux`)},
		{RipWeb, word(`web\W*dl|web\W*rip`)},
		{RipHDTV, word(`hd(tv|rip)`)},
		{RipDVD, word(`dvd\W*rip`)},
		{RipDVDScr, word(`dvd\W*scr`)},
		// Whole words: Scream is not a screener, Tsunami no telesync and Camelot no cam
		{RipScr, word(`(scr|screener)\b`)},
		{RipTC, word(`(tc|telecine)\b`)},
		{RipTS, word(`(ts|telesync|hdts)\b`)},
		{RipCam, word(`(cam|cam\W*rip|hd\W*cam)\b`)},
	}
	// Rips ...
	Rips = []string{"", "CamRip", "TeleSync", "TeleCine", "Screener", "DVD Screener", "DVDRip", "HDTV", "WebDL", "Blu-Ray"}
)

const (
	// RatingUnkown ...
	RatingUnkown = iota
	// RatingProper ...
	RatingProper
	// RatingNuked ...
	RatingNuked
)

var (
	sceneTags = []tag{
		{RatingNuked, word(`nuked`)},
		{RatingProper, word(`proper`)},
	}
)

const (
	// CodecUnknown ...
	CodecUnknown = iota

	// CodecXVid ...
	CodecXVid
	// CodecH264 ...
	CodecH264
	// CodecH265 ...
	CodecH265

	// CodecMp3 ...
	CodecMp3
	// CodecAAC ...
	CodecAAC
	// CodecAC3 ...
	CodecAC3
	// CodecDTS ...
	CodecDTS
	// CodecDTSHD ...
	CodecDTSHD
	// CodecDTSHDMA ...
	CodecDTSHDMA
)

var (
	videoTags = []tag{
		{CodecH265, word(`[hx]265|hevc`)},
		{CodecH264, word(`[hx]264`)},
		{CodecXVid, word(`xvid`)},
	}
	audioTags = []tag{
		{CodecDTSHDMA, word(`dts\W+hd\W+ma`)},
		{CodecDTSHD, word(`dts\W+hd`)},
		{CodecDTS, word(`dts`)},
		{CodecAC3, word(`ac3|d*5\W+1`)},
		{CodecAAC, word(`aac`)},
		{CodecMp3, word(`mp3`)},
	}
	// Codecs ...
	Codecs = []string{"", "Xvid", "H.264", "H.265", "MP3", "AAC", "AC3", "DTS", "DTS HD", "DTS HD MA"}
)

const (
	xtPrefix       = "urn:btih:"
	MaxTorrentSize = 64 << 20 // the biggest ones have a few megabytes
)

// UnmarshalJSON ...
func (t *TorrentFile) UnmarshalJSON(b []byte) error {
	tmp := torrent{}
	if err := json.Unmarshal(b, &tmp); err != nil {
		return err
	}
	*t = TorrentFile(tmp)
	t.initialize()
	return nil
}

// MarshalJSON ...
func (t *TorrentFile) MarshalJSON() ([]byte, error) {
	tmp := torrent(*t)
	b, err := json.Marshal(tmp)
	if err != nil {
		return nil, err
	}
	return b, nil
}

// IsMagnet ...
func (t *TorrentFile) IsMagnet() bool {
	return strings.HasPrefix(t.URI, "magnet:")
}

// NewTorrentFile ...
func NewTorrentFile(uri string) *TorrentFile {
	t := &TorrentFile{
		URI: uri,
	}
	t.initialize()
	return t
}

// TorrentFromMetadata reads a torrent as the database keeps it: a .torrent, or JSON for a magnet. nil without one.
// A .torrent is saved as a file too, to be added from there.
func TorrentFromMetadata(b []byte) *TorrentFile { return fromMetadata(b, (*TorrentFile).LoadFromBytes) }

func fromMetadata(b []byte, load func(*TorrentFile, []byte) error) *TorrentFile {
	t := &TorrentFile{}
	var err error
	if len(b) == 0 {
		return nil
	} else if b[0] == '{' {
		err = t.UnmarshalJSON(b)
	} else {
		err = load(t, b)
	}
	if err != nil {
		torrentFileLog.Warningf("Can't read a saved torrent: %s", err)
		return nil
	}
	return t
}

func (t *TorrentFile) initialize() {
	if t.IsMagnet() {
		t.initializeFromMagnet()
	}

	// An add-on can send numbers that stand for nothing, the lists show their names
	t.Resolution, t.RipType = known(t.Resolution, Resolutions), known(t.RipType, Rips)
	t.VideoCodec, t.AudioCodec = known(t.VideoCodec, Codecs), known(t.AudioCodec, Codecs)

	name := strings.ToLower(t.Name)
	if t.Resolution == ResolutionUnknown {
		t.Resolution = matchTags(name, resolutionTags)
		if t.Resolution == ResolutionUnknown {
			t.Resolution = Resolution480p
		}
	}
	if t.VideoCodec == CodecUnknown {
		t.VideoCodec = matchTags(name, videoTags)
	}
	if t.AudioCodec == CodecUnknown {
		t.AudioCodec = matchTags(name, audioTags)
	}
	if t.RipType == RipUnknown {
		t.RipType = matchTags(name, ripTags)
	}
	if t.SceneRating == RatingUnkown {
		t.SceneRating = matchTags(name, sceneTags)
	}
	t.beautifySize()
	t.parseSize()
}

// known returns the number of a name, 0 if there is none for it.
func known(number int, names []string) int {
	if number < 0 || number >= len(names) {
		return 0
	}
	return number
}

func (t *TorrentFile) initializeFromMagnet() {
	// libtorrent does not support xt groups (like xt.1) so we take 1st group
	// and use it as xt (Exact Topic) if "normal" xt is absent
	if !strings.Contains(t.URI, "xt=") && strings.Contains(t.URI, "xt.1=") {
		t.URI = strings.ReplaceAll(t.URI, "xt.1=", "xt=")
	}

	magnetURI, err := url.Parse(t.URI)
	if err != nil {
		return // without an info hash the torrent is not used
	}
	vals := magnetURI.Query()
	hash := strings.ToUpper(strings.TrimPrefix(vals.Get("xt"), xtPrefix))

	// for backward compatibility
	if len(hash) == 32 {
		if unBase32Hash, err := base32.StdEncoding.DecodeString(hash); err == nil {
			hash = hex.EncodeToString(unBase32Hash)
		}
	}

	// The hash in the link wins, as it is the one that gets added
	if t.InfoHash == "" || len(hash) == 40 {
		t.InfoHash = hash
	}
	t.InfoHash = strings.ToLower(t.InfoHash)
	if t.Name == "" {
		t.Name = vals.Get("dn")
	}
	if t.Title == "" {
		t.Title = t.Name
	}

	if len(t.Trackers) == 0 {
		t.Trackers = make([]string, 0)
		for _, tracker := range vals["tr"] {
			if !slices.Contains(t.Trackers, tracker) {
				t.Trackers = append(t.Trackers, strings.ReplaceAll(string(tracker), "\\", ""))
			}
		}
	}
}

// checkBencode refuses what makes the decoder end the whole program, which no recover can stop: lists in lists without
// end fill the stack, and a string gets the memory for the length it tells, up to 2 GB.
func checkBencode(in []byte) error {
	const maxDepth = 100 // the one of libtorrent
	for i, depth := 0, 0; i < len(in); {
		end := i // of the number here
		switch in[i] {
		case 'l', 'd':
			if depth++; depth > maxDepth {
				return errors.New("Torrent has too many nested lists")
			}
		case 'e':
			if depth--; depth <= 0 {
				return nil
			}
		case 'i':
			if end += bytes.IndexByte(in[i:], 'e'); end < i {
				return io.ErrUnexpectedEOF
			}
		default:
			if end += bytes.IndexByte(in[i:], ':'); end < i {
				return io.ErrUnexpectedEOF
			}
			length, err := strconv.Atoi(string(in[i:end]))
			if err != nil || length < 0 || length >= len(in)-end {
				return errors.New("Torrent has a string with a wrong length")
			}
			end += length
		}
		i = end + 1
	}
	return nil
}

// LoadFromBytes reads a .torrent, and saves it as a file to be added from.
func (t *TorrentFile) LoadFromBytes(in []byte) error {
	if err := t.parse(in); err != nil {
		return err
	}

	fileName := t.GenerateFileName()
	if err := saveTorrentFile(fileName, in); err != nil {
		return err
	}

	t.URI = fileName
	t.hasResolved = true

	t.initialize()

	return nil
}

func (t *TorrentFile) parse(in []byte) error {
	if err := checkBencode(in); err != nil {
		return err
	}

	var torrentFile *TorrentFileRaw

	if err := bencode.DecodeBytes(in, &torrentFile); err != nil {
		return err
	}
	if torrentFile == nil {
		return errors.New("Decoding failed")
	}

	var info map[string]any
	if err := bencode.DecodeBytes(torrentFile.Info, &info); err != nil {
		return fmt.Errorf("Torrent has no info: %w", err)
	}

	// Not the hash the provider tells: it can be wrong, and it becomes the name of the file
	t.InfoHash = fmt.Sprintf("%x", sha1.Sum(torrentFile.Info))

	if t.Name == "" {
		name, ok := info["name"].(string)
		if !ok {
			return errors.New("Torrent has no name")
		}
		t.Name = name
	}
	if t.Title == "" {
		if title, _ := torrentFile.Title.(string); title != "" {
			t.Title = title
		} else {
			t.Title = t.Name
		}
	}

	if private, ok := info["private"].(int64); ok && private == 1 {
		t.IsPrivate = true
	}

	// Also if the provider has sent some: UpdateTorrentTrackers replaces those in the file
	t.Trackers = slices.Clip(t.Trackers) // a copy of t can have the same list, see processLinks
	for _, tracker := range stringsIn([]any{torrentFile.Announce, torrentFile.AnnounceList}) {
		if tracker != "" && !slices.Contains(t.Trackers, tracker) {
			t.Trackers = append(t.Trackers, tracker)
		}
	}
	return nil
}

// Download takes care about torrent's URI and downloads or reads cached file
func (t *TorrentFile) Download() ([]byte, error) {

	// Try to get file from cache
	if p, ok := cachedInfoHash.Load(t.URI); ok && config.Get().UseCacheTorrents {
		_, errf := os.Stat(p.(string))
		if errf == nil {
			b, err := os.ReadFile(p.(string))
			return b, err
		}

		cachedInfoHash.Delete(t.URI)
	}

	// Try to get local file
	if strings.HasPrefix(t.URI, "/") {
		_, err := os.Stat(t.URI)
		if err == nil {
			return os.ReadFile(t.URI)
		} else {
			torrentFileLog.Errorf("Get local file failed: %s", err)
		}
	}

	// Try to download file
	parts := strings.Split(t.URI, "|") // Burst passes headers by adding |key=value to URL
	uri := parts[0]
	if len(parts) > 1 {
		// NexusPHP tracker (before v1.8.15) adds private token to URL like this:
		// URL|token, so we should keep that token. We do this only for the
		// first "part" and only if there is no "=" in it (so it is not from Burst).
		if !strings.Contains(parts[1], "=") {
			uri += "|" + parts[1]
			log.Debug("Added private token back to URL")
		}
	}
	req, err := http.NewRequest("GET", uri, nil)
	if err != nil {
		return nil, err
	}
	if len(parts) > 1 {
		for _, part := range parts[1:] {
			if keyVal := strings.SplitN(part, "=", 2); len(keyVal) > 1 {
				req.Header.Add(keyVal[0], keyVal[1])
				//log.Debugf("Added header %q: %q", keyVal[0], keyVal[1])
			}
		}
	}

	// Tracker sites are protected the same way as provider searches, with cookies bound to the browser fingerprint
	resp, err := proxy.GetProxyClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Request %s failed with code: %d", uri, resp.StatusCode)
	}

	reader := io.Reader(resp.Body)
	if resp.Header.Get("Content-Encoding") == "gzip" {
		if reader, err = gzip.NewReader(resp.Body); err != nil {
			return nil, err
		}
	}
	b, err := io.ReadAll(io.LimitReader(reader, MaxTorrentSize+1))
	if err == nil && len(b) > MaxTorrentSize {
		return nil, fmt.Errorf("Request %s returned more than %d bytes", uri, MaxTorrentSize)
	}
	return b, err
}

// Resolve ...
func (t *TorrentFile) Resolve() error {
	if t.IsMagnet() {
		t.hasResolved = true
		return nil
	}

	uri := t.URI // LoadFromBytes replaces it with the saved file
	b, err := t.Download()
	if err != nil {
		return err
	}

	err = t.LoadFromBytes(b)
	if err != nil {
		return err
	}

	cachedInfoHash.Store(uri, t.URI)

	return nil
}

// GenerateFileName ...
func (t *TorrentFile) GenerateFileName() string {
	name := t.InfoHash
	if t.IsPrivate && t.Provider != "" {
		// Two private trackers can have the same torrent, but each file holds the user's key for its own tracker
		name += fmt.Sprintf("-%08x", crc32.ChecksumIEEE([]byte(t.Provider)))
	}
	return filepath.Join(config.Get().Info.TempPath, name+".torrent")
}

// saveTorrentFile replaces the file as a whole: several providers can find, and save, the same torrent at once.
func saveTorrentFile(path string, b []byte) error { return util.ReplaceFile(path, b, 0600, false) }

// matchTags returns the value of the first tag in the name, 0 when it has none.
func matchTags(name string, tags []tag) int {
	for _, tag := range tags {
		if tag.re.MatchString(name) {
			return tag.value
		}
	}
	return 0
}

// StreamInfo ...
func (t *TorrentFile) StreamInfo() *xbmc.StreamInfo {
	sie := &xbmc.StreamInfo{
		Video: &xbmc.StreamInfoEntry{
			Codec: Codecs[t.VideoCodec],
		},
		Audio: &xbmc.StreamInfoEntry{
			Codec: Codecs[t.AudioCodec],
		},
	}

	switch t.Resolution {
	case Resolution480p:
		sie.Video.Width = 853
		sie.Video.Height = 480
	case Resolution720p:
		sie.Video.Width = 1280
		sie.Video.Height = 720
	case Resolution1080p:
		sie.Video.Width = 1920
		sie.Video.Height = 1080
	case Resolution2K:
		sie.Video.Width = 2560
		sie.Video.Height = 1440
	case Resolution4k:
		sie.Video.Width = 4096
		sie.Video.Height = 2160
	}

	return sie
}

func (t *TorrentFile) beautifySize() {
	// To upper-case
	t.Size = strings.ToUpper(t.Size)

	// Cyrillic-specific translation
	t.Size = strings.ReplaceAll(t.Size, "КБ", "KB")
	t.Size = strings.ReplaceAll(t.Size, "МБ", "MB")
	t.Size = strings.ReplaceAll(t.Size, "ГБ", "GB")
	t.Size = strings.ReplaceAll(t.Size, "ТБ", "TB")
	t.Size = strings.ReplaceAll(t.Size, "MO", "MB")
	t.Size = strings.ReplaceAll(t.Size, "GO", "GB")

	// Replacing "," with "."
	t.Size = strings.ReplaceAll(t.Size, ",", ".")

	// Adding whitespace after number
	t.Size = sizeMatcher.ReplaceAllString(t.Size, "$1 ")
}

func (t *TorrentFile) parseSize() {
	if len(t.Size) == 0 {
		return
	}

	if v, err := humanize.ParseBytes(t.Size); err == nil {
		t.SizeParsed = v
	} else {
		torrentFileLog.Debugf("Could not parse torrent size for '%s': %#v", t.Size, err)
	}
}

// UpdateTorrentTrackers writes the trackers into the magnet link, or with the name into the saved file.
func (t *TorrentFile) UpdateTorrentTrackers() error {
	if t.IsMagnet() {
		if t.IsPrivate {
			return nil
		}
		magnetURI, err := url.Parse(t.URI)
		if err != nil {
			return err
		}
		existing := magnetURI.Query()["tr"]

		for _, tracker := range t.Trackers {
			if !slices.Contains(existing, tracker) {
				t.URI += "&tr=" + url.QueryEscape(tracker)
			}
		}
		return nil
	}

	b, err := os.ReadFile(t.URI)
	if err != nil {
		return err
	}

	tiers := [][]string{}
	for _, tracker := range t.Trackers {
		if tracker != "" {
			tiers = append(tiers, []string{tracker})
		}
	}
	if b, err = editTorrent(b, map[string]any{"title": t.Name, "announce": "", "announce-list": tiers}); err != nil {
		return err
	}
	return saveTorrentFile(t.URI, b)
}
