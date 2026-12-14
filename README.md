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
- **Time zone follows IP** *(optional, off by default)*: switch your VPN to Paris and the Windows clock moves to Paris time; back home (your Windows region) your own time zone returns. Your original time zone is saved first and restored when you turn the option off, exit or uninstall. The menu also shows the local time at the IP's location.
- **Quiet notifications**: a toast only when the country really changes (confirmed on two checks), none for ISPs that rotate your IP.
- Dark-mode menu, high-DPI icons, offline state, diagnose report, per-user installer (no admin rights), starts with Windows.

## Install

Download `IPTray-Setup-*.zip` from [Releases](../../releases), extract it and run `IPTray-Setup.exe`. The installer speaks English, or Persian when Windows' display language is Persian. The app's menu is in English.

The binaries are not code-signed, so Windows SmartScreen may warn: click **More info → Run anyway**. SHA-256 checksums are in `SHA256SUMS.txt` in every release.

A portable `IPTray.exe` is also attached to each release.

Uninstall: *Settings → Apps → Installed apps → IPTray → Uninstall*.

## Settings

Tray menu → **Settings (iptray.ini)…** — changes apply as soon as you save.

| Key | Default | Meaning |
|---|---|---|
| `interval` | `10` | seconds between regular checks (min 3) |
| `method` | `system` | `system` = Windows network settings (like the browser); `builtin` = own client |
| `proxy` | *(empty)* | force a proxy, e.g. `socks5://127.0.0.1:10808` |
| `notify` | `country` | `country`, `ip` or `off` |
| `ipcheck` | *(defaults)* | `https://` IP-check site(s); first is preferred |
| `override` | — | correct a country, by network number `AS64500=IR,Iran` or range `203.0.113.0/24=IR,Iran` (the "Wrong country?" menu writes these) |
| `timezone` | `off` | `on` = set the Windows time zone from the IP's location (also the menu item **Time zone follows IP**) |

If IPTray shows a different IP than a website, use **Diagnose…** in the menu: it writes a report showing what every site sees through every route (and what your PAC script does).

### Time zone follows IP

Turn it on with the menu item **Time zone follows IP**. IPTray then sets the Windows time zone (with `tzutil`, no admin rights) to the time zone the location services report for your IP — only after the new location was seen on two checks in a row, so switching servers doesn't make the clock jump. It changes the time zone once per new location: if you pick another one by hand, IPTray leaves it alone until your location changes.

- **Back home** — when the IP is in your Windows region's country — the time zone you had before returns.
- **Undo**: turn the option off, use **Restore my time zone** in the menu, exit IPTray or uninstall it: your saved time zone is put back (unless you have chosen another one yourself since).
- If Windows' *Set time zone automatically* is on, it may change the time zone back; the menu warns about this.
- If your own connection is shown in the wrong country, fix that first with **Wrong country?** — otherwise the clock would follow the wrong country too.
- Countries with several time zones (US, Russia, …) use the time zone the services report for the city; if none is reported, the clock is left alone.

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

IPTray sends your public IP to the IP-check site and the three geolocation services above (HTTPS only). Nothing else is collected or sent. With **Time zone follows IP**, your original time zone is stored in `HKCU\Software\IPTray` (removed by the uninstaller).

## License

[MIT](LICENSE)
