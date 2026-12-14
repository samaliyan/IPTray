package main

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// The follower engine, run against a fake setting and an in-memory backup.

type mapStore map[string]string

func (m mapStore) get(n string) string { return m[n] }
func (m mapStore) put(n, v string) error {
	m[n] = v
	return nil
}
func (m mapStore) del(n string) { delete(m, n) }

type fakeSetting struct {
	value   string
	failSet bool
	partial bool // a restore puts the value back but fails on the rest
	crash   bool // the set happens, but IPTray "dies" before it returns
	sets    int
}

func newFake(t *testing.T, value string) (*follower, *fakeSetting, mapStore) {
	t.Helper()
	fs := &fakeSetting{value: value}
	store := mapStore{}
	set := func(v string) error {
		fs.sets++
		if fs.failSet {
			return errors.New("refused")
		}
		fs.value = v
		if fs.crash {
			panic("killed")
		}
		return nil
	}
	restore := func(v string) error {
		if fs.partial {
			fs.sets++
			fs.value = v
			return errors.New("some formats didn't come back")
		}
		return set(v)
	}
	f := &follower{
		name:    "time zone",
		key:     "TZ",
		enabled: func(c Config) bool { return c.TimeZone },
		target: func(i Info) string {
			return map[string]string{"FR": "Paris", "DE": "Berlin", "IR": "Tehran", "US": "Eastern"}[i.CountryCode]
		},
		current: func() (string, error) { return fs.value, nil },
		set:     set,
		restore: restore,
		valid:   func(v string) bool { return v != "Atlantis" },
		display: func(v string) string { return v },
		same:    strings.EqualFold,
		store:   store,
	}
	followers = []*follower{f}
	followStopped = false
	restoreRequested.Store(false)
	takeFollowToasts()
	t.Cleanup(func() { followers = nil; followStopped = false; takeFollowToasts() })
	return f, fs, store
}

func at(cc string) Info { return Info{IP: "1.2.3.4", Country: cc, CountryCode: cc} }

// check runs one step like the fetch loop does.
func check(cfg Config, cc, home string) {
	followStep(func() Config { return cfg }, at(cc), true, func() string { return home })
}

var on, off = Config{TimeZone: true}, Config{}

func TestFollowAppliesAfterTwoChecksAndComesBackHome(t *testing.T) {
	_, fs, store := newFake(t, "Tehran")
	check(on, "IR", "IR") // start, at home
	check(on, "FR", "IR")
	if fs.value != "Tehran" {
		t.Fatal("one sighting must not change anything")
	}
	check(on, "FR", "IR")
	if fs.value != "Paris" || store["TZOriginal"] != "Tehran" || store["TZApplied"] != "Paris" || store["TZPending"] != "" {
		t.Fatalf("value %q store %v", fs.value, store)
	}
	lines, _ := takeFollowToasts()
	if len(lines) != 1 || lines[0] != "Time zone changed to Paris" {
		t.Errorf("toast %q", lines)
	}
	check(on, "IR", "IR")
	check(on, "IR", "IR")
	if fs.value != "Tehran" {
		t.Fatalf("home again: %q", fs.value)
	}
	if len(store) != 0 {
		t.Errorf("home again, the backup must go (it would go stale): %v", store)
	}
}

// Reviewer scenario: a value the user picks at home is theirs; the next trip
// must not bring back an older one.
func TestFollowNoStaleOriginal(t *testing.T) {
	_, fs, _ := newFake(t, "Tehran")
	for _, cc := range []string{"FR", "FR", "IR", "IR"} {
		check(on, cc, "IR")
	}
	fs.value = "Dubai" // the user's own choice, at home
	for _, cc := range []string{"IR", "DE", "DE", "IR", "IR"} {
		check(on, cc, "IR")
	}
	if fs.value != "Dubai" {
		t.Errorf("back home must give the user's latest own value, got %q", fs.value)
	}
}

// Also when the user changed it while IPTray wasn't running.
func TestFollowAtHomeUserValueWins(t *testing.T) {
	_, fs, store := newFake(t, "Tehran")
	store["TZOriginal"], store["TZApplied"] = "Tehran", "Paris"
	fs.value = "Dubai"
	check(on, "IR", "IR")
	check(on, "IR", "IR")
	if fs.value != "Dubai" || len(store) != 0 {
		t.Errorf("value %q store %v", fs.value, store)
	}
}

