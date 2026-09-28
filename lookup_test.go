package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestParsers(t *testing.T) {
	samples := map[string]string{
		"ipapi.co":  `{"ip":"5.9.1.1","city":"Frankfurt am Main","region":"Hesse","country_code":"DE","country_name":"Germany","org":"Hetzner Online GmbH"}`,
		"ipwho.is":  `{"ip":"5.9.1.1","success":true,"country":"Germany","country_code":"DE","region":"Hesse","city":"Frankfurt","connection":{"isp":"Hetzner"}}`,
		"ipinfo.io": `{"ip":"5.9.1.1","city":"Frankfurt","region":"Hesse","country":"DE","org":"AS24940 Hetzner Online GmbH"}`,
	}
	for _, p := range geoProviders {
		info, err := p.parse([]byte(samples[p.name]))
		if err != nil || info.IP != "5.9.1.1" || info.CountryCode != "DE" || info.City == "" || info.ISP == "" {
			t.Errorf("%s: err=%v info=%+v", p.name, err, info)
		}
	}
}

// fake services: ipapi.co says AZ, the other two say IR.
func fakeServer() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/ipapi/"):
			json.NewEncoder(w).Encode(map[string]string{"ip": "5.5.5.5", "country_name": "Azerbaijan", "country_code": "AZ", "city": "Baku", "org": "X"})
		case r.URL.Path == "/slow":
			time.Sleep(1 * time.Second)
			w.Write([]byte("9.9.9.9"))
		case strings.HasPrefix(r.URL.Path, "/ipwho/"):
			w.Write([]byte(`{"ip":"5.5.5.5","success":true,"country":"Iran","country_code":"IR","region":"Tehran","city":"Tehran","connection":{"isp":"MCI"}}`))
		case strings.HasPrefix(r.URL.Path, "/ipinfo/"):
			w.Write([]byte(`{"ip":"5.5.5.5","city":"Tehran","region":"Tehran","country":"ir","org":"AS197207 MCI"}`))
		case r.URL.Path == "/broken":
			w.WriteHeader(502)
		case r.URL.Path == "/html":
			w.Write([]byte("<html>captive portal</html>"))
		default:
			w.Write([]byte("5.5.5.5\n"))
		}
	}))
}

func TestFetchIPAndConsensus(t *testing.T) {
	srv := fakeServer()
	defer srv.Close()
	orig := geoProviders
	geoProviders = []geoProvider{
		{name: "ipinfo.io", url: func(ip string) string { return srv.URL + "/ipinfo/" + ip }, parse: orig[0].parse},
		{name: "ipwho.is", url: func(ip string) string { return srv.URL + "/ipwho/" + ip }, parse: orig[1].parse},
		{name: "ipapi.co", url: func(ip string) string { return srv.URL + "/ipapi/" + ip }, parse: orig[2].parse},
	}
	defer func() { geoProviders = orig }()

	f := newGoFetcher(nil)
	defer f.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// broken endpoint and a non-IP (captive portal) answer are skipped
	ip, from, err := fetchIP(ctx, f, []string{srv.URL + "/broken", srv.URL + "/html", srv.URL + "/ip"})
	if err != nil || ip != "5.5.5.5" || from != srv.URL+"/ip" {
		t.Fatalf("fetchIP: %v %q from %q", err, ip, from)
	}
	info, err := fetchGeo(ctx, f, ip)
	if err != nil {
		t.Fatal(err)
	}
	if info.CountryCode != "IR" || info.City != "Tehran" || !strings.Contains(info.Votes, "ipapi.co:AZ") {
		t.Errorf("unexpected consensus: %+v", info)
	}
	t.Logf("%s | %s | via %s | votes: %s", info.IP, info.Location(), info.Source, info.Votes)

	// all endpoints failing -> error
	if _, _, err := fetchIP(ctx, f, []string{srv.URL + "/broken"}); err == nil {
		t.Error("expected error")
	}

	// the first site is preferred even if others would answer too
	ip, from, err = fetchIP(ctx, f, []string{srv.URL + "/slow", srv.URL + "/ip"})
	if err != nil || ip != "9.9.9.9" || from != srv.URL+"/slow" {
		t.Errorf("first site: ip=%q from=%q err=%v", ip, from, err)
	}
	// all sites are reachable in time, even the last of four
	ip, from, err = fetchIP(ctx, f, []string{srv.URL + "/broken", srv.URL + "/broken", srv.URL + "/broken", srv.URL + "/ip"})
	if err != nil || from != srv.URL+"/ip" {
		t.Errorf("4th site not tried: %q %v", from, err)
	}
	// after the first fails, the rest are raced: a slow one doesn't delay a fast one
	start := time.Now()
	ip, _, err = fetchIP(ctx, f, []string{srv.URL + "/broken", srv.URL + "/slow", srv.URL + "/ip"})
	if err != nil || ip != "5.5.5.5" || time.Since(start) > 900*time.Millisecond {
		t.Errorf("race: ip=%q err=%v took %v", ip, err, time.Since(start))
	}
}

