package main

// The Settings window's data: what it shows, how it is checked and how it is
// written back to iptray.ini. Pure (no Windows calls), so it is unit-tested;
// settings_windows.go is the window itself.

import (
	"fmt"
	"strconv"
	"strings"
)

// settingsForm is the content of the Settings window as text.
type settingsForm struct {
	Interval   string // seconds
	Method     string // "system" | "builtin"
	Proxy      string
	Notify     string // "country" | "ip" | "off"
	TimeZone   bool
	DateFormat bool
	IPCheck    string // one site per line ("" = defaults)
	Overrides  string // one correction per line
}

// Choices of the drop-down lists, in display order.
var (
	notifyChoices = []choice{
		{"country", "When the country changes"},
		{"ip", "On every IP change"},
		{"off", "Never"},
	}
	methodChoices = []choice{
		{"system", "Windows network settings (like your browser)"},
		{"builtin", "IPTray's own connection"},
	}
)

type choice struct{ value, label string }

func choiceIndex(cs []choice, value string) int {
	for i, c := range cs {
		if c.value == value {
			return i
		}
	}
	return 0
}

const (
	minInterval = 3
	maxInterval = 3600
)

// formFromConfig fills the window from the current settings. ini is the
// file's text: the ipcheck= and override= lines are shown as written, even
// ones IPTray can't use, so nothing is hidden and nothing is lost on Save.
func formFromConfig(c Config, ini string) settingsForm {
	f := settingsForm{
		Interval:   strconv.Itoa(int(c.Interval.Seconds())),
		Method:     c.Method,
		Proxy:      c.Proxy,
		Notify:     c.Notify,
		TimeZone:   c.TimeZone,
		DateFormat: c.DateFormat,
		IPCheck:    strings.Join(c.IPCheck, "\r\n"),
	}
	if c.BadProxy != "" {
		f.Proxy = c.BadProxy // show what is wrong, so it can be fixed
	}
	var ov []string
	for _, o := range c.Overrides {
		ov = append(ov, o.String())
	}
	f.Overrides = strings.Join(ov, "\r\n")
	if ini != "" {
		f.IPCheck = strings.Join(settingLines(ini, "ipcheck"), "\r\n")
		f.Overrides = strings.Join(settingLines(ini, "override"), "\r\n")
	}
	return f
}

// changed reports which fields differ from orig (what the window showed
// when it opened). Only those are checked and written: a setting changed
// meanwhile from the menu is not undone, and a line the user didn't touch
// is never rewritten.
func (f settingsForm) changed(orig settingsForm) map[string]bool {
	lines := func(s string) string { return strings.Join(formLines(s), "\n") }
	return map[string]bool{
		"interval":   strings.TrimSpace(f.Interval) != strings.TrimSpace(orig.Interval),
		"method":     f.Method != orig.Method,
		"proxy":      strings.TrimSpace(f.Proxy) != strings.TrimSpace(orig.Proxy),
		"notify":     f.Notify != orig.Notify,
		"timezone":   f.TimeZone != orig.TimeZone,
		"dateformat": f.DateFormat != orig.DateFormat,
		"ipcheck":    lines(f.IPCheck) != lines(orig.IPCheck),
		"override":   lines(f.Overrides) != lines(orig.Overrides),
	}
}

// edited: the user changed something in the window.
func (f settingsForm) edited(orig settingsForm) bool {
	for _, c := range f.changed(orig) {
		if c {
			return true
		}
	}
	return false
}

// formField names a field, so the window can put the cursor on a mistake.
type formField int

const (
	fieldNone formField = iota
	fieldInterval
	fieldProxy
	fieldIPCheck
	fieldOverrides
)

// validate returns the first mistake in a changed field ("" = all fine)
// and its field.
func (f settingsForm) validate(orig settingsForm) (formField, string) {
	ch := f.changed(orig)
	n, err := strconv.Atoi(strings.TrimSpace(f.Interval))
	if ch["interval"] && (err != nil || n < minInterval || n > maxInterval) {
		return fieldInterval, fmt.Sprintf("Check every: enter a number of seconds from %d to %d.", minInterval, maxInterval)
	}
	// the proxy always: an invalid one stops every check
	if _, ok := parseProxyValue(f.Proxy); !ok {
		return fieldProxy, "The proxy must look like socks5://127.0.0.1:10808 or http://127.0.0.1:10809 — or be empty."
	}
	for i, l := range formLines(f.IPCheck) {
		if ch["ipcheck"] && !validIPCheck(l) {
			return fieldIPCheck, fmt.Sprintf("IP-check site %d is not an https:// address:\n%s", i+1, l)
		}
	}
	for i, l := range formLines(f.Overrides) {
		if _, ok := parseOverrideValue(l); ch["override"] && !ok {
			return fieldOverrides, fmt.Sprintf("Correction %d is not valid:\n%s\n\nWrite it as AS64500=IR,Iran or 203.0.113.0/24=IR,Iran.", i+1, l)
		}
	}
	return fieldNone, ""
}

// apply writes the changed fields into the ini text; comments, unknown
// lines and every untouched setting stay as they are.
func (f settingsForm) apply(ini string, orig settingsForm) string {
	ch := f.changed(orig)
	onOff := func(b bool) string {
		if b {
			return "on"
		}
		return "off"
	}
	set := func(key, value string) {
		if ch[key] {
			ini = withSetting(ini, key, value)
		}
	}
	set("interval", strings.TrimSpace(f.Interval))
	set("method", f.Method)
	set("proxy", strings.TrimSpace(f.Proxy))
	set("notify", f.Notify)
	set("timezone", onOff(f.TimeZone))
	set("dateformat", onOff(f.DateFormat))
	if ch["ipcheck"] {
		ini = withSettingLines(ini, "ipcheck", formLines(f.IPCheck))
	}
	if ch["override"] {
		ini = withSettingLines(ini, "override", formLines(f.Overrides))
	}
	return ini
}

// formLines: the non-empty lines of a multi-line field, trimmed, without duplicates.
func formLines(s string) []string {
	var out []string
	seen := map[string]bool{}
	for _, l := range strings.Split(strings.ReplaceAll(s, "\r", ""), "\n") {
		if l = strings.TrimSpace(l); l != "" && !seen[l] {
			seen[l] = true
			out = append(out, l)
		}
	}
	return out
}
