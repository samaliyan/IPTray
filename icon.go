package main

import (
	"hash/fnv"
	"image"
	"image/color"
	"math"

	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
)

var boldFont *opentype.Font

func init() {
	f, err := opentype.Parse(gobold.TTF)
	if err != nil {
		panic(err)
	}
	boldFont = f
}

// countryColor picks a stable, reasonably saturated color for a country code,
// so switching VPN location visibly changes the icon color too.
func countryColor(code string) color.RGBA {
	if c, ok := fixedColors[code]; ok {
		return ensureContrast(c)
	}
	h := fnv.New32a()
	h.Write([]byte(code))
	hue := float64(h.Sum32()%360) / 360.0
	r, g, b := hslToRGB(hue, 0.62, 0.40)
	return ensureContrast(color.RGBA{r, g, b, 255})
}

// Badge styles for the non-country states. "Stale" (offline, showing the last
// known country) is a light badge with dark text, so it can never be mistaken
// for a country colour.
var (
	styleLoadingBG = color.RGBA{105, 105, 105, 255}
	styleErrorBG   = color.RGBA{250, 204, 21, 255} // yellow "!" badge: unlike any country
	styleErrorFG   = color.RGBA{24, 24, 27, 255}
	styleStaleBG   = color.RGBA{222, 222, 222, 255}
	styleStaleFG   = color.RGBA{70, 70, 70, 255}
	styleStaleEdge = color.RGBA{120, 120, 120, 255}
)

// relLuminance is the WCAG relative luminance of a colour.
func relLuminance(c color.RGBA) float64 {
	lin := func(v uint8) float64 {
		f := float64(v) / 255
		if f <= 0.03928 {
			return f / 12.92
		}
		return math.Pow((f+0.055)/1.055, 2.4)
	}
	return 0.2126*lin(c.R) + 0.7152*lin(c.G) + 0.0722*lin(c.B)
}

// contrastWithWhite is the WCAG contrast ratio of white text on c.
func contrastWithWhite(c color.RGBA) float64 { return 1.05 / (relLuminance(c) + 0.05) }

// ensureContrast darkens c until white text on it reaches 4.5:1 (WCAG AA).
func ensureContrast(c color.RGBA) color.RGBA {
	for i := 0; i < 30 && contrastWithWhite(c) < 4.5; i++ {
		c = color.RGBA{uint8(float64(c.R) * 0.92), uint8(float64(c.G) * 0.92), uint8(float64(c.B) * 0.92), 255}
	}
	return c
}

// Distinct colors for the most common VPN exit countries so they are easy to
// tell apart at a glance; everything else gets a hashed hue.
var fixedColors = map[string]color.RGBA{
	"US": {37, 99, 235, 255},  // blue
	"GB": {185, 28, 28, 255},  // red
	"DE": {24, 24, 27, 255},   // black (gets a light outline so it shows on a dark taskbar)
	"NL": {234, 88, 12, 255},  // orange
	"FR": {109, 40, 217, 255}, // violet
	"TR": {13, 148, 136, 255}, // teal
	"IR": {21, 128, 61, 255},  // green
	"AE": {146, 64, 14, 255},  // brown
	"SE": {3, 105, 161, 255},  // sky blue
	"FI": {67, 56, 202, 255},  // indigo
	"CA": {219, 39, 119, 255}, // pink
	"SG": {101, 163, 13, 255}, // lime
	"JP": {136, 19, 55, 255},  // wine
	"RU": {161, 98, 7, 255},   // ochre (not grey: grey means offline/checking)
}

func hslToRGB(h, s, l float64) (uint8, uint8, uint8) {
	var r, g, b float64
	if s == 0 {
		r, g, b = l, l, l
	} else {
		var q float64
		if l < 0.5 {
			q = l * (1 + s)
		} else {
			q = l + s - l*s
		}
		p := 2*l - q
		r = hue2rgb(p, q, h+1.0/3)
		g = hue2rgb(p, q, h)
		b = hue2rgb(p, q, h-1.0/3)
	}
	return uint8(r*255 + 0.5), uint8(g*255 + 0.5), uint8(b*255 + 0.5)
}

func hue2rgb(p, q, t float64) float64 {
	if t < 0 {
		t += 1
	}
	if t > 1 {
		t -= 1
	}
	switch {
	case t < 1.0/6:
		return p + (q-p)*6*t
	case t < 1.0/2:
		return q
	case t < 2.0/3:
		return p + (q-p)*(2.0/3-t)*6
	}
	return p
}

