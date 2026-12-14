package main

// Pure decision logic, kept free of Windows calls so it can be unit-tested.

import (
	"fmt"
	"net/url"
	"strings"
	"time"
	"unicode/utf16"
)

// ---------- which geolocation to use for a freshly seen IP ----------

type geoAction int

const (
	geoReuse     geoAction = iota // same IP as before and its location is known
	geoFromCache                  // same /24 block was looked up recently
	geoSkip                       // lookups keep failing: back off, show "unknown"
	geoFetch                      // ask the providers
)

func decideGeo(prev Info, prevHas bool, ip string, force, cacheHit, backoffActive bool) geoAction {
	switch {
	case force:
		return geoFetch
	case prevHas && prev.IP == ip && prev.known():
		return geoReuse
	case cacheHit:
		return geoFromCache
	case backoffActive:
		return geoSkip
	default:
		return geoFetch
	}
}

// known reports whether the location is real (not the "unknown" placeholder).
func (i Info) known() bool { return i.Source != unknownSource }

const unknownSource = "-"

func unknownInfo(ip string) Info {
	return Info{IP: ip, Country: "Unknown location", CountryCode: "??", Source: unknownSource}
}

// geoBackoff grows the wait after repeated geolocation failures
// (15 s, 30 s, 1 min, 2, 4, 8, max 10 min) so rate-limited services aren't
// hammered. Backoffs are cleared when the network changes.
type geoBackoff struct {
	fails int
	next  time.Time
}

func (b *geoBackoff) active(now time.Time) bool { return b.fails > 0 && now.Before(b.next) }
func (b *geoBackoff) success()                  { b.fails = 0 }
func (b *geoBackoff) failure(now time.Time) {
	b.fails++
	d := 15 * time.Second << (b.fails - 1)
	if d > 10*time.Minute || d <= 0 {
		d = 10 * time.Minute
	}
	b.next = now.Add(d)
}

// geoBackoffs keeps one backoff per IP block, so a failure for one network
// (e.g. mid VPN switch) doesn't block lookups for the next one.
type geoBackoffs map[string]*geoBackoff

func (m geoBackoffs) get(ip string) *geoBackoff {
	k := ipBlock(ip)
	if b, ok := m[k]; ok {
		return b
	}
	if len(m) > 100 {
		for k := range m {
			delete(m, k)
		}
	}
	b := &geoBackoff{}
	m[k] = b
	return b
}

// ---------- notifications ----------

type notifier struct {
	quietWant int // after a user correction: 1 = until a corrected result, 2 = until an uncorrected one
	shownAny  bool
	shownIP   string
	shownCode string
	candCode  string // a new country seen once, waiting for confirmation
}

// decide returns the toast title to show for a new result, or "" for none.
//
//   - unknown locations never cause a toast (a failed lookup is not a move)
//   - the first result is announced unless started silently (Windows startup)
//   - mode "country": only when the country changes AND the new country is
//     seen on two checks in a row — switching servers passes briefly through
//     "no VPN", which must not produce a toast; ISPs that rotate the IP inside
//     the same country don't cause toasts either
//   - mode "ip": every IP change;  "off": never
func (n *notifier) decide(mode string, info Info, silentFirst bool) string {
	if !info.known() {
		return ""
	}
	if n.quietWant != 0 {
		// The user just added/removed a correction. Results from checks that
		// started before it are recorded silently; the first result in the
		// new state ends the quiet period, also silently.
		n.shownAny, n.shownIP, n.shownCode, n.candCode = true, info.IP, info.CountryCode, ""
		corrected := info.Source == overrideSource
		if (n.quietWant == 1) == corrected {
			n.quietWant = 0
		}
		return ""
	}
	if !n.shownAny {
		n.shownAny, n.shownIP, n.shownCode = true, info.IP, info.CountryCode
		if mode == "off" || silentFirst {
			return ""
		}
		return "Current IP"
	}
	switch mode {
	case "ip":
		if info.IP != n.shownIP {
			n.shownIP, n.shownCode = info.IP, info.CountryCode
			return "IP changed"
		}
		return ""
	case "country":
		if strings.EqualFold(info.CountryCode, n.shownCode) {
			n.shownIP, n.candCode = info.IP, ""
			return ""
		}
		if !strings.EqualFold(info.CountryCode, n.candCode) {
			n.candCode = info.CountryCode // first sighting: wait for a second one
			return ""
		}
		n.shownIP, n.shownCode, n.candCode = info.IP, info.CountryCode, ""
		return "Location changed"
	default: // off
		n.shownIP, n.shownCode = info.IP, info.CountryCode
		return ""
	}
}

