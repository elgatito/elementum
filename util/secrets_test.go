package util

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
)

func TestHideSecrets(t *testing.T) {
	for in, want := range map[string]string{
		"for show with map[api_key:[abc123] language:[en]] on https":                                      "for show with map[api_key:[***] language:[en]] on https",
		"GET /3/movie?api_key=abc&language=en":                                                            "GET /3/movie?api_key=***&language=en",
		"map[apikey:[abc123] limit:[100]] on /upnext":                                                     "map[apikey:[***] limit:[100]] on /upnext",
		"http://tracker/announce?passkey=0123abc&x=1":                                                     "http://tracker/announce?passkey=***&x=1",
		`{"access_token": "abc.def", "refresh_token":"ghi"}`:                                              `{"access_token": "***", "refresh_token":"***"}`,
		"map[Authorization:[Bearer abc.def] Accept:[*/*]]":                                                "map[Authorization:[Bearer ***] Accept:[*/*]]",
		`URI:"http://t/1.torrent|Cookie=uid=1; pass=abc"`:                                                 `URI:"http://t/1.torrent|Cookie=***"`,
		"http://t/0123456789abcdef0123456789abcdef/announce":                                              "http://t/***/announce",
		"&tr=http%3A%2F%2Ft%2F0123456789abcdef0123456789abcdef%2Fannounce&x=1":                            "&tr=http%3A%2F%2Ft%2F***%2Fannounce&x=1",
		"/play?uri=http%3A%2F%2Ft%2F1.torrent%3Fid%3D5%26passkey%3Dabc%7CCookie%3Duid%3D1&type=movie 200": "/play?uri=http%3A%2F%2Ft%2F1.torrent%3Fid%3D5%26passkey%3D***&type=movie 200",
		"/play?uri=http%3A%2F%2Ft%2F1.torrent%7CCookie%3Duid%3D1&type=movie 200":                          "/play?uri=http%3A%2F%2Ft%2F1.torrent%7CCookie%3D***&type=movie 200",
		"udp://tracker.opentrackr.org:1337/announce":                                                      "udp://tracker.opentrackr.org:1337/announce",
		"ProxyURL: \"Socks5://user:p%40ss@10.0.0.1:1080\"":                                                "ProxyURL: \"Socks5://user:***@10.0.0.1:1080\"",
		"http://t:80/a@b": "http://t:80/a@b",
		"Simkl token refreshed, API key check passed":                    "Simkl token refreshed, API key check passed",
		"xt=urn:btih:a1f4a68b33dc6362bb2a5e13b6eaf6e1ae830b30&dn=Monkey": "xt=urn:btih:a1f4a68b33dc6362bb2a5e13b6eaf6e1ae830b30&dn=Monkey",
	} {
		var out bytes.Buffer
		if n, err := fmt.Fprint(SecretsHider{&out}, in); out.String() != want || n != len(in) || err != nil {
			t.Errorf("%s\n got %s, %d, %v\nwant %s", in, &out, n, err, want)
		}
	}
}

func BenchmarkHideSecrets(b *testing.B) {
	for name, line := range map[string]string{
		"without": "Priorities: [" + strings.Repeat("120:7:100, ", 60) + "]",
		"with":    "Bad status getting mdblist /upnext with map[apikey:[abc123] limit:[100]] on /upnext: 404/Not Found",
	} {
		b.Run(name, func(b *testing.B) {
			for b.Loop() {
				HideSecrets([]byte(line))
			}
		})
	}
}
