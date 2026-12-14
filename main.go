//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"image/color"
	"net"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	appName     = "IPTray"
	windowClass = "IPTrayWindow"
	retryPeriod = 5 * time.Second
	trayIconID  = 1

	timerTrayRetry = 1

	idCopyIP   = 101
	idCopyAll  = 102
	idRefresh  = 103
	idOpenWeb  = 105
	idSettings = 106
	idDiag     = 107

	idFixRegion = 301 // "Wrong country?" -> it's really <Windows region>
	idFixOther  = 302 // -> another country (opens iptray.ini with a ready line)
	idFixRemove = 303 // -> remove my correction

	idFollowTZ      = 401 // "Follow my location" -> Time zone
	idFollowFormats = 402 // -> Date & number formats
	idFollowRestore = 403 // -> Restore my settings
	idExit          = 199
)

// state is written by the fetch goroutine and read by the UI thread.
type state struct {
	mu        sync.Mutex
	info      Info
	hasInfo   bool
	lastErr   string
	updated   time.Time
	route     string // how the last successful check reached the internet
	fallback  bool   // ...and whether that was a fallback route
	proxyDsc  string // Windows proxy settings at the last check
	pacNote   string // what the PAC script does with the IP-check site, if any
	geoFailed bool   // location lookups are currently failing
	v6        Info   // public IPv6 and its location (IP=="" if no IPv6)
	checking  bool   // a check after a network change is running
	ipNote    string // IP-check sites that disagreed with the majority
}

var (
	st            state
	hwnd          windows.Handle
	nid           NOTIFYICONDATAW
	curIcon       windows.Handle
	iconKey       string // what curIcon/tooltip currently show (skip redundant updates)
	trayAdded     bool
	trayRetries   int
	taskbarCreate uint32
	silentStart   bool // started by Windows at logon: no "Current IP" toast
	startSettings bool // started with --settings
	notif         notifier

	refreshNow = make(chan struct{}, 1)
	forceMu    sync.Mutex
	forceGeo   bool // "Refresh now": re-run geolocation even if the IP is unchanged

	openFileMu   sync.Mutex
	openFilePath string // file the UI thread should open (set by the diagnose goroutine)
	diagRunning  atomic.Bool
)

func init() {
	// The Win32 message loop must stay on one OS thread.
	runtime.LockOSThread()
}

func main() {
	windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED)

	for _, a := range os.Args[1:] {
		switch strings.ToLower(strings.TrimLeft(a, "-/")) {
		case "uninstall":
			runUninstall()
			return
		case "autostart":
			silentStart = true
		case "settings":
			startSettings = true // "IPTray.exe --settings": open the Settings window
		}
	}

	// single instance: if already running, tell it to show itself and quit
	mutexName, err := windows.UTF16PtrFromString("Local\\" + appName + "-single-instance")
	if err != nil {
		fatal("single-instance check: " + err.Error())
	}
	_, err = windows.CreateMutex(nil, false, mutexName)
	if err != nil && err != windows.ERROR_ALREADY_EXISTS {
		// without the mutex two copies could run side by side: refuse
		fatal("single-instance check (CreateMutex): " + err.Error())
	}
	if err == windows.ERROR_ALREADY_EXISTS {
		if !silentStart {
			if h, _, _ := pFindWindowW.Call(uintptr(unsafe.Pointer(utf16ptr(windowClass))), 0); h != 0 {
				// we were just launched by the user, so we may hand the
				// foreground right to the running copy (lets its menu work)
				var pid uint32
				pGetWindowThreadProcId.Call(h, uintptr(unsafe.Pointer(&pid)))
				pAllowSetForegroundWin.Call(uintptr(pid))
				what := uintptr(WM_SHOWSELF)
				if startSettings {
					what = WM_SHOWSETTINGS
				}
				pPostMessageW.Call(h, what, 0, 0)
			}
		}
		return
	}

	reloadConfigIfChanged()

	var hInst windows.Handle
	windows.GetModuleHandleEx(0, nil, &hInst)
	className := utf16ptr(windowClass)
	wc := WNDCLASSEXW{
		CbSize:        uint32(unsafe.Sizeof(WNDCLASSEXW{})),
		LpfnWndProc:   windows.NewCallback(wndProc),
		HInstance:     hInst,
		LpszClassName: className,
	}
	if r, _, e := pRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc))); r == 0 {
		fatal("RegisterClassEx: " + e.Error())
	}

	h, _, e := pCreateWindowExW.Call(0, uintptr(unsafe.Pointer(className)),
		uintptr(unsafe.Pointer(utf16ptr(appName))), 0, 0, 0, 0, 0, 0, 0, uintptr(hInst), 0)
	if h == 0 {
		fatal("CreateWindow: " + e.Error())
	}
	hwnd = windows.Handle(h)

	m, _, _ := pRegisterWindowMessageW.Call(uintptr(unsafe.Pointer(utf16ptr("TaskbarCreated"))))
	taskbarCreate = uint32(m)

	initDarkMenus()
	addTrayIcon()
	go fetchLoop()
	startWatchers()
	if startSettings {
		openSettings()
	}

	var msg MSG
	for {
		r, _, _ := pGetMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if int32(r) <= 0 {
			break
		}
		if settingsMessage(&msg) {
			continue // Tab / Enter / Esc in the Settings window
		}
		pTranslateMessage.Call(uintptr(unsafe.Pointer(&msg)))
		pDispatchMessageW.Call(uintptr(unsafe.Pointer(&msg)))
	}
	removeTrayIcon()
}

func fatal(msg string) {
	windows.MessageBox(0, utf16ptr(msg), utf16ptr(appName), 0x10)
	os.Exit(1)
}

// ---- background checking ----