// minGap spaces out event-triggered checks (at most one per gap).
type minGap struct {
	gap  time.Duration
	last time.Time
}

func (m *minGap) wait(now time.Time) time.Duration {
	if m.last.IsZero() || now.Sub(m.last) >= m.gap {
		return 0
	}
	return m.gap - now.Sub(m.last)
}

func (m *minGap) mark(now time.Time) { m.last = now }

// ---------- routes ----------

// ProxySettings is the Windows "Internet Options" proxy configuration — what
// VPN apps such as Happ / v2rayN / Nekoray change, and what browsers follow.
type ProxySettings struct {
	Enabled    bool   // "Use a proxy server" switch
	Server     string // e.g. 127.0.0.1:10809 or http=...;socks=...
	PACURL     string // "Use setup script" address
	AutoDetect bool   // "Automatically detect settings"
}

// Describe gives a short human-readable summary for the menu.
func (ps ProxySettings) Describe() string {
	switch {
	case ps.PACURL != "" && ps.Enabled && ps.Server != "":
		return "script " + ps.PACURL + " + proxy " + ps.Server
	case ps.PACURL != "":
		return "script " + ps.PACURL
	case ps.Enabled && ps.Server != "":
		return ps.Server
	default:
		return "none (direct)"
	}
}

// StaticProxyURL is the manual proxy as a URL for the built-in client ("" if none).
func (ps ProxySettings) StaticProxyURL() string {
	if !ps.Enabled {
		return ""
	}
	return parseProxyServer(ps.Server)
}

type routeKind int

const (
	routeWindows routeKind = iota // WinINet: exactly like the browser
	routeBuiltin                  // Go's own client, direct or via an explicit proxy
)

type routePlan struct {
	kind     routeKind
	proxy    string // for routeBuiltin; "" = direct
	name     string
	fallback bool // only used when the preferred route failed
}

// planRoutes decides, in order, how to check the IP.
//
//   - proxy= in iptray.ini   -> only that proxy
//   - method=builtin         -> built-in client with the Windows manual proxy
//   - method=system (default)-> Windows network settings (same as the browser).
//     A fallback is added only when it cannot give a *different* answer than
//     the browser would: via the same manual proxy, or direct when Windows has
//     no proxy at all. With a PAC script or "Automatically detect settings"
//     (WPAD) there is no fallback: going direct
//     could show the real IP while the browser uses the VPN.
func planRoutes(c Config, ps ProxySettings) []routePlan {
	if c.BadProxy != "" {
		return nil // caller reports "invalid proxy= in iptray.ini"
	}
	if c.Proxy != "" {
		return []routePlan{{kind: routeBuiltin, proxy: c.Proxy, name: "proxy from iptray.ini (" + redactProxy(c.Proxy) + ")"}}
	}
	static := ps.StaticProxyURL()
	builtin := routePlan{kind: routeBuiltin, proxy: static, name: "built-in, direct"}
	if static != "" {
		builtin.name = "built-in via " + static
	}
	if c.Method == "builtin" {
		return []routePlan{builtin}
	}
	plans := []routePlan{{kind: routeWindows, name: "Windows network settings (same as browser)"}}
	if ps.PACURL == "" && !ps.AutoDetect {
		builtin.fallback = true
		builtin.name += " (fallback)"
		plans = append(plans, builtin)
	}
	return plans
}

// shortError keeps the first, most relevant part of a long error for the menu.
func shortError(s string) string {
	if i := strings.Index(s, " || "); i > 0 {
		s = s[:i]
	}
	if i := strings.Index(s, " | "); i > 0 {
		s = s[:i]
	}
	return truncate(s, 90)
}

// ipv6Leak reports whether the public IPv6 is in a different country than the
// IPv4 — i.e. IPv6 traffic bypasses the VPN — and that country's name.
func ipv6Leak(v4, v6 Info) (bool, string) {
	if v6.IP == "" || !v6.known() || !v4.known() {
		return false, ""
	}
	if v4.Source == overrideSource && v6.Source != overrideSource {
		// the user corrected the IPv4 network's country (by address range);
		// the IPv6 address isn't covered, so a difference proves nothing
		return false, ""
	}
	if strings.EqualFold(v4.CountryCode, v6.CountryCode) {
		return false, ""
	}
	return true, v6.Country
}

