//go:build windows

package main

import (
	"image"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// ---- Win32 constants ----
const (
	WM_NULL           = 0x0000
	WM_DESTROY        = 0x0002
	WM_CLOSE          = 0x0010
	WM_SETTINGCHANGE  = 0x001A
	WM_DISPLAYCHANGE  = 0x007E
	WM_TIMER          = 0x0113
	WM_POWERBROADCAST = 0x0218

	PBT_APMRESUMEAUTOMATIC = 0x12
	WM_COMMAND             = 0x0111
	WM_LBUTTONUP           = 0x0202
	WM_LBUTTONDBLCLK       = 0x0203
	WM_RBUTTONUP           = 0x0205
	WM_APP                 = 0x8000

	WM_TRAYICON = WM_APP + 1 // callback message from the tray icon
	WM_REFRESH  = WM_APP + 2 // posted by the fetch goroutine when new data is ready
	WM_OPENFILE = WM_APP + 3 // posted by the diagnose goroutine when its report is ready
	WM_SHOWSELF = WM_APP + 4 // posted by a second instance: "the user launched me again"
	WM_FOLLOW   = WM_APP + 5 // "Follow my location" changed something: a toast is waiting

	WM_SHOWSETTINGS = WM_APP + 6 // posted by a second instance started with --settings
	WM_EXITDONE     = WM_APP + 7 // the exit restore is done: close the window

	WM_QUERYENDSESSION = 0x0011
	WM_ENDSESSION      = 0x0016

	NIM_ADD    = 0x0
	NIM_MODIFY = 0x1
	NIM_DELETE = 0x2

	NIF_MESSAGE  = 0x01
	NIF_ICON     = 0x02
	NIF_TIP      = 0x04
	NIF_INFO     = 0x10
	NIF_REALTIME = 0x40 // drop a toast that can't be shown right away (no stale queue)

	NIIF_NONE               = 0x0
	NIIF_INFO               = 0x1
	NIIF_WARNING            = 0x2
	NIIF_NOSOUND            = 0x10
	NIIF_RESPECT_QUIET_TIME = 0x80

	MF_STRING    = 0x0000
	MF_GRAYED    = 0x0001
	MF_CHECKED   = 0x0008
	MF_SEPARATOR = 0x0800
	MF_POPUP     = 0x0010

	TPM_LEFTALIGN   = 0x0000
	TPM_BOTTOMALIGN = 0x0020
	TPM_RIGHTBUTTON = 0x0002
	TPM_RETURNCMD   = 0x0100
	TPM_VERTICAL    = 0x0040

	SM_CXSMICON = 49

	CF_UNICODETEXT = 13
	GMEM_MOVEABLE  = 0x0002

	DIB_RGB_COLORS = 0
	BI_RGB         = 0
)

// ---- Win32 structs ----
type POINT struct{ X, Y int32 }

type MSG struct {
	HWnd    windows.Handle
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      POINT
	_       uint32
}

type WNDCLASSEXW struct {
	CbSize        uint32
	Style         uint32
	LpfnWndProc   uintptr
	CbClsExtra    int32
	CbWndExtra    int32
	HInstance     windows.Handle
	HIcon         windows.Handle
	HCursor       windows.Handle
	HbrBackground windows.Handle
	LpszMenuName  *uint16
	LpszClassName *uint16
	HIconSm       windows.Handle
}

// NOTIFYICONDATAW (Vista+ layout, 976 bytes on x64)
type NOTIFYICONDATAW struct {
	CbSize           uint32
	HWnd             windows.Handle
	UID              uint32
	UFlags           uint32
	UCallbackMessage uint32
	HIcon            windows.Handle
	SzTip            [128]uint16
	DwState          uint32
	DwStateMask      uint32
	SzInfo           [256]uint16
	UVersion         uint32
	SzInfoTitle      [64]uint16
	DwInfoFlags      uint32
	GuidItem         windows.GUID
	HBalloonIcon     windows.Handle
}

type BITMAPINFOHEADER struct {
	BiSize          uint32
	BiWidth         int32
	BiHeight        int32
	BiPlanes        uint16
	BiBitCount      uint16
	BiCompression   uint32
	BiSizeImage     uint32
	BiXPelsPerMeter int32
	BiYPelsPerMeter int32
	BiClrUsed       uint32
	BiClrImportant  uint32
}

type BITMAPINFO struct {
	Header BITMAPINFOHEADER
	Colors [1]uint32
}

type ICONINFO struct {
	FIcon    int32
	XHotspot uint32
	YHotspot uint32
	HbmMask  windows.Handle
	HbmColor windows.Handle
}

// ---- DLL procs ----
var (
	user32   = windows.NewLazySystemDLL("user32.dll")
	shell32  = windows.NewLazySystemDLL("shell32.dll")
	gdi32    = windows.NewLazySystemDLL("gdi32.dll")
	kernel32 = windows.NewLazySystemDLL("kernel32.dll")

	pRegisterClassExW       = user32.NewProc("RegisterClassExW")
	pCreateWindowExW        = user32.NewProc("CreateWindowExW")
	pDefWindowProcW         = user32.NewProc("DefWindowProcW")
	pGetMessageW            = user32.NewProc("GetMessageW")
	pTranslateMessage       = user32.NewProc("TranslateMessage")
	pDispatchMessageW       = user32.NewProc("DispatchMessageW")
	pPostQuitMessage        = user32.NewProc("PostQuitMessage")
	pPostMessageW           = user32.NewProc("PostMessageW")
	pDestroyWindow          = user32.NewProc("DestroyWindow")
	pCreatePopupMenu        = user32.NewProc("CreatePopupMenu")
	pAppendMenuW            = user32.NewProc("AppendMenuW")
	pTrackPopupMenu         = user32.NewProc("TrackPopupMenu")
	pTrackPopupMenuEx       = user32.NewProc("TrackPopupMenuEx")
	pDestroyMenu            = user32.NewProc("DestroyMenu")
	pSetForegroundWindow    = user32.NewProc("SetForegroundWindow")
	pGetCursorPos           = user32.NewProc("GetCursorPos")
	pGetSystemMetrics       = user32.NewProc("GetSystemMetrics")
	pDestroyIcon            = user32.NewProc("DestroyIcon")
	pCreateIconIndirect     = user32.NewProc("CreateIconIndirect")
	pGetDC                  = user32.NewProc("GetDC")
	pReleaseDC              = user32.NewProc("ReleaseDC")
	pOpenClipboard          = user32.NewProc("OpenClipboard")
	pCloseClipboard         = user32.NewProc("CloseClipboard")
	pEmptyClipboard         = user32.NewProc("EmptyClipboard")
	pSetClipboardData       = user32.NewProc("SetClipboardData")
	pRegisterWindowMessageW = user32.NewProc("RegisterWindowMessageW")
	pFindWindowW            = user32.NewProc("FindWindowW")
	pSetTimer               = user32.NewProc("SetTimer")
	pKillTimer              = user32.NewProc("KillTimer")
	pSetMenuDefaultItem     = user32.NewProc("SetMenuDefaultItem")
	pGetDpiForWindow        = user32.NewProc("GetDpiForWindow")
	pGetSystemMetricsForDpi = user32.NewProc("GetSystemMetricsForDpi")
	pAllowSetForegroundWin  = user32.NewProc("AllowSetForegroundWindow")
	pGetWindowThreadProcId  = user32.NewProc("GetWindowThreadProcessId")
	pShellNotifyIconGetRect = shell32.NewProc("Shell_NotifyIconGetRect")
	pShellNotifyIconW       = shell32.NewProc("Shell_NotifyIconW")
	pShellExecuteW          = shell32.NewProc("ShellExecuteW")
	pCreateDIBSection       = gdi32.NewProc("CreateDIBSection")
	pCreateBitmap           = gdi32.NewProc("CreateBitmap")
	pDeleteObject           = gdi32.NewProc("DeleteObject")
	pGlobalAlloc            = kernel32.NewProc("GlobalAlloc")
	pGlobalLock             = kernel32.NewProc("GlobalLock")
	pGlobalUnlock           = kernel32.NewProc("GlobalUnlock")
	pGlobalFree             = kernel32.NewProc("GlobalFree")
	pRtlMoveMemory          = kernel32.NewProc("RtlMoveMemory")
)

func utf16ptr(s string) *uint16 {
	p, _ := windows.UTF16PtrFromString(s)
	return p
}

// copy a Go string into a fixed UTF-16 buffer with truncation and NUL termination.
// The cut never splits a surrogate pair (emoji etc.) and ends with "…".
func setUTF16(dst []uint16, s string) {
	for i := range dst {
		dst[i] = 0
	}
	u := utf16Fit(s, len(dst)-1)
	copy(dst, u)
}

// ---- Icon creation from an in-memory image ----

// createHIcon converts an RGBA image (alpha-premultiplied, as image.RGBA is)
// to a Windows HICON with a proper 32-bit alpha channel.
func createHIcon(img *image.RGBA) windows.Handle {
	w := img.Bounds().Dx()
	h := img.Bounds().Dy()

	bi := BITMAPINFO{Header: BITMAPINFOHEADER{
		BiSize:        uint32(unsafe.Sizeof(BITMAPINFOHEADER{})),
		BiWidth:       int32(w),
		BiHeight:      -int32(h), // top-down
		BiPlanes:      1,
		BiBitCount:    32,
		BiCompression: BI_RGB,
	}}

	hdc, _, _ := pGetDC.Call(0)
	var bits unsafe.Pointer
	hbmColor, _, _ := pCreateDIBSection.Call(hdc, uintptr(unsafe.Pointer(&bi)), DIB_RGB_COLORS,
		uintptr(unsafe.Pointer(&bits)), 0, 0)
	pReleaseDC.Call(0, hdc)
	if hbmColor == 0 || bits == nil {
		return 0
	}

	dst := unsafe.Slice((*byte)(bits), w*h*4)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			si := y*img.Stride + x*4
			di := (y*w + x) * 4
			// image.RGBA is premultiplied; icon bitmaps use straight alpha,
			// otherwise anti-aliased edges get a dark fringe
			a := uint32(img.Pix[si+3])
			un := func(c uint8) byte {
				if a == 0 {
					return 0
				}
				v := uint32(c) * 255 / a
				if v > 255 {
					v = 255
				}
				return byte(v)
			}
			dst[di+0] = un(img.Pix[si+2]) // B
			dst[di+1] = un(img.Pix[si+1]) // G
			dst[di+2] = un(img.Pix[si+0]) // R
			dst[di+3] = byte(a)           // A
		}
	}

	// zero-filled AND mask (0 = opaque); alpha comes from the 32-bpp color bitmap
	mask := make([]byte, ((w+15)/16)*2*h)
	hbmMask, _, _ := pCreateBitmap.Call(uintptr(w), uintptr(h), 1, 1, uintptr(unsafe.Pointer(&mask[0])))
	ii := ICONINFO{FIcon: 1, HbmMask: windows.Handle(hbmMask), HbmColor: windows.Handle(hbmColor)}
	hIcon, _, _ := pCreateIconIndirect.Call(uintptr(unsafe.Pointer(&ii)))
	pDeleteObject.Call(hbmColor)
	pDeleteObject.Call(hbmMask)
	return windows.Handle(hIcon)
}

