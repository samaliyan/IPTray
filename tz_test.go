package main

import (
	"strings"
	"testing"
	"time"
)

func TestTimeZoneParsers(t *testing.T) {
	samples := map[string]string{
		"ipapi.co":  `{"ip":"5.9.1.1","city":"Paris","country_code":"FR","country_name":"France","org":"X","timezone":"Europe/Paris"}`,
		"ipwho.is":  `{"ip":"5.9.1.1","success":true,"country":"France","country_code":"FR","city":"Paris","connection":{"isp":"X"},"timezone":{"id":"Europe/Paris","utc":"+01:00"}}`,
		"ipinfo.io": `{"ip":"5.9.1.1","city":"Paris","country":"FR","org":"AS1 X","timezone":"Europe/Paris"}`,
	}
	for _, p := range geoProviders {
		info, err := p.parse([]byte(samples[p.name]))
		if err != nil || info.TimeZone != "Europe/Paris" {
			t.Errorf("%s: err=%v tz=%q", p.name, err, info.TimeZone)
		}
	}
}

func TestOverrideDropsTimeZone(t *testing.T) {
	c := parseConfig([]string{"override=AS1=IR,Iran"})
	info := Info{IP: "5.5.5.5", CountryCode: "AZ", ASN: "AS1", TimeZone: "Asia/Baku", Source: "x"}
	c.applyOverride(&info)
	if info.TimeZone != "" || tzTarget(info) != "Iran Standard Time" {
		t.Errorf("override: tz=%q target=%q", info.TimeZone, tzTarget(info))
	}
}

func TestTimeZoneMap(t *testing.T) {
	for iana, win := range map[string]string{
		"Europe/Paris":     "Romance Standard Time",
		"Asia/Tehran":      "Iran Standard Time",
		"America/New_York": "Eastern Standard Time",
		"Europe/Berlin":    "W. Europe Standard Time",
		"Asia/Kolkata":     "India Standard Time", // new name, CLDR uses Asia/Calcutta
		"Europe/Kyiv":      "FLE Standard Time",
		"Asia/Dubai":       "Arabian Standard Time",
		"Europe/Istanbul":  "Turkey Standard Time",
	} {
		if got := ianaToWindows[iana]; got != win {
			t.Errorf("%s -> %q, want %q", iana, got, win)
		}
	}
	for k, v := range ianaToWindows {
		if k == "" || v == "" || strings.ContainsAny(v, `\"`) {
			t.Errorf("bad entry %q=%q", k, v)
		}
	}
	if _, ok := countryWindowsZone["US"]; ok {
		t.Error("US has several time zones: must not have a country default")
	}
	if countryWindowsZone["IR"] != "Iran Standard Time" || countryWindowsZone["DE"] != "W. Europe Standard Time" {
		t.Error("single-zone countries missing")
	}
}

func TestTZTargetAndWant(t *testing.T) {
	paris := Info{IP: "1.1.1.1", CountryCode: "FR", TimeZone: "Europe/Paris", Source: "ipinfo.io"}
	us := Info{IP: "1.1.1.1", CountryCode: "US", Source: "ipinfo.io"} // no time zone
	unk := unknownInfo("1.1.1.1")
	if tzTarget(paris) != "Romance Standard Time" || tzTarget(us) != "" || tzTarget(unk) != "" {
		t.Error("tzTarget")
	}
	odd := Info{IP: "1.1.1.1", CountryCode: "IR", TimeZone: "Mars/Olympus", Source: "x"}
	if tzTarget(odd) != "Iran Standard Time" {
		t.Error("unknown IANA name should fall back to the country")
	}
	// abroad: the location's zone
	if got := followWant(paris, "IR", "Iran Standard Time", "Iran Standard Time", tzTarget(paris)); got != "Romance Standard Time" {
		t.Errorf("abroad: %q", got)
	}
	// home: the saved original, not the services' guess
	home := Info{IP: "2.2.2.2", CountryCode: "ir", TimeZone: "Asia/Tehran", Source: "x"}
	if got := followWant(home, "IR", "Iran Standard Time_dstoff", "Romance Standard Time", tzTarget(home)); got != "Iran Standard Time_dstoff" {
		t.Errorf("home with backup: %q", got)
	}
	// home, never changed: leave whatever is set
	if got := followWant(home, "IR", "", "Arabian Standard Time", tzTarget(home)); got != "Arabian Standard Time" {
		t.Errorf("home without backup: %q", got)
	}
	if followWant(unk, "IR", "x", "y", tzTarget(unk)) != "" {
		t.Error("unknown location must not change anything")
	}
}

