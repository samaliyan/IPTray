package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// Info is what we know about the current public IP.
type Info struct {
	IP          string
	Country     string
	CountryCode string
	Region      string
	City        string
	ISP         string
	Source      string // provider(s) that agreed on the country
	Votes       string // e.g. "ipinfo.io:IR ipwho.is:IR ipapi.co:AZ" when providers disagreed
}

func (i Info) Location() string {
	parts := []string{}
	if i.City != "" {
		parts = append(parts, i.City)
	}
	if i.Region != "" && i.Region != i.City {
		parts = append(parts, i.Region)
	}
	if i.Country != "" {
		parts = append(parts, i.Country)
	}
	return strings.Join(parts, ", ")
}

// ---------- fetchers: how an HTTP GET is performed ----------

// fetcher performs one HTTP GET and returns the body of a 200 response.
type fetcher interface {
	Get(ctx context.Context, url string) ([]byte, error)
	Close()
}

// goFetcher uses Go's own HTTP client, directly or through an explicit proxy.
// A new one is created for every check, with keep-alives off, so a VPN that
// was just switched on/off is never hidden behind an old pooled connection.
type goFetcher struct {
	tr     *http.Transport
	client *http.Client
}

func newGoFetcher(proxy *url.URL) *goFetcher {
	tr := &http.Transport{
		Proxy:                 func(*http.Request) (*url.URL, error) { return proxy, nil },
		DisableKeepAlives:     true,
		TLSHandshakeTimeout:   7 * time.Second,
		ResponseHeaderTimeout: 7 * time.Second,
	}
	return &goFetcher{tr: tr, client: &http.Client{Timeout: 9 * time.Second, Transport: tr}}
}

func (g *goFetcher) Get(ctx context.Context, u string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "text/plain, application/json")
	req.Header.Set("Cache-Control", "no-cache")
	resp, err := g.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("http %d", resp.StatusCode)
	}
	return body, nil
}

func (g *goFetcher) Close() { g.tr.CloseIdleConnections() }

var userAgent = "IPTray/" + appVersion + " (Windows)"

// ---------- step 1: "what is my IP" ----------

// Default IP-check services (HTTPS, IPv4-only hosts, so the result never
// flips between an IPv4 and an IPv6 address).
var defaultIPEndpoints = []string{
	"https://api.ipify.org",
	"https://ipv4.icanhazip.com",
	"https://checkip.amazonaws.com",
	"https://v4.ident.me",
}

// fetchIP returns the public IP and the URL that answered.
//
// The first endpoint is asked alone (one request per check normally), with a
// 5 s timeout. Only if it fails are all the others raced with the remaining
// time. Asking one site first keeps the answer stable when a PAC script
// treats sites differently; the caller puts the last good site first.
func fetchIP(ctx context.Context, f fetcher, endpoints []string) (ip, from string, err error) {
	if len(endpoints) == 0 {
		return "", "", errors.New("no IP-check sites configured")
	}
	var errs []string
	try := func(batch []string, timeout time.Duration) (string, string, bool) {
		type res struct {
			u, ip string
			err   error
		}
		bctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		out := make(chan res, len(batch))
		for _, u := range batch {
			go func(u string) {
				body, err := f.Get(bctx, u)
				if err == nil {
					got := strings.TrimSpace(string(body))
					if net.ParseIP(got) != nil {
						out <- res{u, got, nil}
						return
					}
					err = fmt.Errorf("bad reply %q", truncate(got, 40))
				}
				out <- res{u, "", err}
			}(u)
		}
		for range batch {
			r := <-out
			if r.err == nil {
				return r.ip, r.u, true // cancel() stops the other request
			}
			errs = append(errs, hostOf(r.u)+": "+r.err.Error())
		}
		return "", "", false
	}

	if ip, from, ok := try(endpoints[:1], firstSiteTimeout); ok {
		return ip, from, nil
	}
	if len(endpoints) > 1 && ctx.Err() == nil {
		// race all the others with whatever time is left
		rest := 15 * time.Second
		if dl, ok := ctx.Deadline(); ok {
			rest = time.Until(dl)
		}
		if ip, from, ok := try(endpoints[1:], rest); ok {
			return ip, from, nil
		}
	}
	return "", "", errors.New(strings.Join(errs, " | "))
}

