# Changelog

## 2.3.1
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
