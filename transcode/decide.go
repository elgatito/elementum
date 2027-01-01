package transcode

import (
	"errors"
	"slices"
	"strings"
)

// Caps is what a device plays, by the names of Media.
type Caps struct {
	Containers, Video, Audio []string
	Channels                 int
}

// Plan is how a film gets to a device.
type Plan struct {
	File         bool   // as it is, the rest is unset then
	ConvertVideo bool   // to H.264
	AudioCodec   string // to convert the sound to; "" copies it
	Channels     int    // of the converted sound
}

// ErrCannotConvert means that FFmpeg in this build does not know the picture's codec.
var ErrCannotConvert = errors.New("the video cannot be converted")

// decodable are the codecs that scripts/build-ffmpeg.sh of libtorrent-go puts into FFmpeg.
var decodable = []string{"h264", "hevc", "dv5", "av1", "mpeg1video", "mpeg2", "mpeg4", "msmpeg4v2", "msmpeg4v3", "vc1", "vp8", "vp9", "wmv1", "wmv2", "wmv3"}

// Decide chooses the least work: the file, else the picture copied, else the picture converted. audio is the track to play, nil when
// there is none; chosen tells that the user wants this one and not the file's own choice, so the file will not do.
func Decide(m *Media, caps Caps, audio *Track, chosen bool) (Plan, error) {
	if m.Video == nil {
		return Plan{File: true}, nil
	}
	video := m.Video.Codec
	plays := slices.Contains(caps.Video, video)
	if !chosen && plays && slices.Contains(caps.Containers, m.Container) && (audio == nil || slices.Contains(caps.Audio, audio.Codec)) {
		return Plan{File: true}, nil
	}

	p := Plan{}
	base, _, _ := strings.Cut(video, "_")
	// MPEG-TS carries these two only. It would lose the data without which Dolby Vision 5 has wrong colours
	if !plays || (base != "h264" && base != "hevc") {
		p.ConvertVideo = true
		if !slices.Contains(decodable, base) && !slices.Contains(decodable, video) {
			return p, ErrCannotConvert
		}
	}
	if audio == nil || (slices.Contains(caps.Audio, audio.Codec) && slices.Contains([]string{"aac", "ac3", "eac3", "mp3"}, audio.Codec)) {
		return p, nil
	}
	p.AudioCodec = "aac"
	if ac3 := slices.Index(caps.Audio, "ac3"); ac3 >= 0 {
		if aac := slices.Index(caps.Audio, "aac"); aac < 0 || ac3 < aac {
			p.AudioCodec = "ac3"
		}
	}
	// 0 is a separate file that has not been read: the converter mixes whatever it has
	p.Channels = 2
	switch {
	case audio.Channels == 1:
		p.Channels = 1
	case audio.Channels > 2 && caps.Channels >= 6:
		p.Channels = 6
	}
	return p, nil
}