func TestGeoCache(t *testing.T) {
	storeGeo(Info{IP: "31.171.100.62", CountryCode: "AZ", Country: "Azerbaijan"})
	if c, ok := cachedGeo("31.171.100.19"); !ok || c.IP != "31.171.100.19" || c.CountryCode != "AZ" {
		t.Errorf("same /24 should hit cache: %+v %v", c, ok)
	}
	if _, ok := cachedGeo("31.171.101.198"); ok {
		t.Error("different /24 should miss")
	}
}

func TestParseConfig(t *testing.T) {
	c := parseConfig([]string{
		"\ufeff; comment",
		"interval=1",
		"method=BUILTIN",
		"proxy=127.0.0.1:10809",
		"notify=ip",
		"ipcheck=https://api.ipify.org",
		"ipcheck=not-a-url",
		"override=10.0.0.0/8=",
		"override=31.171.100.0/22=ir,Iran",
		"override=garbage",
	})
	if c.Interval != 3*time.Second || c.Method != "builtin" || c.Proxy != "http://127.0.0.1:10809" ||
		c.Notify != "ip" || len(c.IPCheck) != 1 || len(c.Overrides) != 1 {
		t.Fatalf("bad config: %+v", c)
	}
	info := Info{IP: "31.171.101.198", CountryCode: "AZ", Country: "Azerbaijan"}
	c.applyOverride(&info)
	if info.CountryCode != "IR" || info.Country != "Iran" {
		t.Errorf("override not applied: %+v", info)
	}
	d := parseConfig(nil)
	if d.Interval != 10*time.Second || d.Method != "system" || d.Notify != "country" || len(d.endpoints()) != 4 {
		t.Errorf("bad defaults: %+v", d)
	}
	// the default ini text must parse to the defaults
	e := parseConfig(strings.Split(defaultIni, "\n"))
	if e.Interval != d.Interval || e.Method != d.Method || e.Notify != d.Notify || e.Proxy != "" || len(e.IPCheck) != 0 {
		t.Errorf("defaultIni parses differently: %+v", e)
	}
}

func TestParseProxyServer(t *testing.T) {
	cases := map[string]string{
		"127.0.0.1:10809": "http://127.0.0.1:10809",
		"http=127.0.0.1:10809;https=127.0.0.1:10809;socks=127.0.0.1:10808": "http://127.0.0.1:10809",
		"socks=127.0.0.1:10808": "socks5://127.0.0.1:10808",
		"https=127.0.0.1:2080":  "http://127.0.0.1:2080",
		"":                      "",
	}
	for in, want := range cases {
		if got := parseProxyServer(in); got != want {
			t.Errorf("%q: got %q want %q", in, got, want)
		}
	}
}

func TestBadProxyNeverGoesDirect(t *testing.T) {
	c := parseConfig([]string{"proxy=socks5://"})
	if c.BadProxy == "" || c.Proxy != "" {
		t.Fatalf("bad proxy not detected: %+v", c)
	}
	if r := planRoutes(c, ProxySettings{}); len(r) != 0 {
		t.Errorf("bad proxy must give no routes, got %+v", r)
	}
	c = parseConfig([]string{"proxy=127.0.0.1:10808"})
	if c.Proxy != "http://127.0.0.1:10808" || c.BadProxy != "" {
		t.Errorf("host:port should become http proxy: %+v", c)
	}
}
