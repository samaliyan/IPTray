package main

// The Settings window's layout as an in-memory dialog template. Portable
// (no Windows calls), so tests can check it: no overlaps, everything inside
// the window, unique IDs.

import (
	"encoding/binary"
	"unicode/utf16"
)

const (
	idsStartup    = 1001
	idsInterval   = 1002
	idsNotify     = 1003
	idsTimeZone   = 1004
	idsDateFormat = 1005
	idsMethod     = 1006
	idsProxy      = 1007
	idsIPCheck    = 1008
	idsOverrides  = 1009
	idsOpenFile   = 1010
	idsFollowNote = 1011
	idOK          = 1
	idCancel      = 2
	idsHint       = 1012 // the hints under labels (several; only used for their colour)

	wsChild, wsVisible, wsTabStop, wsGroup = 0x40000000, 0x10000000, 0x00010000, 0x00020000
	wsPopup, wsCaption, wsSysMenu          = 0x80000000, 0x00C00000, 0x00080000
	wsVScroll, wsMinimizeBox               = 0x00200000, 0x00020000
	wsExAppWindow, wsExControlParent       = 0x00040000, 0x00010000
	wsExClientEdge                         = 0x00000200
	dsSetFont, dsModalFrame, dsCenter      = 0x40, 0x80, 0x0800
	bsAutoCheckbox, bsGroupBox             = 0x3, 0x7
	bsDefPushButton                        = 0x1
	esAutoHScroll, esNumber                = 0x0080, 0x2000
	esMultiline, esAutoVScroll, esWantRet  = 0x0004, 0x0040, 0x1000
	cbsDropDownList                        = 0x3
	ssNoPrefix                             = 0x80 // "&" in the text is shown, not underlined

	clsButton, clsEdit, clsStatic, clsCombo = 0x0080, 0x0081, 0x0082, 0x0085
)

// ---- the dialog template ----

type dlgItem struct {
	class        uint16
	style, exs   uint32
	x, y, cx, cy int16
	id           uint16
	text         string
}

type dlgTemplate struct{ b []byte }

func (t *dlgTemplate) u16(v uint16) { t.b = binary.LittleEndian.AppendUint16(t.b, v) }
func (t *dlgTemplate) u32(v uint32) { t.b = binary.LittleEndian.AppendUint32(t.b, v) }
func (t *dlgTemplate) str(s string) {
	for _, c := range utf16.Encode([]rune(s)) {
		t.u16(c)
	}
	t.u16(0)
}
func (t *dlgTemplate) align4() {
	for len(t.b)%4 != 0 {
		t.b = append(t.b, 0)
	}
}

// buildDialog makes a DLGTEMPLATE (classic, Segoe UI 9) with its items.
func buildDialog(title string, cx, cy int16, items []dlgItem) []byte {
	t := &dlgTemplate{}
	t.u32(wsPopup | wsCaption | wsSysMenu | wsMinimizeBox | dsSetFont | dsModalFrame | dsCenter)
	t.u32(wsExAppWindow | wsExControlParent)
	t.u16(uint16(len(items)))
	for _, v := range []int16{0, 0, cx, cy} {
		t.u16(uint16(v))
	}
	t.u16(0) // no menu
	t.u16(0) // default class
	t.str(title)
	t.u16(9)
	t.str("Segoe UI")
	for _, it := range items {
		t.align4()
		t.u32(it.style | wsChild | wsVisible)
		t.u32(it.exs)
		for _, v := range []int16{it.x, it.y, it.cx, it.cy} {
			t.u16(uint16(v))
		}
		t.u16(it.id)
		t.u16(0xFFFF)
		t.u16(it.class)
		t.str(it.text)
		t.u16(0) // no creation data
	}
	return t.b
}

// size of the Settings window in dialog units
const settingsW, settingsH = 280, 362

// settingsLayout: sizes in dialog units (they scale with font and DPI).
// A label comes right before its field (screen readers name the field after
// it, and its "&" letter jumps there); a grey hint follows under the field.
func settingsLayout() []dlgItem {
	const L, F, W = 14, 82, 184 // label x, field x, field width
	label := func(y int16, s string) dlgItem {
		return dlgItem{class: clsStatic, x: L, y: y + 2, cx: F - L - 4, cy: 9, text: s}
	}
	hint := func(y int16, s string) dlgItem { // grey line under a field
		return dlgItem{class: clsStatic, style: ssNoPrefix, x: F, y: y, cx: W, cy: 9, id: idsHint, text: s}
	}
	edit := func(id uint16, y, cx, cy int16, extra uint32) dlgItem {
		return dlgItem{class: clsEdit, style: wsTabStop | wsGroup | extra, exs: wsExClientEdge, x: F, y: y, cx: cx, cy: cy, id: id}
	}
	combo := func(id uint16, y int16) dlgItem {
		return dlgItem{class: clsCombo, style: wsTabStop | wsGroup | wsVScroll | cbsDropDownList, x: F, y: y, cx: W, cy: 80, id: id}
	}
	check := func(id uint16, y int16, s string) dlgItem {
		return dlgItem{class: clsButton, style: wsTabStop | wsGroup | bsAutoCheckbox, x: L, y: y, cx: 252, cy: 10, id: id, text: s}
	}
	group := func(y, cy int16, s string) dlgItem {
		return dlgItem{class: clsButton, style: bsGroupBox, x: 7, y: y, cx: 266, cy: cy, text: s}
	}
	multi := uint32(esMultiline | esAutoVScroll | esWantRet | wsVScroll)
	return []dlgItem{
		group(6, 66, "General"),
		check(idsStartup, 19, "&Start IPTray when Windows starts"),
		label(34, "Check &every"),
		edit(idsInterval, 34, 32, 13, esNumber|esAutoHScroll),
		{class: clsStatic, x: F + 37, y: 36, cx: 60, cy: 9, text: "seconds"},
		label(52, "&Notify me"),
		combo(idsNotify, 52),

		group(78, 91, "Follow my location"),
		check(idsTimeZone, 91, "Change the Windows &time zone to match my location"),
		check(idsDateFormat, 104, "Change the &date, time and number formats to match"),
		// up to 5 lines: home country, what happens, warnings
		{class: clsStatic, style: ssNoPrefix, x: L, y: 118, cx: 252, cy: 45, id: idsFollowNote},

		group(175, 157, "Advanced"),
		label(188, "Check IP &through:"),
		combo(idsMethod, 188),
		label(206, "Use this &proxy:"),
		edit(idsProxy, 206, W, 13, esAutoHScroll),
		hint(221, "Empty = like Windows and your VPN app."),
		label(234, "&IP-check sites:"),
		edit(idsIPCheck, 234, W, 32, multi),
		hint(268, "One https:// site per line; empty = built-in list."),
		label(282, "&Corrections:"),
		edit(idsOverrides, 282, W, 32, multi),
		hint(316, "One per line, e.g. AS64500=IR,Iran"),

		{class: clsButton, style: wsTabStop | wsGroup, x: 7, y: 340, cx: 86, cy: 14, id: idsOpenFile, text: "Open settings &file…"},
		{class: clsButton, style: wsTabStop | wsGroup | bsDefPushButton, x: 163, y: 340, cx: 52, cy: 14, id: idOK, text: "Save"},
		{class: clsButton, style: wsTabStop, x: 221, y: 340, cx: 52, cy: 14, id: idCancel, text: "Cancel"},
	}
}
