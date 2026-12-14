//go:build windows

package main

// The Settings window: a native dialog built in memory (no resource file),
// modeless, one at a time. Values are checked by settingsForm.validate and
// written to iptray.ini, which stays the place the settings are kept.

import (
	"os"
	"strings"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	wmCtlColorStatic                      = 0x0138
	colorBtnFace, colorGrayText           = 15, 17
	wmInitDialog, wmSetIcon, wmNextDlgCtl = 0x0110, 0x0080, 0x0028
	bmGetCheck, bmSetCheck                = 0x00F0, 0x00F1
	cbAddString, cbSetCurSel, cbGetCurSel = 0x0143, 0x014E, 0x0147
	emSetSel, emSetCueBanner              = 0x00B1, 0x1501
	swShow                                = 5
)

var (
	pCreateDialogIndirectParamW = user32.NewProc("CreateDialogIndirectParamW")
	pIsDialogMessageW           = user32.NewProc("IsDialogMessageW")
	pGetDlgItem                 = user32.NewProc("GetDlgItem")
	pSetDlgItemTextW            = user32.NewProc("SetDlgItemTextW")
	pSendDlgItemMessageW        = user32.NewProc("SendDlgItemMessageW")
	pGetWindowTextLengthW       = user32.NewProc("GetWindowTextLengthW")
	pGetWindowTextW             = user32.NewProc("GetWindowTextW")
	pShowWindow                 = user32.NewProc("ShowWindow")
	pSendMessageW               = user32.NewProc("SendMessageW")
	pExtractIconExW             = shell32.NewProc("ExtractIconExW")
	pGetDlgCtrlID               = user32.NewProc("GetDlgCtrlID")
	pGetSysColor                = user32.NewProc("GetSysColor")
	pGetSysColorBrush           = user32.NewProc("GetSysColorBrush")
	pSetTextColor               = gdi32.NewProc("SetTextColor")
	pSetBkColor                 = gdi32.NewProc("SetBkColor")

	settingsDlg     windows.Handle // the open Settings window (0 = none)
	settingsDlgProc = windows.NewCallback(settingsProc)
	settingsIcons   [2]windows.Handle
)

// ---- open / close ----

// openSettings shows the Settings window, or brings it to the front.
func openSettings() {
	if settingsDlg != 0 {
		pShowWindow.Call(uintptr(settingsDlg), 9 /*SW_RESTORE*/)
		pSetForegroundWindow.Call(uintptr(settingsDlg))
		return
	}
	reloadConfigIfChanged()
	tmpl := buildDialog(appName+" Settings", settingsW, settingsH, settingsLayout())
	var hInst windows.Handle
	windows.GetModuleHandleEx(0, nil, &hInst)
	h, _, e := pCreateDialogIndirectParamW.Call(uintptr(hInst), uintptr(unsafe.Pointer(&tmpl[0])), 0, settingsDlgProc, 0)
	if h == 0 {
		showBalloon("Can't open Settings", e.Error())
		return
	}
	settingsDlg = windows.Handle(h)
	pShowWindow.Call(h, swShow)
	pSetForegroundWindow.Call(h)
}

// openSettingsFix opens Settings with a new correction line for target
// ("AS29049=") ready for the country to be typed in.
func openSettingsFix(target string) {
	openSettings()
	if settingsDlg == 0 || target == "" {
		return
	}
	h := settingsDlg
	text := getText(h, idsOverrides)
	if text != "" && !strings.HasSuffix(text, "\n") {
		text += "\r\n"
	}
	text += target + "="
	setText(h, idsOverrides, text)
	modalBox(uintptr(h), "Type the right country after the = sign, as a 2-letter code and a name, e.g.\n\n"+
		target+"=IR,Iran\n\nOnly do this while your VPN is OFF. Then click Save.", appName+" Settings", 0x40)
	if c, _, _ := pGetDlgItem.Call(uintptr(h), idsOverrides); c != 0 {
		pSendMessageW.Call(uintptr(h), wmNextDlgCtl, c, 1)
		n := uintptr(len(utf16.Encode([]rune(text))))
		pSendMessageW.Call(c, emSetSel, n, n)
	}
}

func closeSettings() {
	if settingsDlg != 0 {
		pDestroyWindow.Call(uintptr(settingsDlg))
		settingsDlg = 0
	}
}

// settingsMessage lets the Settings window handle Tab, Enter and Esc
// (called by the message loop). Reports whether the message was used.
func settingsMessage(msg *MSG) bool {
	if settingsDlg == 0 {
		return false
	}
	r, _, _ := pIsDialogMessageW.Call(uintptr(settingsDlg), uintptr(unsafe.Pointer(msg)))
	return r != 0
}

// ---- the dialog procedure ----

