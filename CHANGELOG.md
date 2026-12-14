# Changelog

## 2.6.0
- **Date, time & number formats follow IP** (optional, off by default): the Windows regional format becomes that of the IP's country, e.g. French on a French server. Only the formats change — not the display language, keyboard or Windows region. Your own formats are saved first, including customisations such as a Persian calendar or a custom short date, and restored exactly (home again, option off, **Turn off and put my own back**, Exit, uninstall). `dateformat=on` in iptray.ini.
- **Settings window** (menu **Settings…**, or `IPTray.exe --settings`): every option in one place, validated before saving with the cursor put on any mistake. iptray.ini is still where settings are kept; comments and unknown lines stay.
- **Redesigned menu**: the IP, location and ISP at the top, ⚠ warnings only when they apply and clickable (check again, diagnostics, Settings), plain wording ("No connection – last checked 2 min ago" instead of raw errors), technical lines and the version in **Details**, keyboard letters on every item, "&" in ISP names shown correctly. **Follow my location** shows your home country and your own values, asks before turning an option on, and offers **Turn off and put my own back**. "Run at Windows startup" moved to Settings. "Time there" is shown only when it differs from your clock.
- **Wrong country?** offers the one-click "It's really <home>" only when no proxy is set in Windows (with the VPN on it would hide the VPN), and reminds you to use it with the VPN off.
- Tray icon: an unknown location shows a grey "?" instead of a country-like "??"; a settings mistake is shown as such, not as "No connection".
- **Wrong country? → Another country…** opens Settings with the correction ready to complete instead of a template in Notepad.
- `proxy=` without a port is rejected for SOCKS proxies (it could never work); the interval is limited to 3–3600 seconds in the Settings window.
- Design notes: docs/ux-review.md.
- **From an independent audit** (six reviewers; details in docs/ux-review.md):
  - Follow my location: turning an option off in iptray.ini, or starting with it off and a backup left over, now restores; a value you set at home is never replaced by an older saved one; a change interrupted by shutdown, a kill or an update still restores the original (it is recorded before it is made); failures show a warning toast; a saved value this Windows no longer knows is dropped with a note; zones Windows lacks fall back to the country's main zone; more IANA aliases and a zone for Ukraine.
  - tzutil and PowerShell have time limits and are ended with IPTray, so a stuck tool can't freeze checks or Exit; Exit removes the icon at once and restores in the background.
  - Settings window: writes only what you changed (a menu change made meanwhile is kept), shows and keeps lines it can't use, asks before discarding edits, hints under the fields, room for warnings, keyboard letters and screen-reader names.
  - Location answers are checked (two-letter country code) and cleaned (length, control characters): a huge or malformed answer could freeze or crash IPTray. No direct fallback when Windows auto-detects a proxy (WPAD). Redirects must stay on HTTPS. Proxy passwords are hidden in the menu and the diagnostics report.
  - iptray.ini: `interval` limited to 3–3600 also in the file; very long lines and old Mac line endings no longer cut the file short; a file being replaced by an editor is not taken for "no file".
  - Toasts that arrive while a dialog is open are shown when it closes (none are lost); the uninstaller reports a restore it couldn't make, removes all of IPTray's registry state and runs system tools by full path.

## 2.5.0
- **Time zone follows IP** (optional, off by default; menu item or `timezone=on` in iptray.ini): the Windows time zone is set to the one of your IP's location, e.g. Paris time on a Paris VPN server. Changed only after the new location is seen on two checks in a row, and only once per location, so a time zone you pick by hand isn't overridden. Back in your own country (Windows region) your original time zone returns; it is also restored when the option is turned off, from the menu (**Restore my time zone**), on Exit and on uninstall. Uses `tzutil`, no admin rights. Warns when Windows' "Set time zone automatically" may undo it.
- The menu shows the local time at the IP's location ("Time there: 14:32 (UTC+01:00, Europe/Paris)").
- Location lookups now also read the time zone the services report (taken only from services that agree on the country).

## 2.4.2
- Offline is now unmistakable: the light badge is crossed out with a red line.
- Germany (DE) is black with a light edge instead of grey, so it can't be confused with the offline or "checking" badges.
- Russia (RU) is ochre instead of slate grey for the same reason.

## 2.4.1
- The IP is no longer taken from a single site: two sites are asked at once, and if they disagree, all of them, and the majority wins. Fixes a wrong country (e.g. Azerbaijan instead of Iran) on ISPs that route traffic for some destinations through another country's network. Sites that disagreed are listed in the menu.

## 2.4.0
- **"Wrong country?" menu**: some ISPs use addresses that every location database places in another country (for example Iranian connections that exit through an Azerbaijani network). One click corrects the whole network (by its AS number) to the country of your Windows region; it can be undone from the same menu. A confirmation reminds you to do this only with the VPN off.
- Overrides can target a network number (`override=AS64500=IR,Iran`) as well as an address range.
- Settings file: never reset to defaults when it is temporarily locked; written atomically; UTF-16 files are read; edits are picked up immediately (also on FAT32).
- No "Location changed" toast after your own correction; no false IPv6 warning when only IPv4 was corrected.
- Errors when saving settings or changing autostart are now shown.

## 2.3.1
- Installer/uninstaller dialogs in English, or Persian when Windows is set to Persian.
- IPv6 test uses its own connection; WinINet rejects responses without a status code.
- Diagnose ignores non-IP answers (e.g. captive portals); report written to %TEMP% if the exe folder is read-only.
- Surrogate-safe text truncation in tooltips and notifications.
- Broken settings (invalid `proxy=`) no longer retried every 5 s; re-checked when iptray.ini changes.
- Fails visibly if the single-instance check can't be set up.

## 2.3.0
- Background IPv6 leak test with a yellow warning stripe.
- Remembers the last working IP-check site; "rechecking…" hint after network changes.
- Full ISO 3166 country names; clearer badge colours; outlined offline badge.
- Menu opens beside the tray icon when IPTray is launched again.
- Installer refuses "Run as a different administrator"; reports if the app didn't start.

## 2.2.0
- Instant re-check on proxy/network changes (registry and network notifications), rate-limited.
- Country-change toasts only after two consistent checks.
- Per-network geolocation backoff; straight-alpha icons; `Diagnose…` runs in parallel.

## 2.1.0
- Checks through WinINet (same proxy/PAC settings as the browser); no silent direct fallback with PAC.
- HTTPS-only geolocation, dark-mode menu, DPI-correct icons, version shown in the menu and exe properties.
- Per-user installer with Start-menu shortcut, autostart and uninstaller.

## 1.x
- First versions: tray badge, tooltip, notifications, iptray.ini.
