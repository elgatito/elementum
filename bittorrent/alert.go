package bittorrent

import (
	"strings"

	lt "github.com/ElementumOrg/libtorrent-go"
)

// Alert is a Go copy of a libtorrent alert that somebody waits for.
// libtorrent frees alerts on the next PopAlerts(), so consumers must not get the raw pointer.
type Alert struct {
	Type     int
	Name     string
	Entry    lt.Entry
	InfoHash string
}

var alertWait = lt.Milliseconds(500)

// readAlerts waits for alerts of the session and handles them.
func (s *Service) readAlerts(session lt.SessionHandle) {
	if session.WaitForAlert(alertWait).Swigcptr() == 0 || s.Closer.IsSet() {
		return
	}

	alerts := session.PopAlerts()
	defer lt.DeleteStdVectorAlerts(alerts)
	for i := range int(alerts.Size()) {
		if alert := alerts.Get(i); alert.Swigcptr() != 0 {
			s.handleAlert(alert)
			logAlert(alert)
		}
	}
}

func (s *Service) handleAlert(ltAlert lt.Alert) {
	ptr := ltAlert.Swigcptr()
	switch alert := (&Alert{Type: ltAlert.Type()}); alert.Type {
	case lt.SaveResumeDataAlertAlertType:
		saveResumeData := lt.SwigcptrSaveResumeDataAlert(ptr)
		if t := s.getTorrentByHandle(saveResumeData.GetHandle()); t != nil {
			alert.Name = t.GetStatus().Name
			alert.InfoHash = t.InfoHash()
		}
		alert.Entry = saveResumeData.ResumeData()
		s.alertsBroadcaster.Broadcast(alert)
	case lt.CacheFlushedAlertAlertType, lt.FileRenamedAlertAlertType, lt.FileRenameFailedAlertAlertType:
		if t := s.getTorrentByHandle(lt.SwigcptrTorrentAlert(ptr).GetHandle()); t != nil {
			alert.InfoHash = t.InfoHash()
			s.alertsBroadcaster.Broadcast(alert)
		}
	case lt.MetadataReceivedAlertAlertType:
		if t := s.getTorrentByHandle(lt.SwigcptrMetadataReceivedAlert(ptr).GetHandle()); t != nil {
			t.gotMetainfo.Set()
		}
	case lt.TrackerReplyAlertAlertType:
		ta := lt.SwigcptrTrackerReplyAlert(ptr)
		if t := s.getTorrentByHandle(ta.GetHandle()); t != nil {
			t.trackers.Store(ta.TrackerUrl(), ta.GetNumPeers())
		}
	case lt.DhtReplyAlertAlertType:
		ta := lt.SwigcptrDhtReplyAlert(ptr)
		if t := s.getTorrentByHandle(ta.GetHandle()); t != nil {
			t.trackers.Store("DHT", ta.GetNumPeers())
		}
	case lt.TorrentFinishedAlertAlertType:
		if t := s.getTorrentByHandle(lt.SwigcptrTorrentFinishedAlert(ptr).GetHandle()); t != nil {
			go t.AlertFinished()
		}
	}
}

// quietAlerts are the categories that are not logged, there are too many of them.
var quietAlerts = int(lt.AlertBlockProgressNotification | lt.AlertDhtLogNotification | lt.AlertTrackerNotification |
	lt.AlertPeerLogNotification | lt.AlertPickerLogNotification | lt.AlertTorrentLogNotification)

func logAlert(alert lt.Alert) {
	category := int(alert.Category())
	if category&quietAlerts != 0 {
		return
	}

	logf := log.Noticef
	switch alert.Type() {
	case lt.PieceFinishedAlertAlertType, lt.SaveResumeDataAlertAlertType, lt.UdpErrorAlertAlertType,
		lt.StateChangedAlertAlertType, lt.TorrentFinishedAlertAlertType:
		return
	case lt.ListenSucceededAlertAlertType:
		logf = log.Warningf
	}
	if category&int(lt.AlertErrorNotification) != 0 {
		logf = log.Errorf
	} else if category&int(lt.AlertPerformanceWarning) != 0 {
		logf = log.Warningf
	}

	message := alert.Message()
	if alert.Type() == lt.ExternalIpAlertAlertType {
		message = hideIP(message)
	}
	logf("%s: %s", alert.What(), message)
}

// hideIP keeps only the first number of the address at the end of a message, as in "external IP received: 192.0.2.1".
func hideIP(message string) string {
	text, address, _ := strings.Cut(message, ": ")
	return text + ": " + address[:max(strings.IndexAny(address, ".:"), 0)] + ".XX.XX.XX"
}
