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
	"unicode/utf8"
)

// Info is what we know about the current public IP.
type Info struct {
	IP          string
	Country     string
	CountryCode string
	Region      string
	City        string
	ISP         string
	ASN         string // network number, e.g. "AS29049" ("" if unknown)
	Source      string // provider(s) that agreed on the country
	Votes       string // e.g. "ipinfo.io:IR ipwho.is:IR ipapi.co:AZ" when providers disagreed
	TimeZone    string // IANA time zone of the location, e.g. "Europe/Paris" ("" if unknown)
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
	return &goFetcher{tr: tr, client: &http.Client{Timeout: 9 * time.Second, Transport: tr,
		CheckRedirect: httpsRedirectsOnly}}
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
	"https://ipv4.icanhazip.com",
	"https://checkip.amazonaws.com",
	"https://v4.ident.me",
	"https://api.ipify.org",
}

// ipResult is the outcome of one IP check.
type ipResult struct {
	IP     string   // the public IP most sites agree on
	From   string   // a site that reported it
	Note   string   // set when sites disagreed, e.g. "api.ipify.org saw 31.171.100.193"
	Odd    []string // sites that disagreed with the majority
	Failed []string // sites that didn't answer
}

type siteAnswer struct {
	url, ip string
}

// fetchIP asks two IP-check sites at once and accepts the answer when they
// agree (same network block, see voteBlock). If they disagree or one fails,
// the remaining sites are asked too and the majority wins. Collecting stops as
// soon as the result can no longer change, so a silent (filtered) site never
// holds a check up once enough sites have answered.
//
// Why not trust one site: some ISPs send traffic to different destinations
// out through different networks. Seen in Iran: one site sees an Azerbaijani
// address while all others (and "what is my IP" websites) see the real
// Iranian one. A single site would show the wrong country.
func fetchIP(ctx context.Context, f fetcher, endpoints []string) (ipResult, error) {
	endpoints = dedupe(endpoints)
	if len(endpoints) == 0 {
		return ipResult{}, errors.New("no IP-check sites configured")
	}
	var errs []string
	var answers []siteAnswer
	var failed []string
	ask := func(batch []string, timeout time.Duration, later int) {
		type res struct {
			u, ip string
			err   error
		}
		bctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel() // also stops requests still running when we return early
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
		got := map[string]string{}
		pending := len(batch)
		for pending > 0 {
			r := <-out
			pending--
			if r.err != nil {
				errs = append(errs, hostOf(r.u)+": "+r.err.Error())
				failed = append(failed, r.u)
			} else {
				got[r.u] = r.ip
			}
			// can the sites still running (and those asked later) change the winner?
			cur := append(append([]siteAnswer{}, answers...), ordered(batch, got)...)
			if decided(cur, pending+later) {
				break
			}
		}
		answers = append(answers, ordered(batch, got)...)
	}

	first := endpoints[:min(2, len(endpoints))]
	rest := endpoints[len(first):]
	ask(first, firstSiteTimeout, len(rest))
	// agreement on IPv6 only isn't enough while IPv4 sites are left to ask
	firstAgree := len(answers) == len(first) && agree(answers) &&
		(len(preferIPv4(answers)) == len(answers) && net.ParseIP(answers[0].ip).To4() != nil)
	if !firstAgree && len(rest) > 0 && ctx.Err() == nil {
		budget := 15 * time.Second
		if dl, ok := ctx.Deadline(); ok {
			budget = time.Until(dl)
		}
		ask(rest, budget, 0)
	}
	if len(answers) == 0 {
		return ipResult{Failed: failed}, errors.New(strings.Join(errs, " | "))
	}
	res := pickIP(answers)
	res.Failed = failed
	return res, nil
}

// ordered returns the answers of batch in batch order.
func ordered(batch []string, got map[string]string) []siteAnswer {
	var a []siteAnswer
	for _, u := range batch {
		if ip, ok := got[u]; ok {
			a = append(a, siteAnswer{u, ip})
		}
	}
	return a
}

