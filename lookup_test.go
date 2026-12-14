package main

import (
	"context"
	"encoding/json"
	"fmt"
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
			json.NewEncoder(w).Encode(map[string]string{"ip": "5.5.5.5", "country_name": "Azerbaijan", "country_code": "AZ", "city": "Baku", "org": "X", "timezone": "Asia/Baku"})
		case r.URL.Path == "/slow":
			time.Sleep(1 * time.Second)
			w.Write([]byte("9.9.9.9"))
		case strings.HasPrefix(r.URL.Path, "/ipwho/"):
			w.Write([]byte(`{"ip":"5.5.5.5","success":true,"country":"Iran","country_code":"IR","region":"Tehran","city":"Tehran","connection":{"isp":"MCI"},"timezone":{"id":"Asia/Tehran"}}`))
		case strings.HasPrefix(r.URL.Path, "/ipinfo/"):
			w.Write([]byte(`{"ip":"5.5.5.5","city":"Tehran","region":"Tehran","country":"ir","org":"AS197207 MCI"}`))
		case r.URL.Path == "/az": // the odd site from the real diagnose report
			w.Write([]byte("31.171.100.193"))
		case r.URL.Path == "/az2": // rotating address in the same block
			w.Write([]byte("31.171.100.62"))
		case r.URL.Path == "/ir":
			w.Write([]byte("178.252.138.33\n"))
		case r.URL.Path == "/hang": // a filtered site that never answers
			select {
			case <-r.Context().Done():
			case <-time.After(20 * time.Second):
			}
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
	r, err := fetchIP(ctx, f, []string{srv.URL + "/broken", srv.URL + "/html", srv.URL + "/ip"})
	if err != nil || r.IP != "5.5.5.5" || r.From != srv.URL+"/ip" {
		t.Fatalf("fetchIP: %v %+v", err, r)
	}
	info, err := fetchGeo(ctx, f, r.IP)
	if err != nil {
		t.Fatal(err)
	}
	if info.CountryCode != "IR" || info.City != "Tehran" || !strings.Contains(info.Votes, "ipapi.co:AZ") {
		t.Errorf("unexpected consensus: %+v", info)
	}
	// the winner (ipinfo) gave no time zone: taken from a provider that agrees
	// on the country, never from the one that said Azerbaijan
	if info.TimeZone != "Asia/Tehran" {
		t.Errorf("time zone %q, want Asia/Tehran", info.TimeZone)
	}

	// all endpoints failing -> error
	if _, err := fetchIP(ctx, f, []string{srv.URL + "/broken"}); err == nil {
		t.Error("expected error")
	}

	// the real case: the first site sees an Azerbaijani address, every other
	// site sees the Iranian one -> the Iranian one wins, the odd one is noted
	r, err = fetchIP(ctx, f, []string{srv.URL + "/az", srv.URL + "/ir", srv.URL + "/ir?2", srv.URL + "/ir?3"})
	if err != nil || r.IP != "178.252.138.33" || !strings.Contains(r.Note, "31.171.100.193") {
		t.Errorf("majority: %+v %v", r, err)
	}
	// same with the odd site in second place
	r, _ = fetchIP(ctx, f, []string{srv.URL + "/ir", srv.URL + "/az", srv.URL + "/ir?2"})
	if r.IP != "178.252.138.33" {
		t.Errorf("majority (2nd odd): %+v", r)
	}
	// two sites agree -> no third request needed, no note
	r, _ = fetchIP(ctx, f, []string{srv.URL + "/ir", srv.URL + "/ir?2", srv.URL + "/broken"})
	if r.IP != "178.252.138.33" || r.Note != "" {
		t.Errorf("agreement: %+v", r)
	}
	// an ISP rotating addresses inside one block is agreement, not a dispute
	r, _ = fetchIP(ctx, f, []string{srv.URL + "/az", srv.URL + "/az2"})
	if r.Note != "" || r.IP != "31.171.100.193" {
		t.Errorf("rotation: %+v", r)
	}
	// all sites reachable, even the last of four
	r, err = fetchIP(ctx, f, []string{srv.URL + "/broken", srv.URL + "/broken?2", srv.URL + "/broken?3", srv.URL + "/ip"})
	if err != nil || r.From != srv.URL+"/ip" {
		t.Errorf("4th site not tried: %+v %v", r, err)
	}
	// only one site answers (others broken) -> its answer is used
	r, err = fetchIP(ctx, f, []string{srv.URL + "/broken", srv.URL + "/az", srv.URL + "/broken?2"})
	if err != nil || r.IP != "31.171.100.193" {
		t.Errorf("single answer: %+v %v", r, err)
	}
}

