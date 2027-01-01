package bittorrent

import "testing"

func TestHideIP(t *testing.T) {
	for message, want := range map[string]string{
		"external IP received: 192.0.2.1":        "external IP received: 192.XX.XX.XX",
		"external IP received: 2001:db8::1:2":    "external IP received: 2001.XX.XX.XX",
		"external IP received: ::1":              "external IP received: .XX.XX.XX",
		"external IP received: something else":   "external IP received: .XX.XX.XX",
		"no address at all, and no colon either": "no address at all, and no colon either: .XX.XX.XX",
	} {
		if got := hideIP(message); got != want {
			t.Errorf("%q is logged as %q, want %q", message, got, want)
		}
	}
}
