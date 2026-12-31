package config

import (
	"net/url"
	"testing"
)

func TestProxyURL(t *testing.T) {
	for want, c := range map[string]Configuration{
		"HTTP://10.0.0.1:3128":       {ProxyType: 2, ProxyHost: "10.0.0.1", ProxyPort: 3128},
		"Socks5://me:@10.0.0.1:1080": {ProxyType: 1, ProxyHost: "10.0.0.1", ProxyPort: 1080, ProxyLogin: "me"},
		"HTTP://[::1]:3128":          {ProxyType: 2, ProxyHost: "[::1]", ProxyPort: 3128},
		"HTTPS://proxy:3128":         {ProxyType: 9, ProxyHost: "proxy", ProxyPort: 3128},
	} {
		if got := proxyURL(&c); got != want {
			t.Errorf("%s, want %s", got, want)
		}
	}

	const login, password = "me@home", "p#ss/w:rd%@ ?"
	u, err := url.Parse(proxyURL(&Configuration{ProxyType: 1, ProxyHost: "10.0.0.1", ProxyPort: 1080, ProxyLogin: login, ProxyPassword: password}))
	if err != nil {
		t.Fatal(err)
	}
	if p, _ := u.User.Password(); u.Scheme != "socks5" || u.Host != "10.0.0.1:1080" || u.User.Username() != login || p != password {
		t.Errorf("read back as %+v", u)
	}
}
