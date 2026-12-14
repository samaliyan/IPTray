package main

import (
	"errors"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
)

// Config is read from iptray.ini next to the exe (created with defaults if missing).
// It is re-read automatically when the file changes, no restart needed.
type Config struct {
	Interval   time.Duration // how often to check the IP
	Method     string        // "system" (default): Windows network settings, same as the browser; "builtin": own client
	Proxy      string        // manual proxy URL, overrides everything ("" = none)
	BadProxy   string        // proxy= value that could not be understood (checks stop until fixed)
	Notify     string        // "country" (default) | "ip" | "off"
	IPCheck    []string      // IP-check URLs (empty = defaults)
	Overrides  []Override    // manual location for IP ranges the databases get wrong
	TimeZone   bool          // timezone=on: set the Windows time zone from the IP's location
	DateFormat bool          // dateformat=on: set the date, time & number formats from it
}

// Override sets the country for an IP range ("203.0.113.0/24=IR,Iran") or for
// a whole network by its number ("AS29049=IR,Iran") — for ISPs whose
// addresses the geolocation databases place in another country.
type Override struct {
	Net  *net.IPNet // nil for an ASN override
	ASN  string     // "AS29049", "" for a range override
	Code string
	Name string
}

func (o Override) matches(info *Info, ip net.IP) bool {
	if o.Net != nil {
		return ip != nil && o.Net.Contains(ip)
	}
	return o.ASN != "" && strings.EqualFold(o.ASN, info.ASN)
}

// overrideFor returns the override that applies to info, if any.
func (c Config) overrideFor(info Info) (Override, bool) {
	ip := net.ParseIP(info.IP)
	for _, o := range c.Overrides {
		if o.matches(&info, ip) {
			return o, true
		}
	}
	return Override{}, false
}

func (c Config) endpoints() []string {
	if len(c.IPCheck) > 0 {
		return c.IPCheck
	}
	return defaultIPEndpoints
}

func (c Config) applyOverride(info *Info) {
	if o, ok := c.overrideFor(*info); ok {
		info.CountryCode = o.Code
		info.Country = o.Name
		info.Region, info.City = "", "" // they belonged to the database's (wrong) country
		info.TimeZone = ""              // ...and so did its time zone
		info.Source = overrideSource
		info.Votes = ""
	}
}

const overrideSource = "your correction (iptray.ini)"

const defaultIni = `; IPTray settings  (saved changes are picked up automatically)

; interval: seconds between IP checks (default 10, from 3 to 3600)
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

; ipcheck: which https:// sites to ask for your IP (one per line). Two are
; asked at once and must agree; the others are used when one fails.
; Leave commented to use the built-in list.
;   ipcheck=https://api.ipify.org

; override: correct the country of an IP range or of a whole network (ASN),
; one per line. The tray menu ("Wrong country?") can add these for you.
;   override=203.0.113.0/24=IR,Iran
;   override=AS64500=IR,Iran

; timezone: set the Windows time zone (the clock) from your IP's location,
; e.g. a VPN server in Paris -> Paris time. Also in the menu.
;   off = never change the time zone (default)
;   on  = follow the IP; back in your own country (Windows region) your
;         original time zone returns. Turning it off restores it as well.
timezone=off

; dateformat: the same for the date, time & number formats ("Regional
;   format"), e.g. French formats on a French server. Your own formats,
;   including customised ones, are saved and restored the same way.
dateformat=off
`

func configPath() string {
	exe, err := os.Executable()
	if err != nil {
		return "iptray.ini"
	}
	return filepath.Join(filepath.Dir(exe), "iptray.ini")
}