// Turning the option off in iptray.ini (not through the menu) restores.
func TestFollowOffByHandRestores(t *testing.T) {
	_, fs, store := newFake(t, "Tehran")
	check(on, "FR", "IR")
	check(on, "FR", "IR")
	takeFollowToasts()
	check(off, "FR", "IR")
	if fs.value != "Tehran" || len(store) != 0 {
		t.Fatalf("value %q store %v", fs.value, store)
	}
	if lines, _ := takeFollowToasts(); len(lines) != 1 || !strings.Contains(lines[0], "back") {
		t.Errorf("toast %q", lines)
	}
}

// A backup left from a crash, with the option off at start, is restored.
func TestFollowLeftoverBackupAtStart(t *testing.T) {
	_, fs, store := newFake(t, "Paris")
	store["TZOriginal"], store["TZApplied"] = "Tehran", "Paris"
	check(off, "FR", "IR")
	if fs.value != "Tehran" || len(store) != 0 {
		t.Errorf("value %q store %v", fs.value, store)
	}
}

// IPTray killed during a change: the Pending record still says the value
// is IPTray's, so the original comes back.
func TestFollowKilledMidChange(t *testing.T) {
	f, fs, store := newFake(t, "Tehran")
	check(on, "FR", "IR")
	fs.crash = true
	func() {
		defer func() { recover(); followMu.Unlock() }() // the "dead" process held the lock
		followMu.Lock()
		f.step(on, at("FR"), true, "IR")
	}()
	if fs.value != "Paris" || store["TZPending"] != "Paris" || store["TZApplied"] == "Paris" {
		t.Fatalf("setup: value %q store %v", fs.value, store)
	}
	fs.crash = false
	// next start: the option is off (or Exit / uninstall)
	followers[0] = f
	f.seen = false
	followStop()
	if fs.value != "Tehran" || len(store) != 0 {
		t.Errorf("value %q store %v", fs.value, store)
	}
}

// The user changed the value abroad: turning off leaves their choice.
func TestFollowOffKeepsUserChoice(t *testing.T) {
	_, fs, store := newFake(t, "Tehran")
	check(on, "FR", "IR")
	check(on, "FR", "IR")
	fs.value = "Tokyo"
	check(off, "FR", "IR")
	if fs.value != "Tokyo" || len(store) != 0 {
		t.Errorf("value %q store %v", fs.value, store)
	}
}

func TestFollowFailedRestoreWarnsOnceAndRetriesOnSwitch(t *testing.T) {
	_, fs, store := newFake(t, "Tehran")
	check(on, "FR", "IR")
	check(on, "FR", "IR")
	takeFollowToasts()
	fs.failSet = true
	check(off, "FR", "IR")
	check(off, "FR", "IR")
	_, warns := takeFollowToasts()
	if len(warns) != 1 || !strings.Contains(warns[0], "Couldn't put your time zone back") {
		t.Fatalf("warns %q", warns)
	}
	if fs.sets != 2 || store["TZOriginal"] != "Tehran" {
		t.Fatalf("tried %d times (want once), store %v", fs.sets, store)
	}
	fs.failSet = false
	check(on, "FR", "IR") // switched on and off again: tried again
	check(off, "FR", "IR")
	if fs.value != "Tehran" || len(store) != 0 {
		t.Errorf("value %q store %v", fs.value, store)
	}
}

func TestFollowFailedChangeWarns(t *testing.T) {
	_, fs, _ := newFake(t, "Tehran")
	fs.failSet = true
	check(on, "FR", "IR")
	check(on, "FR", "IR")
	if !followPending() {
		t.Fatal("a failure must reach the UI thread")
	}
	if _, w := takeFollowToasts(); len(w) != 1 || !strings.Contains(w[0], "Couldn't change the time zone") {
		t.Errorf("warns %q", w)
	}
}

func TestFollowUnknownOriginalDropped(t *testing.T) {
	_, fs, store := newFake(t, "Paris")
	store["TZOriginal"], store["TZApplied"] = "Atlantis", "Paris"
	check(off, "FR", "IR")
	if len(store) != 0 || fs.sets != 0 {
		t.Errorf("store %v sets %d", store, fs.sets)
	}
	if _, w := takeFollowToasts(); len(w) != 1 || !strings.Contains(w[0], "Atlantis") {
		t.Errorf("warns %q", w)
	}
}