func settingsProc(h windows.Handle, msg uint32, wParam, lParam uintptr) uintptr {
	switch msg {
	case wmInitDialog:
		settingsDlg = h
		settingsInit(h)
		return 1
	case WM_COMMAND:
		if wParam>>16 != 0 { // only clicks (BN_CLICKED = 0), Enter and Esc
			return 0
		}
		switch uint16(wParam) {
		case idOK:
			if settingsSave(h) {
				closeSettings()
			}
		case idCancel:
			closeSettings()
		case idsOpenFile:
			if settingsRead(h).edited(settingsOrig) {
				switch modalBox(uintptr(h), "Save your changes first?", appName+" Settings", 0x03|0x20 /*YESNOCANCEL|QUESTION*/) {
				case 6: // Yes
					if !settingsSave(h) {
						return 1
					}
				case 7: // No
				default:
					return 1
				}
			}
			closeSettings()
			openSettingsFile()
		}
		return 1
	case WM_CLOSE:
		closeSettings()
		return 1
	case wmCtlColorStatic:
		// hints and the note under "Follow my location" in the grey text colour
		id, _, _ := pGetDlgCtrlID.Call(lParam)
		if id == idsHint || id == idsFollowNote {
			col, _, _ := pGetSysColor.Call(colorGrayText)
			pSetTextColor.Call(wParam, col)
			bg, _, _ := pGetSysColor.Call(colorBtnFace)
			pSetBkColor.Call(wParam, bg)
			br, _, _ := pGetSysColorBrush.Call(colorBtnFace)
			return br
		}
	}
	return 0
}

func settingsInit(h windows.Handle) {
	if settingsIcons[0] == 0 {
		if exe, err := os.Executable(); err == nil {
			pExtractIconExW.Call(uintptr(unsafe.Pointer(utf16ptr(exe))), 0,
				uintptr(unsafe.Pointer(&settingsIcons[1])), uintptr(unsafe.Pointer(&settingsIcons[0])), 1)
		}
	}
	for i, ic := range settingsIcons { // 0 = small, 1 = big
		if ic != 0 {
			pSendMessageW.Call(uintptr(h), wmSetIcon, uintptr(i), uintptr(ic))
		}
	}
	ini := ""
	if b, err := os.ReadFile(configPath()); err == nil {
		ini = decodeIni(b)
	}
	f := formFromConfig(getCfg(), ini)
	settingsOrig = f
	setCheck(h, idsStartup, startupEnabled())
	setText(h, idsInterval, f.Interval)
	fillCombo(h, idsNotify, notifyChoices, f.Notify)
	setCheck(h, idsTimeZone, f.TimeZone)
	setCheck(h, idsDateFormat, f.DateFormat)
	setText(h, idsFollowNote, followNote())
	fillCombo(h, idsMethod, methodChoices, f.Method)
	setText(h, idsProxy, f.Proxy)
	cue(h, idsProxy, "empty = like Windows, e.g. socks5://127.0.0.1:10808")
	setText(h, idsIPCheck, f.IPCheck)
	setText(h, idsOverrides, f.Overrides)
}

// settingsRefreshNote updates the note when a change or failure happened
// while the window is open.
func settingsRefreshNote() {
	if settingsDlg != 0 {
		setText(settingsDlg, idsFollowNote, followNote())
	}
}

// followNote is the text under the "Follow my location" options.
func followNote() string {
	home := "not set in Windows, so IPTray can't tell when you are home"
	if r := windowsRegion(); r != "" {
		home = countryName(r) + " (your Windows region)"
	}
	lines := []string{"Home: " + home + ".",
		"Your own settings are saved first and come back at home, when an option is turned off, on Exit and uninstall."}
	for _, f := range followers {
		if f.info().err != "" { // one line: the details are in the menu
			lines = append(lines, "⚠ A change didn't work – see Follow my location in the menu.")
			break
		}
	}
	if tzAutoOn() && getCfg().TimeZone {
		lines = append(lines, "⚠ Windows sets the time zone automatically and may change it back.")
	}
	return strings.Join(lines, "\r\n")
}

// settingsOrig is what the window showed when it opened.
var settingsOrig settingsForm

// settingsRead is what the window shows now.
func settingsRead(h windows.Handle) settingsForm {
	return settingsForm{
		Interval:   getText(h, idsInterval),
		Method:     methodChoices[comboIndex(h, idsMethod, len(methodChoices))].value,
		Proxy:      getText(h, idsProxy),
		Notify:     notifyChoices[comboIndex(h, idsNotify, len(notifyChoices))].value,
		TimeZone:   getCheck(h, idsTimeZone),
		DateFormat: getCheck(h, idsDateFormat),
		IPCheck:    getText(h, idsIPCheck),
		Overrides:  getText(h, idsOverrides),
	}
}