// renderBadge draws a rounded square of colour bg with short text (a 2-letter
// country code, "!", "--") in colour fg centred in it, at size px.
func renderBadge(size int, bg, fg color.RGBA, text string) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, size, size))
	fs := float64(size)
	radius := fs * 0.22

	// anti-aliased rounded rectangle
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			px := float64(x) + 0.5
			py := float64(y) + 0.5
			d := roundedRectDist(px, py, fs, fs, radius)
			// coverage: 1 inside, 0 outside, smooth over ~1px
			cov := clamp(0.5-d, 0, 1)
			if cov <= 0 {
				continue
			}
			a := uint8(cov*255 + 0.5)
			img.SetRGBA(x, y, color.RGBA{
				R: uint8(float64(bg.R) * cov),
				G: uint8(float64(bg.G) * cov),
				B: uint8(float64(bg.B) * cov),
				A: a,
			})
		}
	}

	// find largest font size that fits
	maxW := fs - fs*0.18
	fontSize := fs * 0.78
	var face font.Face
	for {
		f, err := opentype.NewFace(boldFont, &opentype.FaceOptions{
			Size: fontSize, DPI: 72, Hinting: font.HintingFull,
		})
		if err != nil {
			return img
		}
		w := font.MeasureString(f, text)
		if float64(w)/64 <= maxW || fontSize <= 5 {
			face = f
			break
		}
		f.Close()
		fontSize -= 0.5
	}
	defer face.Close()

	w := font.MeasureString(face, text)
	m := face.Metrics()
	textW := float64(w) / 64
	ascent := float64(m.Ascent) / 64
	descent := float64(m.Descent) / 64
	// cap height is ~0.7 of ascent for Go Bold; center on the cap height
	capH := ascent * 0.72
	x := (fs - textW) / 2
	y := (fs+capH)/2 - 0.3
	_ = descent

	d := &font.Drawer{
		Dst:  img,
		Src:  image.NewUniform(fg),
		Face: face,
		Dot:  fixed.Point26_6{X: fixed.Int26_6(x * 64), Y: fixed.Int26_6(y * 64)},
	}
	d.DrawString(text)
	return img
}

// signed distance to a rounded rectangle occupying [0,w]x[0,h]
func roundedRectDist(px, py, w, h, r float64) float64 {
	cx := px - w/2
	cy := py - h/2
	hx := w/2 - r
	hy := h/2 - r
	dx := math.Abs(cx) - hx
	dy := math.Abs(cy) - hy
	ox := math.Max(dx, 0)
	oy := math.Max(dy, 0)
	outside := math.Sqrt(ox*ox + oy*oy)
	inside := math.Min(math.Max(dx, dy), 0)
	return outside + inside - r
}

func clamp(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// drawWarningStripe paints a yellow band along the bottom edge of the badge
// (below the letters, visible on every badge colour) — used for "IPv6
// bypasses the VPN".
func drawWarningStripe(img *image.RGBA) {
	size := img.Bounds().Dx()
	fs := float64(size)
	h := math.Max(2, math.Round(fs*0.16))
	yellow := color.RGBA{250, 204, 21, 255}
	for y := size - int(h); y < size; y++ {
		for x := 0; x < size; x++ {
			d := roundedRectDist(float64(x)+0.5, float64(y)+0.5, fs, fs, fs*0.22)
			cov := clamp(0.5-d, 0, 1)
			if cov <= 0 {
				continue
			}
			img.SetRGBA(x, y, color.RGBA{uint8(float64(yellow.R) * cov), uint8(float64(yellow.G) * cov),
				uint8(float64(yellow.B) * cov), uint8(255 * cov)})
		}
	}
}

// drawOutline adds a 1 px border inside the badge edge (for the light "stale"
// badge, which would otherwise disappear on a light taskbar).
func drawOutline(img *image.RGBA, c color.RGBA) {
	size := img.Bounds().Dx()
	fs := float64(size)
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			d := roundedRectDist(float64(x)+0.5, float64(y)+0.5, fs, fs, fs*0.22)
			if d > 0 || d < -1.3 {
				continue
			}
			o := img.RGBAAt(x, y)
			if o.A == 0 {
				continue
			}
			// keep the anti-aliased coverage (alpha) of the edge pixel
			a := float64(o.A) / 255
			img.SetRGBA(x, y, color.RGBA{uint8(float64(c.R) * a), uint8(float64(c.G) * a), uint8(float64(c.B) * a), o.A})
		}
	}
}

// needsLightEdge: badges this dark would vanish on a dark taskbar.
func needsLightEdge(bg color.RGBA) bool { return relLuminance(bg) < 0.02 }

// lightEdge is the outline colour for very dark badges.
var lightEdge = color.RGBA{190, 190, 196, 255}

// drawOfflineSlash draws a red diagonal line across the badge (bottom-left to
// top-right): the universal "off / not connected" sign, so the offline badge
// can't be mistaken for any country colour.
func drawOfflineSlash(img *image.RGBA) {
	size := img.Bounds().Dx()
	fs := float64(size)
	red := color.RGBA{220, 38, 38, 255}
	half := math.Max(0.9, fs*0.075) // half the line width
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			px, py := float64(x)+0.5, float64(y)+0.5
			if roundedRectDist(px, py, fs, fs, fs*0.22) > 0 {
				continue // stay inside the badge
			}
			// distance to the line x + y = fs
			d := math.Abs(px+py-fs) / math.Sqrt2
			cov := clamp(half+0.5-d, 0, 1)
			if cov <= 0 {
				continue
			}
			o := img.RGBAAt(x, y)
			blend := func(a, b uint8) uint8 { return uint8(float64(a)*(1-cov) + float64(b)*cov) }
			img.SetRGBA(x, y, color.RGBA{blend(o.R, red.R), blend(o.G, red.G), blend(o.B, red.B), o.A})
		}
	}
}
