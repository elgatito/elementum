package bittorrent

import (
	"cmp"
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
	"strings"

	"github.com/anacrolix/sync"
	"github.com/dustin/go-humanize"
	"github.com/goccy/go-json"
	"github.com/op/go-logging"
	"github.com/zeebo/bencode"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/proxy"
	"github.com/elgatito/elementum/xbmc"
)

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
type TorrentFileRaw struct {
	Title        string             `bencode:"title"`
	Announce     string             `bencode:"announce"`
	AnnounceList [][]string         `bencode:"announce-list"`
	Info         bencode.RawMessage `bencode:"info"`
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
	resolutionTags = []map[*regexp.Regexp]int{
		{regexp.MustCompile(`(?i)\W+240[pр]\W*`): Resolution240p},
		{regexp.MustCompile(`(?i)\W+480[pр]\W*`): Resolution480p},
		{regexp.MustCompile(`(?i)\W+(720[pр]|1280x720)\W*`): Resolution720p},
		{regexp.MustCompile(`(?i)\W+(1080[piр]|1920x1080)\W*`): Resolution1080p},
		{regexp.MustCompile(`(?i)\W+1440[pр]\W*`): Resolution2K},
		{regexp.MustCompile(`(?i)\W+(4k|2160[pр]|UHD)\W*`): Resolution4k},

		{regexp.MustCompile(`(?i)\W+(vhs\-?rip)\W*`): Resolution240p},
		{regexp.MustCompile(`(?i)\W+(tv\-?rip|sat\-?rip|iptv\-?rip|xvid|dvd|hdtv|web\-(dl)?rip)\W*`): Resolution480p},
		{regexp.MustCompile(`(?i)\W+(hd720p?|hd\-?rip|b[rd]rip)\W*`): Resolution720p},
		{regexp.MustCompile(`(?i)\W+(hd1080p?|fullhd|fhd|blu\W*ray|bd\W*remux)\W*`): Resolution1080p},
		{regexp.MustCompile(`(?i)\W+(2k)\W*`): Resolution2K},
		{regexp.MustCompile(`(?i)\W+(4k|hd4k)\W*`): Resolution4k},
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
	ripTags = map[*regexp.Regexp]int{
		regexp.MustCompile(`(?i)\W+(cam|cam\W*rip|hd\W*cam)\W*`):     RipCam,
		regexp.MustCompile(`(?i)\W+(ts|telesync|hdts)\W*`):           RipTS,
		regexp.MustCompile(`(?i)\W+(tc|telecine)\W*`):                RipTC,
		regexp.MustCompile(`(?i)\W+(scr|screener)\W*`):               RipScr,
		regexp.MustCompile(`(?i)\W+dvd\W*scr\W*`):                    RipDVDScr,
		regexp.MustCompile(`(?i)\W+dvd\W*rip\W*`):                    RipDVD,
		regexp.MustCompile(`(?i)\W+hd(tv|rip)\W*`):                   RipHDTV,
		regexp.MustCompile(`(?i)\W+(web\W*dl|web\W*rip)\W*`):         RipWeb,
		regexp.MustCompile(`(?i)\W+(bluray|b[rd]\W*rip|bdremux)\W*`): RipBluRay,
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
	sceneTags = map[*regexp.Regexp]int{
		regexp.MustCompile(`(?i)\W+nuked\W*`):  RatingNuked,
		regexp.MustCompile(`(?i)\W+proper\W*`): RatingProper,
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
	videoTags = map[*regexp.Regexp]int{
		regexp.MustCompile(`(?i)\W+xvid\W*`):           CodecXVid,
		regexp.MustCompile(`(?i)\W+([hx]264)\W*`):      CodecH264,
		regexp.MustCompile(`(?i)\W+([hx]265|hevc)\W*`): CodecH265,
	}
	audioTags = map[*regexp.Regexp]int{
		regexp.MustCompile(`(?i)\W+mp3\W*`):              CodecMp3,
		regexp.MustCompile(`(?i)\W+aac\W*`):              CodecAAC,
		regexp.MustCompile(`(?i)\W+(ac3|[Dd]*5\W+1)\W*`): CodecAC3,
		regexp.MustCompile(`(?i)\W+dts\W*`):              CodecDTS,
		regexp.MustCompile(`(?i)\W+dts\W+hd\W*`):         CodecDTSHD,
		regexp.MustCompile(`(?i)\W+dts\W+hd\W+ma\W*`):    CodecDTSHDMA,
	}
	// Codecs ...
	Codecs = []string{"", "Xvid", "H.264", "H.265", "MP3", "AAC", "AC3", "DTS", "DTS HD", "DTS HD MA"}
)

const (
	xtPrefix = "urn:btih:"
	torCache = "http://itorrents.org/torrent/%s.torrent"

	maxTorrentSize = 64 << 20 // the biggest ones have a few megabytes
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

// IsValidMagnet Taken from anacrolix/torrent
func (t *TorrentFile) IsValidMagnet() (err error) {
	u, err := url.Parse(t.URI)
	if err != nil {
		err = fmt.Errorf("error parsing uri: %s", err)
		return
	}
	if u.Scheme != "magnet" {
		err = fmt.Errorf("unexpected scheme: %q", u.Scheme)
		return
	}
	xt := u.Query().Get("xt")
	if !strings.HasPrefix(xt, xtPrefix) {
		err = fmt.Errorf("bad xt parameter")
		return
	}
	infoHash := xt[len(xtPrefix):]

	// BTIH hash can be in HEX or BASE32 encoding
	// will assign appropriate func judging from symbol length
	var decode func(dst, src []byte) (int, error)
	switch len(infoHash) {
	case 40:
		decode = hex.Decode
	case 32:
		decode = base32.StdEncoding.Decode
	}

	if decode == nil {
		err = fmt.Errorf("unhandled xt parameter encoding: encoded length %d", len(infoHash))
		return
	}
	n, err := decode([]byte(t.InfoHash)[:], []byte(infoHash))
	if err != nil {
		err = fmt.Errorf("error decoding xt: %s", err)
		return
	}
	if n != 20 {
		err = fmt.Errorf("invalid magnet length: %d", n)
		return
	}
	return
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
func TorrentFromMetadata(b []byte) *TorrentFile {
	t := &TorrentFile{}
	var err error
	if len(b) == 0 {
		return nil
	} else if b[0] == '{' {
		err = t.UnmarshalJSON(b)
	} else {
		err = t.LoadFromBytes(b)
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

	if t.Resolution == ResolutionUnknown {
		t.Resolution = matchLowerTags(t, resolutionTags)
		if t.Resolution == ResolutionUnknown {
			t.Resolution = Resolution480p
		}
	}
	if t.VideoCodec == CodecUnknown {
		t.VideoCodec = matchTags(t, videoTags)
	}
	if t.AudioCodec == CodecUnknown {
		t.AudioCodec = matchTags(t, audioTags)
	}
	if t.RipType == RipUnknown {
		t.RipType = matchTags(t, ripTags)
	}
	if t.SceneRating == RatingUnkown {
		t.SceneRating = matchTags(t, sceneTags)
	}
	t.beautifySize()
	t.parseSize()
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

// Magnet ...
func (t *TorrentFile) Magnet(firstTime bool) {
	if !t.hasResolved {
		t.Resolve()
	}

	params := url.Values{}
	params.Set("dn", t.Name)

	if ((config.Get().ModifyTrackersStrategy == modifyTrackersFirstTime && firstTime) || config.Get().ModifyTrackersStrategy == modifyTrackersEveryTime) && config.Get().RemoveOriginalTrackers {
		t.Trackers = []string{}
	} else {
		if len(t.Trackers) != 0 {
			for _, tracker := range t.Trackers {
				params.Add("tr", tracker)
			}
		}
	}

	t.URI = fmt.Sprintf("magnet:?xt=urn:btih:%s&%s", t.InfoHash, params.Encode())

	/*if t.IsValidMagnet() == nil {
		params.Add("as", t.URI)
	} else {
		params.Add("as", fmt.Sprintf(torCache, t.InfoHash))
	}*/
}

// LoadFromBytes ...
func (t *TorrentFile) LoadFromBytes(in []byte) error {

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
		if len(torrentFile.Title) > 0 {
			t.Title = torrentFile.Title
		} else {
			t.Title = t.Name
		}
	}

	if private, ok := info["private"].(int64); ok && private == 1 {
		t.IsPrivate = true
	}

	// Also if the provider has sent some: UpdateTorrentTrackers replaces those in the file
	t.Trackers = slices.Clip(t.Trackers) // a copy of t can have the same list, see processLinks
	for _, trackers := range append([][]string{{torrentFile.Announce}}, torrentFile.AnnounceList...) {
		for _, tracker := range trackers {
			if tracker != "" && !slices.Contains(t.Trackers, tracker) {
				t.Trackers = append(t.Trackers, tracker)
			}
		}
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
			log.Debugf("Added private token %q back to URL", parts[1])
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
	b, err := io.ReadAll(io.LimitReader(reader, maxTorrentSize+1))
	if err == nil && len(b) > maxTorrentSize {
		return nil, fmt.Errorf("Request %s returned more than %d bytes", uri, maxTorrentSize)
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

// EnrichTrackers ...
func (t *TorrentFile) EnrichTrackers() {
	for _, trackerURL := range getExtraTrackers() {
		if !slices.Contains(t.Trackers, trackerURL) {
			t.Trackers = append(t.Trackers, trackerURL)
		}
	}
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
func saveTorrentFile(path string, b []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "*.tmp")
	if err != nil {
		return err
	}
	_, err = tmp.Write(b)
	if err = cmp.Or(err, tmp.Close()); err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		os.Remove(tmp.Name())
	}
	return err
}

func matchTags(t *TorrentFile, tokens map[*regexp.Regexp]int) int {
	lowName := strings.ToLower(t.Name)
	codec := 0
	for re, value := range tokens {
		if re.MatchString(lowName) {
			if value > codec {
				codec = value
			}
		}
	}
	return codec
}

func matchLowerTags(t *TorrentFile, tokens []map[*regexp.Regexp]int) int {
	lowName := strings.ToLower(t.Name)
	for _, res := range tokens {
		for re, value := range res {
			if re.MatchString(lowName) {
				return value
			}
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
