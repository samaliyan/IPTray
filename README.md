# IPTray

A tiny Windows tray app that shows your **public IP and country right next to the clock** — so you can see at a glance whether your VPN is on, without visiting "what is my IP" sites.

[فارسی](README.fa.md)

![platform](https://img.shields.io/badge/platform-Windows%2010%20%7C%2011-blue) ![license](https://img.shields.io/badge/license-MIT-green)

## Features

- **Country badge in the tray** (e.g. `DE`, `NL`, `IR`), a distinct colour per country; hover for IP, city and ISP.
- **Sees what your browser sees**: checks through Windows' own network settings (WinINet), so system proxies and PAC scripts set by VPN apps (Happ, v2rayN, Nekoray, …) are followed exactly like in Edge/Chrome. TUN mode works too.
- **Reacts instantly** to VPN / proxy / network changes (registry + network-change notifications), plus a regular check (default every 10 s).
- **Reliable IP**: asks two IP-check sites at once and, if they disagree, all of them — the majority wins (some ISPs route different destinations through different countries).
- **Reliable location**: asks three services (ipinfo.io, ipwho.is, ipapi.co) over HTTPS and takes the majority.
- **"Wrong country?" correction**: some ISPs use addresses that every database places in another country (e.g. Iranian connections exiting through an Azerbaijani network). One click in the menu marks that network as your real country; undo any time.
- **IPv6 leak hint**: a yellow stripe on the badge when your IPv6 address is in a different country than your IPv4.
- **Follow my location** *(optional, off by default)*: switch your VPN to Paris and the Windows clock moves to Paris time — and, if you like, the date, time & number formats become French too. Back home (your Windows region) your own settings return. They are saved first (formats including your customisations) and restored when you turn the option off, exit or uninstall.
- **Settings window**: every option in one place, checked before it is saved.
- **Quiet notifications**: a toast only when the country really changes (confirmed on two checks), none for ISPs that rotate your IP.
- Dark-mode menu, high-DPI icons, offline state, diagnose report, per-user installer (no admin rights), starts with Windows.

## Install

Download `IPTray-Setup-*.zip` from [Releases](../../releases), extract it and run `IPTray-Setup.exe`. The installer speaks English, or Persian when Windows' display language is Persian. The app's menu is in English.

The binaries are not code-signed, so Windows SmartScreen may warn: click **More info → Run anyway**. SHA-256 checksums are in `SHA256SUMS.txt` in every release.

A portable `IPTray.exe` is also attached to each release.

Uninstall: *Settings → Apps → Installed apps → IPTray → Uninstall*.

## The menu

Click the tray icon:

- **At the top**: your IP (click to copy), city and country, ISP — and a ⚠ line only when something needs attention (offline, IPv6 leak, fallback route). When the clock at the IP's location differs from yours, its local time is shown too.
- **Wrong country?** and **Refresh now**.
- **Follow my location**: switch *Time zone* and *Date & number formats* on or off; see what is set now; **Restore my settings**.
- **Details**: how the IP was checked, which services answered, the Windows proxy, *Open ipinfo.io in browser* and **Diagnose…** (a report of what every site sees through every route).
- **Settings…**

## Settings

**Settings…** opens a window with everything: start with Windows, how often to check, when to notify, the two *Follow my location* options and, under *Advanced*, how the IP is checked, a forced proxy, your own IP-check sites and country corrections. Values are checked before saving; a mistake is pointed out and the cursor put on it. `IPTray.exe --settings` opens the window directly.

The settings are kept in `iptray.ini` next to the exe (the window's **Open settings file…** opens it; edits there are picked up as soon as you save):

| Key | Default | Meaning |
|---|---|---|
| `interval` | `10` | seconds between regular checks (3–3600) |
| `method` | `system` | `system` = Windows network settings (like the browser); `builtin` = own client |
| `proxy` | *(empty)* | force a proxy, e.g. `socks5://127.0.0.1:10808` |
| `notify` | `country` | `country`, `ip` or `off` |
| `ipcheck` | *(defaults)* | `https://` IP-check site(s); first is preferred |
| `override` | — | correct a country, by network number `AS64500=IR,Iran` or range `203.0.113.0/24=IR,Iran` |
| `timezone` | `off` | `on` = the Windows time zone follows the IP |
| `dateformat` | `off` | `on` = the date, time & number formats follow the IP |

## Follow my location

Turn on *Time zone*, *Date & number formats* or both (menu **Follow my location** or the Settings window).

- **Time zone** is set with `tzutil` to the zone the location services report for your IP. Countries with several zones (US, Russia, …) use the reported city's zone; if none is reported, the clock is left alone.
- **Date & number formats** ("Regional format") become those of the IP's country. Only the formats change — not the display language, the keyboard or your Windows region.

The same rules for both:

- A change happens only after the new location was seen on two checks in a row, so switching servers doesn't make things jump; no admin rights are needed.
- **Back home** — when the IP is in your Windows region's country — your own settings return.
- They are saved before the first change — formats with everything you customised (e.g. a Persian calendar or your own short-date format) — and put back when you turn the option off, choose **Restore my settings**, exit IPTray or uninstall it (unless you have changed them yourself since).
- IPTray changes a setting once per new location: if you pick another value by hand, it is left alone until your location changes.
- If Windows' *Set time zone automatically* is on, it may change the time zone back; the menu warns about this.
- If your own connection is shown in the wrong country, fix that first with **Wrong country?** — otherwise your settings would follow the wrong country too.

## Build from source

Requires [Go](https://go.dev/dl/) 1.22+.

```bat
build.bat
```

or, cross-compiling from Linux/macOS:

```sh
./build.sh
```

Output: `IPTray.exe` (portable) and `IPTray-Setup.exe` (installer). Tests: `go test ./...`

The version lives in `version.go`, `setup/version.go` and the two `versioninfo.json` files (a test checks they match). After changing `versioninfo.json`, regenerate the resources with [goversioninfo](https://github.com/josephspurrier/goversioninfo):

```sh
goversioninfo -64 -o rsrc_windows_amd64.syso versioninfo.json
cd setup && goversioninfo -64 -o rsrc_windows_amd64.syso versioninfo.json
```

Releases are built by GitHub Actions when a tag like `v2.4.1` is pushed.

## Privacy

IPTray sends your public IP to the IP-check site and the three geolocation services above (HTTPS only). Nothing else is collected or sent. With **Follow my location**, your original time zone and formats are stored in `HKCU\Software\IPTray` (removed by the uninstaller).

## License

[MIT](LICENSE)