func fetchLoop() {
	backoffs := geoBackoffs{}
	pac := pacCache{}
	lastGood := ""
	demoted := map[string]time.Time{} // IP-check sites that recently failed or disagreed
	var v6At time.Time
	var v6Block string
	timer := time.NewTimer(0)
	for {
		select {
		case <-timer.C:
		case <-refreshNow:
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
		}
		r := doFetch(backoffs, pac, lastGood, demoted)
		st.mu.Lock()
		info, fresh := st.info, r.ok && st.lastErr == "" && !st.geoFailed && st.info.known()
		st.mu.Unlock()
		if followStep(getCfg, info, fresh, windowsRegion) {
			postFollowToast()
		}
		if r.eventDriven {
			lastGood = "" // a new network: the old favourite site may be blocked here
		}
		if r.from != "" {
			lastGood = r.from
		}
		for _, u := range r.badSites {
			demoted[u] = time.Now().Add(demoteFor)
		}
		// IPv6 leak test, in the background so it never delays the icon:
		// on the first check, network changes, a new IPv4 network, Refresh,
		// and otherwise every 3 minutes. It gets its own fetcher built from
		// the winning route's plan (doFetch's fetchers are closed by now).
		if r.ok && (v6At.IsZero() || r.eventDriven || r.force || ipBlock(r.ip) != v6Block || time.Since(v6At) > 3*time.Minute) {
			if startIPv6Test(r.plan) {
				v6At, v6Block = time.Now(), ipBlock(r.ip)
			}
		}
		switch {
		case r.configErr:
			// broken settings (e.g. invalid proxy=) fail the same way every
			// time: don't retry until iptray.ini changes or the user asks
			waitForConfigChange(timer)
		case !r.ok:
			timer.Reset(retryPeriod)
		case r.confirmSoon:
			timer.Reset(confirmDelay) // country just changed: confirm it quickly
		default:
			timer.Reset(r.interval)
		}
	}
}

const (
	confirmDelay     = 3 * time.Second
	configPollPeriod = 3 * time.Second
)

// waitForConfigChange blocks until iptray.ini changes, a refresh/network
// event arrives, or 5 minutes pass (e.g. WinINet may become available). It
// only looks at the file's timestamp; nothing is sent over the network.
func waitForConfigChange(timer *time.Timer) {
	tick := time.NewTicker(configPollPeriod)
	defer tick.Stop()
	deadline := time.Now().Add(5 * time.Minute)
	for time.Now().Before(deadline) {
		select {
		case <-refreshNow:
			timer.Reset(0)
			return
		case <-tick.C:
			if reloadConfigIfChanged() {
				timer.Reset(0)
				return
			}
		}
	}
	timer.Reset(0)
}

// netChanged is set by the change watchers / resume from sleep.
var netChanged atomic.Bool

// requestCheck asks for a check now (network/proxy changed, resume from sleep).
func requestCheck() {
	netChanged.Store(true)
	select {
	case refreshNow <- struct{}{}:
	default:
	}
}

// wakeFetch starts the next check now (e.g. after IPTray edited its settings).
func wakeFetch() {
	select {
	case refreshNow <- struct{}{}:
	default:
	}
}

// requestRefresh is "Refresh now": check and look the location up again.
func requestRefresh() {
	forceMu.Lock()
	forceGeo = true
	forceMu.Unlock()
	requestCheck()
}

// pacCache remembers what the PAC script does with a URL for 5 minutes, so
// the script isn't evaluated on every check. Cleared on network/proxy changes.
type pacCache map[string]pacEntry

type pacEntry struct {
	d  string
	at time.Time
}

func (p pacCache) cached(pacURL, target string) (string, bool) {
	e, ok := p[pacURL+"|"+target]
	if ok && time.Since(e.at) < 5*time.Minute {
		return e.d, true
	}
	return "", false
}

func (p pacCache) decision(pacURL, target string) string {
	key := pacURL + "|" + target
	if d, ok := p.cached(pacURL, target); ok {
		return d
	}
	d := pacDecision(pacURL, target)
	if len(p) > 20 {
		p.clear()
	}
	p[key] = pacEntry{d, time.Now()}
	return d
}

func pacNoteText(from, decision string) string {
	if decision == "" {
		return ""
	}
	return "PAC sends " + hostOf(from) + " " + decision
}

func (p pacCache) clear() {
	for k := range p {
		delete(p, k)
	}
}

type fetchResult struct {
	ok, confirmSoon, eventDriven, force bool
	configErr                           bool     // failure caused by settings, not the network
	badSites                            []string // IP-check sites that failed or disagreed
	ip, from                            string
	plan                                routePlan     // how the IP was reached (to build new fetchers from)
	interval                            time.Duration // settings read once per check
}

