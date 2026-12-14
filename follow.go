package main

// "Follow my IP": Windows settings (time zone, date & number formats) that
// follow the country of the public IP. Pure decisions, no Windows calls, so
// they can be unit-tested; follow_windows.go does the changing.
//
// The rules, the same for every setting:
//   - a new value is applied only after the location was seen on two checks
//     in a row (switching VPN servers passes briefly through other places)
//   - and only once per location: a value the user picks by hand afterwards
//     is left alone until the location changes again
//   - back in the user's own country (Windows region) their original value
//     returns — the one they chose, not a guess from the location services
//   - the original is saved before the first change and put back when the
//     option is turned off (if the value is still the one IPTray set), from
//     the menu, on Exit and on uninstall

import "strings"

// followWant is the value the setting should have now ("" = leave it).
// target is the value for the location (from tzTarget / localeTarget).
func followWant(info Info, homeRegion, original, current, target string) string {
	if !info.known() {
		return ""
	}
	if homeRegion != "" && strings.EqualFold(info.CountryCode, homeRegion) {
		if original != "" {
			return original
		}
		return current // never changed: what is set now is the user's own
	}
	return target
}

// followSyncer decides when to change a setting (see the rules above).
type followSyncer struct {
	cand      string // target seen on the last check
	applied   string // last target acted on
	immediate bool   // the next target needs no second sighting (user just turned it on)
}

// next returns the value to set now, or "" for nothing to do.
func (s *followSyncer) next(target, current string, same func(a, b string) bool) string {
	if target == "" {
		s.cand = "" // unknown location: start over
		return ""
	}
	if !same(target, s.cand) && !s.immediate {
		s.cand = target
		return ""
	}
	s.cand, s.immediate = target, false
	if s.applied != "" && same(target, s.applied) {
		return ""
	}
	s.applied = target
	if same(target, current) {
		return ""
	}
	return target
}

// reset forgets what was applied; immediate: act on the very next result.
func (s *followSyncer) reset(immediate bool) { *s = followSyncer{immediate: immediate} }

// restoreOnOff: the option is off and a backup exists. Put the original back
// only if the setting still has the value IPTray set (otherwise the user has
// chosen one themselves since). The backup is dropped either way.
func restoreOnOff(original, applied, current string, same func(a, b string) bool) bool {
	return original != "" && applied != "" && current != "" &&
		same(current, applied) && !same(current, original)
}

// ---------- date & number formats ----------

// localeCandidates are the Windows locale names to try for a country, best
// first, e.g. "fr-FR"; "sr-RS" then "sr-Cyrl-RS". Windows decides which exist.
func localeCandidates(country string) []string {
	cc := strings.ToUpper(country)
	if !isCountryCode(cc) {
		return nil
	}
	ls, ok := countryLanguage[cc]
	if !ok {
		ls = "en_Latn" // CLDR: a country without an entry uses English
	}
	lang, script, _ := strings.Cut(ls, "_")
	out := []string{lang + "-" + cc}
	if script != "" {
		out = append(out, lang+"-"+script+"-"+cc)
	}
	return out
}

// validLocaleName: only plain BCP-47 names ("fr-FR", "sr-Latn-RS") are ever
// passed to Windows tools.
// An alternate sort may follow after "_" (letters only), as Windows stores
// it: "es-ES_tradnl", "de-DE_phoneb".
func validLocaleName(s string) bool {
	if base, sort, ok := strings.Cut(s, "_"); ok {
		if len(sort) < 1 || len(sort) > 10 {
			return false
		}
		for _, c := range sort {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z') {
				return false
			}
		}
		s = base
	}
	if len(s) < 2 || len(s) > 20 {
		return false
	}
	for i, c := range s {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '-' && i > 0 && i < len(s)-1 && s[i-1] != '-':
		default:
			return false
		}
	}
	return true
}

func sameLocale(a, b string) bool { return strings.EqualFold(a, b) }