func dedupe(eps []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, e := range eps {
		if !seen[e] {
			seen[e] = true
			out = append(out, e)
		}
	}
	return out
}

// voteBlock groups answers for voting: the /16 of an IPv4 address (ISPs that
// share addresses can hand out different /24s from one pool) or the /32 of an
// IPv6 one. Addresses of different networks/countries differ much earlier.
func voteBlock(ip string) string {
	p := net.ParseIP(ip)
	if p == nil {
		return ip
	}
	if v4 := p.To4(); v4 != nil {
		return v4.Mask(net.CIDRMask(16, 32)).String() + "/16"
	}
	return p.Mask(net.CIDRMask(32, 128)).String() + "/32"
}

// agree: all answers are in the same vote block.
func agree(a []siteAnswer) bool {
	for _, x := range a[1:] {
		if voteBlock(x.ip) != voteBlock(a[0].ip) {
			return false
		}
	}
	return len(a) > 0
}

// decided reports whether `more` further answers could no longer change the
// winning block: it has at least two votes and leads by more than `more`.
func decided(a []siteAnswer, more int) bool {
	a = preferIPv4(a)
	count := map[string]int{}
	for _, x := range a {
		count[voteBlock(x.ip)]++
	}
	best, second := 0, 0
	for _, c := range count {
		if c > best {
			best, second = c, best
		} else if c > second {
			second = c
		}
	}
	return best >= 2 && best-second > more
}

// preferIPv4 drops IPv6 answers when there are IPv4 ones (a dual-stack site
// in a custom ipcheck list must not outvote the IPv4 sites).
func preferIPv4(a []siteAnswer) []siteAnswer {
	var v4 []siteAnswer
	for _, x := range a {
		if p := net.ParseIP(x.ip); p != nil && p.To4() != nil {
			v4 = append(v4, x)
		}
	}
	if len(v4) > 0 {
		return v4
	}
	return a
}

// pickIP chooses the block most sites saw (ties: the site asked first wins —
// the caller orders sites by how trustworthy they have been) and, inside it,
// the most common address.
func pickIP(a []siteAnswer) ipResult {
	a = preferIPv4(a)
	count := map[string]int{}
	for _, x := range a {
		count[voteBlock(x.ip)]++
	}
	best := ""
	for _, x := range a { // first in order wins ties
		b := voteBlock(x.ip)
		if best == "" || count[b] > count[best] {
			best = b
		}
	}
	ipCount := map[string]int{}
	var res ipResult
	for _, x := range a {
		if voteBlock(x.ip) != best {
			continue
		}
		ipCount[x.ip]++
		if res.IP == "" || ipCount[x.ip] > ipCount[res.IP] {
			res.IP, res.From = x.ip, x.url
		}
	}
	for _, x := range a {
		if voteBlock(x.ip) != best {
			res.Odd = append(res.Odd, x.url)
			res.Note = appendNote(res.Note, hostOf(x.url)+" saw "+x.ip)
		}
	}
	if res.Note != "" {
		res.Note = "Ignored (other sites disagree): " + res.Note
	}
	return res
}

func appendNote(n, s string) string {
	if n == "" {
		return s
	}
	return n + ", " + s
}