// doFetch runs one IPv4 check. Only called from fetchLoop, never concurrently.
func doFetch(backoffs geoBackoffs, pac pacCache, lastGood string, demoted map[string]time.Time) (res fetchResult) {
	reloadConfigIfChanged()
	c := getCfg()
	ps := readProxySettings()

	forceMu.Lock()
	dirty := takeCfgDirty() // always consume it, so it can't force a second check later
	force := forceGeo || dirty
	forceGeo = false
	forceMu.Unlock()
	eventDriven := netChanged.Swap(false)
	if eventDriven || force {
		// a new network: give location lookups and the PAC note a fresh start,
		// forget the IPv6 result (it belonged to the old network) and show
		// "rechecking" until this check is done
		for k := range backoffs {
			delete(backoffs, k)
		}
		pac.clear()
		lastGood = ""
		if eventDriven { // other network, other routes: trust all sites again
			for k := range demoted {
				delete(demoted, k)
			}
		}
		st.mu.Lock()
		v6Gen.Add(1)
		st.v6 = Info{}
		st.checking = true
		st.mu.Unlock()
		pPostMessageW.Call(uintptr(hwnd), WM_REFRESH, 0, 0)
	}
	res.eventDriven, res.force, res.interval = eventDriven, force, c.Interval

	routes := buildRoutes(c, ps)
	defer closeRoutes(routes)
	endpoints := orderEndpoints(c.endpoints(), lastGood, demoted, time.Now())

	// step 1: find the public IP, trying each route with its own time budget
	var ip, from, ipNote string
	var used *route
	var errs []string
	for i := range routes {
		budget := 15 * time.Second
		if routes[i].fallback {
			budget = 9 * time.Second
		}
		ctx, cancel := context.WithTimeout(context.Background(), budget)
		got, err := fetchIP(ctx, routes[i].f, endpoints)
		cancel()
		if err == nil {
			// demote only what the working route saw (a dead route says
			// nothing about the sites)
			res.badSites = append(append([]string{}, got.Failed...), got.Odd...)
			ip, from, used, ipNote = got.IP, got.From, &routes[i], got.Note
			break
		}
		errs = append(errs, routes[i].name+": "+err.Error())
	}

	var err error
	switch {
	case c.BadProxy != "":
		err = fmt.Errorf("invalid proxy=%s in iptray.ini", redactProxy(c.BadProxy))
		res.configErr = true
	case len(routes) == 0:
		err = errors.New("no way to connect (WinINet unavailable)")
		res.configErr = true
	case used == nil:
		err = errors.New(strings.Join(errs, " || "))
	}

	st.mu.Lock()
	prev, prevHas := st.info, st.hasInfo
	st.mu.Unlock()

	var info Info
	geoFailed := false
	pacNote := ""
	pacPending := false
	if err == nil && ps.PACURL != "" && used.kind == routeWindows {
		// a cached PAC answer is instant; otherwise keep the old note until
		// the (possibly slow) script has been evaluated below
		if d, ok := pac.cached(ps.PACURL, from); ok {
			pacNote = pacNoteText(from, d)
		} else {
			st.mu.Lock()
			pacNote = st.pacNote
			st.mu.Unlock()
			pacPending = true
		}
	}
	if err == nil {
		info, geoFailed = locate(ip, used.f, prev, prevHas, force, backoffs)
		c.applyOverride(&info)
		res.ok, res.ip, res.from, res.plan = true, ip, from, used.routePlan
		res.confirmSoon = prevHas && prev.known() && info.known() &&
			!strings.EqualFold(prev.CountryCode, info.CountryCode)
	}

	st.mu.Lock()
	st.proxyDsc = ps.Describe()
	st.checking = false
	if err != nil {
		st.lastErr = err.Error()
	} else {
		st.lastErr = ""
		st.info = info
		st.hasInfo = true
		st.updated = time.Now()
		st.route = used.name
		st.fallback = used.fallback
		st.pacNote = pacNote
		st.ipNote = ipNote
		st.geoFailed = geoFailed
	}
	st.mu.Unlock()
	pPostMessageW.Call(uintptr(hwnd), WM_REFRESH, 0, 0)

	// What does the PAC script do with the site that answered? (explains a
	// mismatch with the browser). Done after the icon is updated, as a slow
	// PAC server must not delay it.
	if pacPending {
		note := pacNoteText(from, pac.decision(ps.PACURL, from))
		st.mu.Lock()
		changed := st.pacNote != note
		st.pacNote = note
		st.mu.Unlock()
		if changed {
			pPostMessageW.Call(uintptr(hwnd), WM_REFRESH, 0, 0)
		}
	}
	return res
}

var (
	v6Running  atomic.Bool
	v6Gen      atomic.Int64    // bumped on every network change; stale results are dropped
	v6Backoffs = geoBackoffs{} // only used by the (single) IPv6 test goroutine
	v6LastGen  int64           // generation v6Backoffs belongs to (same goroutine)
)

// startIPv6Test asks an IPv6-only site through the same route; if there is
// public IPv6, it is located and compared with the IPv4 country (a mismatch
// means IPv6 traffic bypasses the VPN). Runs in the background; at most one.
func startIPv6Test(plan routePlan) bool {
	if !v6Running.CompareAndSwap(false, true) {
		return false
	}
	gen := v6Gen.Load()
	go func() {
		defer v6Running.Store(false)
		f := newFetcher(plan)
		defer f.Close()
		if gen != v6LastGen { // new network: old failures don't count
			for k := range v6Backoffs {
				delete(v6Backoffs, k)
			}
			v6LastGen = gen
		}
		var v6 Info
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		body, err := f.Get(ctx, ipv6Endpoint)
		cancel()
		if a := strings.TrimSpace(string(body)); err == nil && strings.Contains(a, ":") && net.ParseIP(a) != nil {
			v6, _ = locate(a, f, Info{}, false, false, v6Backoffs)
			v6.IP = a
			getCfg().applyOverride(&v6)
		}
		st.mu.Lock()
		if gen != v6Gen.Load() { // checked under st.mu: doFetch bumps it there
			st.mu.Unlock()
			return // the network changed meanwhile: this result is stale
		}
		changed := st.v6 != v6
		st.v6 = v6
		st.mu.Unlock()
		if changed {
			pPostMessageW.Call(uintptr(hwnd), WM_REFRESH, 0, 0)
		}
	}()
	return true
}