var (
	cfgMu     sync.RWMutex
	cfgVal    Config
	cfgMtime  time.Time
	cfgSize   int64
	cfgLoaded bool
	cfgDirty  bool // settings changed since the last takeCfgDirty()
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
	if os.IsNotExist(err) {
		// first run: write defaults so the user can find and edit them
		writeFileAtomic(path, []byte(defaultIniText()))
		fi, err = os.Stat(path)
	}
	var mt time.Time
	var size int64 = -1
	if err == nil {
		mt, size = fi.ModTime(), fi.Size()
	}
	if mt.IsZero() {
		mt = time.Unix(1, 0) // no readable file: defaults, don't re-parse every tick
	}
	cfgMu.RLock()
	// size too: some file systems (FAT32) only keep the time to 2 seconds
	same := !cfgMtime.IsZero() && mt.Equal(cfgMtime) && size == cfgSize
	cfgMu.RUnlock()
	if same {
		return false
	}
	c, rerr := parseConfigFile(path)
	if rerr != nil && os.IsNotExist(rerr) && err == nil {
		rerr = errors.New("replaced while reading") // an editor saving: not "no file"
	}
	if rerr != nil && !os.IsNotExist(rerr) {
		// exists but can't be read right now (locked by antivirus/backup):
		// keep the current settings and try again next time — never fall
		// back to defaults, that could silently drop a proxy= line
		cfgMu.Lock()
		first := cfgMtime.IsZero() && !cfgLoaded
		if first {
			cfgVal, cfgLoaded = c, true // nothing better to use yet
		}
		cfgMu.Unlock()
		return false
	}
	cfgMu.Lock()
	cfgVal, cfgMtime, cfgSize, cfgDirty, cfgLoaded = c, mt, size, true, true
	cfgMu.Unlock()
	return true
}

// forceConfigReload makes the next reloadConfigIfChanged re-read the file
// (used right after IPTray itself edited it).
func forceConfigReload() {
	cfgMu.Lock()
	cfgMtime = time.Time{}
	cfgMu.Unlock()
}

// defaultIniText is the default settings file with Windows line endings.
func defaultIniText() string { return strings.ReplaceAll(defaultIni, "\n", "\r\n") }

// writeFileAtomic writes to a temporary file and renames it over the target,
// so a crash or a reader never sees a half-written file.
func writeFileAtomic(path string, data []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0644); err != nil {
		return err
	}
	// MoveFileEx(REPLACE_EXISTING) on Windows; it fails while another program
	// (or our own reader) briefly has the file open, so retry a few times
	var err error
	for i := 0; i < 10; i++ {
		if err = os.Rename(tmp, path); err == nil {
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	os.Remove(tmp)
	return err
}

// decodeIni returns the file as text: UTF-8 (with or without BOM) or
// UTF-16 ("Unicode" in old Notepad), which is converted.
func decodeIni(b []byte) string {
	if len(b) >= 2 && b[0] == 0xFF && b[1] == 0xFE { // UTF-16 LE
		u := make([]uint16, 0, len(b)/2)
		for i := 2; i+1 < len(b); i += 2 {
			u = append(u, uint16(b[i])|uint16(b[i+1])<<8)
		}
		return string(utf16.Decode(u))
	}
	if len(b) >= 2 && b[0] == 0xFE && b[1] == 0xFF { // UTF-16 BE
		u := make([]uint16, 0, len(b)/2)
		for i := 2; i+1 < len(b); i += 2 {
			u = append(u, uint16(b[i])<<8|uint16(b[i+1]))
		}
		return string(utf16.Decode(u))
	}
	return strings.TrimPrefix(string(b), "\ufeff")
}

func parseConfigFile(path string) (Config, error) {
	b, err := os.ReadFile(path)
	for i := 0; i < 5 && err != nil && !os.IsNotExist(err); i++ {
		time.Sleep(100 * time.Millisecond) // briefly locked (antivirus, backup)
		b, err = os.ReadFile(path)
	}
	if err != nil {
		return parseConfig(nil), err
	}
	return parseConfig(iniLines(decodeIni(b))), nil
}

// iniLines splits on any line ending (CRLF, LF, and old Mac CR), with no
// limit on a line's length.
func iniLines(s string) []string {
	return strings.Split(strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n"), "\n")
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
				n = max(minInterval, min(n, maxInterval)) // same limits as the Settings window
				cfg.Interval = time.Duration(n) * time.Second
			}
		case "method":
			switch strings.ToLower(v) {
			case "system", "builtin":
				cfg.Method = strings.ToLower(v)
			}
		case "proxy":
			if p, ok := parseProxyValue(v); ok {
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
		case "timezone":
			if b, ok := parseOnOff(v); ok {
				cfg.TimeZone = b
			}
		case "dateformat":
			if b, ok := parseOnOff(v); ok {
				cfg.DateFormat = b
			}
		case "ipcheck":
			if validIPCheck(v) {
				cfg.IPCheck = append(cfg.IPCheck, v)
			}
		case "override":
			if o, ok := parseOverrideValue(v); ok {
				cfg.Overrides = append(cfg.Overrides, o)
			}
		}
	}
	return cfg
}

