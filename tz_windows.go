//go:build windows

package main

// "Time zone follows IP" (timezone=on): sets the Windows time zone to the one
// of the IP's location with tzutil.exe — the same tool Settings uses; normal
// users may change the time zone, no admin rights needed. Before the first
// change the user's own time zone is saved (HKCU\Software\IPTray) and it is
// put back when they come home, turn the option off, exit or uninstall.

import (
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	stateKey    = `Software\IPTray`
	tzZonesKey  = `SOFTWARE\Microsoft\Windows NT\CurrentVersion\Time Zones`
	tzAutoKey   = `SYSTEM\CurrentControlSet\Services\tzautoupdate`
	valOriginal = "TZOriginal" // the user's own time zone, saved before the first change
	valApplied  = "TZApplied"  // the time zone IPTray set last
	tzIDInvalid = 0xFFFFFFFF
)

var (
	tzMu      sync.Mutex // one time zone change at a time (fetch goroutine / UI thread)
	tzSync    tzSyncer   // guarded by tzMu
	tzErr     string     // last failure, for the menu (guarded by tzMu)
	tzToast   *[2]string // a toast for the UI thread (guarded by tzMu)
	tzStopped bool       // exiting: no more changes (guarded by tzMu)
	tzRetry   = true     // the off-state restore may be tried (guarded by tzMu)

	pGetDynamicTimeZoneInformation = kernel32.NewProc("GetDynamicTimeZoneInformation")
)

type systemTime struct{ Year, Month, DayOfWeek, Day, Hour, Minute, Second, Milliseconds uint16 }

type dynamicTimeZoneInformation struct {
	Bias                        int32
	StandardName                [32]uint16
	StandardDate                systemTime
	StandardBias                int32
	DaylightName                [32]uint16
	DaylightDate                systemTime
	DaylightBias                int32
	TimeZoneKeyName             [128]uint16
	DynamicDaylightTimeDisabled uint8
}

// currentTimeZone is the Windows time zone ID, as tzutil /g prints it.
func currentTimeZone() (string, error) {
	var tz dynamicTimeZoneInformation
	if r, _, e := pGetDynamicTimeZoneInformation.Call(uintptr(unsafe.Pointer(&tz))); uint32(r) == tzIDInvalid {
		return "", e
	}
	id := windows.UTF16ToString(tz.TimeZoneKeyName[:])
	if id == "" {
		return "", errors.New("no time zone name")
	}
	if tz.DynamicDaylightTimeDisabled != 0 {
		id += dstOffSuffix
	}
	return id, nil
}

