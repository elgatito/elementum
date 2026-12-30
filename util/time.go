package util

import (
	"time"
)

// NowInt64 ...
func NowInt64() int64 {
	return time.Now().UTC().Unix()
}

// NowPlusSecondsInt ..
func NowPlusSecondsInt(seconds int) int {
	return int(time.Now().UTC().Add(time.Duration(seconds) * time.Second).Unix())
}

// UTCBod returns the start of a day for Now().UTC()
func UTCBod() time.Time {
	t := time.Now().UTC()
	year, month, day := t.Date()
	return time.Date(year, month, day, 0, 0, 0, 0, t.Location())
}

// AirDateWithAiredCheck returns the aired date and flag if it was already aired
func AirDateWithAiredCheck(dt string, dateFormat string, allowSameDay bool) (airDate time.Time, isAired bool) {
	airDate, err := time.Parse(dateFormat, dt)
	if err != nil {
		return airDate, false
	}

	now := UTCBod()
	//if we got date with time - we also should compare air time with our time
	if dateFormat != time.DateOnly {
		now = time.Now().UTC()
	}

	if airDate.After(now) || (!allowSameDay && airDate.Equal(now)) {
		return airDate, false
	}

	return airDate, true
}
