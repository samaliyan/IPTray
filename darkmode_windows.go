//go:build windows

package main

import (
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// Dark context menu that follows the Windows (taskbar) theme, like the
// menus of Windows' own tray icons. Uses the uxtheme ordinals that Windows
// apps such as Notepad++ also use; silently does nothing on older Windows.

var (
	setPreferredAppMode uintptr // uxtheme #135 (Windows 10 1903+)
	flushMenuThemes     uintptr // uxtheme #136
)

func initDarkMenus() {
	v := windows.RtlGetVersion()
	if v.MajorVersion < 10 || v.BuildNumber < 18362 {
		return
	}
	h, err := windows.LoadLibraryEx("uxtheme.dll", 0, windows.LOAD_LIBRARY_SEARCH_SYSTEM32)
	if err != nil {
		return
	}
	setPreferredAppMode, _ = windows.GetProcAddressByOrdinal(h, 135)
	flushMenuThemes, _ = windows.GetProcAddressByOrdinal(h, 136)
	applyMenuTheme()
}

// applyMenuTheme: ForceDark (2) when the Windows mode is dark, ForceLight (3) otherwise.
func applyMenuTheme() {
	if setPreferredAppMode == 0 {
		return
	}
	mode := uintptr(3)
	if k, err := registry.OpenKey(registry.CURRENT_USER,
		`Software\Microsoft\Windows\CurrentVersion\Themes\Personalize`, registry.QUERY_VALUE); err == nil {
		if v, _, err := k.GetIntegerValue("SystemUsesLightTheme"); err == nil && v == 0 {
			mode = 2
		}
		k.Close()
	}
	syscallN(setPreferredAppMode, mode)
	if flushMenuThemes != 0 {
		syscallN(flushMenuThemes)
	}
}
