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

// formFromConfig fills the window from the current settings.
func formFromConfig(c Config) settingsForm {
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
	return f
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

// validate returns the first mistake ("" = all fine) and its field.
func (f settingsForm) validate() (formField, string) {
	n, err := strconv.Atoi(strings.TrimSpace(f.Interval))
	if err != nil || n < minInterval || n > maxInterval {
		return fieldInterval, fmt.Sprintf("\"Check every\" must be a number of seconds from %d to %d.", minInterval, maxInterval)
	}
	if _, ok := parseProxyValue(f.Proxy); !ok {
		return fieldProxy, "The proxy must look like socks5://127.0.0.1:10808 or http://127.0.0.1:10809 — or be empty."
	}
	for i, l := range formLines(f.IPCheck) {
		if !validIPCheck(l) {
			return fieldIPCheck, fmt.Sprintf("IP-check site %d is not an https:// address:\n%s", i+1, l)
		}
	}
	for i, l := range formLines(f.Overrides) {
		if _, ok := parseOverrideValue(l); !ok {
			return fieldOverrides, fmt.Sprintf("Correction %d is not valid:\n%s\n\nWrite it as AS64500=IR,Iran or 203.0.113.0/24=IR,Iran.", i+1, l)
		}
	}
	return fieldNone, ""
}

// apply writes the form into the ini text; comments and unknown lines stay.
func (f settingsForm) apply(ini string) string {
	onOff := func(b bool) string {
		if b {
			return "on"
		}
		return "off"
	}
	ini = withSetting(ini, "interval", strings.TrimSpace(f.Interval))
	ini = withSetting(ini, "method", f.Method)
	ini = withSetting(ini, "proxy", strings.TrimSpace(f.Proxy))
	ini = withSetting(ini, "notify", f.Notify)
	ini = withSetting(ini, "timezone", onOff(f.TimeZone))
	ini = withSetting(ini, "dateformat", onOff(f.DateFormat))
	ini = withSettingLines(ini, "ipcheck", formLines(f.IPCheck))
	ini = withSettingLines(ini, "override", formLines(f.Overrides))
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
