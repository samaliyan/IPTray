//go:build windows

package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// writeDiagReport asks every IP-check site what IP it sees, through every
// route (Windows settings / built-in direct / built-in via proxy), and writes
// the answers to iptray-diag.txt next to the exe. It does not touch the state
// of the normal checks. Returns the file path ("" on failure).
func writeDiagReport() string {
	c := getCfg()
	ps := readProxySettings()

	var b strings.Builder
	nl := "\r\n"
	fmt.Fprintf(&b, "IPTray %s diagnostic report   %s%s", appVersion, time.Now().Format("2006-01-02 15:04:05"), nl)
	fmt.Fprintf(&b, "(This report contains your IP addresses. Proxy passwords are hidden.)%s%s", nl, nl)
	fmt.Fprintf(&b, "Windows proxy settings:%s", nl)
	fmt.Fprintf(&b, "  Use a proxy server : %v%s", ps.Enabled, nl)
	fmt.Fprintf(&b, "  Proxy address      : %s%s", ps.Server, nl)
	fmt.Fprintf(&b, "  Setup script (PAC) : %s%s", ps.PACURL, nl)
	fmt.Fprintf(&b, "  Auto-detect        : %v%s", ps.AutoDetect, nl)
	fmt.Fprintf(&b, "iptray.ini: method=%s proxy=%q notify=%s interval=%s%s",
		c.Method, redactProxy(c.Proxy), c.Notify, c.Interval, nl)
	if c.BadProxy != "" {
		fmt.Fprintf(&b, "  !! invalid proxy= value: %q%s", redactProxy(c.BadProxy), nl)
	}
	b.WriteString(nl)

	type named struct {
		name string
		f    fetcher
	}
	var routes []named
	if err := winInetAvailable(); err == nil {
		refreshWinInetSettings()
		routes = append(routes, named{"Windows network settings (same as browser)", winInetFetcher{}})
	} else {
		fmt.Fprintf(&b, "WinINet unavailable: %v%s", err, nl)
	}
	routes = append(routes, named{"built-in, direct (no proxy)", newGoFetcher(nil)})
	if s := ps.StaticProxyURL(); s != "" {
		routes = append(routes, named{"built-in via " + s, newGoFetcher(proxyURLOrNil(s))})
	}
	if c.Proxy != "" {
		routes = append(routes, named{"built-in via iptray.ini proxy " + redactProxy(c.Proxy), newGoFetcher(proxyURLOrNil(c.Proxy))})
	}
	defer func() {
		for _, r := range routes {
			r.f.Close()
		}
	}()

	endpoints := append([]string{}, c.endpoints()...)
	if len(c.IPCheck) > 0 {
		endpoints = append(endpoints, defaultIPEndpoints...)
	}
	fmt.Fprintf(&b, "IPTray is checking with: %s%s%s", strings.Join(c.endpoints(), ", "), nl, nl)

	if ps.PACURL != "" {
		fmt.Fprintf(&b, "What the PAC script does with each IP-check site:%s", nl)
		for _, ep := range endpoints {
			dec := pacDecision(ps.PACURL, ep)
			if dec == "" {
				dec = "(could not evaluate the script)"
			}
			fmt.Fprintf(&b, "  %-34s %s%s", hostOf(ep), dec, nl)
		}
		b.WriteString(nl)
	}

	// ask every site through every route, all at once (10 s limit each)
	type answer struct {
		ip  string
		err error
	}
	results := make([][]answer, len(routes))
	var wg sync.WaitGroup
	for ri, r := range routes {
		results[ri] = make([]answer, len(endpoints)+1)
		for ei, ep := range append(append([]string{}, endpoints...), ipv6Endpoint) {
			wg.Add(1)
			go func(ri, ei int, f fetcher, ep string) {
				defer wg.Done()
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				body, err := f.Get(ctx, ep)
				results[ri][ei] = answer{strings.TrimSpace(string(body)), err}
			}(ri, ei, r.f, ep)
		}
	}
	wg.Wait()

	seen := map[string]fetcher{}
	for ri, r := range routes {
		fmt.Fprintf(&b, "== %s ==%s", r.name, nl)
		for ei, ep := range append(append([]string{}, endpoints...), ipv6Endpoint) {
			a := results[ri][ei]
			label := hostOf(ep)
			if ep == ipv6Endpoint {
				label += " (IPv6 test)"
			}
			if a.err != nil {
				fmt.Fprintf(&b, "  %-34s ERROR: %v%s", label, a.err, nl)
				continue
			}
			if net.ParseIP(a.ip) == nil {
				// empty or junk (e.g. a captive-portal page): report, don't locate
				fmt.Fprintf(&b, "  %-34s NOT AN IP: %q%s", label, truncate(a.ip, 50), nl)
				continue
			}
			fmt.Fprintf(&b, "  %-34s %s%s", label, a.ip, nl)
			if _, ok := seen[a.ip]; !ok {
				seen[a.ip] = r.f
			}
		}
		b.WriteString(nl)
	}

	if len(seen) > 0 {
		fmt.Fprintf(&b, "== Location of each IP seen ==%s", nl)
		type loc struct {
			g   Info
			err error
		}
		locs := map[string]*loc{}
		var mu sync.Mutex
		for ip, f := range seen {
			wg.Add(1)
			go func(ip string, f fetcher) {
				defer wg.Done()
				ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
				defer cancel()
				g, err := fetchGeo(ctx, f, ip)
				mu.Lock()
				locs[ip] = &loc{g, err}
				mu.Unlock()
			}(ip, f)
		}
		wg.Wait()
		ips := make([]string, 0, len(locs))
		for ip := range locs {
			ips = append(ips, ip)
		}
		sort.Strings(ips)
		for _, ip := range ips {
			l := locs[ip]
			if l.err != nil {
				fmt.Fprintf(&b, "  %-40s ERROR: %v%s", ip, l.err, nl)
				continue
			}
			fmt.Fprintf(&b, "  %-40s %s — %s", ip, l.g.Location(), l.g.ISP)
			if l.g.Votes != "" {
				fmt.Fprintf(&b, "   (disagree: %s)", l.g.Votes)
			}
			b.WriteString(nl)
		}
	}

	// next to the exe; if that folder is read-only (portable copy), in %TEMP%
	var dirs []string
	if exe, err := os.Executable(); err == nil {
		dirs = append(dirs, filepath.Dir(exe))
	}
	dirs = append(dirs, os.TempDir())
	for _, dir := range dirs {
		path := filepath.Join(dir, "iptray-diag.txt")
		if err := os.WriteFile(path, []byte(b.String()), 0644); err == nil {
			return path
		}
	}
	return ""
}
