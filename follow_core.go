package main

// The engine of "Follow my location" (rules: follow.go). Each followed
// setting is a follower; the Windows calls are plugged in by
// tz_windows.go / locale_windows.go, the backup store by follow_windows.go,
// so the whole sequence can be tested without Windows (follow_test.go).
//
// The user's own value is saved in the store before the first change:
//
//	<key>Original  the user's own value
//	<key>Applied   the value IPTray set last
//	<key>Pending   the value IPTray is setting right now. Written before the
//	               change and removed after it, so a crash, a kill or a
//	               shutdown in the middle still leaves a record that the
//	               value is IPTray's and the original must come back.

import (
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// followStore keeps the backup (the registry on Windows).
type followStore interface {
	get(name string) string
	put(name, value string) error
	del(name string)
}

// follower is one Windows setting that can follow the IP's location.
type follower struct {
	name    string // for messages: "time zone"
	key     string // store value prefix
	enabled func(Config) bool
	target  func(Info) string           // value for a location ("" = unknown)
	current func() (string, error)      // value now
	set     func(string) error          // switch to a value
	save    func() error                // optional: save more than the value (before the first change)
	restore func(original string) error // back to exactly what was saved
	drop    func()                      // optional: delete what save saved
	valid   func(string) bool           // optional: Windows still knows a saved value
	display func(string) string         // readable name
	same    func(a, b string) bool
	store   followStore

	// guarded by followMu
	sync   followSyncer
	failed bool // the off-state restore failed: not retried until the option is switched
	seen   bool // wasOn is known
	wasOn  bool // the option at the last step
	// guarded by followStateMu
	err string // last failure, for the menu and the Settings window
}

var (
	followers []*follower // set by follow_windows.go

	// followMu serialises all changes (fetch goroutine, menu, Exit). Changes
	// can take seconds (PowerShell), so the UI thread never waits for it;
	// what the menu shows is guarded by followStateMu.
	followMu      sync.Mutex
	followStopped bool // exiting: nothing is changed any more

	followStateMu sync.Mutex
	followToasts  []string // "Time zone changed to (UTC+01:00) Paris…", for the UI thread
	followWarns   []string // failures, shown as a warning toast

	// restoreRequested: "Turn off and restore" was chosen; the forced restore
	// runs next, so a step must not drop the backup before it.
	restoreRequested atomic.Bool
)

func (f *follower) setErr(e string) {
	followStateMu.Lock()
	changed := e != "" && e != f.err
	f.err = e
	if changed {
		followWarns = append(followWarns, e)
	}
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

// takeFollowToasts returns the waiting toast lines and failures (UI thread).
func takeFollowToasts() (lines, warns []string) {
	followStateMu.Lock()
	defer followStateMu.Unlock()
	lines, warns = followToasts, followWarns
	followToasts, followWarns = nil, nil
	return lines, warns
}

// ---- backup ----

type followBackup struct{ original, applied, pending string }

func (f *follower) backup() followBackup {
	return followBackup{
		original: f.store.get(f.key + "Original"),
		applied:  f.store.get(f.key + "Applied"),
		pending:  f.store.get(f.key + "Pending"),
	}
}

func (b followBackup) empty() bool { return b.original == "" && b.applied == "" && b.pending == "" }

// ours: the setting has a value IPTray set (or was setting).
func (f *follower) ours(b followBackup, current string) bool {
	return current != "" && (b.applied != "" && f.same(current, b.applied) ||
		b.pending != "" && f.same(current, b.pending))
}

func (f *follower) clearBackup() {
	f.store.del(f.key + "Original")
	f.store.del(f.key + "Applied")
	f.store.del(f.key + "Pending")
	if f.drop != nil {
		f.drop()
	}
}

// change sets z (restore: put the saved original back), recording it as
// Pending first. On success Applied = z.
func (f *follower) change(z string, restore bool, original string) error {
	if err := f.store.put(f.key+"Pending", z); err != nil {
		return err
	}
	var err error
	if restore {
		err = f.restore(original)
	} else {
		err = f.set(z)
	}
	if err == nil {
		err = f.store.put(f.key+"Applied", z)
	}
	f.store.del(f.key + "Pending")
	return err
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// ---- steps ----

// followStep runs after every check (fetch goroutine). ok: info is a fresh,
// real location; home: the Windows region. The settings are read here,
// under the lock, so a step never acts on an older state of an option.
// Reports whether a toast is waiting.
func followStep(cfg func() Config, info Info, ok bool, home func() string) bool {
	followMu.Lock()
	defer followMu.Unlock()
	if followStopped {
		return false
	}
	c := cfg()
	h := ""
	if ok {
		h = home()
	}
	for _, f := range followers {
		if t := f.step(c, info, ok, h); t != "" {
			addFollowToast(t)
		}
	}
	return followPending()
}

// followPending: a toast or a failure waits for the UI thread.
func followPending() bool {
	followStateMu.Lock()
	defer followStateMu.Unlock()
	return len(followToasts)+len(followWarns) > 0
}

// step returns a toast line, or "".
func (f *follower) step(c Config, info Info, ok bool, home string) string {
	on := f.enabled(c)
	if f.seen && on != f.wasOn { // switched (Settings, menu or iptray.ini)
		f.sync.reset(on) // turned on: act on the next result right away
		f.failed = false
		f.setErr("")
	}
	f.seen, f.wasOn = true, on

	b := f.backup()
	if b.original != "" && f.valid != nil && !f.valid(b.original) {
		// e.g. a time zone this Windows doesn't have: it can never come back
		f.clearBackup()
		f.setErr("Your saved " + f.name + " (" + b.original + ") isn't known to this Windows any more, so it can't be put back.")
		b = followBackup{}
	}
	current, err := f.current()
	if err != nil {
		return ""
	}

	if !on {
		f.sync.reset(false)
		if b.empty() || restoreRequested.Load() {
			return ""
		}
		if f.failed {
			// a restore failed (maybe half done): keep the backup, it is
			// tried again when the option is switched, and on Exit
			return ""
		}
		toast := ""
		if b.original != "" && f.ours(b, current) && !f.same(current, b.original) {
			if err := f.change(b.original, true, b.original); err != nil {
				f.failed = true
				f.setErr("Couldn't put your " + f.name + " back: " + err.Error() + retryHint)
				return ""
			}
			toast = "Your " + f.name + " is back: " + f.display(b.original)
		}
		f.clearBackup() // otherwise the user has chosen a value themselves since
		f.setErr("")
		return toast
	}
	if !ok {
		return ""
	}

	atHome := home != "" && strings.EqualFold(info.CountryCode, home)
	if atHome && b.original != "" && !f.ours(b, current) && !f.failed {
		// back home and the value is the user's (their original, or one they
		// picked since): it is their own now; the next trip saves it afresh
		f.clearBackup()
		b = followBackup{}
	}

	want := followWant(info, home, b.original, current, f.target(info))
	z := f.sync.next(want, current, f.same)
	if z == "" {
		return ""
	}
	if b.original == "" {
		// never change anything that couldn't be put back
		if f.valid != nil && !f.valid(current) {
			f.setErr("IPTray can't save your " + f.name + " (" + current + "), so it does not change it.")
			return ""
		}
		if f.save != nil {
			if err := f.save(); err != nil {
				f.setErr("Couldn't back up your " + f.name + ", so IPTray did not change it: " + err.Error())
				return ""
			}
		}
		if err := f.store.put(f.key+"Original", current); err != nil {
			f.setErr("Couldn't back up your " + f.name + ", so IPTray did not change it: " + err.Error())
			return ""
		}
		b.original = current
	}
	back := f.same(z, b.original)
	if err := f.change(z, back, b.original); err != nil {
		if back {
			f.failed = true // keep the backup; tried again on Exit
			f.setErr("Couldn't put your " + f.name + " back: " + err.Error() + retryHint)
		} else {
			f.setErr("Couldn't change the " + f.name + ": " + err.Error())
		}
		return ""
	}
	f.setErr("")
	f.failed = false
	if back {
		f.clearBackup() // home again: the user's value is theirs, nothing to keep
		return "Your " + f.name + " is back: " + f.display(z)
	}
	return capitalize(f.name) + " changed to " + f.display(z)
}

// retryHint tells how to try a failed restore again.
const retryHint = ". Turn the option on and off, or exit IPTray, to try again."

// followRetry: the user switched the options for which switched() is true;
// a failed restore of those may be tried again. (The switch itself is
// noticed by the next step.)
func followRetry(switched func(*follower) bool) {
	go func() {
		followMu.Lock()
		defer followMu.Unlock()
		for _, f := range followers {
			if switched(f) {
				f.failed = false
			}
		}
	}()
}

// followRestoreBegin: "Turn off and put my own back" was chosen. Call it
// before the options are switched off, so no check drops the backup first;
// then followRestoreNow, or followRestoreCancel if switching off failed.
func followRestoreBegin()  { restoreRequested.Store(true) }
func followRestoreCancel() { restoreRequested.Store(false) }

// followRestoreNow puts every saved original back, whatever is set now.
// The options are off by now. Runs in the background; done() is called
// when finished.
func followRestoreNow(done func()) {
	restoreRequested.Store(true)
	go func() {
		followMu.Lock()
		for _, f := range followers {
			f.seen, f.wasOn = true, false // the switch to off is this restore
			if orig, err := f.restoreSaved(true); err != nil {
				f.failed = true
				f.setErr("Couldn't put your " + f.name + " back: " + err.Error() + retryHint)
			} else if orig != "" {
				addFollowToast("Your " + f.name + " is back: " + f.display(orig))
			}
		}
		restoreRequested.Store(false)
		followMu.Unlock()
		done()
	}()
}

// followStop: the user exits IPTray or uninstalls it. Settings that still
// have the value IPTray set go back to the user's own; nothing is changed
// any more. Returns what could not be put back.
func followStop() []string {
	followMu.Lock()
	defer followMu.Unlock()
	followStopped = true
	var failed []string
	for _, f := range followers {
		orig := f.backup().original
		if _, err := f.restoreSaved(false); err != nil {
			failed = append(failed, f.name+" ("+f.display(orig)+"): "+err.Error())
		}
	}
	return failed
}

// followHalt: Windows is shutting down or IPTray is closed by its installer.
// Waits (at most wait) for a change in progress and stops; the backup stays
// for next time. A change still running then is recorded as Pending.
func followHalt(wait time.Duration) {
	done := make(chan struct{})
	go func() {
		followMu.Lock()
		followStopped = true
		followMu.Unlock()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(wait):
	}
}

// restoreSaved (followMu held). force: also when the user changed it since.
// A failed restore keeps the backup.
func (f *follower) restoreSaved(force bool) (string, error) {
	b := f.backup()
	if b.original == "" {
		if !b.empty() {
			f.clearBackup()
		}
		return "", nil
	}
	current, err := f.current()
	if err != nil {
		return "", err
	}
	restored := ""
	// after a failed (maybe half done) restore, try it again even when the
	// main value already looks right: the formats behind it may not be
	halfDone := f.failed && (f.same(current, b.original) || f.ours(b, current))
	if halfDone || !f.same(current, b.original) && (force || f.ours(b, current)) {
		if err := f.change(b.original, true, b.original); err != nil {
			return "", err
		}
		restored = b.original
	}
	f.failed = false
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
	return followInfo{current: cur, original: f.backup().original, err: f.lastErr()}
}

// anySaved: some setting has a saved original that differs from now
// (offer "Turn off and restore").
func anySaved() bool {
	for _, f := range followers {
		if i := f.info(); i.original != "" && i.current != "" && !f.same(i.original, i.current) {
			return true
		}
	}
	return false
}
