package ui

import (
	"sync"

	"github.com/elgatito/elementum/xbmc"
)

var (
	apps = HTTPHost{B: Default}
	web  = HTTPHost{B: Default, To: Audience{Web: true}}
)

// background serves code that runs without a request: toasts go to every connected host, questions to the first
// connected one: an app, then Kodi, then the Web UI, so an open browser tab does not take Kodi's questions. With
// nobody connected it logs.
var background = notifying{Multi{apps, LocalKodi, web}}

var (
	notifiersMu sync.RWMutex
	notifiers   []func(Notice)
)

// AddNotifier registers a notify-only sink for background toasts (for packages that ui cannot import). It answers
// no question and does not count as a connected host.
func AddNotifier(f func(Notice)) {
	notifiersMu.Lock()
	notifiers = append(notifiers, f)
	notifiersMu.Unlock()
}

// notifying is Multi plus the notifiers; every other method, Connected included, is Multi's.
type notifying struct{ Multi }

func (n notifying) Notify(notice Notice) {
	n.Multi.Notify(notice)
	notifiersMu.RLock()
	defer notifiersMu.RUnlock()
	for _, f := range notifiers {
		f(notice)
	}
}

// Background returns the host for code without a request. It is never nil.
func Background() Host { return background }

// Toast shows an "Elementum" toast on the background host, with the addon icon for Kodi.
func Toast(message string) { ToastOn(background, message) }

// ToastOn is Toast on a given host.
func ToastOn(h Host, message string) {
	h.Notify(Notice{Title: "Elementum", Message: message, Image: addonIcon()})
}

// For returns the host for code that may hold a request's Kodi host: that Kodi when there is one (output
// unchanged), or the Web UI tab that sent the request (h.UIClient), with the Kodi when the tab is gone. With nil
// (an API session, or a remote Kodi that is not registered) only HTTP clients are reached, never the local Kodi,
// which belongs to somebody else; with none connected it only logs.
func For(h *xbmc.XBMCHost) Host {
	switch {
	case h == nil:
		return httpOnly
	case h.UIClient != "":
		return firstOnly{Multi{HTTPHost{B: Default, To: Audience{Client: h.UIClient}}, Kodi(h)}}
	}
	return Kodi(h)
}

var httpOnly = Multi{apps, web}

// ForClient returns the host for one HTTP client. With that client gone it only logs, so nobody else is asked.
func ForClient(id string) Host {
	return Multi{HTTPHost{B: Default, To: Audience{Client: id}}}
}

// firstOnly is Multi with the toasts going where the questions go: to the first connected host only.
type firstOnly struct{ Multi }

func (f firstOnly) Notify(n Notice) { f.first().Notify(n) }
