//go:build windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	uninstallKey = `Software\Microsoft\Windows\CurrentVersion\Uninstall\IPTray`

	mbYesNo        = 0x04
	mbIconInfo     = 0x40
	mbIconQuest    = 0x20
	mbIconWarn     = 0x30
	mbRight        = 0x00080000
	mbRTLReading   = 0x00100000
	idYes          = 6
	createNoWindow = 0x08000000
)

// persianUI: dialogs are in Persian (right-to-left) when Windows' display
// language is Persian, otherwise in English.
func persianUI() bool {
	lang, _, _ := kernel32.NewProc("GetUserDefaultUILanguage").Call()
	return lang&0x3ff == 0x29 // LANG_PERSIAN
}

// msgBoxLocal shows fa or en depending on the Windows display language.
func msgBoxLocal(fa, en string, flags uint32) int32 {
	text := en
	if persianUI() {
		text, flags = fa, flags|mbRight|mbRTLReading
	}
	r, _ := windows.MessageBox(0, utf16ptr(text), utf16ptr(appName), flags)
	return r
}

// closeRunningInstance asks a running tray instance to exit and waits for it.
// NOTE: setup/main.go has its own copy on purpose (separate binary). This one
// excludes its own PID from taskkill (it IS IPTray.exe); setup's doesn't need
// to but waits a little longer afterwards. Keep both in mind when editing.
func closeRunningInstance() {
	cls := uintptr(unsafe.Pointer(utf16ptr(windowClass)))
	// up to 15 s: IPTray first finishes a time zone / format change in progress
	for i := 0; i < 150; i++ {
		h, _, _ := pFindWindowW.Call(cls, 0)
		if h == 0 {
			return
		}
		if i == 0 {
			pPostMessageW.Call(h, WM_CLOSE, 0, 0)
		}
		time.Sleep(100 * time.Millisecond)
	}
	// still running: force it (never kills ourselves: /FI excludes our PID)
	k := exec.Command(sysExe("taskkill.exe"), "/F", "/IM", appName+".exe", "/FI", fmt.Sprintf("PID ne %d", os.Getpid()))
	k.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
	k.Run()
	time.Sleep(500 * time.Millisecond)
}

// runUninstall is started by Windows "Apps & features" (IPTray.exe --uninstall).
func runUninstall() {
	exe, err := os.Executable()
	if err != nil {
		return
	}
	dir := filepath.Dir(exe)

	if msgBoxLocal("IPTray از این کامپیوتر حذف شود؟", "Remove IPTray from this computer?", mbYesNo|mbIconQuest) != idYes {
		return
	}
	closeRunningInstance()
	if failed := followStop(); len(failed) > 0 { // the user's own time zone and formats back
		msgBoxLocal("IPTray نتوانست این تنظیمات شما را برگرداند:\n"+strings.Join(failed, "\n")+"\n\nلطفاً در تنظیمات ویندوز (Time & language) درستش کنید.",
			"IPTray couldn't put back your own:\n"+strings.Join(failed, "\n")+"\n\nPlease set it in Windows Settings › Time & language.", mbIconWarn)
	}
	registry.DeleteKey(registry.CURRENT_USER, localeBackupKey) // subkey first: DeleteKey isn't recursive
	registry.DeleteKey(registry.CURRENT_USER, stateKey)        // IPTray's saved state

	// startup entry (only if it points to this installation)
	if k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.QUERY_VALUE|registry.SET_VALUE); err == nil {
		if v, _, err := k.GetStringValue(appName); err == nil && strings.Contains(strings.ToLower(v), strings.ToLower(dir)) {
			k.DeleteValue(appName)
		}
		k.Close()
	}
	registry.DeleteKey(registry.CURRENT_USER, uninstallKey)
	if appData := os.Getenv("APPDATA"); appData != "" {
		os.Remove(filepath.Join(appData, `Microsoft\Windows\Start Menu\Programs\IPTray.lnk`))
	}

	msgBoxLocal("IPTray حذف شد.", "IPTray has been removed.", mbIconInfo)

	// This exe can't delete itself while running: let a hidden cmd remove the
	// folder two seconds after we exit. Only ever remove IPTray's own folder.
	installDir := filepath.Join(os.Getenv("LOCALAPPDATA"), "Programs", appName)
	if os.Getenv("LOCALAPPDATA") != "" && strings.EqualFold(filepath.Clean(dir), installDir) {
		sys := sysExe("")
		if strings.Contains(dir, "%") || sys == "" {
			return // cmd would expand %…%; leave the folder rather than risk it
		}
		cmd := exec.Command(sysExe("cmd.exe"))
		cmd.SysProcAttr = &syscall.SysProcAttr{
			HideWindow:    true,
			CreationFlags: createNoWindow,
			// raw command line: cmd.exe does its own (non-standard) quote parsing
			// /s /c "…": cmd removes exactly the outer quotes, the inner ones stay
			CmdLine: `cmd.exe /s /c ""` + sysExe("ping.exe") + `" 127.0.0.1 -n 3 >nul & rmdir /s /q "` + dir + `""`,
		}
		cmd.Dir = sys // never the current folder: cmd looks for programs there first
		cmd.Start()
	}
}

// sysExe is the full path of a Windows tool (never one found by PATH or in
// the current folder); "" gives the System32 folder itself.
func sysExe(name string) string {
	sys, err := windows.GetSystemDirectory()
	if err != nil {
		return ""
	}
	return filepath.Join(sys, name)
}