// parseProxyValue checks a proxy= value ("" = no proxy). A bare
// "host:port" means an HTTP proxy.
func parseProxyValue(v string) (string, bool) {
	v = strings.TrimSpace(v)
	if v == "" {
		return "", true
	}
	p := v
	if !strings.Contains(p, "://") {
		p = "http://" + p
	}
	u, err := url.Parse(p)
	if err != nil || u.Host == "" || u.Port() == "" && !strings.HasPrefix(u.Scheme, "http") {
		return "", false
	}
	switch u.Scheme {
	case "http", "https", "socks5", "socks5h":
		return p, true
	}
	return "", false
}

// validIPCheck: an ipcheck= site must be HTTPS (the answer is your VPN IP).
func validIPCheck(v string) bool {
	u, err := url.Parse(v)
	return err == nil && u.Scheme == "https" && u.Host != "" && strings.HasPrefix(v, "https://")
}

// parseOverrideValue parses "CIDR=CC,Name" or "ASnnn=CC,Name" (Name optional).
func parseOverrideValue(v string) (Override, bool) {
	target, rest, ok := strings.Cut(v, "=")
	if !ok {
		return Override{}, false
	}
	target = strings.TrimSpace(target)
	var ipnet *net.IPNet
	asn := ""
	if strings.HasPrefix(strings.ToUpper(target), "AS") {
		if asn = normASN(target); asn == "" {
			return Override{}, false
		}
	} else {
		var err error
		if _, ipnet, err = net.ParseCIDR(target); err != nil {
			return Override{}, false
		}
	}
	code, name, _ := strings.Cut(rest, ",")
	code = strings.ToUpper(strings.TrimSpace(code))
	name = strings.TrimSpace(name)
	if !isCountryCode(code) || code == "XX" { // XX = unfilled template
		return Override{}, false
	}
	if name == "" {
		name = countryName(code)
	}
	return Override{Net: ipnet, ASN: asn, Code: code, Name: name}, true
}

// String is the override as written in iptray.ini.
func (o Override) String() string {
	t := o.ASN
	if o.Net != nil {
		t = o.Net.String()
	}
	return t + "=" + o.Code + "," + o.Name
}

// ---- editing overrides in iptray.ini (used by the "Wrong country?" menu) ----

// withOverride returns the ini text with an override line for target added
// (replacing an existing one for the same target).
func withOverride(ini, target, code, name string) string {
	ini = withoutOverride(ini, target)
	if ini != "" && !strings.HasSuffix(ini, "\n") {
		ini += "\r\n"
	}
	return ini + "override=" + target + "=" + strings.ToUpper(code) + "," + name + "\r\n"
}

func parseOnOff(v string) (value, ok bool) {
	switch strings.ToLower(v) {
	case "on", "yes", "true", "1":
		return true, true
	case "off", "no", "false", "0":
		return false, true
	}
	return false, false
}

// withSetting returns the ini text with key=value: the first active line for
// key is replaced (later duplicates removed), or the line is appended.
// Comments and every other line stay as they are.
func withSetting(ini, key, value string) string {
	return withSettingLines(ini, key, []string{value})
}

