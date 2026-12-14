package main

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

func TestLocaleCandidates(t *testing.T) {
	for cc, want := range map[string]string{
		"FR": "fr-FR fr-Latn-FR",
		"ir": "fa-IR fa-Arab-IR",
		"RS": "sr-RS sr-Cyrl-RS",
		"US": "en-US en-Latn-US", // not in the table: English
		"GB": "en-GB en-Latn-GB",
		"??": "",
		"":   "",
	} {
		if got := strings.Join(localeCandidates(cc), " "); got != want {
			t.Errorf("%s: %q, want %q", cc, got, want)
		}
	}
	for cc, ls := range countryLanguage {
		if !isCountryCode(cc) || !strings.Contains(ls, "_") {
			t.Errorf("bad entry %q=%q", cc, ls)
		}
		for _, c := range localeCandidates(cc) {
			if !validLocaleName(c) {
				t.Errorf("%s gives invalid name %q", cc, c)
			}
		}
	}
}

func TestValidLocaleName(t *testing.T) {
	for _, ok := range []string{"en-US", "fa-IR", "sr-Latn-RS", "zh-Hans-CN"} {
		if !validLocaleName(ok) {
			t.Errorf("%q should be valid", ok)
		}
	}
	// nothing that could break out of the PowerShell quotes or the registry path
	for _, bad := range []string{"", "x", "en-US'; Remove-Item", "en US", "-en", "en-", "en--US", `en\US`, "en-US\"", strings.Repeat("a", 21)} {
		if validLocaleName(bad) {
			t.Errorf("%q should be invalid", bad)
		}
	}
}

func TestFollowWantFormats(t *testing.T) {
	fr := Info{IP: "1.1.1.1", CountryCode: "FR", Source: "x"}
	if got := followWant(fr, "IR", "fa-IR", "fa-IR", "fr-FR"); got != "fr-FR" {
		t.Errorf("abroad: %q", got)
	}
	home := Info{IP: "2.2.2.2", CountryCode: "IR", Source: "x"}
	if got := followWant(home, "IR", "en-US", "fr-FR", "fa-IR"); got != "en-US" {
		t.Errorf("home: back to the user's own (en-US), not the country's: %q", got)
	}
	// a location without a value (e.g. a country Windows has no format for)
	if got := followWant(fr, "IR", "", "fa-IR", ""); got != "" {
		t.Errorf("no target: %q", got)
	}
}

func TestSyncerWithLocales(t *testing.T) {
	var s followSyncer
	s.reset(true)
	if s.next("fr-FR", "FR-fr", sameLocale) != "" {
		t.Error("case differences are the same format")
	}
}

func TestZoneDiffers(t *testing.T) {
	now := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	if !zoneDiffers("Europe/Paris", now, 3*3600+1800) { // Tehran +03:30 vs Paris +02:00 (summer)
		t.Error("different offsets")
	}
	if zoneDiffers("Europe/Paris", now, 2*3600) || zoneDiffers("", now, 0) || zoneDiffers("No/Zone", now, 0) {
		t.Error("same offset / unknown zone: no line")
	}
}

func TestWithSettingLines(t *testing.T) {
	ini := "; ipcheck=https://comment\r\nipcheck=https://a\r\ninterval=10\r\nipcheck=https://b\r\n"
	got := withSettingLines(ini, "ipcheck", []string{"https://c", "https://d"})
	want := "; ipcheck=https://comment\r\nipcheck=https://c\r\nipcheck=https://d\r\ninterval=10\r\n"
	if got != want {
		t.Errorf("replace:\n%q\nwant\n%q", got, want)
	}
	if got := withSettingLines(ini, "ipcheck", nil); got != "; ipcheck=https://comment\r\ninterval=10\r\n" {
		t.Errorf("remove: %q", got)
	}
	if got := withSettingLines("interval=10", "override", nil); got != "interval=10" {
		t.Errorf("nothing to remove, nothing to add: %q", got)
	}
}

