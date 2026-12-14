//go:build windows

package main

// The Windows side of "Follow my IP" (rules: follow.go). Each followed
// setting is a follower; the user's own value is saved under
// HKCU\Software\IPTray (<key>Original, <key>Applied) before the first change.

import (
	"strings"
	"sync"

	"golang.org/x/sys/windows/registry"
)

const stateKey = `Software\IPTray`

// follower is one Windows setting that can follow the IP's location.
type follower struct {
	name    string // for messages: "time zone"
	key     string // registry value prefix
	enabled func(Config) bool
	target  func(Info) string           // value for a location ("" = unknown)
	current func() (string, error)      // value now
	set     func(string) error          // switch to a value
	save    func() error                // optional: save more than the value (before the first change)
	restore func(original string) error // back to exactly what was saved
	drop    func()                      // optional: delete what save saved
	display func(string) string         // readable name
	same    func(a, b string) bool

	// guarded by followMu
	sync  followSyncer
	retry bool // the off-state restore may be tried again
	// guarded by followStateMu
	err string // last failure, for the menu and the Settings window
}

var (
	followers = []*follower{tzFollower, localeFollower}

	// followMu serialises all changes (fetch goroutine, menu, Exit). Changes
	// can take seconds (PowerShell), so the UI thread only takes it on Exit;
	// what the menu shows is guarded by followStateMu.
	followMu      sync.Mutex
	followStopped bool // exiting: nothing is changed any more

	followStateMu sync.Mutex
	followToasts  []string // "Time zone changed: (UTC+01:00) Paris…", for the UI thread
)

func (f *follower) setErr(e string) {
	followStateMu.Lock()
	f.err = e
	followStateMu.Unlock()
}

func (f *follower) lastErr() string {
	followStateMu.Lock()
	defer followStateMu.Unlock()
	return f.err
}

func addFollowToast(s string) {
	followStateMu.Lock()
	followToasts = append(followToasts, s)
	followStateMu.Unlock()
}

// takeFollowToasts returns the waiting toast lines (UI thread).
func takeFollowToasts() []string {
	followStateMu.Lock()
	defer followStateMu.Unlock()
	t := followToasts
	followToasts = nil
	return t
}

// ---- backup ----

func (f *follower) backup() (original, applied string) {
	k, err := registry.OpenKey(registry.CURRENT_USER, stateKey, registry.QUERY_VALUE)
	if err != nil {
		return "", ""
	}
	defer k.Close()
	original, _, _ = k.GetStringValue(f.key + "Original")
	applied, _, _ = k.GetStringValue(f.key + "Applied")
	return original, applied
}

func saveState(name, value string) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, stateKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	return k.SetStringValue(name, value)
}

func (f *follower) clearBackup() {
	if k, err := registry.OpenKey(registry.CURRENT_USER, stateKey, registry.SET_VALUE); err == nil {
		k.DeleteValue(f.key + "Original")
		k.DeleteValue(f.key + "Applied")
		k.Close()
	}
	if f.drop != nil {
		f.drop()
	}
}

// ---- steps ----

// followStep runs after every check (fetch goroutine). ok: info is a fresh,
// real location. Reports whether a toast is waiting.
func followStep(c Config, info Info, ok bool) bool {
	followMu.Lock()
	defer followMu.Unlock()
	if followStopped {
		return false
	}
	home := ""
	if ok {
		home = windowsRegion()
	}
	any := false
	for _, f := range followers {
		if t := f.step(c, info, ok, home); t != "" {
			addFollowToast(t)
			any = true
		}
	}
	return any
}

