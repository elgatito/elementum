package bittorrent

import "testing"

// The name tells the resolution, the release type and the codecs, for sorting and for the list of torrents.
func TestTagsOfName(t *testing.T) {
	for _, test := range []struct {
		name                          string
		resolution, rip, video, audio int
	}{
		{"Movie 2020 1080p BluRay x264 DTS-HD.MA 5.1-GROUP", Resolution1080p, RipBluRay, CodecH264, CodecDTSHDMA},
		{"Movie.2020.2160p.UHD.WEB-DL.HEVC.DD5.1", Resolution4k, RipWeb, CodecH265, CodecAC3},
		{"Movie (2020) 720p HDTV [H.264] AAC2.0", Resolution720p, RipHDTV, CodecUnknown, CodecAAC},
		{"Movie.2020.BDRip.XviD.MP3", Resolution480p, RipBluRay, CodecXVid, CodecMp3}, // xvid goes before bdrip
		{"Movie.2020.BluRay.480p", Resolution480p, RipBluRay, CodecUnknown, CodecUnknown},
		{"Movie.2020.Blu-Ray.x265", Resolution1080p, RipUnknown, CodecH265, CodecUnknown},
		{"Фильм 2020 1080р WEBRip", Resolution1080p, RipWeb, CodecUnknown, CodecUnknown}, // Cyrillic р
		{"Movie 2020", Resolution480p, RipUnknown, CodecUnknown, CodecUnknown},
		{"Movie 2020 DVDScr", Resolution480p, RipDVDScr, CodecUnknown, CodecUnknown},
		{"Movie 2020 SCR", Resolution480p, RipScr, CodecUnknown, CodecUnknown},
		{"Movie 2020 HD-TS x264", Resolution480p, RipTS, CodecH264, CodecUnknown},
		{"Movie 2020 TELECINE", Resolution480p, RipTC, CodecUnknown, CodecUnknown},
		{"Movie 2020 HDCAM", Resolution480p, RipCam, CodecUnknown, CodecUnknown},
		{"Movie 2020 CAM-Rip", Resolution480p, RipCam, CodecUnknown, CodecUnknown},
		// words that only begin like a tag
		{"The Camelot 1080p", Resolution1080p, RipUnknown, CodecUnknown, CodecUnknown},
		{"My Scream 720p", Resolution720p, RipUnknown, CodecUnknown, CodecUnknown},
		{"The Tsunami 720p", Resolution720p, RipUnknown, CodecUnknown, CodecUnknown},
	} {
		f := &TorrentFile{Name: test.name}
		f.initialize()
		if f.Resolution != test.resolution || f.RipType != test.rip || f.VideoCodec != test.video || f.AudioCodec != test.audio {
			t.Errorf("%s: resolution %s, %s, video %s, audio %s", test.name, Resolutions[f.Resolution], Rips[f.RipType], Codecs[f.VideoCodec], Codecs[f.AudioCodec])
		}
	}
}
