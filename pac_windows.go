//go:build windows

package main

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

// pacDecision asks the PAC script (via WinHTTP) what it does with a URL:
// "DIRECT" or "PROXY host:port". Many PAC files only send *blocked* sites
// through the VPN, so an unblocked IP-check site may go direct and show the
// real IP; the menu shows this so the user understands why.

var (
	winhttp                = windows.NewLazySystemDLL("winhttp.dll")
	pWinHttpOpen           = winhttp.NewProc("WinHttpOpen")
	pWinHttpCloseHandle    = winhttp.NewProc("WinHttpCloseHandle")
	pWinHttpGetProxyForUrl = winhttp.NewProc("WinHttpGetProxyForUrl")
	pWinHttpSetTimeouts    = winhttp.NewProc("WinHttpSetTimeouts")
)

type winhttpAutoproxyOptions struct {
	dwFlags                uint32
	dwAutoDetectFlags      uint32
	lpszAutoConfigUrl      *uint16
	lpvReserved            uintptr
	dwReserved             uint32
	fAutoLogonIfChallenged int32
}

type winhttpProxyInfo struct {
	dwAccessType    uint32
	lpszProxy       *uint16
	lpszProxyBypass *uint16
}

const (
	winhttpAccessTypeNoProxy    = 1
	winhttpAccessTypeNamedProxy = 3
	winhttpAutoproxyConfigURL   = 0x2
	winhttpAutoproxyNoCacheCli  = 0x00080000 // Windows 8+: always evaluate the current script
	winhttpAutoproxyNoCacheSvc  = 0x00100000
)

func pacDecision(pacURL, target string) string {
	if pacURL == "" || winhttp.Load() != nil {
		return ""
	}
	s, _, _ := pWinHttpOpen.Call(uintptr(unsafe.Pointer(utf16ptr(userAgent))), winhttpAccessTypeNoProxy, 0, 0, 0)
	if s == 0 {
		return ""
	}
	defer pWinHttpCloseHandle.Call(s)
	pWinHttpSetTimeouts.Call(s, 5000, 5000, 5000, 5000)

	pac := utf16ptr(pacURL)
	opts := winhttpAutoproxyOptions{
		dwFlags:                winhttpAutoproxyConfigURL | winhttpAutoproxyNoCacheCli | winhttpAutoproxyNoCacheSvc,
		lpszAutoConfigUrl:      pac,
		fAutoLogonIfChallenged: 0, // never send Windows credentials to a PAC server
	}
	var info winhttpProxyInfo
	t := utf16ptr(target)
	r, _, _ := pWinHttpGetProxyForUrl.Call(s, uintptr(unsafe.Pointer(t)),
		uintptr(unsafe.Pointer(&opts)), uintptr(unsafe.Pointer(&info)))
	if r == 0 {
		// Windows 7 doesn't know the no-cache flags: try once without them
		opts.dwFlags = winhttpAutoproxyConfigURL
		r, _, _ = pWinHttpGetProxyForUrl.Call(s, uintptr(unsafe.Pointer(t)),
			uintptr(unsafe.Pointer(&opts)), uintptr(unsafe.Pointer(&info)))
	}
	if r == 0 {
		return ""
	}
	defer func() {
		if info.lpszProxy != nil {
			pGlobalFree.Call(uintptr(unsafe.Pointer(info.lpszProxy)))
		}
		if info.lpszProxyBypass != nil {
			pGlobalFree.Call(uintptr(unsafe.Pointer(info.lpszProxyBypass)))
		}
	}()
	if info.dwAccessType == winhttpAccessTypeNamedProxy && info.lpszProxy != nil {
		return "PROXY " + windows.UTF16PtrToString(info.lpszProxy)
	}
	return "DIRECT"
}
