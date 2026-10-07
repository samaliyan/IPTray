//go:build windows

package main

import (
	"net/url"
)

// route is one way of reaching the internet that IPTray can try.
type route struct {
	routePlan
	f fetcher
}

func proxyURLOrNil(s string) *url.URL {
	if s == "" {
		return nil
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return nil
	}
	return u
}

// buildRoutes turns the plan (see planRoutes) into fetchers.
// The caller must Close() every returned fetcher.
func buildRoutes(c Config, ps ProxySettings) []route {
	var rs []route
	for _, p := range planRoutes(c, ps) {
		switch p.kind {
		case routeWindows:
			if winInetAvailable() != nil {
				continue
			}
			refreshWinInetSettings()
		}
		rs = append(rs, route{p, newFetcher(p)})
	}
	return rs
}

func closeRoutes(rs []route) {
	for _, r := range rs {
		r.f.Close()
	}
}

// newFetcher builds a fresh fetcher for a plan. Every user owns (and closes)
// its own fetcher; a fetcher is never used after Close.
func newFetcher(p routePlan) fetcher {
	if p.kind == routeWindows {
		return winInetFetcher{}
	}
	return newGoFetcher(proxyURLOrNil(p.proxy))
}