func TestFollowSyncer(t *testing.T) {
	var s followSyncer
	const paris, tehran, berlin = "Romance Standard Time", "Iran Standard Time", "W. Europe Standard Time"
	if s.next(paris, tehran, sameZone) != "" {
		t.Fatal("first sighting must wait for confirmation")
	}
	if s.next(paris, tehran, sameZone) != paris {
		t.Fatal("second sighting must apply")
	}
	if s.next(paris, paris, sameZone) != "" || s.next(paris, tehran, sameZone) != "" {
		t.Fatal("applied once: don't fight a manual change")
	}
	// a server switch passes briefly through Berlin: not applied
	if s.next(berlin, paris, sameZone) != "" || s.next(paris, paris, sameZone) != "" {
		t.Fatal("a single sighting must not change the clock")
	}
	if s.next("", paris, sameZone) != "" || s.next(berlin, paris, sameZone) != "" || s.next(berlin, paris, sameZone) != berlin {
		t.Fatal("new location after confirmation")
	}
	// already in place: nothing to do, but remembered
	s.reset(false)
	s.next(tehran, tehran, sameZone)
	if s.next(tehran, tehran, sameZone) != "" {
		t.Fatal("same zone: no change")
	}
	// turned on by the user: act right away
	s.reset(true)
	if s.next(paris, tehran, sameZone) != paris {
		t.Fatal("immediate after the user turned it on")
	}
	if s.next(berlin, paris, sameZone) != "" {
		t.Fatal("immediate is used up after one result")
	}
	// _dstoff is the same zone
	s.reset(true)
	if s.next(tehran, tehran+"_dstoff", sameZone) != "" {
		t.Fatal("dstoff variant counts as the same zone")
	}
}

func TestRestoreOnOff(t *testing.T) {
	const orig, set = "Iran Standard Time", "Romance Standard Time"
	if !restoreOnOff(orig, set, set, sameZone) {
		t.Error("still ours: restore")
	}
	if restoreOnOff(orig, set, "Arabian Standard Time", sameZone) {
		t.Error("user changed it meanwhile: leave it")
	}
	if restoreOnOff(orig, orig, orig, sameZone) || restoreOnOff(orig, "", set, sameZone) || restoreOnOff("", set, set, sameZone) {
		t.Error("nothing to restore")
	}
}

func TestTimeThere(t *testing.T) {
	now := time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)
	if got := timeThere("Europe/Paris", now); got != "Time there: 13:00 (UTC+01:00, Europe/Paris)" {
		t.Errorf("paris: %q", got)
	}
	if got := timeThere("Asia/Tehran", now); got != "Time there: 15:30 (UTC+03:30, Asia/Tehran)" {
		t.Errorf("tehran: %q", got)
	}
	if got := timeThere("America/St_Johns", now); got != "Time there: 08:30 (UTC-03:30, America/St_Johns)" {
		t.Errorf("st johns: %q", got)
	}
	if timeThere("", now) != "" || timeThere("No/Such_Zone", now) != "" {
		t.Error("unknown zone must give no line")
	}
}

func TestTimeZoneSetting(t *testing.T) {
	if parseConfig(nil).TimeZone || parseConfig(strings.Split(defaultIni, "\n")).TimeZone {
		t.Error("off by default")
	}
	if !parseConfig([]string{"timezone=ON"}).TimeZone || parseConfig([]string{"timezone=on", "timezone=off"}).TimeZone {
		t.Error("parse timezone=")
	}
	// replaced in place; comments mentioning it stay
	ini := "; timezone: ...\r\n;   on = follow\r\ninterval=10\r\ntimezone=off\r\nnotify=ip\r\n"
	got := withSetting(ini, "timezone", "on")
	want := "; timezone: ...\r\n;   on = follow\r\ninterval=10\r\ntimezone=on\r\nnotify=ip\r\n"
	if got != want {
		t.Errorf("replace:\n%q\nwant\n%q", got, want)
	}
	// missing (settings file of an older version): appended
	if got := withSetting("interval=10", "timezone", "on"); got != "interval=10\r\ntimezone=on\r\n" {
		t.Errorf("append: %q", got)
	}
	// duplicates collapse to one
	if got := withSetting("TimeZone = on\r\ntimezone=on\r\n", "timezone", "off"); got != "timezone=off\r\n" {
		t.Errorf("dupes: %q", got)
	}
	if !parseConfig(strings.Split(withSetting(defaultIniText(), "timezone", "on"), "\n")).TimeZone {
		t.Error("round trip")
	}
}

func TestTZAliases(t *testing.T) {
	for alias := range tzAliases {
		if ianaToWindows[alias] == "" {
			t.Errorf("%s has no Windows zone", alias)
		}
	}
	if tzTarget(Info{IP: "1.1.1.1", Country: "Ukraine", CountryCode: "UA"}) != "FLE Standard Time" {
		t.Error("UA needs a main zone")
	}
	// a zone this Windows lacks falls back to the country's main zone
	got := tzTargetWith(Info{IP: "1.1.1.1", Country: "Ukraine", CountryCode: "UA", TimeZone: "Europe/Kyiv"},
		func(z string) bool { return z != "FLE Standard Time" })
	if got != "" {
		t.Errorf("nothing known: %q", got)
	}
	got = tzTargetWith(Info{IP: "1.1.1.1", Country: "Iran", CountryCode: "IR", TimeZone: "Asia/Nowhere"}, nil)
	if got != "Iran Standard Time" {
		t.Errorf("country fallback: %q", got)
	}
}