func TestParseProxyValue(t *testing.T) {
	for in, want := range map[string]string{
		"":                        "",
		"127.0.0.1:10809":         "http://127.0.0.1:10809",
		"socks5://127.0.0.1:1080": "socks5://127.0.0.1:1080",
		"http://proxy.lan":        "http://proxy.lan",
	} {
		if got, ok := parseProxyValue(in); !ok || got != want {
			t.Errorf("%q -> %q %v, want %q", in, got, ok, want)
		}
	}
	for _, bad := range []string{"ftp://x:1", "socks5://127.0.0.1", "://", "socks5://"} {
		if _, ok := parseProxyValue(bad); ok {
			t.Errorf("%q should be rejected", bad)
		}
	}
}

func TestSettingsForm(t *testing.T) {
	ini := defaultIniText() + "override=AS1=IR,Iran\r\n"
	c := parseConfig(strings.Split(ini, "\n"))
	f := formFromConfig(c, ini)
	orig := f
	if f.Interval != "10" || f.Method != "system" || f.Notify != "country" || f.Overrides != "AS1=IR,Iran" || f.TimeZone || f.DateFormat {
		t.Fatalf("form from defaults: %+v", f)
	}
	if fld, msg := f.validate(orig); msg != "" {
		t.Fatalf("defaults must validate: %v %s", fld, msg)
	}
	// saving the unchanged form changes nothing at all
	if got := f.apply(ini, orig); got != ini {
		t.Errorf("unchanged form rewrote the file:\n%s", got)
	}
	if f.edited(orig) {
		t.Error("nothing was edited")
	}

	f.Interval, f.Method, f.Proxy, f.Notify = " 30 ", "builtin", "socks5://127.0.0.1:10808", "ip"
	f.TimeZone, f.DateFormat = true, true
	f.IPCheck = "https://api.ipify.org\r\n\r\n  https://v4.ident.me \r\nhttps://api.ipify.org"
	f.Overrides = "AS1=IR,Iran\r\n203.0.113.0/24=tr"
	if _, msg := f.validate(orig); msg != "" {
		t.Fatal(msg)
	}
	if !f.edited(orig) {
		t.Error("edited")
	}
	out := f.apply(ini, orig)
	got := parseConfig(strings.Split(out, "\n"))
	if got.Interval != 30*time.Second || got.Method != "builtin" || got.Proxy != "socks5://127.0.0.1:10808" ||
		got.Notify != "ip" || !got.TimeZone || !got.DateFormat || len(got.IPCheck) != 2 || len(got.Overrides) != 2 {
		t.Errorf("applied: %+v", got)
	}
	if !strings.Contains(out, "; interval: seconds between IP checks") {
		t.Error("comments must stay")
	}
	if got.Overrides[1].Name != "Türkiye" && got.Overrides[1].Name != "Turkey" && got.Overrides[1].Name != "TR" {
		t.Errorf("name from the code: %q", got.Overrides[1].Name)
	}

	for _, c := range []struct {
		f     func(*settingsForm)
		field formField
	}{
		{func(f *settingsForm) { f.Interval = "2" }, fieldInterval},
		{func(f *settingsForm) { f.Interval = "abc" }, fieldInterval},
		{func(f *settingsForm) { f.Interval = "99999" }, fieldInterval},
		{func(f *settingsForm) { f.Proxy = "socks5://nohost" }, fieldProxy},
		{func(f *settingsForm) { f.IPCheck = "http://insecure.example" }, fieldIPCheck},
		{func(f *settingsForm) { f.Overrides = "AS1=" }, fieldOverrides},
		{func(f *settingsForm) { f.Overrides = "AS1=XX,Template" }, fieldOverrides},
	} {
		g := formFromConfig(parseConfig(nil), "")
		o := g
		c.f(&g)
		if fld, msg := g.validate(o); fld != c.field || msg == "" {
			t.Errorf("%+v: field %v msg %q, want field %v", g, fld, msg, c.field)
		}
	}
}

func TestBadProxyShownInForm(t *testing.T) {
	f := formFromConfig(parseConfig([]string{"proxy=ftp://nope"}), "")
	if f.Proxy != "ftp://nope" {
		t.Errorf("the invalid value must be shown so it can be fixed: %q", f.Proxy)
	}
	if fld, _ := f.validate(f); fld != fieldProxy {
		t.Error("and it must not validate, even unchanged (it stops every check)")
	}
}

