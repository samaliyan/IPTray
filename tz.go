package main

// "Time zone follows IP": which Windows time zone a location has (pure,
// unit-tested). The when/how of changing it is in follow.go.

import (
	"fmt"
	"strings"
	"time"
	_ "time/tzdata" // Windows PCs have no IANA database for "Time there" in the menu
)

// tzTarget is the Windows time zone for a location ("" = unknown: leave the
// clock alone). The services' own time zone wins; without one (or after a
// correction, which drops it) only countries with a single time zone qualify.
func tzTarget(info Info) string {
	if !info.known() {
		return ""
	}
	if w, ok := ianaToWindows[info.TimeZone]; ok && info.TimeZone != "" {
		return w
	}
	return countryWindowsZone[strings.ToUpper(info.CountryCode)]
}

// sameZone compares Windows time zone IDs. A switched-off daylight saving
// ("…_dstoff") is ignored: it is the user's choice within the same zone.
func sameZone(a, b string) bool {
	return strings.EqualFold(strings.TrimSuffix(a, dstOffSuffix), strings.TrimSuffix(b, dstOffSuffix))
}

const dstOffSuffix = "_dstoff"

// zoneDiffers: the clock at the IP's location (IANA tz) shows another time
// than this PC (localOffset, seconds east of UTC) — only then is
// "Time there" worth a line in the menu.
func zoneDiffers(tz string, now time.Time, localOffset int) bool {
	if tz == "" {
		return false
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return false
	}
	_, off := now.In(loc).Zone()
	return off != localOffset
}

// timeThere is the menu line with the time at the IP's location, e.g.
// "Time there: 14:32 (UTC+01:00, Europe/Paris)"; "" if unknown.
func timeThere(tz string, now time.Time) string {
	if tz == "" {
		return ""
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return ""
	}
	t := now.In(loc)
	_, off := t.Zone()
	sign := '+'
	if off < 0 {
		sign, off = '-', -off
	}
	return fmt.Sprintf("Time there: %s (UTC%c%02d:%02d, %s)", t.Format("15:04"), sign, off/3600, off%3600/60, tz)
}
