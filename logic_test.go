package main

import (
	"encoding/json"
	"fmt"
	"image/color"
	"os"
	"testing"
	"time"
)

func TestDecideGeo(t *testing.T) {
	known := Info{IP: "1.1.1.1", CountryCode: "DE", Source: "ipinfo.io"}
	unk := unknownInfo("1.1.1.1")
	cases := []struct {
		name                     string
		prev                     Info
		prevHas                  bool
		ip                       string
		force, cacheHit, backoff bool
		want                     geoAction
	}{
		{"force always fetches", known, true, "1.1.1.1", true, true, true, geoFetch},
		{"same ip known -> reuse", known, true, "1.1.1.1", false, false, true, geoReuse},
		{"same ip unknown -> retry", unk, true, "1.1.1.1", false, false, false, geoFetch},
		{"same ip unknown, backoff -> skip", unk, true, "1.1.1.1", false, false, true, geoSkip},
		{"new ip same block -> cache", known, true, "1.1.1.9", false, true, false, geoFromCache},
		{"new ip, backoff -> skip", known, true, "2.2.2.2", false, false, true, geoSkip},
		{"new ip -> fetch", known, true, "2.2.2.2", false, false, false, geoFetch},
		{"first run -> fetch", Info{}, false, "2.2.2.2", false, false, false, geoFetch},
	}
	for _, c := range cases {
		if got := decideGeo(c.prev, c.prevHas, c.ip, c.force, c.cacheHit, c.backoff); got != c.want {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}

func TestGeoBackoff(t *testing.T) {
	var b geoBackoff
	now := time.Now()
	if b.active(now) {
		t.Fatal("fresh backoff must be inactive")
	}
	b.failure(now)
	if !b.active(now.Add(10*time.Second)) || b.active(now.Add(16*time.Second)) {
		t.Error("first failure: 15 seconds")
	}
	for i := 0; i < 10; i++ {
		b.failure(now)
	}
	if b.active(now.Add(10*time.Minute + time.Second)) {
		t.Error("backoff must cap at 10 minutes")
	}
	b.success()
	if b.active(now) {
		t.Error("success resets")
	}
}

func TestNotifier(t *testing.T) {
	ir := Info{IP: "5.5.5.1", CountryCode: "IR", Source: "x"}
	ir2 := Info{IP: "5.5.5.2", CountryCode: "IR", Source: "x", ISP: "different spelling"}
	de := Info{IP: "9.9.9.9", CountryCode: "DE", Source: "x"}
	nl := Info{IP: "8.8.8.8", CountryCode: "NL", Source: "x"}
	unk := unknownInfo("7.7.7.7")

	var n notifier
	if got := n.decide("country", de, false); got != "Current IP" {
		t.Errorf("first: %q", got)
	}
	// switching DE -> NL passes briefly through IR (no VPN): no toast for IR
	if got := n.decide("country", ir, false); got != "" {
		t.Errorf("transient IR must be quiet: %q", got)
	}
	if got := n.decide("country", nl, false); got != "" {
		t.Errorf("NL first sighting must wait: %q", got)
	}
	if got := n.decide("country", nl, false); got != "Location changed" {
		t.Errorf("NL confirmed: %q", got)
	}
	if got := n.decide("country", unk, false); got != "" {
		t.Errorf("unknown must be quiet: %q", got)
	}
	if got := n.decide("country", nl, false); got != "" {
		t.Errorf("same country again must be quiet: %q", got)
	}

	var rot notifier
	rot.decide("country", ir, false)
	for i := 0; i < 3; i++ {
		if got := rot.decide("country", ir2, false); got != "" {
			t.Errorf("rotating IP / ISP spelling in same country must be quiet: %q", got)
		}
	}

	var s notifier
	if got := s.decide("country", ir, true); got != "" {
		t.Errorf("silent start: %q", got)
	}
	s.decide("country", de, true)
	if got := s.decide("country", de, true); got != "Location changed" {
		t.Errorf("after silent start, changes still notify: %q", got)
	}

	var ipm notifier
	ipm.decide("ip", ir, false)
	if got := ipm.decide("ip", ir2, false); got != "IP changed" {
		t.Errorf("ip mode: %q", got)
	}
	var off notifier
	if off.decide("off", ir, false) != "" || off.decide("off", de, false) != "" || off.decide("off", de, false) != "" {
		t.Error("off must be silent")
	}
}

func TestGeoBackoffsPerBlock(t *testing.T) {
	m := geoBackoffs{}
	now := time.Now()
	m.get("5.5.5.1").failure(now)
	if !m.get("5.5.5.200").active(now) {
		t.Error("same /24 shares the backoff")
	}
	if m.get("9.9.9.9").active(now) {
		t.Error("another network must not be blocked")
	}
}

func TestMinGap(t *testing.T) {
	g := minGap{gap: 3 * time.Second}
	now := time.Now()
	if g.wait(now) != 0 {
		t.Error("first is free")
	}
	g.mark(now)
	if w := g.wait(now.Add(time.Second)); w != 2*time.Second {
		t.Errorf("wait %v", w)
	}
	if g.wait(now.Add(4*time.Second)) != 0 {
		t.Error("after the gap it's free")
	}
}

func TestIPv6Leak(t *testing.T) {
	de := Info{IP: "9.9.9.9", CountryCode: "DE", Source: "x"}
	v6ir := Info{IP: "2a01::1", CountryCode: "IR", Country: "Iran", Source: "x"}
	v6de := Info{IP: "2a01::2", CountryCode: "de", Country: "Germany", Source: "x"}
	if leak, c := ipv6Leak(de, v6ir); !leak || c != "Iran" {
		t.Errorf("leak not detected")
	}
	if leak, _ := ipv6Leak(de, v6de); leak {
		t.Error("same country is not a leak")
	}
	if leak, _ := ipv6Leak(de, Info{}); leak {
		t.Error("no IPv6 is not a leak")
	}
	if leak, _ := ipv6Leak(de, unknownInfo("2a01::3")); leak {
		t.Error("unknown IPv6 location is not a leak")
	}
}

func TestPlanRoutes(t *testing.T) {
	sys := Config{Method: "system"}
	// no proxy: Windows route, direct fallback is harmless
	r := planRoutes(sys, ProxySettings{})
	if len(r) != 2 || r[0].kind != routeWindows || !r[1].fallback || r[1].proxy != "" {
		t.Errorf("no proxy: %+v", r)
	}
	// manual proxy: fallback only via the same proxy, never direct
	r = planRoutes(sys, ProxySettings{Enabled: true, Server: "127.0.0.1:10809"})
	if len(r) != 2 || r[1].proxy != "http://127.0.0.1:10809" {
		t.Errorf("manual proxy: %+v", r)
	}
	// PAC: no fallback at all
	r = planRoutes(sys, ProxySettings{PACURL: "http://127.0.0.1/pac"})
	if len(r) != 1 || r[0].kind != routeWindows {
		t.Errorf("PAC: %+v", r)
	}
	// builtin
	r = planRoutes(Config{Method: "builtin"}, ProxySettings{Enabled: true, Server: "socks=127.0.0.1:1080"})
	if len(r) != 1 || r[0].kind != routeBuiltin || r[0].proxy != "socks5://127.0.0.1:1080" {
		t.Errorf("builtin: %+v", r)
	}
	// ini proxy wins
	r = planRoutes(Config{Method: "system", Proxy: "http://1.2.3.4:8080"}, ProxySettings{PACURL: "x"})
	if len(r) != 1 || r[0].proxy != "http://1.2.3.4:8080" {
		t.Errorf("ini proxy: %+v", r)
	}
}

func TestBadgeColorsReadable(t *testing.T) {
	codes := []string{"US", "GB", "DE", "NL", "FR", "TR", "IR", "AE", "SE", "FI", "CA", "SG", "JP", "RU", "??"}
	for c1 := 'A'; c1 <= 'Z'; c1++ {
		for c2 := 'A'; c2 <= 'Z'; c2 += 5 {
			codes = append(codes, string([]rune{c1, c2}))
		}
	}
	for _, c := range codes {
		col := countryColor(c)
		if r := contrastWithWhite(col); r < 4.5 {
			t.Errorf("%s: contrast %.2f < 4.5 (%v)", c, r, col)
		}
		if col == styleStaleBG || col == styleLoadingBG {
			t.Errorf("%s collides with a status colour", c)
		}
	}
	if contrastWithWhite(styleLoadingBG) < 4.5 {
		t.Error("status colours must be readable")
	}
	if relLuminance(styleErrorBG) < 0.5 || relLuminance(styleErrorFG) > 0.05 {
		t.Error("error badge must be light with dark text")
	}
	// stale and error badges use dark text on a light badge
	for name, pair := range map[string][2]color.RGBA{
		"stale": {styleStaleBG, styleStaleFG},
		"error": {styleErrorBG, styleErrorFG},
	} {
		if r := contrast(pair[0], pair[1]); r < 4.5 {
			t.Errorf("%s badge text contrast %.2f < 4.5", name, r)
		}
	}
}

func TestShortError(t *testing.T) {
	s := shortError("Windows network settings: api.ipify.org: timeout | ipv4.icanhazip.com: timeout || fallback: x")
	if s != "Windows network settings: api.ipify.org: timeout" {
		t.Errorf("got %q", s)
	}
}

// versioninfo.json (exe Properties) and version.go must agree.
func TestVersionInSync(t *testing.T) {
	for _, p := range []string{"versioninfo.json", "setup/versioninfo.json"} {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		var v struct {
			FixedFileInfo struct {
				FileVersion struct{ Major, Minor, Patch int }
			}
			StringFileInfo struct{ FileVersion, ProductVersion string }
		}
		if err := json.Unmarshal(b, &v); err != nil {
			t.Fatal(err)
		}
		fv := v.FixedFileInfo.FileVersion
		if got := fmt.Sprintf("%d.%d.%d", fv.Major, fv.Minor, fv.Patch); got != appVersion ||
			v.StringFileInfo.FileVersion != appVersion || v.StringFileInfo.ProductVersion != appVersion {
			t.Errorf("%s says %s / %s, version.go says %s", p, got, v.StringFileInfo.FileVersion, appVersion)
		}
	}
	sv, _ := os.ReadFile("setup/version.go")
	if !containsStr(string(sv), `"`+appVersion+`"`) {
		t.Errorf("setup/version.go out of sync with %s", appVersion)
	}
	for _, p := range []string{"app.manifest", "setup.manifest"} {
		b, _ := os.ReadFile(p)
		if !containsStr(string(b), `name="IPTray" version="`+appVersion+`.0"`) &&
			!containsStr(string(b), `version="`+appVersion+`.0"`) {
			t.Errorf("%s: assemblyIdentity version is not %s.0", p, appVersion)
		}
	}
	if cl, _ := os.ReadFile("CHANGELOG.md"); !containsStr(string(cl), "## "+appVersion) {
		t.Errorf("CHANGELOG.md has no entry for %s", appVersion)
	}
}

func containsStr(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func TestOrderEndpoints(t *testing.T) {
	eps := []string{"a", "b", "c", "d"}
	now := time.Now()
	none := map[string]time.Time{}
	if got := orderEndpoints(eps, "c", none, now); fmt.Sprint(got) != "[c a b d]" {
		t.Errorf("got %v", got)
	}
	if fmt.Sprint(orderEndpoints(eps, "zzz", none, now)) != "[a b c d]" || fmt.Sprint(eps) != "[a b c d]" {
		t.Error("unknown last-good keeps order and input is not modified")
	}
	// a site that failed/disagreed recently goes last, even if it was lastGood
	dem := map[string]time.Time{"a": now.Add(time.Minute), "c": now.Add(time.Minute), "d": now.Add(-time.Minute)}
	if got := orderEndpoints(eps, "c", dem, now); fmt.Sprint(got) != "[b d a c]" {
		t.Errorf("demoted: %v", got)
	}
}

func TestBuildTooltip(t *testing.T) {
	long := "Very Long Internet Service Provider Name Incorporated Holding Company Limited"
	tip := buildTooltip([]string{"⚠ IPv6 bypasses the VPN (Iran)", "185.220.101.254", "Frankfurt am Main, Germany"}, long, "(checked via fallback route)")
	if utf16Len(tip) > tooltipMax {
		t.Fatalf("too long: %d", utf16Len(tip))
	}
	for _, must := range []string{"IPv6", "185.220.101.254", "Frankfurt am Main, Germany"} {
		if !containsStr(tip, must) {
			t.Errorf("required line %q lost: %q", must, tip)
		}
	}
	if containsStr(tip, long) {
		t.Errorf("optional line should have been dropped: %q", tip)
	}
	if got := buildTooltip([]string{"a"}, "b", "", "c"); got != "a\nb\nc" {
		t.Errorf("got %q", got)
	}
}

func TestTruncateRunes(t *testing.T) {
	if got := truncate("Tehrān — Iran", 6); got != "Tehrān…" {
		t.Errorf("got %q", got)
	}
	if got := truncate("تهران", 3); got != "تهر…" {
		t.Errorf("got %q", got)
	}
}

func TestASNTrimAndCountries(t *testing.T) {
	info, err := geoProviders[0].parse([]byte(`{"ip":"1.2.3.4","country":"UZ","org":"AS12345 Uzbektelecom"}`))
	if err != nil || info.ISP != "Uzbektelecom" || info.Country != "Uzbekistan" {
		t.Errorf("got %+v %v", info, err)
	}
	info, _ = geoProviders[0].parse([]byte(`{"ip":"1.2.3.4","country":"SE","org":"Sample AB"}`))
	if info.ISP != "Sample AB" {
		t.Errorf("org without ASN must stay intact: %q", info.ISP)
	}
	if len(countryNames) < 249 || countryNames["IR"] != "Iran" {
		t.Error("country table incomplete")
	}
}

func contrast(a, b color.RGBA) float64 {
	la, lb := relLuminance(a), relLuminance(b)
	if la < lb {
		la, lb = lb, la
	}
	return (la + 0.05) / (lb + 0.05)
}

func TestUTF16Fit(t *testing.T) {
	// "ab" + emoji (2 UTF-16 units) + "cd": cutting must never split the emoji
	s := "ab\U0001F600cd"
	for max := 1; max <= 7; max++ {
		u := utf16Fit(s, max)
		if len(u) > max {
			t.Errorf("max %d: got %d units", max, len(u))
		}
		for i, c := range u {
			if c >= 0xD800 && c <= 0xDBFF && (i+1 >= len(u) || u[i+1] < 0xDC00 || u[i+1] > 0xDFFF) {
				t.Errorf("max %d: lone high surrogate in %v", max, u)
			}
		}
	}
	if got := utf16Fit("abc", 10); len(got) != 3 {
		t.Errorf("short string must be unchanged: %v", got)
	}
}

func TestASNOverride(t *testing.T) {
	c := parseConfig([]string{"override=as64500=ir,Iran", "override=AS=XX,bad", "override=ASabc=XX,bad"})
	if len(c.Overrides) != 1 || c.Overrides[0].ASN != "AS64500" || c.Overrides[0].Net != nil {
		t.Fatalf("parse: %+v", c.Overrides)
	}
	// rotating addresses from anywhere in the network are all corrected
	for _, ip := range []string{"192.0.2.10", "198.51.100.77"} {
		info := Info{IP: ip, ASN: "AS64500", CountryCode: "AZ", Country: "Azerbaijan", City: "Baku", Region: "Baku City", Source: "x"}
		c.applyOverride(&info)
		if info.CountryCode != "IR" || info.Country != "Iran" || info.City != "" || info.Source != overrideSource {
			t.Errorf("%s not corrected: %+v", ip, info)
		}
	}
	other := Info{IP: "192.0.2.10", ASN: "AS65000", CountryCode: "DE", Source: "x"}
	c.applyOverride(&other)
	if other.CountryCode != "DE" {
		t.Error("another network must not be touched")
	}
}

func TestEditOverrides(t *testing.T) {
	ini := "interval=10\r\n;override=AS64500=XX,Country name\r\noverride=AS64500=AZ,Azerbaijan\r\n"
	got := withOverride(ini, "AS64500", "ir", "Iran")
	if !containsStr(got, "override=AS64500=IR,Iran\r\n") || containsStr(got, "override=AS64500=AZ") {
		t.Errorf("withOverride: %q", got)
	}
	if !containsStr(got, ";override=AS64500=XX") || !containsStr(got, "interval=10") {
		t.Errorf("comments and other lines must stay: %q", got)
	}
	c := parseConfig(splitLines(got))
	if len(c.Overrides) != 1 || c.Overrides[0].Code != "IR" {
		t.Errorf("result must parse to one override: %+v", c.Overrides)
	}
	removed := withoutOverride(got, "as64500")
	if c := parseConfig(splitLines(removed)); len(c.Overrides) != 0 {
		t.Errorf("not removed: %q", removed)
	}
	if got := withOverride("interval=5", "203.0.113.0/24", "IR", "Iran"); got != "interval=5\r\noverride=203.0.113.0/24=IR,Iran\r\n" {
		t.Errorf("no trailing newline case: %q", got)
	}
}

func splitLines(s string) []string {
	var out []string
	cur := ""
	for _, r := range s {
		if r == '\n' {
			out = append(out, cur)
			cur = ""
			continue
		}
		if r != '\r' {
			cur += string(r)
		}
	}
	return append(out, cur)
}

func TestNormASNAndProviders(t *testing.T) {
	for in, want := range map[string]string{"AS29049 ": "AS29049", "as1": "AS1", "29049": "AS29049", "0": "", "": "", "ASx": ""} {
		if got := normASN(in); got != want {
			t.Errorf("normASN(%q)=%q want %q", in, got, want)
		}
	}
	a, _ := geoProviders[0].parse([]byte(`{"ip":"1.2.3.4","country":"AZ","org":"AS29049 Delta Telecom Ltd"}`))
	b, _ := geoProviders[1].parse([]byte(`{"ip":"1.2.3.4","success":true,"country":"Azerbaijan","country_code":"AZ","connection":{"isp":"Delta Telecom","asn":29049}}`))
	c, _ := geoProviders[2].parse([]byte(`{"ip":"1.2.3.4","country_code":"AZ","country_name":"Azerbaijan","org":"Delta Telecom","asn":"AS29049"}`))
	for i, x := range []Info{a, b, c} {
		if x.ASN != "AS29049" {
			t.Errorf("provider %d ASN %q", i, x.ASN)
		}
	}
	if a.ISP != "Delta Telecom Ltd" {
		t.Errorf("ISP %q", a.ISP)
	}
}

func TestEditConfigSafety(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/iptray.ini"
	// missing file: starts from the defaults
	if err := editConfigAt(path, func(s string) string { return withOverride(s, "AS64500", "IR", "Iran") }); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	if !containsStr(string(b), "interval=10") || !containsStr(string(b), "override=AS64500=IR,Iran") {
		t.Errorf("defaults + override expected: %q", b)
	}
	// unreadable (here: a directory) -> error, nothing overwritten
	if err := editConfigAt(dir, func(s string) string { return "x" }); err == nil {
		t.Error("a read error must not be treated as 'missing file'")
	}
	// UTF-16 file (Notepad "Unicode") is read and written back as UTF-8
	u16 := []byte{0xFF, 0xFE}
	for _, r := range "proxy=127.0.0.1:1080\r\n" {
		u16 = append(u16, byte(r), 0)
	}
	os.WriteFile(path, u16, 0644)
	if c, _ := parseConfigFile(path); c.Proxy != "http://127.0.0.1:1080" {
		t.Errorf("UTF-16 not parsed: %+v", c)
	}
	editConfigAt(path, func(s string) string { return withOverride(s, "AS1", "IR", "Iran") })
	b, _ = os.ReadFile(path)
	if c := parseConfig(splitLines(string(b))); c.Proxy != "http://127.0.0.1:1080" || len(c.Overrides) != 1 {
		t.Errorf("settings lost after edit: %q", b)
	}
	if _, err := os.Stat(path + ".tmp"); err == nil {
		t.Error("temp file left behind")
	}
}

func TestOverrideNormalisation(t *testing.T) {
	ini := "override=203.0.113.7/24=IR,Iran\r\noverride=AS029049=IR,Iran\r\n"
	if got := withoutOverride(ini, "203.0.113.0/24"); containsStr(got, "203.0.113.7/24") {
		t.Errorf("non-canonical CIDR not removed: %q", got)
	}
	if got := withoutOverride(ini, "AS29049"); containsStr(got, "AS029049") {
		t.Errorf("ASN with leading zero not removed: %q", got)
	}
	c := parseConfig([]string{"override=AS29049=Iran", "override=AS29049=XX,Country name", "override=AS 29049=ir,Iran"})
	if len(c.Overrides) != 1 || c.Overrides[0].Code != "IR" || c.Overrides[0].ASN != "AS29049" {
		t.Errorf("only the valid line (with space in ASN) should parse: %+v", c.Overrides)
	}
	for in, want := range map[string]string{"AS029049": "AS29049", "AS 29049": "AS29049", "AS000": ""} {
		if got := normASN(in); got != want {
			t.Errorf("normASN(%q)=%q want %q", in, got, want)
		}
	}
	a, _ := geoProviders[0].parse([]byte(`{"ip":"1.2.3.4","country":"AZ","org":"AS29049"}`))
	if a.ASN != "AS29049" || a.ISP != "" {
		t.Errorf("org with only the ASN: %+v", a)
	}
}

func TestCorrectionQuiet(t *testing.T) {
	az := Info{IP: "1.1.1.1", CountryCode: "AZ", Source: "x"}
	ir := Info{IP: "1.1.1.1", CountryCode: "IR", Source: overrideSource}
	var n notifier
	n.decide("country", az, false)
	n.rebase(true)
	// a check that started before the correction still reports AZ
	if got := n.decide("country", az, false); got != "" {
		t.Errorf("stale result during quiet period: %q", got)
	}
	for i := 0; i < 3; i++ {
		if got := n.decide("country", ir, false); got != "" {
			t.Errorf("own correction must not toast: %q", got)
		}
	}
	// after the quiet period, a real move still notifies
	de := Info{IP: "9.9.9.9", CountryCode: "DE", Source: "x"}
	n.decide("country", de, false)
	if got := n.decide("country", de, false); got != "Location changed" {
		t.Errorf("real change after correction: %q", got)
	}
	// removing the correction is quiet as well
	n.decide("country", ir, false)
	n.decide("country", ir, false)
	n.rebase(false)
	if got := n.decide("country", ir, false); got != "" { // stale, still corrected
		t.Errorf("stale corrected result: %q", got)
	}
	if got := n.decide("country", az, false); got != "" {
		t.Errorf("removal must not toast: %q", got)
	}
	n.decide("country", az, false)
	if n.quietWant != 0 {
		t.Error("quiet period must end")
	}
	// IPv6 not covered by a range correction is not reported as a leak
	v6 := Info{IP: "2001:db8::1", CountryCode: "AZ", Country: "Azerbaijan", Source: "x"}
	if leak, _ := ipv6Leak(ir, v6); leak {
		t.Error("false IPv6 warning after a correction")
	}
}

func TestOfflineLooksDifferentFromEveryCountry(t *testing.T) {
	dist := func(a, b color.RGBA) int {
		d := func(x, y uint8) int {
			if x > y {
				return int(x - y)
			}
			return int(y - x)
		}
		return d(a.R, b.R) + d(a.G, b.G) + d(a.B, b.B)
	}
	codes := []string{"US", "GB", "DE", "NL", "FR", "TR", "IR", "AE", "SE", "FI", "CA", "SG", "JP", "RU"}
	for c1 := 'A'; c1 <= 'Z'; c1++ {
		for c2 := 'A'; c2 <= 'Z'; c2++ {
			codes = append(codes, string([]rune{c1, c2}))
		}
	}
	for _, c := range codes {
		col := countryColor(c)
		if dist(col, styleStaleBG) < 150 || dist(col, styleLoadingBG) < 60 {
			t.Errorf("%s badge %v too close to the offline/loading badge", c, col)
		}
	}
	if !needsLightEdge(countryColor("DE")) {
		t.Error("black DE badge needs a light edge for dark taskbars")
	}
	if needsLightEdge(countryColor("IR")) || needsLightEdge(styleStaleBG) {
		t.Error("only very dark badges get the light edge")
	}
	// the offline slash really changes the badge
	img := renderBadge(16, styleStaleBG, styleStaleFG, "DE")
	before := img.RGBAAt(3, 12)
	drawOfflineSlash(img)
	if after := img.RGBAAt(3, 12); after.R <= after.G || after == before {
		t.Errorf("no red slash drawn: %v -> %v", before, after)
	}
}