// settingLines returns the values of all active key= lines, as written.
func settingLines(ini, key string) []string {
	var out []string
	for _, l := range iniLines(ini) {
		t := strings.TrimSpace(strings.TrimPrefix(l, "\ufeff"))
		if t == "" || t[0] == ';' || t[0] == '#' {
			continue
		}
		if k, v, ok := strings.Cut(t, "="); ok && strings.EqualFold(strings.TrimSpace(k), key) {
			if v = strings.TrimSpace(v); v != "" {
				out = append(out, v)
			}
		}
	}
	return out
}

// withSettingLines is withSetting for keys that may appear several times
// (ipcheck=, override=): all active lines for key are replaced by one line
// per value, where the first one was. No values: the lines are removed.
func withSettingLines(ini, key string, values []string) string {
	block := ""
	for _, v := range values {
		block += key + "=" + v + "\r\n"
	}
	lines := strings.SplitAfter(ini, "\n")
	var out strings.Builder
	done := false
	for _, l := range lines {
		t := strings.TrimSpace(strings.TrimPrefix(l, "\ufeff"))
		if k, _, ok := strings.Cut(t, "="); ok && t[0] != ';' && t[0] != '#' &&
			strings.EqualFold(strings.TrimSpace(k), key) {
			if done {
				continue
			}
			done = true
			if strings.HasPrefix(l, "\ufeff") {
				out.WriteString("\ufeff")
			}
			out.WriteString(block)
			continue
		}
		out.WriteString(l)
	}
	res := out.String()
	if !done && block != "" {
		if res != "" && !strings.HasSuffix(res, "\n") {
			res += "\r\n"
		}
		res += block
	}
	return res
}

// withoutOverride removes active override lines for target (comments stay).
func withoutOverride(ini, target string) string {
	lines := strings.SplitAfter(ini, "\n")
	var out strings.Builder
	for _, l := range lines {
		t := strings.TrimSpace(strings.TrimPrefix(l, "\ufeff"))
		if k, v, ok := strings.Cut(t, "="); ok && strings.EqualFold(strings.TrimSpace(k), "override") {
			tgt, _, _ := strings.Cut(v, "=")
			if sameOverrideTarget(tgt, target) {
				continue
			}
		}
		out.WriteString(l)
	}
	return out.String()
}

// editConfig applies f to iptray.ini (creating it with defaults if needed).
// Only a missing file starts from the defaults; any other read error (file
// locked by an editor or antivirus) is returned, so settings are never lost.
// The file is always written back as UTF-8, atomically.
func editConfig(f func(string) string) error {
	if err := editConfigAt(configPath(), f); err != nil {
		return err
	}
	forceConfigReload()
	return nil
}

func editConfigAt(path string, f func(string) string) error {
	b, err := os.ReadFile(path)
	switch {
	case err == nil:
	case os.IsNotExist(err):
		b = []byte(defaultIniText())
	default:
		return err
	}
	text := decodeIni(b)
	if !strings.Contains(text, "\n") { // old Mac line endings: make them Windows ones
		text = strings.ReplaceAll(text, "\r", "\r\n")
	}
	return writeFileAtomic(path, []byte(f(text)))
}

// normTarget turns an override target into a canonical form: "AS29049" or
// the network address of a CIDR ("203.0.113.7/24" -> "203.0.113.0/24").
func normTarget(t string) string {
	t = strings.TrimSpace(t)
	if strings.HasPrefix(strings.ToUpper(t), "AS") {
		return normASN(t)
	}
	if _, n, err := net.ParseCIDR(t); err == nil {
		return n.String()
	}
	return strings.ToUpper(t)
}

func sameOverrideTarget(a, b string) bool {
	na := normTarget(a)
	return na != "" && na == normTarget(b)
}

// isCountryCode: exactly two letters A-Z.
func isCountryCode(s string) bool {
	return len(s) == 2 && s[0] >= 'A' && s[0] <= 'Z' && s[1] >= 'A' && s[1] <= 'Z'
}
