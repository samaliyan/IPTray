package main

import (
	"bufio"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Config is read from iptray.ini next to the exe (created with defaults if missing).
// It is re-read automatically when the file changes, no restart needed.
type Config struct {
	Interval  time.Duration // how often to check the IP
	Method    string        // "system" (default): Windows network settings, same as the browser; "builtin": own client
	Proxy     string        // manual proxy URL, overrides everything ("" = none)
	BadProxy  string        // proxy= value that could not be understood (checks stop until fixed)
	Notify    string        // "country" (default) | "ip" | "off"
	IPCheck   []string      // IP-check URLs (empty = defaults)
	Overrides []Override    // manual location for IP ranges the databases get wrong
}

// Override maps an IP range to a country, e.g. "31.171.100.0/22=IR,Iran".
type Override struct {
	Net  *net.IPNet
	Code string
	Name string
}

func (c Config) endpoints() []string {
	if len(c.IPCheck) > 0 {
		return c.IPCheck
	}
	return defaultIPEndpoints
}

func (c Config) applyOverride(info *Info) {
	ip := net.ParseIP(info.IP)
	if ip == nil {
		return
	}
	for _, o := range c.Overrides {
		if o.Net.Contains(ip) {
			info.CountryCode = o.Code
			info.Country = o.Name
			info.Source = "iptray.ini override"
			info.Votes = ""
			return
		}
	}
}

const defaultIni = `; IPTray settings  (saved changes are picked up automatically)

; interval: seconds between IP checks (default 10, minimum 3)
interval=10

; method: how the IP is checked
;   system  = through Windows network settings, exactly like Edge/Chrome
;             (follows your VPN app's system proxy / PAC script)   <- default
;   builtin = IPTray's own connection (uses the manual proxy of Windows, if any)
method=system

; proxy: force a specific proxy (normally leave empty), e.g.
;   proxy=socks5://127.0.0.1:10808
;   proxy=http://127.0.0.1:10809
proxy=

; notify: when to show a notification
;   country = only when the country changes (default; confirmed on 2 checks)
;   ip      = on every IP change
;   off     = never
notify=country

; ipcheck: which https:// site(s) to ask for your IP; the first is used, the
; others only if it fails (one per line).
; Leave commented to use the defaults (api.ipify.org, ipv4.icanhazip.com, ...).
;   ipcheck=https://api.ipify.org

; override: force a location for an IP range (one per line), e.g.
;   override=31.171.100.0/22=IR,Iran
`

func configPath() string {
	exe, err := os.Executable()
	if err != nil {
		return "iptray.ini"
	}
	return filepath.Join(filepath.Dir(exe), "iptray.ini")
}

var (
	cfgMu    sync.RWMutex
	cfgVal   Config
	cfgMtime time.Time
	cfgDirty bool // settings changed since the last takeCfgDirty()
)

// takeCfgDirty reports (once) that the settings were reloaded, so the next
// check re-evaluates the location (e.g. an override line was removed).
func takeCfgDirty() bool {
	cfgMu.Lock()
	defer cfgMu.Unlock()
	d := cfgDirty
	cfgDirty = false
	return d
}

// getCfg returns the current settings (safe from any goroutine).
func getCfg() Config {
	cfgMu.RLock()
	defer cfgMu.RUnlock()
	return cfgVal
}

// reloadConfigIfChanged (re)loads iptray.ini on first call and whenever the
// file's modification time changes; reports whether it (re)loaded.
func reloadConfigIfChanged() bool {
	path := configPath()
	fi, err := os.Stat(path)
	if err != nil {
		// first run: write defaults so the user can find and edit them
		os.WriteFile(path, []byte(defaultIni), 0644)
		fi, err = os.Stat(path)
	}
	var mt time.Time
	if err == nil {
		mt = fi.ModTime()
	}
	if mt.IsZero() {
		mt = time.Unix(1, 0) // no readable file: defaults, don't re-parse every tick
	}
	cfgMu.RLock()
	same := !cfgMtime.IsZero() && mt.Equal(cfgMtime)
	cfgMu.RUnlock()
	if same {
		return false
	}
	c := parseConfigFile(path)
	cfgMu.Lock()
	cfgVal, cfgMtime, cfgDirty = c, mt, true
	cfgMu.Unlock()
	return true
}

func parseConfigFile(path string) Config {
	f, err := os.Open(path)
	if err != nil {
		return parseConfig(nil)
	}
	defer f.Close()
	var lines []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	return parseConfig(lines)
}

func parseConfig(lines []string) Config {
	cfg := Config{Interval: 10 * time.Second, Method: "system", Notify: "country"}
	for _, line := range lines {
		line = strings.TrimSpace(strings.TrimPrefix(line, "\ufeff")) // Notepad may add a BOM
		if line == "" || line[0] == ';' || line[0] == '#' {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.ToLower(strings.TrimSpace(k))
		v = strings.TrimSpace(v)
		switch k {
		case "interval":
			if n, err := strconv.Atoi(v); err == nil {
				if n < 3 {
					n = 3
				}
				cfg.Interval = time.Duration(n) * time.Second
			}
		case "method":
			switch strings.ToLower(v) {
			case "system", "builtin":
				cfg.Method = strings.ToLower(v)
			}
		case "proxy":
			if v == "" {
				cfg.Proxy = ""
				continue
			}
			p := v
			if !strings.Contains(p, "://") {
				p = "http://" + p
			}
			if u, err := url.Parse(p); err == nil && u.Host != "" &&
				(u.Scheme == "http" || u.Scheme == "https" || u.Scheme == "socks5" || u.Scheme == "socks5h") {
				cfg.Proxy, cfg.BadProxy = p, ""
			} else {
				// never silently go direct when the user asked for a proxy
				cfg.Proxy, cfg.BadProxy = "", v
			}
		case "notify":
			switch strings.ToLower(v) {
			case "ip", "off", "country":
				cfg.Notify = strings.ToLower(v)
			}
		case "ipcheck":
			if strings.HasPrefix(v, "https://") { // HTTPS only: the answer is your (VPN) IP
				cfg.IPCheck = append(cfg.IPCheck, v)
			}
		case "override":
			// CIDR=CC,Name
			cidr, rest, ok := strings.Cut(v, "=")
			if !ok {
				continue
			}
			_, ipnet, err := net.ParseCIDR(strings.TrimSpace(cidr))
			if err != nil {
				continue
			}
			code, name, _ := strings.Cut(rest, ",")
			code = strings.ToUpper(strings.TrimSpace(code))
			name = strings.TrimSpace(name)
			if name == "" {
				name = countryName(code)
			}
			if code != "" {
				cfg.Overrides = append(cfg.Overrides, Override{Net: ipnet, Code: code, Name: name})
			}
		}
	}
	return cfg
}
