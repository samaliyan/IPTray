package main

import "strings"

func parseProxyServer(server string) string {
	server = strings.TrimSpace(server)
	if server == "" {
		return ""
	}
	entries := map[string]string{}
	for _, part := range strings.Split(server, ";") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if k, v, ok := strings.Cut(part, "="); ok {
			entries[strings.ToLower(strings.TrimSpace(k))] = strings.TrimSpace(v)
		} else {
			entries[""] = part
		}
	}
	// preference: plain entry (applies to everything) > http > https > socks
	for _, key := range []string{"", "http", "https"} {
		if v, ok := entries[key]; ok && v != "" {
			return withScheme(v, "http")
		}
	}
	if v, ok := entries["socks"]; ok && v != "" {
		return withScheme(v, "socks5")
	}
	return ""
}

func withScheme(hostport, scheme string) string {
	if strings.Contains(hostport, "://") {
		return hostport
	}
	return scheme + "://" + hostport
}
