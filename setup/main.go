//go:build windows

// IPTray-Setup: a tiny per-user installer (no admin rights needed).
//
// It copies the embedded IPTray.exe to %LOCALAPPDATA%\Programs\IPTray,
// registers it to start with Windows, adds a Start-menu shortcut and an entry
// in "Apps & features" (uninstall runs "IPTray.exe --uninstall"), then starts it.
package main

import (
	_ "embed"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

//go:embed IPTray.exe
var payload []byte

const (
	appName      = "IPTray"
	windowClass  = "IPTrayWindow"
	runKey       = `Software\Microsoft\Windows\CurrentVersion\Run`
	uninstallKey = `Software\Microsoft\Windows\CurrentVersion\Uninstall\IPTray`

	mbYesNo      = 0x04
	mbIconError  = 0x10
	mbIconQuest  = 0x20
	mbIconInfo   = 0x40
	mbRight      = 0x00080000
	mbRTLReading = 0x00100000
	idYes        = 6
	wmClose      = 0x0010

	createNoWindow = 0x08000000
)

var (
	user32       = windows.NewLazySystemDLL("user32.dll")
	pFindWindowW = user32.NewProc("FindWindowW")
	pPostMessage = user32.NewProc("PostMessageW")

	pGetShellWindow           = user32.NewProc("GetShellWindow")
	pGetWindowThreadProcessId = user32.NewProc("GetWindowThreadProcessId")

	ole32             = windows.NewLazySystemDLL("ole32.dll")
	pCoCreateInstance = ole32.NewProc("CoCreateInstance")
)

func init() { runtime.LockOSThread() }

func u16(s string) *uint16 {
	p, _ := windows.UTF16PtrFromString(s)
	return p
}

// persianUI: dialogs are shown in Persian (right-to-left) when Windows' display
// language is Persian, otherwise in English.
var persianUI = func() bool {
	lang, _, _ := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetUserDefaultUILanguage").Call()
	return lang&0x3ff == 0x29 // LANG_PERSIAN
}()

// tr picks the Persian or English text.
func tr(fa, en string) string {
	if persianUI {
		return fa
	}
	return en
}

func msg(text string, flags uint32) int32 {
	if persianUI {
		flags |= mbRight | mbRTLReading
	}
	r, _ := windows.MessageBox(0, u16(text), u16(appName+" Setup"), flags)
	return r
}

func fail(what string, err error) {
	msg(fmt.Sprintf(tr("نصب انجام نشد.", "Installation failed.")+"\n\n%s:\n%v", what, err), mbIconError)
	os.Exit(1)
}

func main() {
	if msg(tr("برنامه نصب شود؟\n"+
		"IPTray "+appVersion+"\n\n"+
		"بعد از نصب، با هر بار روشن شدن ویندوز خودش اجرا می‌شود و آیکونش کنار ساعت می‌آید.",
		"Install IPTray "+appVersion+"?\n\n"+
			"It starts with Windows and shows your public IP and country next to the clock."), mbYesNo|mbIconQuest) != idYes {
		return
	}

	// Elevated with another account's password ("Run as administrator" as a
	// different user) would install into THAT user's profile. Refuse.
	if windows.GetCurrentProcessToken().IsElevated() && !sameUserAsShell() {
		msg(tr("نصب‌کننده را بدون «Run as administrator» اجرا کن.\n\n"+
			"این برنامه برای کاربر فعلی نصب می‌شود و به دسترسی ادمین نیاز ندارد.",
			"Please run the installer without \"Run as administrator\".\n\n"+
				"IPTray is installed for the current user and needs no admin rights."), mbIconError)
		return
	}

	base := os.Getenv("LOCALAPPDATA")
	if base == "" {
		fail("LOCALAPPDATA not set", fmt.Errorf("unknown user folder"))
	}
	dir := filepath.Join(base, "Programs", appName)
	exe := filepath.Join(dir, appName+".exe")
	if err := os.MkdirAll(dir, 0755); err != nil {
		fail("create folder", err)
	}

	// an older copy (installed or portable) may be running: close it first
	closeRunningInstance()

	if err := writeExe(exe); err != nil {
		fail("copy IPTray.exe", err)
	}

	// Start with Windows. On an upgrade, keep the user's choice: if they
	// turned "Run at Windows startup" off, it stays off.
	upgrade := false
	if k, err := registry.OpenKey(registry.CURRENT_USER, uninstallKey, registry.QUERY_VALUE); err == nil {
		upgrade = true
		k.Close()
	}
	if k, _, err := registry.CreateKey(registry.CURRENT_USER, runKey, registry.QUERY_VALUE|registry.SET_VALUE); err == nil {
		_, _, existErr := k.GetStringValue(appName)
		if !upgrade || existErr == nil {
			k.SetStringValue(appName, `"`+exe+`" --autostart`)
		}
		k.Close()
	} else {
		fail("startup registry entry", err)
	}

	// "Apps & features" entry
	if k, _, err := registry.CreateKey(registry.CURRENT_USER, uninstallKey, registry.SET_VALUE); err == nil {
		k.SetStringValue("DisplayName", appName)
		k.SetStringValue("DisplayVersion", appVersion)
		k.SetStringValue("Publisher", appName)
		k.SetStringValue("DisplayIcon", exe+",0")
		k.SetStringValue("InstallLocation", dir)
		k.SetStringValue("UninstallString", `"`+exe+`" --uninstall`)
		k.SetDWordValue("NoModify", 1)
		k.SetDWordValue("NoRepair", 1)
		k.SetDWordValue("EstimatedSize", uint32(len(payload)/1024))
		k.Close()
	}

	// Start-menu shortcut (not critical if it fails)
	if appData := os.Getenv("APPDATA"); appData != "" {
		lnk := filepath.Join(appData, `Microsoft\Windows\Start Menu\Programs`, appName+".lnk")
		createShortcut(lnk, exe, dir, "Shows your public IP and location next to the clock")
	}

	// start it now; if an old copy was still exiting, the new one may quit
	// at once (single instance), so check that its window appears and retry
	started := false
	for attempt := 0; attempt < 3 && !started; attempt++ {
		// If setup runs elevated ("Run as administrator"), start IPTray through
		// Explorer so it runs as the normal user, not as admin.
		var cmd *exec.Cmd
		if windows.GetCurrentProcessToken().IsElevated() {
			cmd = exec.Command(filepath.Join(os.Getenv("WINDIR"), "explorer.exe"), exe)
		} else {
			cmd = exec.Command(exe)
		}
		cmd.Dir = dir
		if err := cmd.Start(); err != nil {
			fail("start IPTray", err)
		}
		cmd.Process.Release()
		for i := 0; i < 30; i++ {
			time.Sleep(100 * time.Millisecond)
			if h, _, _ := pFindWindowW.Call(uintptr(unsafe.Pointer(u16(windowClass))), 0); h != 0 {
				started = true
				break
			}
		}
		if !started {
			time.Sleep(1500 * time.Millisecond)
		}
	}

	if !started {
		msg(tr("نصب انجام شد، ولی برنامه اجرا نشد.\n"+
			"IPTray "+appVersion+"\n\n"+
			"آن را از منوی Start باز کن. اگر باز هم اجرا نشد، یک بار کامپیوتر را ری‌استارت کن.",
			"IPTray "+appVersion+" was installed but did not start.\n\n"+
				"Open it from the Start menu. If it still doesn't start, restart the computer once."), mbIconError)
		return
	}
	msg(tr("نصب انجام شد و برنامه اجرا شد.\n"+
		"IPTray "+appVersion+"\n\n"+
		"آیکون برنامه کنار ساعت است و کد کشور را نشان می‌دهد.\n"+
		"اگر آن را نمی‌بینی، روی فلش کوچک کنار ساعت کلیک کن.\n\n"+
		"برای اینکه آیکون همیشه دیده شود:\n"+
		"۱. روی تسک‌بار کلیک راست کن\n"+
		"۲. گزینه‌ی زیر را بزن:\n"+
		"Taskbar settings\n"+
		"۳. بخش زیر را باز کن:\n"+
		"Other system tray icons\n"+
		"۴. کلید جلوی این نام را روشن کن:\n"+
		"IPTray",
		"IPTray "+appVersion+" is installed and running.\n\n"+
			"Its icon next to the clock shows your country code.\n"+
			"If you don't see it, click the small arrow next to the clock.\n\n"+
			"To always show the icon:\n"+
			"1. Right-click the taskbar\n"+
			"2. Choose Taskbar settings\n"+
			"3. Open Other system tray icons\n"+
			"4. Turn IPTray on"), mbIconInfo)
}

// closeRunningInstance asks a running IPTray to exit and waits for it.
// NOTE: ../uninstall_windows.go has its own copy on purpose (separate binary);
// that one must exclude its own PID from taskkill. Keep both in mind.
func closeRunningInstance() {
	cls := uintptr(unsafe.Pointer(u16(windowClass)))
	// up to 15 s: IPTray first finishes a time zone / format change in progress
	for i := 0; i < 150; i++ {
		h, _, _ := pFindWindowW.Call(cls, 0)
		if h == 0 {
			time.Sleep(300 * time.Millisecond) // let the process finish exiting
			return
		}
		if i == 0 {
			pPostMessage.Call(h, wmClose, 0, 0)
		}
		time.Sleep(100 * time.Millisecond)
	}
	// still there: force it
	k := exec.Command("taskkill.exe", "/F", "/IM", appName+".exe")
	k.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
	k.Run()
	time.Sleep(500 * time.Millisecond)
}

// writeExe writes the payload next to the target and swaps it in, retrying
// for a few seconds in case the old file is still locked.
func writeExe(exe string) error {
	tmp := exe + ".new"
	if err := os.WriteFile(tmp, payload, 0755); err != nil {
		return err
	}
	var err error
	for i := 0; i < 20; i++ {
		if err = os.Rename(tmp, exe); err == nil {
			return nil
		}
		time.Sleep(300 * time.Millisecond)
	}
	os.Remove(tmp)
	return err
}

// ---- Start-menu shortcut via the IShellLink COM object ----

type comObj struct{ vtbl *[32]uintptr }

// uintptrescapes: pointers converted to uintptr in the call's arguments (e.g.
// &pf for QueryInterface) are heap-allocated and kept alive for the call, so a
// stack move can't leave COM writing to a stale address.
//
//go:uintptrescapes
func (o *comObj) call(idx int, args ...uintptr) uintptr {
	a := append([]uintptr{uintptr(unsafe.Pointer(o))}, args...)
	r, _, _ := syscall.SyscallN(o.vtbl[idx], a...)
	return r
}

var (
	clsidShellLink  = windows.GUID{Data1: 0x00021401, Data4: [8]byte{0xC0, 0, 0, 0, 0, 0, 0, 0x46}}
	iidIShellLinkW  = windows.GUID{Data1: 0x000214F9, Data4: [8]byte{0xC0, 0, 0, 0, 0, 0, 0, 0x46}}
	iidIPersistFile = windows.GUID{Data1: 0x0000010B, Data4: [8]byte{0xC0, 0, 0, 0, 0, 0, 0, 0x46}}
)

// vtable slots
const (
	vtQueryInterface = 0
	vtRelease        = 2
	slSetDescription = 7
	slSetWorkingDir  = 9
	slSetIconLoc     = 17
	slSetPath        = 20
	pfSave           = 6
)

func createShortcut(lnk, target, workDir, desc string) {
	windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED) // "already initialised" is fine too
	var sl *comObj
	hr, _, _ := pCoCreateInstance.Call(uintptr(unsafe.Pointer(&clsidShellLink)), 0, 1, /* CLSCTX_INPROC_SERVER */
		uintptr(unsafe.Pointer(&iidIShellLinkW)), uintptr(unsafe.Pointer(&sl)))
	if hr != 0 || sl == nil {
		return
	}
	defer sl.call(vtRelease)

	pTarget, pDir, pDesc, pLnk := u16(target), u16(workDir), u16(desc), u16(lnk)
	sl.call(slSetPath, uintptr(unsafe.Pointer(pTarget)))
	sl.call(slSetWorkingDir, uintptr(unsafe.Pointer(pDir)))
	sl.call(slSetDescription, uintptr(unsafe.Pointer(pDesc)))
	sl.call(slSetIconLoc, uintptr(unsafe.Pointer(pTarget)), 0)

	var pf *comObj
	if sl.call(vtQueryInterface, uintptr(unsafe.Pointer(&iidIPersistFile)), uintptr(unsafe.Pointer(&pf))) != 0 || pf == nil {
		return
	}
	defer pf.call(vtRelease)
	pf.call(pfSave, uintptr(unsafe.Pointer(pLnk)), 1)
	runtime.KeepAlive(pTarget)
	runtime.KeepAlive(pDir)
	runtime.KeepAlive(pDesc)
	runtime.KeepAlive(pLnk)
}

// sameUserAsShell reports whether this process runs as the same user as the
// desktop (Explorer). If it can't tell, it assumes yes.
func sameUserAsShell() bool {
	shell, _, _ := pGetShellWindow.Call()
	if shell == 0 {
		return true
	}
	var pid uint32
	pGetWindowThreadProcessId.Call(shell, uintptr(unsafe.Pointer(&pid)))
	if pid == 0 {
		return true
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return true
	}
	defer windows.CloseHandle(h)
	var tok windows.Token
	if err := windows.OpenProcessToken(h, windows.TOKEN_QUERY, &tok); err != nil {
		return true
	}
	defer tok.Close()
	shellUser, err := tok.GetTokenUser()
	if err != nil {
		return true
	}
	me, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return true
	}
	return windows.EqualSid(shellUser.User.Sid, me.User.Sid)
}