// firstSiteTimeout is how long the preferred IP-check site gets on its own
// before the others are raced.
const firstSiteTimeout = 5 * time.Second

// IPv6 check: all IPv4 checks above can't see an IPv6 leak (a TUN VPN that
// only carries IPv4 while the ISP gives native IPv6). This asks an IPv6-only
// host; no IPv6 connectivity simply fails fast.
var ipv6Endpoint = "https://api6.ipify.org"

// ---------- step 2: geolocation of a known IP ----------

type geoProvider struct {
	name  string
	url   func(ip string) string
	parse func([]byte) (Info, error)
}

var geoProviders = []geoProvider{
	{
		name: "ipinfo.io",
		url:  func(ip string) string { return "https://ipinfo.io/" + ip + "/json" },
		parse: func(b []byte) (Info, error) {
			var r struct {
				IP, City, Region, Country, Org string
			}
			if err := json.Unmarshal(b, &r); err != nil {
				return Info{}, err
			}
			if r.IP == "" || r.Country == "" {
				return Info{}, errors.New("empty")
			}
			return Info{IP: r.IP, Country: countryName(r.Country), CountryCode: r.Country,
				Region: r.Region, City: r.City, ISP: asnPrefix.ReplaceAllString(r.Org, "")}, nil
		},
	},
	{
		name: "ipwho.is",
		url:  func(ip string) string { return "https://ipwho.is/" + ip },
		parse: func(b []byte) (Info, error) {
			var r struct {
				IP          string `json:"ip"`
				Success     bool   `json:"success"`
				Country     string `json:"country"`
				CountryCode string `json:"country_code"`
				Region      string `json:"region"`
				City        string `json:"city"`
				Connection  struct {
					ISP string `json:"isp"`
				} `json:"connection"`
			}
			if err := json.Unmarshal(b, &r); err != nil {
				return Info{}, err
			}
			if !r.Success || r.IP == "" || r.CountryCode == "" {
				return Info{}, errors.New("failed")
			}
			return Info{IP: r.IP, Country: r.Country, CountryCode: r.CountryCode,
				Region: r.Region, City: r.City, ISP: r.Connection.ISP}, nil
		},
	},
	{
		name: "ipapi.co",
		url:  func(ip string) string { return "https://ipapi.co/" + ip + "/json/" },
		parse: func(b []byte) (Info, error) {
			var r struct {
				IP          string `json:"ip"`
				City        string `json:"city"`
				Region      string `json:"region"`
				CountryCode string `json:"country_code"`
				CountryName string `json:"country_name"`
				Org         string `json:"org"`
				Error       bool   `json:"error"`
				Reason      string `json:"reason"`
			}
			if err := json.Unmarshal(b, &r); err != nil {
				return Info{}, err
			}
			if r.Error || r.IP == "" || r.CountryCode == "" {
				return Info{}, fmt.Errorf("failed: %s", r.Reason)
			}
			return Info{IP: r.IP, Country: r.CountryName, CountryCode: r.CountryCode,
				Region: r.Region, City: r.City, ISP: r.Org}, nil
		},
	},
}

