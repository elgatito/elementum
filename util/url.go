package util

import (
	"fmt"
	"net/url"
	"os"
	"strings"
)

// TrailerURL returns trailer url, constructed for Kodi
func TrailerURL(u string) (ret string) {
	if len(u) == 0 {
		return
	}

	if strings.Contains(u, "?v=") {
		ret = fmt.Sprintf("plugin://plugin.video.youtube/play/?video_id=%s", strings.Split(u, "?v=")[1])
	} else {
		ret = fmt.Sprintf("plugin://plugin.video.youtube/play/?video_id=%s", u)
	}

	return
}

// URLQuery adds pairs of names and values to an address
func URLQuery(route string, query ...string) string {
	v := url.Values{}
	for i := 0; i < len(query); i += 2 {
		v.Add(query[i], query[i+1])
	}
	return route + "?" + v.Encode()
}

// EncodeFileURL encode file path into proper url
func EncodeFileURL(u string) (ret string) {
	us := strings.Split(u, string(os.PathSeparator))
	for i, v := range us {
		us[i] = url.PathEscape(v)
	}

	return strings.Join(us, "/")
}

// ReconstructFileURL reconstructs file path from already decoded url with correct separator
func ReconstructFileURL(u string) (ret string) {
	return strings.Join(strings.Split(u, string("/")), string(os.PathSeparator))
}
