//go:build windows

package main

// Date, time & number formats ("Regional format" in Windows Settings) that
// follow the IP (dateformat=on). Only the formats change: not the display
// language, not the keyboard, not the Windows region (which IPTray uses to
// know when you are home).
//
// Applying a format uses PowerShell's Set-Culture, which resets the format
// to that country's defaults. So before the first change, the user's own
// formats — including anything customised, such as the Persian calendar or
// a custom short date — are saved, and restoring puts each one back with
// SetLocaleInfo, the API Windows' own region settings use.

import (
	"context"
	"errors"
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
	intlKey         = `Control Panel\International`
	localeBackupKey = stateKey + `\LocaleBackup`

	localeUserDefault        = 0x0400 // LOCALE_USER_DEFAULT
	localeSEnglishDisplayNam = 0x0072 // LOCALE_SENGLISHDISPLAYNAME
	hwndBroadcast            = 0xFFFF
	smtoAbortIfHung          = 0x0002
)

var (
	pIsValidLocaleName  = kernel32.NewProc("IsValidLocaleName")
	pGetLocaleInfoEx    = kernel32.NewProc("GetLocaleInfoEx")
	pSetLocaleInfoW     = kernel32.NewProc("SetLocaleInfoW")
	pSendMessageTimeout = user32.NewProc("SendMessageTimeoutW")
)

// intlItems: the user-customisable formats, by their value name under
// HKCU\Control Panel\International and their LCTYPE for SetLocaleInfo.
var intlItems = map[string]uint32{
	"sShortDate": 0x1F, "sLongDate": 0x20, "sYearMonth": 0x1006,
	"sTimeFormat": 0x1003, "sShortTime": 0x79, "s1159": 0x28, "s2359": 0x29,
	"iCalendarType": 0x1009, "iFirstDayOfWeek": 0x100C, "iFirstWeekOfYear": 0x100D,
	"sDecimal": 0x0E, "sThousand": 0x0F, "sGrouping": 0x10, "iDigits": 0x11,
	"iLZero": 0x12, "iNegNumber": 0x1010, "sNativeDigits": 0x13, "NumShape": 0x1014,
	"sNegativeSign": 0x51, "sPositiveSign": 0x50, "sList": 0x0C, "iMeasure": 0x0D,
	"sCurrency": 0x14, "sMonDecimalSep": 0x16, "sMonThousandSep": 0x17,
	"sMonGrouping": 0x18, "iCurrDigits": 0x19, "iCurrency": 0x1B, "iNegCurr": 0x1C,
	"iPaperSize": 0x100A,
}

var localeFollower = &follower{
	name:    "date & number format",
	key:     "Locale",
	enabled: func(c Config) bool { return c.DateFormat },
	target:  localeTarget,
	current: currentLocale,
	set:     setLocale,
	save:    saveLocaleFormats,
	restore: restoreLocale,
	drop:    func() { registry.DeleteKey(registry.CURRENT_USER, localeBackupKey) },
	display: localeDisplay,
	same:    sameLocale,
}

// currentLocale is the user's regional format, e.g. "en-US". Read from the
// registry: the value a process caches at start-up would be stale.
func currentLocale() (string, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, intlKey, registry.QUERY_VALUE)
	if err != nil {
		return "", err
	}
	defer k.Close()
	v, _, err := k.GetStringValue("LocaleName")
	if err == nil && v == "" {
		err = errors.New("no regional format set")
	}
	return v, err
}

func localeKnown(name string) bool {
	if !validLocaleName(name) {
		return false
	}
	r, _, _ := pIsValidLocaleName.Call(uintptr(unsafe.Pointer(utf16ptr(name))))
	return r != 0
}

// localeTarget: the regional format of the location's country ("" if
// Windows has none).
func localeTarget(info Info) string {
	if !info.known() {
		return ""
	}
	for _, c := range localeCandidates(info.CountryCode) {
		if localeKnown(c) {
			return c
		}
	}
	return ""
}

