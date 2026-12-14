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

	idCopyIP  = 101
	idCopyAll = 102
	idRefresh = 103
	idStartup = 104
	idOpenWeb = 105
	idOpenIni = 106
	idDiag    = 107

	idFixRegion = 301 // "Wrong country?" -> it's really <Windows region>
	idFixOther  = 302 // -> another country (opens iptray.ini with a ready line)
	idFixRemove = 303 // -> remove my correction

	idTZToggle  = 401 // "Time zone follows IP"
	idTZRestore = 402 // put the saved time zone back (and turn the option off)
	idExit      = 199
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
				pPostMessageW.Call(h, WM_SHOWSELF, 0, 0)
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

	var msg MSG
	for {
		r, _, _ := pGetMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if int32(r) <= 0 {
			break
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
		if timeZoneStep(getCfg(), info, fresh) {
			pPostMessageW.Call(uintptr(hwnd), WM_TZ, 0, 0)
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
		v6Gen.Add(1)
		st.mu.Lock()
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
		err = fmt.Errorf("invalid proxy=%s in iptray.ini", c.BadProxy)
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
		if gen != v6Gen.Load() {
			return // the network changed meanwhile: this result is stale
		}
		st.mu.Lock()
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
	pShellNotifyIconW.Call(NIM_DELETE, uintptr(unsafe.Pointer(&nid)))
	destroyIcon(curIcon)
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
	case !has && lastErr == "":
		text, bg = "--", styleLoadingBG
		tip = buildTooltip([]string{appName, "Checking your IP…"})
	case !has:
		text, bg, fg = "!", styleErrorBG, styleErrorFG
		tip = buildTooltip([]string{appName, "No connection"}, shortError(lastErr))
	default:
		code := strings.ToUpper(info.CountryCode)
		if code == "" {
			code = "??"
		}
		text, bg = code, countryColor(code)
		loc := info.shortLocation()
		if geoFailed {
			loc = "Location unknown (retrying)"
		}
		var first []string
		var extra []string
		switch {
		case lastErr != "":
			stale = true
			bg, fg = styleStaleBG, styleStaleFG
			first = []string{"OFFLINE – last known:", info.IP, loc}
		default:
			if leak, c := ipv6Leak(info, v6); leak {
				warn = true
				first = []string{"⚠ IPv6 shows another country: " + c}
			}
			if checking {
				first = append(first, "Network changed – rechecking…")
			}
			if info.Source == overrideSource {
				loc += " (your correction)"
			}
			first = append(first, info.IP, loc)
			if fallback {
				extra = append(extra, "(checked via fallback route)")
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
	pendingBalloon *[2]string
)

// showBalloon shows a quiet toast. Toasts about changes use NIF_REALTIME so a
// burst of VPN switches can't queue up toasts with out-of-date IPs.
func showBalloon(title, text string) {
	if menuOpen {
		pendingBalloon = &[2]string{title, text} // never over the open menu
		return
	}
	setUTF16(nid.SzInfoTitle[:], title)
	setUTF16(nid.SzInfo[:], text)
	nid.DwInfoFlags = NIIF_INFO | NIIF_NOSOUND | NIIF_RESPECT_QUIET_TIME
	nid.UFlags = NIF_MESSAGE | NIF_ICON | NIF_TIP | NIF_INFO | NIF_REALTIME
	pShellNotifyIconW.Call(NIM_MODIFY, uintptr(unsafe.Pointer(&nid)))
	nid.UFlags = NIF_MESSAGE | NIF_ICON | NIF_TIP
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

// onTimeZone shows the toast of a time zone change (UI thread). Right after a
// location toast both go into one, or the second would replace the first.
func onTimeZone() {
	t := takeTZToast()
	if t == nil || getCfg().Notify == "off" {
		return
	}
	if time.Since(lastToast.at) < 8*time.Second {
		showBalloon(lastToast.title, lastToast.text+"\n"+t[0]+": "+t[1])
		lastToast.at = time.Time{}
		return
	}
	showBalloon(t[0], t[1])
}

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
	add := func(flags uintptr, id uintptr, text string) {
		pAppendMenuW.Call(menu, flags, id, uintptr(unsafe.Pointer(utf16ptr(text))))
	}
	note := func(text string) { add(MF_STRING|MF_GRAYED, 0, truncate(text, 80)) }

	note(appName + " " + appVersion)
	add(MF_SEPARATOR, 0, "")
	if s.has {
		add(MF_STRING, idCopyIP, "IP:  "+s.info.IP+"\tCopy")
		loc := s.info.Location()
		if s.geoFailed {
			loc = "Location lookup failed (retrying)"
		}
		add(MF_STRING, idCopyAll, loc+"\tCopy all")
		if s.info.ISP != "" {
			note(s.info.ISP)
		}
		if t := timeThere(s.info.TimeZone, time.Now()); t != "" && !s.geoFailed {
			note(t)
		}
		if s.v6.IP != "" {
			v6 := "IPv6: " + s.v6.IP
			if s.v6.known() {
				v6 += "  (" + s.v6.Country + ")"
			}
			if leak, _ := ipv6Leak(s.info, s.v6); leak {
				v6 = "⚠ " + v6 + " – different country than IPv4 (IPv6 may bypass the VPN)"
			}
			note(v6)
		}
		ago := time.Since(s.updated).Round(time.Second)
		if s.lastErr != "" {
			note(fmt.Sprintf("OFFLINE – last successful check %s ago", ago))
			note("Error: " + shortError(s.lastErr))
		} else {
			note(fmt.Sprintf("Checked %s ago", ago))
		}
		if s.info.Source == overrideSource {
			note("Country set by you (Wrong country? menu / iptray.ini)")
		} else if s.info.Source != "" && s.info.Source != unknownSource {
			note("Location data: " + strings.ReplaceAll(s.info.Source, "+", ", "))
		}
		if s.info.Votes != "" {
			note("Sources disagree: " + s.info.Votes)
		}
		via := "Via: " + s.route
		if s.fallback {
			via = "Via FALLBACK: " + s.route
		}
		note(via)
		if s.ipNote != "" {
			note(s.ipNote)
		}
		if s.pacNt != "" {
			note(s.pacNt)
		}
	} else if s.lastErr != "" {
		note("No connection")
		note("Error: " + shortError(s.lastErr))
	} else {
		note("Checking…")
	}
	if s.proxyDsc != "" {
		note("Windows proxy: " + s.proxyDsc)
	}
	add(MF_SEPARATOR, 0, "")
	// "Wrong country?": some ISPs use addresses that every database places in
	// another country (e.g. Iranian ISPs exiting through Azerbaijani networks).
	var fix fixTarget
	if s.has && s.lastErr == "" && !s.geoFailed && s.info.known() {
		fix = correctionTarget(s.info)
		sub, _, _ := pCreatePopupMenu.Call()
		subAdd := func(flags uintptr, id uintptr, text string) {
			pAppendMenuW.Call(sub, flags, id, uintptr(unsafe.Pointer(utf16ptr(text))))
		}
		if fix.active {
			subAdd(MF_STRING|MF_GRAYED, 0, truncate("Corrected for "+fix.label, 80))
			subAdd(MF_STRING, idFixRemove, "Remove my correction")
		} else if fix.target != "" {
			subAdd(MF_STRING|MF_GRAYED, 0, truncate("This network: "+fix.label, 80))
			if r := windowsRegion(); r != "" && !strings.EqualFold(r, s.info.CountryCode) {
				fix.regionCode, fix.regionName = r, countryName(r)
				subAdd(MF_STRING, idFixRegion, "It's really "+fix.regionName+" (your Windows region)")
			}
			subAdd(MF_STRING, idFixOther, "Another country… (edit settings)")
		}
		if fix.target != "" {
			pAppendMenuW.Call(menu, MF_POPUP, sub, uintptr(unsafe.Pointer(utf16ptr("Wrong country?"))))
		} else {
			pDestroyMenu.Call(sub)
		}
	}
	add(MF_STRING, idRefresh, "Refresh now")
	add(MF_STRING, idOpenWeb, "Open ipinfo.io in browser")
	add(MF_SEPARATOR, 0, "")
	// "Time zone follows IP": the clock shows the time of the VPN's country
	tzOn := getCfg().TimeZone
	tz := tzMenuState()
	tzFlags := uintptr(MF_STRING)
	if tzOn {
		tzFlags |= MF_CHECKED
	}
	add(tzFlags, idTZToggle, "Time zone follows IP")
	if tzOn {
		if tz.current != "" {
			note("Windows time zone: " + tzDisplay(tz.current))
		}
		if tz.auto {
			note("⚠ Windows \"Set time zone automatically\" is on and may change it back")
		}
	}
	if tz.err != "" {
		note("⚠ " + tz.err)
	}
	if tz.original != "" && !sameZone(tz.original, tz.current) {
		add(MF_STRING, idTZRestore, truncate("Restore my time zone: "+tzDisplay(tz.original), 80))
	}
	add(MF_SEPARATOR, 0, "")
	add(MF_STRING, idOpenIni, "Settings (iptray.ini)…")
	add(MF_STRING, idDiag, "Diagnose…")
	flags := uintptr(MF_STRING)
	if startupEnabled() {
		flags |= MF_CHECKED
	}
	add(flags, idStartup, "Run at Windows startup")
	add(MF_SEPARATOR, 0, "")
	add(MF_STRING, idExit, "Exit")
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
	menuOpen = true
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
	menuOpen = false
	pPostMessageW.Call(uintptr(hwnd), WM_NULL, 0, 0)
	pDestroyMenu.Call(menu)
	if pendingBalloon != nil {
		b := pendingBalloon
		pendingBalloon = nil
		showBalloon(b[0], b[1])
	}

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
		menuOpen = true
		r, _ := windows.MessageBox(windows.HWND(hwnd), utf16ptr(q), utf16ptr(appName),
			0x04|0x20|0x100|0x10000|0x40000 /*YESNO|QUESTION|DEFBUTTON2|SETFOREGROUND|TOPMOST*/)
		menuOpen = false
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
		// add a ready-made line to fill in, then open the file
		line := "; Wrong country? Remove the ';' below and put the right 2-letter code and name:\r\n" +
			";override=" + fix.target + "=XX,Country name\r\n"
		if err := editConfig(func(ini string) string {
			if strings.Contains(ini, ";override="+fix.target+"=XX") {
				return ini
			}
			if ini != "" && !strings.HasSuffix(ini, "\n") {
				ini += "\r\n"
			}
			return ini + line
		}); err != nil {
			showBalloon("Can't open the settings", err.Error())
		} else {
			openURL(configPath())
		}
	case idTZToggle:
		on := !getCfg().TimeZone
		value := "off"
		if on {
			value = "on"
		}
		if err := editConfig(func(ini string) string { return withSetting(ini, "timezone", value) }); err != nil {
			showBalloon("Can't save the setting", err.Error())
			break
		}
		reloadConfigIfChanged() // the menu shows the new state right away
		tzOptionChanged(on)
		wakeFetch() // the settings change makes it act on the location now
	case idTZRestore:
		if err := editConfig(func(ini string) string { return withSetting(ini, "timezone", "off") }); err != nil {
			showBalloon("Can't save the setting", err.Error())
			break
		}
		reloadConfigIfChanged()
		tzOptionChanged(false)
		if z, err := tzRestoreNow(); err != nil {
			showBalloon("Can't restore your time zone", err.Error())
		} else if z != "" {
			showBalloon("Time zone restored", tzDisplay(z)+"\n(Time zone follows IP is off)")
		}
		wakeFetch()
	case idRefresh:
		requestRefresh()
	case idOpenWeb:
		openURL("https://ipinfo.io/")
	case idOpenIni:
		reloadConfigIfChanged() // creates the file if it's missing
		if _, err := os.Stat(configPath()); err != nil {
			windows.MessageBox(windows.HWND(hwnd), utf16ptr("Can't create the settings file:\n"+configPath()+
				"\n\nThe folder is probably read-only. Install IPTray with IPTray-Setup.exe or move it to a writable folder."),
				utf16ptr(appName), 0x30)
			break
		}
		openURL(configPath())
	case idDiag:
		if !diagRunning.CompareAndSwap(false, true) {
			break // already running
		}
		showBalloon("Diagnose", "Running checks… the report opens when done.")
		go func() {
			defer diagRunning.Store(false)
			path := writeDiagReport()
			openFileMu.Lock()
			openFilePath = path
			openFileMu.Unlock()
			pPostMessageW.Call(uintptr(hwnd), WM_OPENFILE, 0, 0)
		}()
	case idStartup:
		if err := setStartup(!startupEnabled()); err != nil {
			showBalloon("Can't change startup setting", err.Error())
		}
	case idExit:
		tzStop() // the clock goes back to your own time zone
		pDestroyWindow.Call(uintptr(hwnd))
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
		onShowSelf()
		return 0
	case WM_TZ:
		onTimeZone()
		return 0
	case WM_OPENFILE:
		openFileMu.Lock()
		p := openFilePath
		openFileMu.Unlock()
		if p != "" {
			openURL(p)
		} else {
			showBalloon("Diagnose", "Could not write the report file (no writable folder).")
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
		pDestroyWindow.Call(uintptr(h))
		return 0
	case WM_DESTROY:
		pPostQuitMessage.Call(0)
		return 0
	}
	if taskbarCreate != 0 && msg == taskbarCreate {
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