func destroyIcon(h windows.Handle) {
	if h != 0 {
		pDestroyIcon.Call(uintptr(h))
	}
}

// smallIconSize is the tray icon size in pixels for the taskbar's DPI.
// (In a per-monitor-DPI-aware process plain GetSystemMetrics reports the
// size for the DPI at start-up, which is wrong after a scaling change.)
func smallIconSize() int {
	var n uintptr
	if pGetDpiForWindow.Find() == nil && pGetSystemMetricsForDpi.Find() == nil {
		if tray, _, _ := pFindWindowW.Call(uintptr(unsafe.Pointer(utf16ptr("Shell_TrayWnd"))), 0); tray != 0 {
			if dpi, _, _ := pGetDpiForWindow.Call(tray); dpi != 0 {
				n, _, _ = pGetSystemMetricsForDpi.Call(SM_CXSMICON, dpi)
			}
		}
	}
	if n == 0 {
		n, _, _ = pGetSystemMetrics.Call(SM_CXSMICON)
	}
	if n < 16 {
		return 16
	}
	return int(n)
}

func syscallN(p uintptr, args ...uintptr) uintptr {
	r, _, _ := syscall.SyscallN(p, args...)
	return r
}

// ---- Clipboard ----
func setClipboardText(s string) bool {
	u := windows.StringToUTF16(s)
	size := uintptr(len(u) * 2)
	// another app may briefly hold the clipboard; retry a few times
	opened := false
	for i := 0; i < 10; i++ {
		if ok, _, _ := pOpenClipboard.Call(uintptr(hwnd)); ok != 0 {
			opened = true
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !opened {
		return false
	}
	defer pCloseClipboard.Call()
	pEmptyClipboard.Call()
	hMem, _, _ := pGlobalAlloc.Call(GMEM_MOVEABLE, size)
	if hMem == 0 {
		return false
	}
	ptr, _, _ := pGlobalLock.Call(hMem)
	if ptr == 0 {
		pGlobalFree.Call(hMem)
		return false
	}
	pRtlMoveMemory.Call(ptr, uintptr(unsafe.Pointer(&u[0])), size)
	pGlobalUnlock.Call(hMem)
	if r, _, _ := pSetClipboardData.Call(CF_UNICODETEXT, hMem); r == 0 {
		pGlobalFree.Call(hMem)
		return false
	}
	return true
}

func openURL(u string) {
	pShellExecuteW.Call(0, uintptr(unsafe.Pointer(utf16ptr("open"))),
		uintptr(unsafe.Pointer(utf16ptr(u))), 0, 0, 1 /*SW_SHOWNORMAL*/)
}

// windowsRegion is the 2-letter country of the Windows "Region" setting
// ("" if unknown or not a country, e.g. "001" = World).
var pGetUserDefaultGeoName = kernel32.NewProc("GetUserDefaultGeoName") // Windows 10 1709+

func windowsRegion() string {
	p := pGetUserDefaultGeoName
	if p.Find() != nil {
		return ""
	}
	buf := make([]uint16, 16)
	if n, _, _ := p.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf))); n == 0 {
		return ""
	}
	s := strings.ToUpper(windows.UTF16ToString(buf))
	if len(s) != 2 || s[0] < 'A' || s[0] > 'Z' || s[1] < 'A' || s[1] > 'Z' {
		return ""
	}
	return s
}