func TestFetchIPDoesNotWaitForSilentSites(t *testing.T) {
	srv := fakeServer()
	defer srv.Close()
	f := newGoFetcher(nil)
	defer f.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	// first two disagree, then two more: one agrees, one hangs. 2 IR vs 1 AZ
	// with one site left could still tie, so... the hanging one is the 4th:
	// IR leads 2:1 and one pending -> must wait. Use 5 sites so IR gets 3.
	start := time.Now()
	r, err := fetchIP(ctx, f, []string{srv.URL + "/az", srv.URL + "/ir", srv.URL + "/ir?2", srv.URL + "/ir?3", srv.URL + "/hang"})
	if err != nil || r.IP != "178.252.138.33" {
		t.Fatalf("%+v %v", r, err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("waited for a silent site although the result was decided: %v", d)
	}
	if len(r.Odd) != 1 || r.Odd[0] != srv.URL+"/az" {
		t.Errorf("odd site not reported: %+v", r)
	}
	// IPv6 answers never outvote IPv4 ones
	p := pickIP([]siteAnswer{{"x", "2a01::1"}, {"y", "2a01::2"}, {"z", "178.252.138.33"}})
	if p.IP != "178.252.138.33" {
		t.Errorf("IPv6 outvoted IPv4: %+v", p)
	}
	// an ISP pool spanning several /24s in one /16 is agreement
	if !agree([]siteAnswer{{"a", "31.171.100.1"}, {"b", "31.171.101.9"}}) {
		t.Error("same /16 must agree")
	}
	// two dual-stack sites agreeing on IPv6 don't stop IPv4 sites being asked
	r6, _ := fetchIP(ctx, fakeFetcher{"a": "2001:db8::1", "b": "2001:db8::2", "c": "5.6.7.8"}, []string{"a", "b", "c"})
	if r6.IP != "5.6.7.8" {
		t.Errorf("IPv6-only agreement won: %+v", r6)
	}
	// duplicated site counts once
	if got := dedupe([]string{"a", "b", "a"}); fmt.Sprint(got) != "[a b]" {
		t.Errorf("dedupe: %v", got)
	}
}

func TestPickIPTies(t *testing.T) {
	// one against one: the earlier site in the order wins
	r := pickIP([]siteAnswer{{"a", "1.1.1.1"}, {"b", "2.2.2.2"}})
	if r.IP != "1.1.1.1" || r.Note == "" {
		t.Errorf("tie: %+v", r)
	}
	r = pickIP([]siteAnswer{{"a", "1.1.1.1"}, {"b", "2.2.2.2"}, {"c", "2.2.2.9"}})
	if r.IP != "2.2.2.2" {
		t.Errorf("block majority: %+v", r)
	}
}

func TestGeoCache(t *testing.T) {
	storeGeo(Info{IP: "203.0.113.62", CountryCode: "AZ", Country: "Azerbaijan"})
	if c, ok := cachedGeo("203.0.113.19"); !ok || c.IP != "203.0.113.19" || c.CountryCode != "AZ" {
		t.Errorf("same /24 should hit cache: %+v %v", c, ok)
	}
	if _, ok := cachedGeo("198.51.100.198"); ok {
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
		"override=198.51.100.0/24=ir,Iran",
		"override=garbage",
	})
	if c.Interval != 3*time.Second || c.Method != "builtin" || c.Proxy != "http://127.0.0.1:10809" ||
		c.Notify != "ip" || len(c.IPCheck) != 1 || len(c.Overrides) != 1 {
		t.Fatalf("bad config: %+v", c)
	}
	info := Info{IP: "198.51.100.198", CountryCode: "AZ", Country: "Azerbaijan"}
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

// fakeFetcher answers from a map (url -> body); unknown URLs fail.
type fakeFetcher map[string]string

func (f fakeFetcher) Get(ctx context.Context, u string) ([]byte, error) {
	if b, ok := f[u]; ok {
		return []byte(b), nil
	}
	return nil, fmt.Errorf("no such site")
}

func (fakeFetcher) Close() {}