// locate finds the location of ip: reused, from the /24 cache, or asked from
// the providers (with a per-block backoff when they keep failing).
func locate(ip string, f fetcher, prev Info, prevHas, force bool, backoffs geoBackoffs) (Info, bool) {
	cached, cacheHit := cachedGeo(ip)
	b := backoffs.get(ip)
	now := time.Now()
	switch decideGeo(prev, prevHas, ip, force, cacheHit, b.active(now)) {
	case geoReuse:
		return prev, false
	case geoFromCache:
		return cached, false
	case geoSkip:
		return unknownInfo(ip), true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	g, err := fetchGeo(ctx, f, ip)
	if err != nil {
		b.failure(now)
		return unknownInfo(ip), true
	}
	b.success()
	storeGeo(g)
	return g, false
}

// ---- tray icon ----

func addTrayIcon() {
	nid = NOTIFYICONDATAW{}
	nid.CbSize = uint32(unsafe.Sizeof(nid))
	nid.HWnd = hwnd
	nid.UID = trayIconID
	nid.UFlags = NIF_MESSAGE | NIF_ICON | NIF_TIP
	nid.UCallbackMessage = WM_TRAYICON
	iconKey = ""
	updateIconAndTip()
	tryAddTray()
}

// tryAddTray adds the icon; at logon the taskbar may not be ready yet, so on
// failure it retries every 2 s for up to 2 minutes.
func tryAddTray() {
	if exiting {
		return
	}
	r, _, _ := pShellNotifyIconW.Call(NIM_ADD, uintptr(unsafe.Pointer(&nid)))
	if r == 0 {
		// maybe it already exists (e.g. after a TaskbarCreated race): try modify
		r, _, _ = pShellNotifyIconW.Call(NIM_MODIFY, uintptr(unsafe.Pointer(&nid)))
	}
	trayAdded = r != 0
	if trayAdded {
		pKillTimer.Call(uintptr(hwnd), timerTrayRetry)
		trayRetries = 0
		return
	}
	if trayRetries < 60 {
		trayRetries++
		pSetTimer.Call(uintptr(hwnd), timerTrayRetry, 2000, 0)
	}
}

func removeTrayIcon() {
	if trayAdded {
		pShellNotifyIconW.Call(NIM_DELETE, uintptr(unsafe.Pointer(&nid)))
		trayAdded = false
	}
	pKillTimer.Call(uintptr(hwnd), timerTrayRetry)
	destroyIcon(curIcon)
	curIcon, nid.HIcon, iconKey = 0, 0, ""
}

// exiting: Exit was chosen or Windows/the installer closes IPTray (UI thread).
var exiting bool

// beginExit removes the icon at once and puts the user's own time zone and
// formats back in the background (restore), or only waits for a change in
// progress (installer). The window keeps answering meanwhile; it is
// destroyed when that is done, after at most a minute.
func beginExit(restore bool) {
	if exiting {
		return
	}
	exiting = true
	closeSettings()
	removeTrayIcon()
	go func() {
		done := make(chan []string, 1)
		go func() {
			if restore {
				done <- followStop()
			} else {
				followHalt(time.Minute)
				done <- nil
			}
		}()
		select {
		case failed := <-done:
			if len(failed) > 0 {
				windows.MessageBox(0, utf16ptr("IPTray couldn't put back your own "+strings.Join(failed, "\n")+
					"\n\nPlease set it in Windows Settings › Time & language."), utf16ptr(appName), 0x30|0x10000)
			}
		case <-time.After(time.Minute):
		}
		pPostMessageW.Call(uintptr(hwnd), WM_EXITDONE, 0, 0)
	}()
}

// updateIconAndTip re-renders the badge and tooltip from current state (UI
// thread). Nothing is done when neither changed.
func updateIconAndTip() {
	st.mu.Lock()
	info, has, lastErr, fallback, geoFailed, v6, checking := st.info, st.hasInfo, st.lastErr, st.fallback, st.geoFailed, st.v6, st.checking
	st.mu.Unlock()

	warn, stale := false, false
	fg := color.RGBA{255, 255, 255, 255}
	var bg color.RGBA
	var text, tip string
	switch {
	case getCfg().BadProxy != "":
		// a mistake in the settings, not the network: say so
		text, bg, fg = "!", styleErrorBG, styleErrorFG
		tip = buildTooltip([]string{appName, "Settings problem: the proxy is not valid", "Open Settings from the menu to fix it."})
	case !has && lastErr == "":
		text, bg = "--", styleLoadingBG
		tip = buildTooltip([]string{appName, "Checking your IP…"})
	case !has:
		text, bg, fg = "!", styleErrorBG, styleErrorFG
		tip = buildTooltip([]string{appName, "No internet connection", "Retrying…"})
	default:
		code := strings.ToUpper(info.CountryCode)
		text, bg = code, countryColor(code)
		if code == "" || geoFailed || !info.known() {
			text, bg = "?", styleLoadingBG // no country: never a country-like colour
		}
		loc := info.shortLocation()
		if geoFailed || !info.known() {
			loc = "Location unknown – retrying"
		}
		var first []string
		var extra []string
		switch {
		case lastErr != "":
			stale = true
			bg, fg = styleStaleBG, styleStaleFG
			first = []string{appName + " – offline", "Last known: " + info.IP, loc}
		default:
			if leak, c := ipv6Leak(info, v6); leak {
				warn = true
				first = []string{ipv6Warning(c)}
			}
			if checking {
				first = append(first, "Network changed – rechecking…")
			}
			if info.Source == overrideSource {
				loc += " (your correction)"
			}
			first = append(first, info.IP, loc)
			if fallback {
				extra = append(extra, "(checked through IPTray's own connection)")
			}
		}
		tip = buildTooltip(first, append([]string{info.ISP}, extra...)...)
	}

	size := smallIconSize()
	key := fmt.Sprintf("%d|%s|%v|%v|%v|%v|%s", size, text, bg, fg, warn, stale, tip)
	if key == iconKey && curIcon != 0 {
		return
	}
	img := renderBadge(size, bg, fg, text)
	switch {
	case stale:
		drawOutline(img, styleStaleEdge)
		drawOfflineSlash(img) // offline: crossed out, unlike any country badge
	case needsLightEdge(bg):
		drawOutline(img, lightEdge) // e.g. black DE on a dark taskbar
	}
	if warn {
		drawWarningStripe(img)
	}
	newIcon := createHIcon(img)
	old := curIcon
	if newIcon == 0 {
		newIcon, old = curIcon, 0 // keep the previous icon rather than showing nothing
	} else {
		iconKey = key
	}
	curIcon = newIcon
	nid.HIcon = curIcon
	setUTF16(nid.SzTip[:], tip)
	nid.UFlags = NIF_MESSAGE | NIF_ICON | NIF_TIP
	if trayAdded {
		pShellNotifyIconW.Call(NIM_MODIFY, uintptr(unsafe.Pointer(&nid)))
	}
	destroyIcon(old)
}

var (
	menuOpen       bool
	pendingBalloon *balloon
)

// showBalloon shows a quiet toast. Toasts about changes use NIF_REALTIME so a
// burst of VPN switches can't queue up toasts with out-of-date IPs.
func showBalloon(title, text string) { queueBalloon(balloon{title, text, false}) }

// showWarning: a failure. Not "realtime", so Windows keeps it until it can
// be shown, and with the warning icon.
func showWarning(title, text string) { queueBalloon(balloon{title, text, true}) }

type balloon struct {
	title, text string
	warn        bool
}

func queueBalloon(b balloon) {
	if exiting {
		return
	}
	if menuOpen { // never over the open menu or a dialog; shown when it closes
		if p := pendingBalloon; p != nil { // keep both: the newer title, all lines
			b.text = p.text + "\n" + b.text
			b.warn = b.warn || p.warn
		}
		pendingBalloon = &b
		return
	}
	setUTF16(nid.SzInfoTitle[:], b.title)
	setUTF16(nid.SzInfo[:], b.text)
	nid.DwInfoFlags = NIIF_INFO | NIIF_NOSOUND | NIIF_RESPECT_QUIET_TIME
	nid.UFlags = NIF_MESSAGE | NIF_ICON | NIF_TIP | NIF_INFO | NIF_REALTIME
	if b.warn {
		nid.DwInfoFlags = NIIF_WARNING | NIIF_NOSOUND
		nid.UFlags = NIF_MESSAGE | NIF_ICON | NIF_TIP | NIF_INFO
	}
	pShellNotifyIconW.Call(NIM_MODIFY, uintptr(unsafe.Pointer(&nid)))
	nid.UFlags = NIF_MESSAGE | NIF_ICON | NIF_TIP
}

// modalBox is a MessageBox that blocks the tray menu while it is open.
func modalBox(owner uintptr, text, title string, flags uint32) int32 {
	modalBegin()
	defer modalEnd()
	r, _ := windows.MessageBox(windows.HWND(owner), utf16ptr(text), utf16ptr(title), flags)
	return r
}

// modalBegin / modalEnd surround the menu and every dialog: no second menu
// or dialog opens meanwhile, and toasts wait until it is closed.
func modalBegin() { menuOpen = true }

func modalEnd() {
	menuOpen = false
	if b := pendingBalloon; b != nil {
		pendingBalloon = nil
		queueBalloon(*b)
	}
}

// onRefresh runs on the UI thread after a check finished.
func onRefresh() {
	updateIconAndTip()

	st.mu.Lock()
	info, has, lastErr, geoFailed := st.info, st.hasInfo, st.lastErr, st.geoFailed
	st.mu.Unlock()
	if !has || lastErr != "" || geoFailed {
		return
	}
	if title := notif.decide(getCfg().Notify, info, silentStart); title != "" {
		text := fmt.Sprintf("%s\n%s", info.IP, info.Location())
		showBalloon(title, text)
		lastToast = toastShown{title, text, time.Now()}
	}
}

// lastToast is the last location toast (UI thread).
type toastShown struct {
	title, text string
	at          time.Time
}

var lastToast toastShown

// onFollowToast shows what "Follow my location" changed (UI thread). Right
// after a location toast both go into one, or the second would replace the first.
func onFollowToast() {
	settingsRefreshNote()
	lines, warns := takeFollowToasts()
	if getCfg().Notify == "off" {
		lines = nil
	}
	if len(warns) > 0 {
		// failures always show (even with notify=off): the user must know
		// their clock or formats did not change, or did not come back
		showWarning("Follow my location", strings.Join(append(lines, warns...), "\n"))
		return
	}
	if len(lines) == 0 {
		return
	}
	text := strings.Join(lines, "\n")
	if time.Since(lastToast.at) < 8*time.Second {
		showBalloon(lastToast.title, lastToast.text+"\n"+text)
		lastToast.at = time.Time{}
		return
	}
	showBalloon("Follow my location", text)
}

// postFollowToast asks the UI thread to show the waiting follow toast.
func postFollowToast() { pPostMessageW.Call(uintptr(hwnd), WM_FOLLOW, 0, 0) }

// onShowSelf: the user started IPTray again (e.g. from the Start menu). Open
// the menu right at the tray icon — a toast could be hidden by Focus Assist.
func onShowSelf() {
	if menuOpen {
		return
	}
	id := notifyIconIdentifier{hWnd: hwnd, uID: trayIconID}
	id.cbSize = uint32(unsafe.Sizeof(id))
	var rc windows.Rect
	if hr, _, _ := pShellNotifyIconGetRect.Call(uintptr(unsafe.Pointer(&id)), uintptr(unsafe.Pointer(&rc))); hr == 0 && rc.Right > rc.Left {
		iconRect = &rc
		defer func() { iconRect = nil }()
		showMenu(&POINT{X: (rc.Left + rc.Right) / 2, Y: (rc.Top + rc.Bottom) / 2})
		return
	}
	showMenu(nil)
}

// iconRect, while set, is kept free by the menu (works for a taskbar on any
// screen edge: Windows places the menu beside the icon, not over it).
var iconRect *windows.Rect

type tpmParams struct {
	cbSize    uint32
	rcExclude windows.Rect
}

type notifyIconIdentifier struct {
	cbSize   uint32
	hWnd     windows.Handle
	uID      uint32
	guidItem windows.GUID
}

// ---- menu ----

// showMenu opens the menu at *at, or at the mouse cursor when at is nil.
func showMenu(at *POINT) {
	reloadConfigIfChanged() // an edit of iptray.ini shows at once, whatever the interval
	st.mu.Lock()
	s := struct {
		info, v6                        Info
		has, fallback, geoFailed        bool
		lastErr, route, proxyDsc, pacNt string
		ipNote                          string
		updated                         time.Time
	}{st.info, st.v6, st.hasInfo, st.fallback, st.geoFailed, st.lastErr, st.route, st.proxyDsc, st.pacNote, st.ipNote, st.updated}
	st.mu.Unlock()

	menu, _, _ := pCreatePopupMenu.Call()
	details, _, _ := pCreatePopupMenu.Call()
	// item: a fixed label, may hold an "&" access key. add / note: text that
	// may come from the network ("AT&T"): every "&" is shown as it is.
	item := func(m uintptr, flags uintptr, id uintptr, label string) {
		pAppendMenuW.Call(m, flags, id, uintptr(unsafe.Pointer(utf16ptr(label))))
	}
	add := func(m uintptr, flags uintptr, id uintptr, text string) { item(m, flags, id, menuText(text)) }
	note := func(m uintptr, text string) { add(m, MF_STRING|MF_GRAYED, 0, truncate(text, 80)) }
	popup := func(m, sub uintptr, label string) {
		pAppendMenuW.Call(m, MF_POPUP, sub, uintptr(unsafe.Pointer(utf16ptr(label))))
	}
	badSettings := getCfg().BadProxy != ""

	// 1. status: what you need at a glance; warnings only when there is one.
	// Everything technical is under "Details".
	if badSettings {
		item(menu, MF_STRING, idSettings, "⚠ The proxy in Settings is not valid – fix it…")
		add(menu, MF_SEPARATOR, 0, "")
	}
	ago := humanAgo(time.Since(s.updated))
	if s.has {
		known := !s.geoFailed && s.info.known()
		ipLabel := "IP:  "
		if s.lastErr != "" {
			ipLabel = "Last IP:  "
		}
		add(menu, MF_STRING, idCopyIP, ipLabel+s.info.IP+"\tCopy")
		if known {
			add(menu, MF_STRING, idCopyAll, s.info.Location()+"\tCopy all")
		} else {
			note(menu, "Location unknown – retrying")
		}
		if s.info.ISP != "" {
			note(menu, s.info.ISP)
		}
		if s.lastErr != "" && !badSettings {
			add(menu, MF_STRING, idRefresh, "⚠ No connection – last checked "+ago)
		}
		if leak, c := ipv6Leak(s.info, s.v6); leak {
			add(menu, MF_STRING, idDiag, ipv6Warning(c))
		}
		if s.fallback {
			note(menu, "⚠ Checked through IPTray's own connection (see Details)")
		}
		if !s.geoFailed && zoneDiffers(s.info.TimeZone, time.Now(), localOffset()) {
			note(menu, timeThere(s.info.TimeZone, time.Now()))
		}

		if s.lastErr != "" {
			note(details, "Error: "+shortError(s.lastErr))
		} else {
			note(details, "Checked "+ago)
		}
		if s.v6.IP != "" {
			v6 := "IPv6: " + s.v6.IP
			if s.v6.known() {
				v6 += "  (" + s.v6.Country + ")"
			}
			note(details, v6)
		}
		if s.info.Source == overrideSource {
			note(details, "Country set by you (Wrong country?)")
		} else if s.info.Source != "" && s.info.Source != unknownSource {
			note(details, "Location data: "+strings.ReplaceAll(s.info.Source, "+", ", "))
		}
		if s.info.Votes != "" {
			note(details, "Sources disagree: "+s.info.Votes)
		}
		note(details, "Checked through: "+s.route)
		if s.ipNote != "" {
			note(details, s.ipNote)
		}
		if s.pacNt != "" {
			note(details, s.pacNt)
		}
	} else if s.lastErr != "" && !badSettings {
		add(menu, MF_STRING, idRefresh, "⚠ No internet connection – try again")
		item(menu, MF_STRING, idDiag, "Run diagnostics")
		note(details, "Error: "+shortError(s.lastErr))
	} else if !badSettings {
		note(menu, "Checking…")
	}
	if s.proxyDsc != "" {
		note(details, "Windows proxy: "+s.proxyDsc)
	}
	add(menu, MF_SEPARATOR, 0, "")

	// 2. actions on this connection
	// "Wrong country?": some ISPs use addresses that every database places in
	// another country (e.g. Iranian ISPs exiting through Azerbaijani networks).
	var fix fixTarget
	if s.has && s.lastErr == "" && !s.geoFailed && s.info.known() {
		fix = correctionTarget(s.info)
		sub, _, _ := pCreatePopupMenu.Call()
		// with a proxy set in Windows the VPN is most likely on: then the
		// one-click "It's really <home>" would hide the VPN, so it is not offered
		noProxy := s.proxyDsc == "" || s.proxyDsc == "none (direct)"
		if fix.active {
			note(sub, "Shown as "+s.info.Country+" (your correction for "+fix.label+")")
			add(sub, MF_STRING, idFixRemove, "Remove my correction")
		} else if fix.target != "" {
			note(sub, "Only with your VPN turned off!")
			note(sub, "This network: "+fix.label)
			if r := windowsRegion(); r != "" && noProxy && !strings.EqualFold(r, s.info.CountryCode) {
				fix.regionCode, fix.regionName = r, countryName(r)
				add(sub, MF_STRING, idFixRegion, "It's really "+fix.regionName+" (your Windows region)")
			}
			add(sub, MF_STRING, idFixOther, "Another country…")
		}
		if fix.target != "" {
			popup(menu, sub, "&Wrong country?")
		} else {
			pDestroyMenu.Call(sub)
		}
	}
	item(menu, MF_STRING, idRefresh, "&Check now")
	add(menu, MF_SEPARATOR, 0, "")

	// 3. "Follow my location": Windows settings that follow the IP
	c := getCfg()
	follow, _, _ := pCreatePopupMenu.Call()
	checked := func(on bool) uintptr {
		if on {
			return MF_STRING | MF_CHECKED
		}
		return MF_STRING
	}
	item(follow, checked(c.TimeZone), idFollowTZ, "&Time zone")
	item(follow, checked(c.DateFormat), idFollowFormats, "Date, time && number &formats")
	add(follow, MF_SEPARATOR, 0, "")
	tzi, lci := tzFollower.info(), localeFollower.info()
	warn := false
	if r := windowsRegion(); r != "" {
		note(follow, "Home: "+countryName(r)+" (your Windows region)")
	} else {
		note(follow, "Home: not set in Windows (Region settings)")
	}
	if tzi.current != "" {
		note(follow, "Time zone: "+tzDisplay(tzi.current))
		if tzi.original != "" && !sameZone(tzi.original, tzi.current) {
			note(follow, "      yours: "+tzDisplay(tzi.original))
		}
	}
	if lci.current != "" {
		note(follow, "Formats: "+localeDisplay(lci.current))
		if lci.original != "" && !sameLocale(lci.original, lci.current) {
			note(follow, "      yours: "+localeDisplay(lci.original))
		}
	}
	for _, e := range []string{tzi.err, lci.err} {
		if e != "" {
			note(follow, "⚠ "+e)
			warn = true
		}
	}
	if c.TimeZone && tzAutoOn() {
		note(follow, "⚠ Windows sets the time zone automatically and may change it back")
	}
	if anySaved() {
		add(follow, MF_SEPARATOR, 0, "")
		item(follow, MF_STRING, idFollowRestore, "Turn off and put my own back")
	}
	followTitle := "&Follow my location"
	if warn {
		followTitle += "  ⚠"
	}
	popup(menu, follow, followTitle)

	// 4. the rest
	add(details, MF_SEPARATOR, 0, "")
	item(details, MF_STRING, idOpenWeb, "Open ipinfo.io in browser")
	item(details, MF_STRING, idDiag, "Run diagnostics")
	add(details, MF_SEPARATOR, 0, "")
	note(details, appName+" "+appVersion)
	popup(menu, details, "&Details")
	item(menu, MF_STRING, idSettings, "&Settings…")
	add(menu, MF_SEPARATOR, 0, "")
	item(menu, MF_STRING, idExit, "E&xit")
	if s.has {
		pSetMenuDefaultItem.Call(menu, idCopyIP, 0) // bold IP line
	}

	var pt POINT
	if at != nil {
		pt = *at
	} else {
		pGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	}
	pSetForegroundWindow.Call(uintptr(hwnd)) // required so the menu closes on outside click
	modalBegin()
	var r uintptr
	if iconRect != nil {
		tp := tpmParams{rcExclude: *iconRect}
		tp.cbSize = uint32(unsafe.Sizeof(tp))
		r, _, _ = pTrackPopupMenuEx.Call(menu, TPM_LEFTALIGN|TPM_BOTTOMALIGN|TPM_VERTICAL|TPM_RIGHTBUTTON|TPM_RETURNCMD,
			uintptr(pt.X), uintptr(pt.Y), uintptr(hwnd), uintptr(unsafe.Pointer(&tp)))
	} else {
		r, _, _ = pTrackPopupMenu.Call(menu, TPM_LEFTALIGN|TPM_BOTTOMALIGN|TPM_RIGHTBUTTON|TPM_RETURNCMD,
			uintptr(pt.X), uintptr(pt.Y), 0, uintptr(hwnd), 0)
	}
	cmd := uintptr(uint32(r))
	pPostMessageW.Call(uintptr(hwnd), WM_NULL, 0, 0)
	pDestroyMenu.Call(menu)
	modalEnd()

	switch cmd {
	case idCopyIP:
		setClipboardText(s.info.IP)
	case idCopyAll:
		text := s.info.IP + " — " + s.info.Location()
		if s.info.ISP != "" {
			text += " — " + s.info.ISP
		}
		setClipboardText(text)
	case idFixRegion:
		// a correction must be made with the VPN OFF, or it would hide the VPN
		who := "All location databases place"
		if s.info.Votes != "" {
			who = "Most location databases place"
		}
		q := fmt.Sprintf("Only do this while your VPN is OFF.\n\n"+
			"%s this network in %s:\n%s\n\n"+
			"Show it as %s from now on?\n(You can undo this in the same menu.)",
			who, s.info.Country, fix.label, fix.regionName)
		if s.proxyDsc != "" && s.proxyDsc != "none (direct)" {
			q = "Warning: a proxy/VPN is set in Windows (" + s.proxyDsc + ").\n\n" + q
		}
		// menuOpen blocks a second menu/dialog while this one is up (MessageBox
		// runs its own message loop, so tray clicks still arrive)
		modalBegin()
		r, _ := windows.MessageBox(windows.HWND(hwnd), utf16ptr(q), utf16ptr(appName),
			0x04|0x20|0x100|0x10000|0x40000 /*YESNO|QUESTION|DEFBUTTON2|SETFOREGROUND|TOPMOST*/)
		modalEnd()
		if r != 6 {
			break
		}
		if err := editConfig(func(ini string) string {
			return withOverride(ini, fix.target, fix.regionCode, fix.regionName)
		}); err != nil {
			showBalloon("Can't save the correction", err.Error())
			break
		}
		notif.rebase(true) // the user didn't move: no "Location changed" toast
		requestRefresh()
	case idFixRemove:
		if err := editConfig(func(ini string) string { return withoutOverride(ini, fix.target) }); err != nil {
			showBalloon("Can't save", err.Error())
			break
		}
		notif.rebase(false)
		requestRefresh()
	case idFixOther:
		openSettingsFix(fix.target)
	case idFollowTZ, idFollowFormats:
		old := getCfg()
		key, on := "timezone", !old.TimeZone
		if cmd == idFollowFormats {
			key, on = "dateformat", !old.DateFormat
		}
		value := "off"
		if on {
			value = "on"
			what := "time zone"
			if cmd == idFollowFormats {
				what = "date, time and number formats"
			}
			q := "IPTray will change the Windows " + what + " to match the country of your IP, after it was seen on two checks.\n\n" +
				"Your own settings are saved first. They come back when your IP is in your home country (your Windows region) again, " +
				"when you turn this off, or when you exit IPTray.\n\nTurn it on?"
			if modalBox(uintptr(hwnd), q, appName+" – Follow my location", 0x04|0x20|0x10000 /*YESNO|QUESTION|SETFOREGROUND*/) != 6 {
				break
			}
		}
		if err := editConfig(func(ini string) string { return withSetting(ini, key, value) }); err != nil {
			showBalloon("Can't save the setting", err.Error())
			break
		}
		reloadConfigIfChanged() // the menu shows the new state right away
		settingsApplied(old, getCfg())
	case idFollowRestore:
		followRestoreBegin() // first, so no check drops the backup before the restore
		if err := editConfig(func(ini string) string {
			return withSetting(withSetting(ini, "timezone", "off"), "dateformat", "off")
		}); err != nil {
			followRestoreCancel() // still on: restoring now would be undone again
			showBalloon("Can't save the setting", err.Error())
			break
		}
		reloadConfigIfChanged()
		// not settingsApplied: its retry would clear a failure of this restore
		followRestoreNow(postFollowToast)
		wakeFetch()
	case idRefresh:
		requestRefresh()
	case idOpenWeb:
		openURL("https://ipinfo.io/")
	case idSettings:
		openSettings()
	case idDiag:
		if !diagRunning.CompareAndSwap(false, true) {
			break // already running
		}
		showBalloon("Diagnostics", "Running checks… the report opens when done.")
		go func() {
			defer diagRunning.Store(false)
			path := writeDiagReport()
			openFileMu.Lock()
			openFilePath = path
			openFileMu.Unlock()
			pPostMessageW.Call(uintptr(hwnd), WM_OPENFILE, 0, 0)
		}()
	case idExit:
		beginExit(true)
	}
}

// ---- window proc ----

func wndProc(h windows.Handle, msg uint32, wParam, lParam uintptr) uintptr {
	switch msg {
	case WM_TRAYICON:
		switch lParam {
		case WM_RBUTTONUP, WM_LBUTTONUP:
			if !menuOpen {
				showMenu(nil)
			}
		}
		return 0
	case WM_REFRESH:
		onRefresh()
		return 0
	case WM_SHOWSELF:
		if !exiting {
			onShowSelf()
		}
		return 0
	case WM_SHOWSETTINGS:
		if !exiting {
			openSettings()
		}
		return 0
	case WM_FOLLOW:
		onFollowToast()
		return 0
	case WM_OPENFILE:
		openFileMu.Lock()
		p := openFilePath
		openFileMu.Unlock()
		if p != "" {
			openURL(p)
		} else {
			showBalloon("Diagnostics", "Could not write the report file (no writable folder).")
		}
		return 0
	case WM_TIMER:
		if wParam == timerTrayRetry {
			pKillTimer.Call(uintptr(h), timerTrayRetry)
			tryAddTray()
		}
		return 0
	case WM_POWERBROADCAST:
		if wParam == PBT_APMRESUMEAUTOMATIC {
			requestCheck() // back from sleep: the network may be different
		}
		return 1
	case WM_SETTINGCHANGE, WM_DISPLAYCHANGE:
		applyMenuTheme() // light/dark switch
		updateIconAndTip()
		return 0
	case WM_CLOSE:
		// the installer or uninstaller closes IPTray: finish a change in
		// progress, keep the backup (the uninstaller restores it itself)
		beginExit(false)
		return 0
	case WM_EXITDONE:
		pDestroyWindow.Call(uintptr(h))
		return 0
	case WM_QUERYENDSESSION:
		return 1
	case WM_ENDSESSION:
		if wParam != 0 {
			// Windows is shutting down or signing out: wait for a change in
			// progress, keep the backup; IPTray continues from it next time
			followHalt(4 * time.Second) // never hold up the shutdown for long
		}
		return 0
	case WM_DESTROY:
		pPostQuitMessage.Call(0)
		return 0
	}
	if taskbarCreate != 0 && msg == taskbarCreate && !exiting {
		// Explorer (re)started: re-add our icon, re-rendered for the current DPI
		iconKey = ""
		updateIconAndTip()
		trayRetries = 0
		tryAddTray()
		return 0
	}
	r, _, _ := pDefWindowProcW.Call(uintptr(h), uintptr(msg), wParam, lParam)
	return r
}

// ---- startup (HKCU Run key) ----

const runKey = `Software\Microsoft\Windows\CurrentVersion\Run`

func startupEnabled() bool {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	_, _, err = k.GetStringValue(appName)
	return err == nil
}

func setStartup(enable bool) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	if !enable {
		return k.DeleteValue(appName)
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	return k.SetStringValue(appName, `"`+exe+`" --autostart`)
}

// fixTarget describes what a "Wrong country?" correction would apply to.
type fixTarget struct {
	target     string // "AS29049" or "203.0.113.0/24"; "" if nothing usable
	label      string // human-readable, for the menu
	active     bool   // a correction already applies to this network
	regionCode string
	regionName string
}

// correctionTarget prefers the network number (ASN): ISPs that share one
// public address among many users hand out different addresses from large
// blocks, but the network stays the same. Falls back to the /24 block.
func correctionTarget(info Info) fixTarget {
	c := getCfg()
	if o, ok := c.overrideFor(info); ok {
		t := fixTarget{active: true, label: o.Name}
		if o.ASN != "" {
			t.target, t.label = o.ASN, o.ASN+" → "+o.Name
		} else if o.Net != nil {
			t.target, t.label = o.Net.String(), o.Net.String()+" → "+o.Name
		}
		return t
	}
	if info.ASN != "" {
		label := info.ASN
		if info.ISP != "" {
			label += " " + info.ISP
		}
		return fixTarget{target: info.ASN, label: label}
	}
	if b := ipBlock(info.IP); strings.Contains(b, "/") && info.IP != "" {
		return fixTarget{target: b, label: b}
	}
	return fixTarget{}
}
