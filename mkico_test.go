//go:build !windows

package main

import (
	"bytes"
	"encoding/binary"
	"image/color"
	"image/png"
	"os"
	"testing"
)

// TestMakeIco writes app.ico (used as the .exe file icon) from the badge renderer.
// Run with MKICO=1 to regenerate app.ico; skipped otherwise so tests don't
// write into the source tree.
func TestMakeIco(t *testing.T) {
	if os.Getenv("MKICO") == "" {
		t.Skip("set MKICO=1 to regenerate app.ico")
	}
	sizes := []int{16, 24, 32, 48, 64, 128, 256}
	var pngs [][]byte
	for _, s := range sizes {
		var b bytes.Buffer
		png.Encode(&b, renderBadge(s, color.RGBA{41, 98, 255, 255}, color.RGBA{255, 255, 255, 255}, "IP"))
		pngs = append(pngs, b.Bytes())
	}
	var out bytes.Buffer
	binary.Write(&out, binary.LittleEndian, uint16(0))
	binary.Write(&out, binary.LittleEndian, uint16(1))
	binary.Write(&out, binary.LittleEndian, uint16(len(sizes)))
	off := 6 + 16*len(sizes)
	for i, s := range sizes {
		w, h := byte(s), byte(s)
		if s >= 256 {
			w, h = 0, 0
		}
		out.Write([]byte{w, h, 0, 0})
		binary.Write(&out, binary.LittleEndian, uint16(1))
		binary.Write(&out, binary.LittleEndian, uint16(32))
		binary.Write(&out, binary.LittleEndian, uint32(len(pngs[i])))
		binary.Write(&out, binary.LittleEndian, uint32(off))
		off += len(pngs[i])
	}
	for _, p := range pngs {
		out.Write(p)
	}
	os.WriteFile("app.ico", out.Bytes(), 0644)
}