// firstSiteTimeout is how long the first two IP-check sites get before the
// others are asked.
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
				IP, City, Region, Country, Org, Timezone string
			}
			if err := json.Unmarshal(b, &r); err != nil {
				return Info{}, err
			}
			if r.IP == "" || r.Country == "" {
				return Info{}, errors.New("empty")
			}
			return Info{IP: r.IP, Country: countryName(r.Country), CountryCode: r.Country,
				Region: r.Region, City: r.City, ISP: asnPrefix.ReplaceAllString(r.Org, ""),
				ASN: normASN(asnPrefix.FindString(r.Org)), TimeZone: r.Timezone}, nil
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
					ASN int    `json:"asn"`
				} `json:"connection"`
				Timezone struct {
					ID string `json:"id"`
				} `json:"timezone"`
			}
			if err := json.Unmarshal(b, &r); err != nil {
				return Info{}, err
			}
			if !r.Success || r.IP == "" || r.CountryCode == "" {
				return Info{}, errors.New("failed")
			}
			return Info{IP: r.IP, Country: r.Country, CountryCode: r.CountryCode,
				Region: r.Region, City: r.City, ISP: r.Connection.ISP, ASN: normASN(fmt.Sprint(r.Connection.ASN)),
				TimeZone: r.Timezone.ID}, nil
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
				ASN         string `json:"asn"`
				Error       bool   `json:"error"`
				Reason      string `json:"reason"`
				Timezone    string `json:"timezone"`
			}
			if err := json.Unmarshal(b, &r); err != nil {
				return Info{}, err
			}
			if r.Error || r.IP == "" || r.CountryCode == "" {
				return Info{}, fmt.Errorf("failed: %s", r.Reason)
			}
			return Info{IP: r.IP, Country: r.CountryName, CountryCode: r.CountryCode,
				Region: r.Region, City: r.City, ISP: r.Org, ASN: normASN(r.ASN), TimeZone: r.Timezone}, nil
		},
	},
}

// httpsRedirectsOnly: a redirect may never leave HTTPS (the answer is the
// VPN's IP and its location).
func httpsRedirectsOnly(req *http.Request, via []*http.Request) error {
	if req.URL.Scheme != "https" {
		return errors.New("redirect to a non-https address refused")
	}
	if len(via) >= 5 {
		return errors.New("too many redirects")
	}
	return nil
}

// maxField caps every text a provider returns (a city, an ISP…): the tray,
// menu and toasts measure and copy them, and a provider could send 64 KB.
const maxField = 100

// cleanText drops control characters (a NUL would break every Win32 call)
// and caps the length.
func cleanText(s string) string {
	var b strings.Builder
	n := 0
	for _, r := range s {
		if n >= maxField {
			break
		}
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) || r == utf8.RuneError {
			continue
		}
		b.WriteRune(r)
		n++
	}
	return strings.TrimSpace(b.String())
}

// cleanInfo validates a provider's answer: the country must be a 2-letter
// code, every text is cleaned.
func cleanInfo(i Info) (Info, error) {
	cc := strings.ToUpper(strings.TrimSpace(i.CountryCode))
	if !isCountryCode(cc) {
		return Info{}, errors.New("no valid country code")
	}
	i.CountryCode = cc
	for _, f := range []*string{&i.IP, &i.Country, &i.Region, &i.City, &i.ISP, &i.ASN, &i.TimeZone} {
		*f = cleanText(*f)
	}
	if i.Country == "" {
		i.Country = countryName(cc)
	}
	return i, nil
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
			if err == nil {
				info, err = cleanInfo(info)
			}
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
	if info.ASN == "" { // not every provider reports it
		for _, i := range ok {
			if a := results[i].info.ASN; a != "" {
				info.ASN = a
				break
			}
		}
	}
	if info.TimeZone == "" { // only from a provider that agrees on the country
		for _, i := range votes[codes[0]] {
			if z := results[i].info.TimeZone; z != "" {
				info.TimeZone = z
				break
			}
		}
	}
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

var asnPrefix = regexp.MustCompile(`^AS\d+(\s+|$)`)

// normASN turns "AS29049 ", "as29049" or "29049" into "AS29049" ("" if not a number).
func normASN(s string) string {
	s = strings.ToUpper(strings.Join(strings.Fields(s), "")) // also "AS 29049"
	s = strings.TrimPrefix(s, "AS")
	s = strings.TrimLeft(s, "0") // "AS029049" -> "AS29049"
	if s == "" {
		return ""
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return ""
		}
	}
	return "AS" + s
}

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
