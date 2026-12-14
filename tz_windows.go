//go:build windows

package main

// The Windows time zone: read with GetDynamicTimeZoneInformation, set with
// tzutil.exe — the same tool Settings uses; normal users may change the time
// zone, no admin rights needed. When it is changed: follow_windows.go.

import (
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
	tzZonesKey  = `SOFTWARE\Microsoft\Windows NT\CurrentVersion\Time Zones`
	tzAutoKey   = `SYSTEM\CurrentControlSet\Services\tzautoupdate`
	tzIDInvalid = 0xFFFFFFFF
)

var pGetDynamicTimeZoneInformation = kernel32.NewProc("GetDynamicTimeZoneInformation")

// tzFollower: "Time zone follows IP" (timezone=on). The registry names
// TZOriginal / TZApplied are those of 2.5.0: keep them, backups survive updates.
var tzFollower = &follower{
	name:    "time zone",
	key:     "TZ",
	enabled: func(c Config) bool { return c.TimeZone },
	target:  tzTarget,
	current: currentTimeZone,
	set:     setTimeZone,
	restore: setTimeZone,
	display: tzDisplay,
	same:    sameZone,
}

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

// localOffset is this PC's current offset from UTC in seconds (east = +),
// read from Windows each time: Go's time.Local is fixed at start-up and
// would be wrong once IPTray changed the time zone.
func localOffset() int {
	var tz dynamicTimeZoneInformation
	r, _, _ := pGetDynamicTimeZoneInformation.Call(uintptr(unsafe.Pointer(&tz)))
	bias := tz.Bias
	switch uint32(r) {
	case 1: // TIME_ZONE_ID_STANDARD
		bias += tz.StandardBias
	case 2: // TIME_ZONE_ID_DAYLIGHT
		bias += tz.DaylightBias
	case tzIDInvalid:
		_, off := time.Now().Zone()
		return off
	}
	return -int(bias) * 60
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
