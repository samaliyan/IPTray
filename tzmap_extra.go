package main

// Additions to the CLDR tables in tzmap.go (which stays as generated):
// older IANA names that location services still report, resolved through
// their current name, and a main zone for countries CLDR leaves without one.

var tzAliases = map[string]string{
	"Europe/Uzhgorod":     "Europe/Kyiv",
	"Europe/Zaporozhye":   "Europe/Kyiv",
	"Asia/Choibalsan":     "Asia/Ulaanbaatar",
	"America/Nipigon":     "America/Toronto",
	"America/Thunder_Bay": "America/Toronto",
	"America/Rainy_River": "America/Winnipeg",
	"America/Yellowknife": "America/Edmonton",
	"America/Pangnirtung": "America/Iqaluit",
	"America/Atikokan":    "America/Panama",
	"Asia/Chongqing":      "Asia/Shanghai",
	"Asia/Chungking":      "Asia/Shanghai",
	"Asia/Harbin":         "Asia/Shanghai",
	"Asia/Kashgar":        "Asia/Urumqi",
	"Asia/Dacca":          "Asia/Dhaka",
	"Europe/Nicosia":      "Asia/Nicosia",
}

var extraCountryZones = map[string]string{
	"UA": "FLE Standard Time", // CLDR lists Simferopol first
}

func init() {
	for alias, canon := range tzAliases {
		if _, ok := ianaToWindows[alias]; !ok && ianaToWindows[canon] != "" {
			ianaToWindows[alias] = ianaToWindows[canon]
		}
	}
	for cc, z := range extraCountryZones {
		if countryWindowsZone[cc] == "" {
			countryWindowsZone[cc] = z
		}
	}
}
