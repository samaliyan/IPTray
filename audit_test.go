package main

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

// Tests for the fixes of the 2.6.0 audit.

func TestCleanInfo(t *testing.T) {
	big := strings.Repeat("x", 64*1024)
	i, err := cleanInfo(Info{IP: "1.2.3.4", CountryCode: " ir ", City: "a\x00b\u0085c" + big, ISP: "AT&T\n"})
	if err != nil {
		t.Fatal(err)
	}
	if i.CountryCode != "IR" || i.Country == "" || !strings.HasPrefix(i.City, "abc") ||
		len([]rune(i.City)) != maxField || i.ISP != "AT&T" {
		t.Errorf("%+v", i)
	}
	for _, cc := range []string{"", "I", "IRN", "1R", strings.Repeat("A", 60000)} {
		if _, err := cleanInfo(Info{IP: "1.2.3.4", CountryCode: cc}); err == nil {
			t.Errorf("country code %.10q must be refused", cc)
		}
	}
}

// Truncating a huge text took 17 s (quadratic); it must be instant.
func TestTruncationIsLinear(t *testing.T) {
	big := strings.Repeat("ab😀", 30000)
	start := time.Now()
	tip := buildTooltip([]string{big})
	u := utf16Fit(big, 64)
	if d := time.Since(start); d > 200*time.Millisecond {
		t.Errorf("took %v", d)
	}
	if utf16Len(tip) > tooltipMax || len(u) > 64 || !strings.HasSuffix(tip, "…") {
		t.Errorf("tip %d units, fit %d", utf16Len(tip), len(u))
	}
	if cutUTF16("a😀b", 2) != "a" || cutUTF16("a😀b", 3) != "a😀" || cutUTF16("abc", 9) != "abc" {
		t.Error("cutUTF16 must cut on a character boundary")
	}
}

func TestNoDirectFallbackWithWPAD(t *testing.T) {
	c := parseConfig(nil)
	for _, p := range planRoutes(c, ProxySettings{AutoDetect: true}) {
		if p.fallback {
			t.Error("with auto-detect a direct fallback could show the real IP")
		}
	}
	if ps := planRoutes(c, ProxySettings{}); len(ps) != 2 || !ps[1].fallback {
		t.Error("no proxy at all: the direct fallback stays")
	}
}

func TestHTTPSRedirectsOnly(t *testing.T) {
	r := func(s string) *http.Request { u, _ := url.Parse(s); return &http.Request{URL: u} }
	if httpsRedirectsOnly(r("http://x/"), nil) == nil {
		t.Error("https -> http must be refused")
	}
	if httpsRedirectsOnly(r("https://x/"), nil) != nil {
		t.Error("https -> https is fine")
	}
}

func TestRedactProxy(t *testing.T) {
	if got := redactProxy("socks5://me:secret@127.0.0.1:1080"); strings.Contains(got, "secret") {
		t.Error(got)
	}
	if got := redactProxy("http://127.0.0.1:8080"); got != "http://127.0.0.1:8080" {
		t.Error(got)
	}
	if strings.Contains(planRoutes(parseConfig([]string{"proxy=socks5://me:secret@127.0.0.1:1080"}), ProxySettings{})[0].name, "secret") {
		t.Error("the menu shows the route name")
	}
}

func TestMenuTextAndWording(t *testing.T) {
	if menuText("AT&T") != "AT&&T" {
		t.Error("menuText")
	}
	for d, want := range map[time.Duration]string{
		0: "just now", 45 * time.Second: "45 s ago", 3*time.Minute + 5*time.Second: "3 min ago", 2 * time.Hour: "2 h ago",
	} {
		if got := humanAgo(d); got != want {
			t.Errorf("%v: %q, want %q", d, got, want)
		}
	}
}

func TestConfigParsingRobust(t *testing.T) {
	ini := "; " + strings.Repeat("c", 70*1024) + "\r\nproxy=socks5://127.0.0.1:1080\r\n"
	if c := parseConfig(iniLines(ini)); c.Proxy != "socks5://127.0.0.1:1080" {
		t.Error("a long line must not end the file")
	}
	if c := parseConfig(iniLines("interval=20\rnotify=ip\r")); c.Interval != 20*time.Second || c.Notify != "ip" {
		t.Errorf("CR-only line endings: %+v", c)
	}
	for in, want := range map[string]time.Duration{"interval=1": 3 * time.Second, "interval=10000000000": time.Hour, "interval=5000": time.Hour} {
		if c := parseConfig([]string{in}); c.Interval != want {
			t.Errorf("%s: %v, want %v", in, c.Interval, want)
		}
	}
}

func TestSettingLines(t *testing.T) {
	ini := "ipcheck=https://a\r\n; ipcheck=https://commented\r\nIPCHECK = http://b \r\noverride=AS1=IR,Iran\r\n"
	if got := settingLines(ini, "ipcheck"); len(got) != 2 || got[1] != "http://b" {
		t.Errorf("%q", got)
	}
}