// tzKnown: Windows has this time zone (only such names reach tzutil).
func tzKnown(id string) bool {
	id = strings.TrimSuffix(id, dstOffSuffix)
	if id == "" || strings.ContainsAny(id, `\"`) {
		return false
	}
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, tzZonesKey+`\`+id, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	k.Close()
	return true
}

// tzDisplay is the readable name, e.g. "(UTC+01:00) Brussels, Copenhagen, Madrid, Paris".
func tzDisplay(id string) string {
	base := strings.TrimSuffix(id, dstOffSuffix)
	if k, err := registry.OpenKey(registry.LOCAL_MACHINE, tzZonesKey+`\`+base, registry.QUERY_VALUE); err == nil {
		defer k.Close()
		if d, _, err := k.GetStringValue("Display"); err == nil && d != "" && !strings.HasPrefix(d, "@") {
			return d
		}
	}
	return id
}

// tzAutoOn: Windows "Set time zone automatically" is on (it may undo changes).
func tzAutoOn() bool {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, tzAutoKey, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	v, _, err := k.GetIntegerValue("Start")
	return err == nil && v == 3 // 3 = on (started on demand), 4 = off
}

func setTimeZone(id string) error {
	if !tzKnown(id) {
		return errors.New("Windows doesn't know the time zone " + id)
	}
	sys, err := windows.GetSystemDirectory()
	if err != nil {
		return err
	}
	cmd := exec.Command(filepath.Join(sys, "tzutil.exe"), "/s", id)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
	out, err := cmd.CombinedOutput()
	if now, _ := currentTimeZone(); sameZone(now, id) {
		return nil
	}
	if msg := strings.TrimSpace(string(out)); msg != "" {
		return errors.New("tzutil: " + truncate(msg, 120))
	}
	if err != nil {
		return errors.New("tzutil: " + err.Error())
	}
	return errors.New("Windows did not accept the time zone " + id)
}

// ---- backup (HKCU\Software\IPTray) ----

func tzBackup() (original, applied string) {
	k, err := registry.OpenKey(registry.CURRENT_USER, stateKey, registry.QUERY_VALUE)
	if err != nil {
		return "", ""
	}
	defer k.Close()
	original, _, _ = k.GetStringValue(valOriginal)
	applied, _, _ = k.GetStringValue(valApplied)
	return original, applied
}

func tzSave(name, value string) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, stateKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	return k.SetStringValue(name, value)
}

func tzClearBackup() {
	if k, err := registry.OpenKey(registry.CURRENT_USER, stateKey, registry.SET_VALUE); err == nil {
		k.DeleteValue(valOriginal)
		k.DeleteValue(valApplied)
		k.Close()
	}
}

// ---- the steps ----

// timeZoneStep runs after every check (fetch goroutine). ok: info is a
// fresh, real location. Reports whether a toast is waiting.
func timeZoneStep(c Config, info Info, ok bool) bool {
	tzMu.Lock()
	defer tzMu.Unlock()
	timeZoneStepLocked(c, info, ok)
	return tzToast != nil
}

func timeZoneStepLocked(c Config, info Info, ok bool) {
	if tzStopped {
		return
	}
	original, applied := tzBackup()
	current, err := currentTimeZone()
	if err != nil {
		return
	}
	if !c.TimeZone {
		tzSync.reset(false)
		if original == "" && applied == "" {
			tzErr = ""
			return
		}
		if tzRestoreOnOff(original, applied, current) {
			if !tzRetry {
				return
			}
			if err := setTimeZone(original); err != nil {
				tzRetry = false // shown in the menu; tried again when the option is toggled
				tzErr = "Can't restore your time zone: " + err.Error()
				return
			}
			tzToast = &[2]string{"Time zone restored", tzDisplay(original)}
		}
		tzClearBackup()
		tzErr = ""
		return
	}
	if !ok {
		return
	}
	z := tzSync.next(tzWant(info, windowsRegion(), original, current), current)
	if z == "" {
		return
	}
	if original == "" {
		// never change anything that couldn't be put back
		if err := tzSave(valOriginal, current); err != nil {
			tzErr = "Can't save your time zone: " + err.Error()
			return
		}
		original = current
	}
	if err := setTimeZone(z); err != nil {
		tzErr = "Can't change the time zone: " + err.Error()
		return
	}
	tzErr = ""
	tzSave(valApplied, z)
	title := "Time zone changed"
	if sameZone(z, original) {
		title = "Your time zone is back"
	}
	text := tzDisplay(z)
	if l := info.shortLocation(); l != "" && !sameZone(z, original) {
		text += "\nfor " + l
	}
	tzToast = &[2]string{title, text}
}

// tzOptionChanged: the user switched the option (menu). Turning it on acts on
// the current location right away; turning it off allows a new restore try.
func tzOptionChanged(on bool) {
	tzMu.Lock()
	defer tzMu.Unlock()
	tzSync.reset(on)
	tzRetry, tzErr = true, ""
}

// tzRestoreNow puts the saved time zone back (menu "Restore", uninstall),
// whatever is set now. Returns the restored zone ("" if there was none).
func tzRestoreNow() (string, error) {
	tzMu.Lock()
	defer tzMu.Unlock()
	return tzRestoreLocked(true)
}

// tzStop is called when the user exits IPTray: the clock goes back to the
// user's time zone if it still shows the one IPTray set, and nothing is
// changed any more.
func tzStop() {
	tzMu.Lock()
	defer tzMu.Unlock()
	tzStopped = true
	tzRestoreLocked(false)
}

func tzRestoreLocked(force bool) (string, error) {
	original, applied := tzBackup()
	if original == "" {
		tzClearBackup()
		return "", nil
	}
	current, err := currentTimeZone()
	if err != nil {
		return "", err
	}
	if force && !sameZone(current, original) || tzRestoreOnOff(original, applied, current) {
		if err := setTimeZone(original); err != nil {
			tzErr = "Can't restore your time zone: " + err.Error()
			return "", err
		}
	}
	tzClearBackup()
	tzSync.reset(false)
	tzErr = ""
	return original, nil
}

// tzMenuState is what the menu shows (UI thread).
type tzMenuInfo struct {
	current, original, err string
	auto                   bool
}

func tzMenuState() tzMenuInfo {
	tzMu.Lock()
	e := tzErr
	tzMu.Unlock()
	cur, _ := currentTimeZone()
	orig, _ := tzBackup()
	return tzMenuInfo{current: cur, original: orig, err: e, auto: tzAutoOn()}
}

// takeTZToast returns a pending time zone toast (UI thread).
func takeTZToast() *[2]string {
	tzMu.Lock()
	defer tzMu.Unlock()
	t := tzToast
	tzToast = nil
	return t
}