// orderEndpoints decides which sites are asked first: the site that agreed
// with the majority last time, then the others, and last the sites that
// recently failed or disagreed (demoted), so a filtered or misrouted site
// doesn't slow every check down. The input slice is not modified.
func orderEndpoints(eps []string, lastGood string, demoted map[string]time.Time, now time.Time) []string {
	isDemoted := func(e string) bool { t, ok := demoted[e]; return ok && now.Before(t) }
	out := make([]string, 0, len(eps))
	for _, e := range eps {
		if e == lastGood && !isDemoted(e) {
			out = append(out, e)
		}
	}
	for _, e := range eps {
		if e != lastGood && !isDemoted(e) {
			out = append(out, e)
		}
	}
	for _, e := range eps {
		if isDemoted(e) {
			out = append(out, e)
		}
	}
	return out
}

// demoteFor is how long a failing or disagreeing site is asked last.
const demoteFor = 30 * time.Minute

// tooltipMax is the tray tooltip limit (128 UTF-16 units incl. the NUL).
const tooltipMax = 127

// buildTooltip joins lines by priority: required lines first, optional ones
// (ISP, notes) only while they fit, so nothing important is ever cut off.
func buildTooltip(required []string, optional ...string) string {
	tip := strings.Join(required, "\n")
	for _, o := range optional {
		if o == "" {
			continue
		}
		if utf16Len(tip)+1+utf16Len(o) <= tooltipMax {
			tip += "\n" + o
		}
	}
	if utf16Len(tip) > tooltipMax {
		tip = cutUTF16(tip, tooltipMax-1) + "…"
	}
	return tip
}

func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		if r >= 0x10000 {
			n += 2
		} else {
			n++
		}
	}
	return n
}

// shortLocation is "City, Country" (no region) for the small tooltip.
func (i Info) shortLocation() string {
	switch {
	case i.City != "" && i.Country != "" && i.City != i.Country:
		return i.City + ", " + i.Country
	case i.Country != "":
		return i.Country
	default:
		return i.City
	}
}

// utf16Fit encodes s as UTF-16 in at most max units (no NUL), cutting on a
// character boundary and adding "…" when it had to cut.
func utf16Fit(s string, max int) []uint16 {
	if max <= 0 {
		return nil
	}
	if utf16Len(s) <= max {
		return utf16.Encode([]rune(s))
	}
	return utf16.Encode([]rune(cutUTF16(s, max-1) + "…"))
}

// cutUTF16 is the longest prefix of s that fits in max UTF-16 units (one pass).
func cutUTF16(s string, max int) string {
	n := 0
	for i, r := range s {
		w := 1
		if r >= 0x10000 {
			w = 2
		}
		if n+w > max {
			return s[:i]
		}
		n += w
	}
	return s
}

// rebase: the user just added (corrected=true) or removed a correction — they
// didn't move, so no toast until a result in the new state has been seen.
func (n *notifier) rebase(corrected bool) {
	n.quietWant = 2
	if corrected {
		n.quietWant = 1
	}
}

// redactProxy hides a password in a proxy address for the menu and the
// diagnostics report ("socks5://me:xxxxx@host:1080").
func redactProxy(p string) string {
	if u, err := url.Parse(p); err == nil && u.User != nil {
		return u.Redacted()
	}
	return p
}

// menuText shows text from the network or settings in a menu as it is
// ("AT&T", not an underlined T).
func menuText(s string) string { return strings.ReplaceAll(s, "&", "&&") }

// ipv6Warning is the one wording of the IPv6 leak, everywhere.
func ipv6Warning(country string) string {
	return "⚠ IPv6 is not protected by the VPN (shows " + country + ")"
}

// humanAgo: "just now", "45 s ago", "3 min ago", "2 h ago".
func humanAgo(d time.Duration) string {
	switch {
	case d < 2*time.Second:
		return "just now"
	case d < time.Minute:
		return fmt.Sprintf("%d s ago", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%d min ago", int(d.Minutes()))
	default:
		return fmt.Sprintf("%d h ago", int(d.Hours()))
	}
}
