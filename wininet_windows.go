//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// winInetFetcher performs requests through WinINet, i.e. with exactly the
// proxy configuration the browser uses: manual proxy, PAC script
// (AutoConfigURL), "automatically detect settings" and bypass lists. This is
// what makes IPTray see the same IP as a "what is my IP" site in Edge/Chrome.
//
// Every request gets its own WinINet session, so a request can be aborted
// (by closing its session) without disturbing requests running in parallel.

var (
	wininet              = windows.NewLazySystemDLL("wininet.dll")
	pInternetOpenW       = wininet.NewProc("InternetOpenW")
	pInternetOpenUrlW    = wininet.NewProc("InternetOpenUrlW")
	pInternetReadFile    = wininet.NewProc("InternetReadFile")
	pInternetCloseHandle = wininet.NewProc("InternetCloseHandle")
	pInternetSetOptionW  = wininet.NewProc("InternetSetOptionW")
	pHttpQueryInfoW      = wininet.NewProc("HttpQueryInfoW")
)

const (
	internetOpenTypePreconfig = 0 // use the system (Internet Options) settings

	internetOptionConnectTimeout  = 2
	internetOptionSendTimeout     = 5
	internetOptionReceiveTimeout  = 6
	internetOptionRefresh         = 37
	internetOptionSettingsChanged = 39

	internetFlagReload        = 0x80000000
	internetFlagNoCacheWrite  = 0x04000000
	internetFlagPragmaNoCache = 0x00000100
	internetFlagNoCookies     = 0x00080000
	internetFlagNoUI          = 0x00000200

	httpQueryStatusCode = 19
	httpQueryFlagNumber = 0x20000000

	winInetTimeoutMs = 6000
)

// refreshWinInetSettings makes WinINet re-read the proxy settings from the
// registry (a VPN app may have changed them since the last check).
func refreshWinInetSettings() {
	pInternetSetOptionW.Call(0, internetOptionSettingsChanged, 0, 0)
	pInternetSetOptionW.Call(0, internetOptionRefresh, 0, 0)
}

type winInetFetcher struct{}

func winInetAvailable() error { return wininet.Load() }

func (winInetFetcher) Close() {}

// wiSession owns one session handle and (while it runs) one request handle.
// Both are closed exactly once, request first, whichever side (worker or
// cancel) gets there first — so no handle is ever closed twice.
type wiSession struct {
	h      uintptr
	mu     sync.Mutex
	req    uintptr
	closed bool
}

// setReq records the request handle; returns false if the session was
// already closed (then the caller must close req itself right away).
func (s *wiSession) setReq(req uintptr) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	s.req = req
	return true
}

func (s *wiSession) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

func (s *wiSession) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.closed = true
	if s.req != 0 {
		pInternetCloseHandle.Call(s.req)
		s.req = 0
	}
	pInternetCloseHandle.Call(s.h)
}

func openWiSession() (*wiSession, error) {
	if err := wininet.Load(); err != nil {
		return nil, err
	}
	h, _, e := pInternetOpenW.Call(uintptr(unsafe.Pointer(utf16ptr(userAgent))),
		internetOpenTypePreconfig, 0, 0, 0)
	if h == 0 {
		return nil, fmt.Errorf("InternetOpen: %v", e)
	}
	for _, opt := range []uintptr{internetOptionConnectTimeout, internetOptionSendTimeout, internetOptionReceiveTimeout} {
		v := uint32(winInetTimeoutMs)
		pInternetSetOptionW.Call(h, opt, uintptr(unsafe.Pointer(&v)), 4)
	}
	return &wiSession{h: h}, nil
}

type wiResult struct {
	body []byte
	err  error
}

func (winInetFetcher) Get(ctx context.Context, u string) ([]byte, error) {
	s, err := openWiSession()
	if err != nil {
		return nil, err
	}
	done := make(chan wiResult, 1)
	go func() {
		b, err := wiGet(s, u)
		s.close()
		done <- wiResult{b, err}
	}()
	select {
	case r := <-done:
		return r.body, r.err
	case <-ctx.Done():
		// WinINet can't take a context; closing the session aborts the request.
		// The goroutine finishes on its own (buffered channel).
		s.close()
		return nil, ctx.Err()
	}
}

func wiGet(s *wiSession, u string) ([]byte, error) {
	flags := uintptr(internetFlagReload | internetFlagNoCacheWrite | internetFlagPragmaNoCache |
		internetFlagNoCookies | internetFlagNoUI)
	// Connection: close -> never reuse a pooled socket that may predate a VPN switch
	hdr := utf16ptr("Connection: close\r\n")
	req, _, e := pInternetOpenUrlW.Call(s.h, uintptr(unsafe.Pointer(utf16ptr(u))),
		uintptr(unsafe.Pointer(hdr)), uintptr(^uint32(0)), flags, 0)
	if req == 0 {
		return nil, winInetError(e)
	}
	if !s.setReq(req) {
		pInternetCloseHandle.Call(req) // cancelled meanwhile; session already closed
		return nil, errors.New("aborted")
	}
	// req is closed by s.close()

	var status, size uint32 = 0, 4
	r, _, qe := pHttpQueryInfoW.Call(req, httpQueryStatusCode|httpQueryFlagNumber,
		uintptr(unsafe.Pointer(&status)), uintptr(unsafe.Pointer(&size)), 0)
	if r == 0 {
		// no status code means we can't trust the body either
		return nil, fmt.Errorf("no HTTP status: %v", winInetError(qe))
	}
	if status != 200 {
		return nil, fmt.Errorf("http %d", status)
	}

	var out []byte
	buf := make([]byte, 8192)
	for len(out) < 64*1024 {
		if s.isClosed() { // cancelled: never touch the (closed) handle again
			return nil, errors.New("aborted")
		}
		var n uint32
		r, _, e := pInternetReadFile.Call(req, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)),
			uintptr(unsafe.Pointer(&n)))
		if r == 0 {
			return nil, winInetError(e)
		}
		if n == 0 {
			break
		}
		out = append(out, buf[:n]...)
	}
	return out, nil
}

// winInetError turns the common WinINet error codes into readable text.
func winInetError(e error) error {
	var errno syscall.Errno
	if errors.As(e, &errno) {
		switch errno {
		case 12002:
			return errors.New("timeout")
		case 12007:
			return errors.New("name not resolved")
		case 12017:
			return errors.New("aborted")
		case 12029:
			return errors.New("cannot connect")
		case 12030:
			return errors.New("connection dropped")
		case 12031:
			return errors.New("connection reset")
		case 12157, 12175:
			return errors.New("TLS/secure channel error")
		case 12166:
			return errors.New("proxy script (PAC) error")
		case 12037, 12038, 12044, 12045, 12057, 12169:
			return errors.New("certificate problem (filtered or intercepted connection?)")
		case 12152:
			return errors.New("invalid server response")
		case 12180:
			return errors.New("proxy auto-detection failed")
		}
		return fmt.Errorf("wininet error %d", uint32(errno))
	}
	return e
}
