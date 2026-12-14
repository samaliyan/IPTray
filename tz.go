package main

// "Time zone follows IP": pure decisions, no Windows calls (unit-tested).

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

// tzWant is the time zone Windows should have for this location. In the
// user's own country (Windows region) that is their original time zone — the
// one they chose, not the services' guess — or, if IPTray never changed it,
// whatever is set now.
func tzWant(info Info, homeRegion, original, current string) string {
	if !info.known() {
		return ""
	}
	if homeRegion != "" && strings.EqualFold(info.CountryCode, homeRegion) {
		if original != "" {
			return original
		}
		return current
	}
	return tzTarget(info)
}

// tzSyncer decides when to change the time zone. A new target is applied
// only after it was seen on two checks in a row (switching VPN servers passes
// briefly through other locations), and only once: if the user then sets
// another time zone by hand, IPTray doesn't fight them until the location
// changes again.
type tzSyncer struct {
	cand      string // target seen on the last check
	applied   string // last target acted on
	immediate bool   // the next target needs no second sighting (user just turned it on)
}

// next returns the time zone to set now, or "" for nothing to do.
func (s *tzSyncer) next(target, current string) string {
	if target == "" {
		s.cand = "" // unknown location: start over
		return ""
	}
	if target != s.cand && !s.immediate {
		s.cand = target
		return ""
	}
	s.cand, s.immediate = target, false
	if strings.EqualFold(target, s.applied) {
		return ""
	}
	s.applied = target
	if sameZone(target, current) {
		return ""
	}
	return target
}

// reset forgets what was applied; immediate: act on the very next result.
func (s *tzSyncer) reset(immediate bool) {
	*s = tzSyncer{immediate: immediate}
}

// sameZone compares Windows time zone IDs.
// A switched-off daylight saving ("…_dstoff") is ignored: it is the user's
// choice within the same zone, not another zone.
func sameZone(a, b string) bool {
	return strings.EqualFold(strings.TrimSuffix(a, dstOffSuffix), strings.TrimSuffix(b, dstOffSuffix))
}

const dstOffSuffix = "_dstoff"

// tzRestoreOnOff: the feature is off and a backup exists. Restore it only if
// the clock still shows the zone IPTray set (otherwise the user has chosen
// one themselves since). The backup is dropped either way.
func tzRestoreOnOff(original, applied, current string) bool {
	return original != "" && applied != "" && current != "" &&
		sameZone(current, applied) && !sameZone(current, original)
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