// localeDisplay: "French (France)".
func localeDisplay(name string) string {
	if validLocaleName(name) {
		buf := make([]uint16, 128)
		if n, _, _ := pGetLocaleInfoEx.Call(uintptr(unsafe.Pointer(utf16ptr(name))), localeSEnglishDisplayNam,
			uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf))); n != 0 {
			return windows.UTF16ToString(buf)
		}
	}
	return name
}

func setLocale(name string) error {
	if !localeKnown(name) {
		return errors.New("Windows doesn't know the format " + name)
	}
	sys, err := windows.GetSystemDirectory()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// name is a validated plain locale name (letters, digits, '-')
	cmd := exec.CommandContext(ctx, filepath.Join(sys, `WindowsPowerShell\v1.0\powershell.exe`),
		"-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass",
		"-Command", "Set-Culture -CultureInfo '"+name+"'")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
	out, err := cmd.CombinedOutput()
	if now, _ := currentLocale(); sameLocale(now, name) {
		broadcastIntlChange()
		return nil
	}
	if msg := strings.TrimSpace(string(out)); msg != "" {
		return errors.New(truncate(firstLine(msg), 120))
	}
	if err != nil {
		return errors.New("PowerShell: " + err.Error())
	}
	return errors.New("Windows did not accept the format " + name)
}

// saveLocaleFormats copies the user's formats to HKCU\Software\IPTray\LocaleBackup.
func saveLocaleFormats() error {
	src, err := registry.OpenKey(registry.CURRENT_USER, intlKey, registry.QUERY_VALUE)
	if err != nil {
		return err
	}
	defer src.Close()
	registry.DeleteKey(registry.CURRENT_USER, localeBackupKey) // no leftovers of an older backup
	dst, _, err := registry.CreateKey(registry.CURRENT_USER, localeBackupKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer dst.Close()
	for name := range intlItems {
		if v, _, err := src.GetStringValue(name); err == nil {
			if err := dst.SetStringValue(name, v); err != nil {
				return err
			}
		}
	}
	return nil
}

// restoreLocale: the saved format, then each customised item as it was.
func restoreLocale(original string) error {
	if now, err := currentLocale(); err != nil || !sameLocale(now, original) {
		if err := setLocale(original); err != nil {
			return err
		}
	}
	saved, err := registry.OpenKey(registry.CURRENT_USER, localeBackupKey, registry.QUERY_VALUE)
	if err != nil {
		return nil // nothing customised was saved (or it was lost): the format itself is back
	}
	defer saved.Close()
	cur, err := registry.OpenKey(registry.CURRENT_USER, intlKey, registry.QUERY_VALUE)
	if err != nil {
		return err
	}
	defer cur.Close()
	var failed []string
	changed := false
	for name, lctype := range intlItems {
		want, _, err := saved.GetStringValue(name)
		if err != nil {
			continue
		}
		if have, _, _ := cur.GetStringValue(name); have == want {
			continue
		}
		changed = true
		r, _, _ := pSetLocaleInfoW.Call(localeUserDefault, uintptr(lctype), uintptr(unsafe.Pointer(utf16ptr(want))))
		if have, _, _ := cur.GetStringValue(name); r == 0 || have != want {
			failed = append(failed, name)
		}
	}
	if changed {
		broadcastIntlChange()
	}
	if len(failed) > 0 {
		return errors.New("some custom formats could not be restored (" + strings.Join(failed, ", ") + ")")
	}
	return nil
}

// broadcastIntlChange tells running programs to reload their formats.
func broadcastIntlChange() {
	var res uintptr
	pSendMessageTimeout.Call(hwndBroadcast, WM_SETTINGCHANGE, 0, uintptr(unsafe.Pointer(utf16ptr("intl"))),
		smtoAbortIfHung, 1000, uintptr(unsafe.Pointer(&res)))
}

func firstLine(s string) string {
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		return s[:i]
	}
	return s
}
