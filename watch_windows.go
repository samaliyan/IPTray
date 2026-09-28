//go:build windows

package main

import (
	"sync/atomic"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// Change watchers: instead of waiting for the next poll, re-check within about
// a second when a VPN app flips the system proxy / PAC (registry change) or a
// TUN adapter comes up or goes down (address / route change).

var (
	iphlpapi           = windows.NewLazySystemDLL("iphlpapi.dll")
	pNotifyAddrChange  = iphlpapi.NewProc("NotifyAddrChange")
	pNotifyRouteChange = iphlpapi.NewProc("NotifyRouteChange")

	netEvents = make(chan struct{}, 1)
)

func signalNetChange() {
	select {
	case netEvents <- struct{}{}:
	default:
	}
}

func startWatchers() {
	go debounceNetChanges()
	proxySnap.Store(readProxySettings())
	go watchProxyKey(`Software\Microsoft\Windows\CurrentVersion\Internet Settings`)
	go watchProxyKey(`Software\Microsoft\Windows\CurrentVersion\Internet Settings\Connections`)
	go watchIphlp(pNotifyAddrChange)
	go watchIphlp(pNotifyRouteChange)
}

// debounceNetChanges waits until events have been quiet for 800 ms (a VPN
// switch produces a burst of them), then asks for one check — but never more
// than one event-driven check per 3 s, whatever keeps firing. Events that
// arrive while waiting simply extend the wait (one timer, no sleeping).
func debounceNetChanges() {
	const quiet = 800 * time.Millisecond
	limit := minGap{gap: 3 * time.Second}
	t := time.NewTimer(time.Hour)
	t.Stop()
	pending := false
	for {
		select {
		case <-netEvents:
			pending = true
			// fire after the burst is quiet, and not before the rate limit allows
			d := quiet
			if w := limit.wait(time.Now()); w > d {
				d = w
			}
			if !t.Stop() {
				select {
				case <-t.C:
				default:
				}
			}
			t.Reset(d)
		case <-t.C:
			if pending {
				pending = false
				limit.mark(time.Now())
				requestCheck()
			}
		}
	}
}

// proxySnap is the last seen proxy configuration; watchers only signal when
// it really changed (Windows and browsers rewrite other values under the
// same keys all the time).
var proxySnap atomic.Value // ProxySettings

func watchProxyKey(path string) {
	k, err := registry.OpenKey(registry.CURRENT_USER, path, registry.NOTIFY|registry.QUERY_VALUE)
	if err != nil {
		return
	}
	defer k.Close()
	for {
		// synchronous, this key only (not subkeys): blocks until one of its values changes
		if err := windows.RegNotifyChangeKeyValue(windows.Handle(k), false, windows.REG_NOTIFY_CHANGE_LAST_SET, 0, false); err != nil {
			time.Sleep(10 * time.Second)
			continue
		}
		now := readProxySettings()
		if prev, _ := proxySnap.Swap(now).(ProxySettings); prev != now {
			signalNetChange()
		}
	}
}

// watchIphlp calls NotifyAddrChange / NotifyRouteChange synchronously (both
// arguments NULL): each call blocks until the next change.
func watchIphlp(p *windows.LazyProc) {
	if p.Find() != nil {
		return
	}
	for {
		r, _, _ := p.Call(0, 0)
		if r != 0 { // NO_ERROR expected
			time.Sleep(10 * time.Second)
			continue
		}
		signalNetChange()
	}
}
