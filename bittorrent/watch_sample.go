package bittorrent

import (
	"math"
	"strconv"
)

type fileStatus int

const (
	fileUnknown fileStatus = iota
	fileCurrent
	fileChanged
)

type watchSample struct {
	position, duration float64
}

// A failed read is inconclusive, never a zero position or proof of a stop.
func readWatchSample(read func() map[string]string, verify func() fileStatus) (watchSample, fileStatus) {
	ret := read()
	if status := verify(); status != fileCurrent {
		return watchSample{}, status
	}
	position, posErr := strconv.ParseFloat(ret["watchedTime"], 64)
	duration, durErr := strconv.ParseFloat(ret["videoDuration"], 64)
	if ret["error"] != "" || posErr != nil || durErr != nil ||
		!(position >= 0 && duration > 0 && position <= duration) || math.IsInf(duration, 1) {
		return watchSample{}, fileUnknown
	}
	return watchSample{position, duration}, fileCurrent
}