// Lines IPTray can't use are shown and kept; Save only writes what changed,
// so a change made meanwhile from the menu is not undone.
func TestSettingsFormKeepsAndMerges(t *testing.T) {
	ini := "; mine\r\ninterval=10\r\nipcheck=http://my.lan/ip\r\noverride=AS1=XX,todo\r\ntimezone=off\r\n"
	f := formFromConfig(parseConfig(strings.Split(ini, "\n")), ini)
	if f.IPCheck != "http://my.lan/ip" || f.Overrides != "AS1=XX,todo" {
		t.Fatalf("rejected lines must be shown: %q %q", f.IPCheck, f.Overrides)
	}
	orig := f
	f.Interval = "20"
	if _, msg := f.validate(orig); msg != "" {
		t.Fatalf("untouched invalid lines must not block saving: %s", msg)
	}
	// meanwhile the menu turned the time zone on
	now := withSetting(ini, "timezone", "on")
	out := f.apply(now, orig)
	for _, want := range []string{"interval=20", "ipcheck=http://my.lan/ip", "override=AS1=XX,todo", "timezone=on", "; mine"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	// a touched field is checked
	f.IPCheck += "\r\nhttps://ok.example"
	if fld, _ := f.validate(orig); fld != fieldIPCheck {
		t.Error("an edited field with a bad line must not validate")
	}
}

func TestChoices(t *testing.T) {
	if choiceIndex(notifyChoices, "ip") != 1 || choiceIndex(methodChoices, "nonsense") != 0 {
		t.Error("choiceIndex")
	}
	for _, v := range []string{"country", "ip", "off"} {
		if notifyChoices[choiceIndex(notifyChoices, v)].value != v {
			t.Errorf("notify %s missing", v)
		}
	}
}

func TestDefaultIniHasNewKeys(t *testing.T) {
	for _, k := range []string{"\ntimezone=off", "\ndateformat=off"} {
		if !strings.Contains(defaultIni, k) {
			t.Errorf("defaultIni lacks %q", k)
		}
	}
}

func TestSettingsLayout(t *testing.T) {
	items := settingsLayout()
	type rect struct{ x0, y0, x1, y1 int }
	var rs []rect
	ids := map[uint16]bool{}
	for _, it := range items {
		if it.id != 0 && it.id != idsHint {
			if ids[it.id] {
				t.Errorf("duplicate id %d", it.id)
			}
			ids[it.id] = true
		}
		cy := it.cy
		if it.class == clsCombo {
			cy = 13 // a closed drop-down list is one line high
		}
		r := rect{int(it.x), int(it.y), int(it.x + it.cx), int(it.y + cy)}
		if r.x0 < 4 || r.y0 < 4 || r.x1 > settingsW-4 || r.y1 > settingsH-4 {
			t.Errorf("%q (id %d) is outside the window: %+v", it.text, it.id, r)
		}
		if it.style&0xF == bsGroupBox && it.class == clsButton {
			continue // group boxes surround other controls
		}
		for j, o := range rs {
			if r.x0 < o.x1 && o.x0 < r.x1 && r.y0 < o.y1 && o.y0 < r.y1 {
				t.Errorf("%q (id %d) overlaps item %d", it.text, it.id, j)
			}
		}
		rs = append(rs, r)
	}
	for _, id := range []uint16{idsStartup, idsInterval, idsNotify, idsTimeZone, idsDateFormat, idsMethod,
		idsProxy, idsIPCheck, idsOverrides, idsOpenFile, idsFollowNote, idOK, idCancel} {
		if !ids[id] {
			t.Errorf("control %d missing", id)
		}
	}
	// the template: header count matches and every item is DWORD-aligned
	b := buildDialog("IPTray Settings", settingsW, settingsH, items)
	if n := int(b[8]) | int(b[9])<<8; n != len(items) {
		t.Errorf("cdit %d, want %d", n, len(items))
	}
	if os.Getenv("IPTRAY_LAYOUT_DUMP") != "" {
		f, _ := os.Create(os.Getenv("IPTRAY_LAYOUT_DUMP"))
		defer f.Close()
		for _, it := range items {
			fmt.Fprintf(f, "%d\t%d\t%d\t%d\t%d\t%d\t%s\n", it.class, it.style&0xF, it.x, it.y, it.cx, it.cy, it.text)
		}
	}
}
