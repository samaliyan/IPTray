# UX review and redesign (2.6.0)

A review of IPTray 2.5.0 as a user meets it — the tray icon, its menu, the
settings and the toasts — and what 2.6.0 changes, with the reasons.

## Findings in 2.5.0

| # | Where | Problem | Severity |
|---|---|---|---|
| 1 | Menu | Up to 12 greyed-out lines (route, data sources, proxy, PAC, sites that disagreed, …) between the IP and the first action. Grey menu items read as *disabled*, and technical detail buries the one answer people open the menu for: *which country am I in?* | High |
| 2 | Settings | All settings are in a text file. A typo is silently ignored (e.g. `interval=1O`), and nothing tells the user why. Non-technical users don't edit `.ini` files. | High |
| 3 | Menu | Warnings (offline, IPv6 leak, fallback route) look exactly like the technical notes around them. | Medium |
| 4 | Menu | "Run at Windows startup" is a once-per-install choice taking a permanent menu slot. | Low |
| 5 | Menu | "Wrong country? → Another country…" appended a commented template to the ini file and opened Notepad: the user had to find the line, remove a `;`, and replace `XX` and a placeholder name. | Medium |
| 6 | Menu | "Time zone follows IP" and its status/restore lines are four top-level items for one optional feature; a second such feature would double that. | Medium |
| 7 | Menu | "Time there" is shown even when it is the same as the PC's own clock. | Low |
| 8 | Toasts | A time zone toast right after a location toast replaced it (fixed in 2.5.0 by merging). | — |

## Changes in 2.6.0

**Menu: status first, detail on demand** (findings 1, 3, 4, 6, 7)

```
IPTray 2.6.0
────────────
IP:  185.220.101.4                 Copy      ← bold, default
Frankfurt am Main, Hesse, Germany  Copy all
Hetzner Online GmbH
⚠ IPv6 shows Iran – IPv6 may bypass the VPN   ← only when true
Time there: 13:32 (UTC+01:00, Europe/Berlin)  ← only when it differs
────────────
Wrong country?            ▸
Refresh now
────────────
Follow my location        ▸   ✓ Time zone
                              ✓ Date & number formats
                              ─────
                              Time zone: (UTC+01:00) Amsterdam, Berlin, …
                              Formats: German (Germany)
                              ─────
                              Restore my settings
Details                   ▸   Checked 4s ago · Via … · Location data … ·
                              Windows proxy … · Open ipinfo.io · Diagnose…
Settings…
────────────
Exit
```

- The top block answers "where am I" in two lines; anything after it is
  either an action or a ⚠ warning that only appears when it applies.
- Technical lines moved, unchanged, into **Details** (with Diagnose).
- Both "follow" options share one submenu with their current state and a
  single **Restore my settings**; a ⚠ is added to the submenu title when one
  of them has a problem, so it is visible without opening it.
- "Run at Windows startup" moved to Settings.

**Settings window** (findings 2, 5)

- A native dialog (no extra runtime, follows the system font and DPI) with
  three groups: *General*, *Follow my location*, *Advanced*.
- Every field is validated with the same parser the app uses for the file;
  a mistake is explained and the cursor placed on it. Nothing invalid can be
  saved, and an invalid `proxy=` from the file is shown so it can be fixed.
- Multi-line fields carry a hint line ("one per line, empty = default").
- `iptray.ini` stays the storage (comments and unknown lines are kept), so
  existing setups, scripts and the "edit by hand" path keep working.
- "Another country…" opens the window with `AS…=` ready and the cursor after
  it, plus a one-line explanation, instead of a commented template in Notepad.
- `IPTray.exe --settings` opens it directly (also into a running instance).

## Engineering

- The rules of "follow my location" are written once (`follow.go`, pure and
  unit-tested) and used by both settings through a small `follower`
  interface (`follow_windows.go`); time zone and formats only supply
  read / set / restore.
- Slow changes (PowerShell for formats) never run on the UI thread; the menu
  reads state through a separate lock so it never waits for them.
- The dialog layout is portable code with a test that rejects overlaps,
  out-of-window controls and duplicate IDs.

## Not done (recommended next)

- **Persian UI.** The installer speaks Persian but the app does not; most
  users read the Persian README. Localising the menu, toasts and the Settings
  window (RTL layout) is the largest remaining UX gain.
- **Dark Settings window.** The menu follows the Windows theme; the dialog
  uses the classic light controls.