// "Turn off and put my own back": a check running in between with the new
// "off" setting must not drop the backup first.
func TestFollowRestoreNowWinsTheRace(t *testing.T) {
	_, fs, store := newFake(t, "Tehran")
	check(on, "FR", "IR")
	check(on, "FR", "IR")
	fs.value = "Tokyo" // changed by hand: an ordinary "off" would keep it
	followRestoreBegin()
	check(off, "FR", "IR") // the options are off now; a check runs before the restore
	done := make(chan bool)
	followRestoreNow(func() { done <- true })
	<-done
	if fs.value != "Tehran" || len(store) != 0 {
		t.Errorf("value %q store %v", fs.value, store)
	}
}

func TestFollowStopped(t *testing.T) {
	_, fs, _ := newFake(t, "Tehran")
	check(on, "FR", "IR")
	followHalt(time.Second)
	check(on, "FR", "IR")
	if fs.value != "Tehran" {
		t.Error("nothing changes after Exit began")
	}
}

// A value IPTray couldn't put back (e.g. an unknown name) is never changed.
func TestFollowNeverChangesWhatCantBeRestored(t *testing.T) {
	_, fs, store := newFake(t, "Atlantis")
	check(on, "FR", "IR")
	check(on, "FR", "IR")
	if fs.value != "Atlantis" || fs.sets != 0 || len(store) != 0 {
		t.Errorf("value %q sets %d store %v", fs.value, fs.sets, store)
	}
	if _, w := takeFollowToasts(); len(w) != 1 {
		t.Errorf("warns %q", w)
	}
}

// A half-done restore keeps the backup and is tried again on Exit.
func TestFollowPartialRestoreKeepsBackup(t *testing.T) {
	_, fs, store := newFake(t, "Tehran")
	check(on, "FR", "IR")
	check(on, "FR", "IR")
	fs.partial = true
	check(off, "FR", "IR")
	check(off, "FR", "IR")
	if store["TZOriginal"] != "Tehran" {
		t.Fatalf("the backup must stay: %v", store)
	}
	fs.partial = false
	if failed := followStop(); len(failed) != 0 || len(store) != 0 || fs.sets != 3 { // set, half restore, restore on Exit
		t.Errorf("failed %q store %v sets %d", failed, store, fs.sets)
	}
}

// A failed "put my own back" warns once and is not tried again by itself.
func TestFollowRestoreNowFailsOnce(t *testing.T) {
	_, fs, store := newFake(t, "Tehran")
	check(on, "FR", "IR")
	check(on, "FR", "IR")
	takeFollowToasts()
	fs.failSet = true
	followRestoreBegin()
	done := make(chan bool)
	followRestoreNow(func() { done <- true })
	<-done
	check(off, "FR", "IR")
	check(off, "FR", "IR")
	if _, w := takeFollowToasts(); len(w) != 1 || fs.sets != 2 || store["TZOriginal"] == "" {
		t.Errorf("warns %q sets %d store %v", w, fs.sets, store)
	}
}

func TestValidLocaleNameSorts(t *testing.T) {
	for _, ok := range []string{"es-ES_tradnl", "de-DE_phoneb", "ja-JP_radstr"} {
		if !validLocaleName(ok) {
			t.Errorf("%s", ok)
		}
	}
	for _, bad := range []string{"es-ES_", "_x", "es-ES_trad'nl", "es_ES_x", "es-ES_123"} {
		if validLocaleName(bad) {
			t.Errorf("%s must be refused", bad)
		}
	}
}

// The menu's "put my own back" must not be undone by a retry of the
// switched options (as Settings' save does): a failure stays failed and
// the backup is kept, also with a value picked by hand.
func TestFollowRestoreNowFailureNotClearedByRetry(t *testing.T) {
	_, fs, store := newFake(t, "Tehran")
	check(on, "FR", "IR")
	check(on, "FR", "IR")
	fs.value = "Tokyo"
	fs.failSet = true
	followRestoreBegin()
	done := make(chan bool)
	followRestoreNow(func() { done <- true })
	<-done
	check(off, "FR", "IR")
	if store["TZOriginal"] != "Tehran" {
		t.Fatalf("backup lost: %v", store)
	}
}

// After a failed restore, a value the user then picks by hand is theirs:
// Exit doesn't overwrite it, and a later success clears the failure.
func TestFollowFailedThenUserChoice(t *testing.T) {
	_, fs, store := newFake(t, "Tehran")
	check(on, "FR", "IR")
	check(on, "FR", "IR")
	fs.failSet = true
	check(on, "IR", "IR")
	check(on, "IR", "IR") // back home, restore fails
	fs.failSet = false
	fs.value = "Dubai" // the user sets it by hand
	followStop()
	if fs.value != "Dubai" || len(store) != 0 {
		t.Errorf("value %q store %v", fs.value, store)
	}
}