func settingsSave(h windows.Handle) bool {
	old := getCfg()
	f := settingsRead(h)
	if field, problem := f.validate(settingsOrig); problem != "" {
		modalBox(uintptr(h), problem, appName+" Settings", 0x30 /*MB_ICONWARNING*/)
		id := map[formField]uint16{fieldInterval: idsInterval, fieldProxy: idsProxy, fieldIPCheck: idsIPCheck, fieldOverrides: idsOverrides}[field]
		if c, _, _ := pGetDlgItem.Call(uintptr(h), uintptr(id)); c != 0 {
			pSendMessageW.Call(uintptr(h), wmNextDlgCtl, c, 1)
			pSendMessageW.Call(c, emSetSel, 0, ^uintptr(0))
		}
		return false
	}
	if err := editConfig(func(ini string) string { return f.apply(ini, settingsOrig) }); err != nil {
		modalBox(uintptr(h), "The settings could not be saved:\n"+err.Error()+"\n\n"+configPath(),
			appName+" Settings", 0x10 /*MB_ICONERROR*/)
		return false
	}
	if on := getCheck(h, idsStartup); on != startupEnabled() {
		if err := setStartup(on); err != nil {
			showBalloon("Can't change the startup setting", err.Error())
		}
	}
	reloadConfigIfChanged()
	settingsApplied(old, getCfg())
	return true
}

// settingsApplied reacts to saved settings (also used by the menu toggles).
func settingsApplied(old, now Config) {
	if old.TimeZone != now.TimeZone || old.DateFormat != now.DateFormat {
		followRetry(func(f *follower) bool { return f.enabled(old) != f.enabled(now) })
	}
	if overridesText(old) != overridesText(now) {
		// the user corrected (or uncorrected) a network, they didn't move
		st.mu.Lock()
		info := st.info
		st.mu.Unlock()
		_, corrected := now.overrideFor(info)
		notif.rebase(corrected)
	}
	wakeFetch()
}

func overridesText(c Config) string {
	var s []string
	for _, o := range c.Overrides {
		s = append(s, o.String())
	}
	return strings.Join(s, "\n")
}

// openSettingsFile opens iptray.ini in the editor (Settings → "Open settings file…").
func openSettingsFile() {
	reloadConfigIfChanged() // creates the file if it's missing
	if _, err := os.Stat(configPath()); err != nil {
		modalBox(uintptr(hwnd), "Can't create the settings file:\n"+configPath()+
			"\n\nThe folder is probably read-only. Install IPTray with IPTray-Setup.exe or move it to a writable folder.",
			appName, 0x30)
		return
	}
	openURL(configPath())
}

// ---- control helpers ----

func setText(h windows.Handle, id uint16, s string) {
	pSetDlgItemTextW.Call(uintptr(h), uintptr(id), uintptr(unsafe.Pointer(utf16ptr(s))))
}

func getText(h windows.Handle, id uint16) string {
	c, _, _ := pGetDlgItem.Call(uintptr(h), uintptr(id))
	if c == 0 {
		return ""
	}
	n, _, _ := pGetWindowTextLengthW.Call(c)
	buf := make([]uint16, n+1)
	pGetWindowTextW.Call(c, uintptr(unsafe.Pointer(&buf[0])), n+1)
	return windows.UTF16ToString(buf)
}

func setCheck(h windows.Handle, id uint16, on bool) {
	v := uintptr(0)
	if on {
		v = 1
	}
	pSendDlgItemMessageW.Call(uintptr(h), uintptr(id), bmSetCheck, v, 0)
}

func getCheck(h windows.Handle, id uint16) bool {
	r, _, _ := pSendDlgItemMessageW.Call(uintptr(h), uintptr(id), bmGetCheck, 0, 0)
	return r == 1
}

func fillCombo(h windows.Handle, id uint16, cs []choice, value string) {
	for _, c := range cs {
		pSendDlgItemMessageW.Call(uintptr(h), uintptr(id), cbAddString, 0, uintptr(unsafe.Pointer(utf16ptr(c.label))))
	}
	pSendDlgItemMessageW.Call(uintptr(h), uintptr(id), cbSetCurSel, uintptr(choiceIndex(cs, value)), 0)
}

func comboIndex(h windows.Handle, id uint16, n int) int {
	r, _, _ := pSendDlgItemMessageW.Call(uintptr(h), uintptr(id), cbGetCurSel, 0, 0)
	if i := int(int32(r)); i >= 0 && i < n {
		return i
	}
	return 0
}

func cue(h windows.Handle, id uint16, s string) {
	pSendDlgItemMessageW.Call(uintptr(h), uintptr(id), emSetCueBanner, 1, uintptr(unsafe.Pointer(utf16ptr(s))))
}