// fetchGeo asks all providers at once and takes the majority country
// (a single database sometimes mislabels a range). All providers use HTTPS,
// so the (VPN) IP being looked up is never sent in clear text.
func fetchGeo(ctx context.Context, f fetcher, ip string) (Info, error) {
	type result struct {
		name string
		info Info
		err  error
	}
	results := make([]result, len(geoProviders))
	var wg sync.WaitGroup
	for i, p := range geoProviders {
		wg.Add(1)
		go func(i int, p geoProvider) {
			defer wg.Done()
			body, err := f.Get(ctx, p.url(ip))
			if err != nil {
				results[i] = result{name: p.name, err: err}
				return
			}
			info, err := p.parse(body)
			results[i] = result{name: p.name, info: info, err: err}
		}(i, p)
	}
	wg.Wait()

	votes := map[string][]int{} // country code -> indexes of providers that said so
	var ok []int
	var errs []string
	for i, r := range results {
		if r.err != nil {
			errs = append(errs, r.name+": "+r.err.Error())
			continue
		}
		code := strings.ToUpper(r.info.CountryCode)
		votes[code] = append(votes[code], i)
		ok = append(ok, i)
	}
	if len(ok) == 0 {
		return Info{}, errors.New(strings.Join(errs, " | "))
	}

	// majority; ties resolved by provider order (ipinfo first)
	codes := make([]string, 0, len(votes))
	for c := range votes {
		codes = append(codes, c)
	}
	sort.Slice(codes, func(a, b int) bool {
		va, vb := votes[codes[a]], votes[codes[b]]
		if len(va) != len(vb) {
			return len(va) > len(vb)
		}
		return va[0] < vb[0]
	})
	winner := votes[codes[0]][0]
	info := results[winner].info
	info.IP = ip
	info.CountryCode = strings.ToUpper(info.CountryCode)

	var names []string
	for _, i := range votes[codes[0]] {
		names = append(names, results[i].name)
	}
	info.Source = strings.Join(names, "+")
	if len(codes) > 1 {
		var v []string
		for _, i := range ok {
			v = append(v, results[i].name+":"+strings.ToUpper(results[i].info.CountryCode))
		}
		info.Votes = strings.Join(v, "  ")
	}
	return info, nil
}

// ---------- geo cache ----------
// Some ISPs (carrier-grade NAT) hand out a different public IP on every
// connection, all from the same block. Results are cached per /24 (IPv4) or
// /48 (IPv6) so the geo services are not asked again every few seconds.

const geoCacheTTL = 2 * time.Hour

type geoCacheEntry struct {
	info Info
	at   time.Time
}

var (
	geoCacheMu sync.Mutex
	geoCache   = map[string]geoCacheEntry{}
)

func ipBlock(ip string) string {
	p := net.ParseIP(ip)
	if p == nil {
		return ip
	}
	if v4 := p.To4(); v4 != nil {
		return v4.Mask(net.CIDRMask(24, 32)).String() + "/24"
	}
	return p.Mask(net.CIDRMask(48, 128)).String() + "/48"
}

func cachedGeo(ip string) (Info, bool) {
	geoCacheMu.Lock()
	defer geoCacheMu.Unlock()
	e, ok := geoCache[ipBlock(ip)]
	if !ok || time.Since(e.at) > geoCacheTTL {
		return Info{}, false
	}
	info := e.info
	info.IP = ip
	return info, true
}

func storeGeo(info Info) {
	geoCacheMu.Lock()
	defer geoCacheMu.Unlock()
	if len(geoCache) > 200 {
		geoCache = map[string]geoCacheEntry{}
	}
	geoCache[ipBlock(info.IP)] = geoCacheEntry{info: info, at: time.Now()}
}

// ---------- helpers ----------

var asnPrefix = regexp.MustCompile(`^AS\d+\s+`)

func hostOf(u string) string {
	if p, err := url.Parse(u); err == nil && p.Host != "" {
		return p.Host
	}
	return u
}

// truncate shortens s to at most n characters (runes, never mid-character).
func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// countryName gives a readable name for common codes when the provider
// only returns the code; otherwise returns the code itself.
func countryName(code string) string {
	if n, ok := countryNames[strings.ToUpper(code)]; ok {
		return n
	}
	return code
}