// step returns a toast line, or "".
func (f *follower) step(c Config, info Info, ok bool, home string) string {
	original, applied := f.backup()
	current, err := f.current()
	if err != nil {
		return ""
	}
	if !f.enabled(c) {
		f.sync.reset(false)
		if original == "" && applied == "" {
			f.setErr("")
			return ""
		}
		toast := ""
		if restoreOnOff(original, applied, current, f.same) {
			if !f.retry {
				return "" // failed before: shown, retried when the option is switched
			}
			if err := f.restore(original); err != nil {
				f.retry = false
				f.setErr("Can't restore your " + f.name + ": " + err.Error())
				return ""
			}
			toast = "Your " + f.name + " is back: " + f.display(original)
		}
		f.clearBackup()
		f.setErr("")
		return toast
	}
	if !ok {
		return ""
	}
	want := followWant(info, home, original, current, f.target(info))
	z := f.sync.next(want, current, f.same)
	if z == "" {
		return ""
	}
	if original == "" {
		// never change anything that couldn't be put back
		if f.save != nil {
			if err := f.save(); err != nil {
				f.setErr("Can't save your " + f.name + ": " + err.Error())
				return ""
			}
		}
		if err := saveState(f.key+"Original", current); err != nil {
			f.setErr("Can't save your " + f.name + ": " + err.Error())
			return ""
		}
		original = current
	}
	back := f.same(z, original)
	if back {
		err = f.restore(original)
	} else {
		err = f.set(z)
	}
	if err != nil {
		f.setErr("Can't change the " + f.name + ": " + err.Error())
		return ""
	}
	f.setErr("")
	saveState(f.key+"Applied", z)
	if back {
		return "Your " + f.name + " is back: " + f.display(z)
	}
	return strings.ToUpper(f.name[:1]) + f.name[1:] + ": " + f.display(z)
}

// followOptionChanged: the user switched an option. Turning it on acts on
// the current location right away; either way a failed restore is retried.
func followOptionChanged(f *follower, on bool) {
	go func() {
		followMu.Lock()
		defer followMu.Unlock()
		f.sync.reset(on)
		f.retry = true
		f.setErr("")
	}()
}

// followRestoreNow puts every saved original back, whatever is set now
// (menu "Restore my settings"). Runs in the background; toasts when done.
func followRestoreNow() {
	go func() {
		followMu.Lock()
		for _, f := range followers {
			if orig, err := f.restoreSaved(true); err != nil {
				f.setErr("Can't restore your " + f.name + ": " + err.Error())
			} else if orig != "" {
				addFollowToast("Your " + f.name + " is back: " + f.display(orig))
			}
		}
		followMu.Unlock()
		postFollowToast()
	}()
}

// followStop: the user exits IPTray or uninstalls it. Settings that still
// have the value IPTray set go back to the user's own; nothing is changed
// any more.
func followStop() {
	followMu.Lock()
	defer followMu.Unlock()
	followStopped = true
	for _, f := range followers {
		f.restoreSaved(false)
	}
}

// restoreSaved (followMu held). force: also when the user changed it since.
func (f *follower) restoreSaved(force bool) (string, error) {
	original, applied := f.backup()
	if original == "" {
		if applied != "" {
			f.clearBackup()
		}
		return "", nil
	}
	current, err := f.current()
	if err != nil {
		return "", err
	}
	restored := ""
	if force && !f.same(current, original) || restoreOnOff(original, applied, current, f.same) {
		if err := f.restore(original); err != nil {
			return "", err
		}
		restored = original
	}
	f.clearBackup()
	f.sync.reset(false)
	f.setErr("")
	return restored, nil
}

// followInfo is what the menu and the Settings window show about a follower.
type followInfo struct {
	current, original, err string
}

func (f *follower) info() followInfo {
	cur, _ := f.current()
	orig, _ := f.backup()
	return followInfo{current: cur, original: orig, err: f.lastErr()}
}

// anySaved: some setting has a saved original that differs from now
// (offer "Restore my settings").
func anySaved() bool {
	for _, f := range followers {
		if i := f.info(); i.original != "" && i.current != "" && !f.same(i.original, i.current) {
			return true
		}
	}
	return false
}
