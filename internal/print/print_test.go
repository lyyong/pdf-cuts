package print

import (
	"encoding/binary"
	"image"
	"image/color"
	"testing"

	"golang.org/x/sys/windows"
)

func TestPixelSize(t *testing.T) {
	cases := []struct {
		w, h float64
		dpi  int
		want [2]int
	}{
		{60, 40, 203, [2]int{480, 320}}, // 60/25.4*203 = 479.5 -> 480
		{60, 40, 300, [2]int{709, 472}}, // 40/25.4*300 = 472.4 -> 472
		{0.01, 0.01, 203, [2]int{1, 1}}, // clamped to >= 1 px
	}
	for _, c := range cases {
		w, h := PixelSize(c.w, c.h, c.dpi, c.dpi)
		if w != c.want[0] || h != c.want[1] {
			t.Errorf("PixelSize(%v, %v, %d) = %dx%d, want %dx%d", c.w, c.h, c.dpi, w, h, c.want[0], c.want[1])
		}
	}
}

// TestSetPaperSizeFallback exercises the DMPAPER_USER custom-size path
// (paperIndex == 0): PaperWidth/PaperLength must be set in tenths of mm.
func TestSetPaperSizeFallback(t *testing.T) {
	var dm devMode
	setPaperSize(&dm, 60, 40, 0)

	if dm.PaperWidth != 600 || dm.PaperLength != 400 {
		t.Errorf("paper = %dx%d tenths-mm, want 600x400", dm.PaperWidth, dm.PaperLength)
	}
	if dm.PaperSize != dmPaperUser {
		t.Errorf("PaperSize = %d, want DMPAPER_USER (%d)", dm.PaperSize, dmPaperUser)
	}
	if dm.Orientation != dmOrientPortrait {
		t.Errorf("Orientation = %d, want portrait (%d)", dm.Orientation, dmOrientPortrait)
	}
	want := uint32(dmOrientation | dmPaperSize | dmPaperLength | dmPaperWidth)
	if dm.Fields&want != want {
		t.Errorf("Fields = %#x, want bits %#x", dm.Fields, want)
	}
}

// TestSetPaperSizeExactIndex: a positive paperIndex (1-based DMPAPER_ form)
// must be stored directly.
func TestSetPaperSizeExactIndex(t *testing.T) {
	var dm devMode
	setPaperSize(&dm, 40, 30, 7)
	if dm.PaperSize != 7 {
		t.Errorf("PaperSize = %d, want 7", dm.PaperSize)
	}
	if dm.PaperWidth != 400 || dm.PaperLength != 300 {
		t.Errorf("paper = %dx%d tenths-mm, want 400x300", dm.PaperWidth, dm.PaperLength)
	}
}

// TestSetPaperSizeNoop: zero/invalid sizes must leave the DEVMODE untouched.
func TestSetPaperSizeNoop(t *testing.T) {
	var dm devMode
	setPaperSize(&dm, 0, 0, 0)
	if dm.Fields != 0 || dm.PaperWidth != 0 || dm.PaperSize != 0 {
		t.Errorf("zero size must not modify DEVMODE, got %+v", dm)
	}
}

// TestPatchFormsBlob verifies the Xprinter FORMS-table patch: the active
// entry's width/height at +68/+72 in micrometres (entry 0 "USER").
func TestPatchFormsBlob(t *testing.T) {
	// build a 2-entry FORMS table
	blob := make([]byte, 2*112)
	name, _ := windows.UTF16FromString("USER")
	for i, u := range name {
		binary.LittleEndian.PutUint16(blob[4+i*2:], u)
	}
	binary.LittleEndian.PutUint32(blob[68:], 101600) // current 101.6mm
	binary.LittleEndian.PutUint32(blob[72:], 152300) // current 152.3mm

	out, err := patchFormsBlob(blob, 40, 30, 0)
	if err != nil {
		t.Fatalf("patchFormsBlob: %v", err)
	}
	if w := binary.LittleEndian.Uint32(out[68:]); w != 40000 {
		t.Errorf("width = %d µm, want 40000", w)
	}
	if h := binary.LittleEndian.Uint32(out[72:]); h != 30000 {
		t.Errorf("height = %d µm, want 30000", h)
	}
	// original untouched
	if w := binary.LittleEndian.Uint32(blob[68:]); w != 101600 {
		t.Errorf("input mutated: width = %d, want 101600", w)
	}

	// wrong layout / wrong name must be rejected
	if _, err := patchFormsBlob(blob[:100], 40, 30, 0); err == nil {
		t.Errorf("short blob must fail")
	}
	bad := append([]byte(nil), blob...)
	other := windows.StringToUTF16("OTHER")
	for i := range bad {
		bad[i] = 0
	}
	for i, u := range other {
		binary.LittleEndian.PutUint16(bad[4+i*2:], u)
	}
	if _, err := patchFormsBlob(bad, 40, 30, 0); err == nil {
		t.Errorf("non-USER entry 0 must fail")
	}
}

// TestPatchFormsBlobPreset verifies patching a preset entry (driver in
// "selected preset" mode uses that entry, not USER).
func TestPatchFormsBlobPreset(t *testing.T) {
	blob := make([]byte, 18*112) // full 18-entry table
	// preset entry 11 "30mm x 50mm"
	name := windows.StringToUTF16("30mm x 50mm")
	for i, u := range name {
		binary.LittleEndian.PutUint16(blob[11*112+4+i*2:], u)
	}
	binary.LittleEndian.PutUint32(blob[11*112+68:], 30000)
	binary.LittleEndian.PutUint32(blob[11*112+72:], 50000)

	out, err := patchFormsBlob(blob, 40, 30, 11)
	if err != nil {
		t.Fatalf("patchFormsBlob preset: %v", err)
	}
	if w := binary.LittleEndian.Uint32(out[11*112+68:]); w != 40000 {
		t.Errorf("preset width = %d µm, want 40000", w)
	}
	if h := binary.LittleEndian.Uint32(out[11*112+72:]); h != 30000 {
		t.Errorf("preset height = %d µm, want 30000", h)
	}
	// out of range entry rejected
	if _, err := patchFormsBlob(blob, 40, 30, 99); err == nil {
		t.Errorf("out-of-range entry must fail")
	}
}

// TestCenterOffset checks that content smaller than the printable area is
// centred (integer division) and that oversized content is clamped to 0.
func TestCenterOffset(t *testing.T) {
	if off := centerOffset(100, 300); off != 100 {
		t.Errorf("centerOffset(100, 300) = %d, want 100", off)
	}
	if off := centerOffset(101, 300); off != 99 {
		t.Errorf("centerOffset(101, 300) = %d, want 99", off)
	}
	if off := centerOffset(300, 300); off != 0 {
		t.Errorf("centerOffset(300, 300) = %d, want 0", off)
	}
	if off := centerOffset(400, 300); off != 0 {
		t.Errorf("centerOffset(400, 300) = %d, want 0", off)
	}
}

// TestToBGRABinarize checks that a thresholded image contains only pure
// black and pure white pixels, and that a black glyph on white survives.
func TestToBGRABinarize(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 4, 4))
	// mostly white with a black diagonal and two anti-aliased gray pixels.
	for y := range 4 {
		for x := range 4 {
			src.Set(x, y, color.White)
		}
	}
	src.Set(0, 0, color.Black)
	src.Set(1, 1, color.Gray{Y: 40})  // should become black
	src.Set(2, 2, color.Gray{Y: 220}) // should become white

	pix, w, h := toBGRA(src, true)
	if w != 4 || h != 4 {
		t.Fatalf("size = %dx%d, want 4x4", w, h)
	}
	for i := 0; i < len(pix); i += 4 {
		b, g, r := pix[i], pix[i+1], pix[i+2]
		if !(r == 0 && g == 0 && b == 0) && !(r == 255 && g == 255 && b == 255) {
			t.Fatalf("pixel %d = (%d,%d,%d), want pure black or white", i/4, r, g, b)
		}
	}
	// pixel (1,1) gray 40 -> black
	if pix[(1*4+1)*4] != 0 || pix[(1*4+1)*4+1] != 0 || pix[(1*4+1)*4+2] != 0 {
		t.Errorf("gray 40 must be binarized to black")
	}
	// pixel (2,2) gray 220 -> white
	if pix[(2*4+2)*4] != 255 || pix[(2*4+2)*4+1] != 255 || pix[(2*4+2)*4+2] != 255 {
		t.Errorf("gray 220 must be binarized to white")
	}
}

// TestToBGRABinarizeOff keeps grayscale values when binarization is off.
func TestToBGRABinarizeOff(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 1, 1))
	src.Set(0, 0, color.Gray{Y: 128})
	pix, _, _ := toBGRA(src, false)
	if pix[0] != 128 || pix[1] != 128 || pix[2] != 128 {
		t.Errorf("binarize=false must keep gray 128, got (%d,%d,%d)", pix[0], pix[1], pix[2])
	}
}

// TestOtsuThresholdUniform falls back to 128 on a uniform image.
func TestOtsuThresholdUniform(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for y := range 8 {
		for x := range 8 {
			img.Set(x, y, color.White)
		}
	}
	if thr := otsuThreshold(img); thr != 128 {
		t.Errorf("otsuThreshold(all white) = %d, want 128", thr)
	}
}

// TestPaperMatches checks the size-mismatch tolerance.
func TestPaperMatches(t *testing.T) {
	if !paperMatches(40, 30, 40, 30) {
		t.Errorf("exact match must pass")
	}
	if !paperMatches(39, 30, 40, 30) {
		t.Errorf("1mm off must pass (tolerance 3mm)")
	}
	if paperMatches(101, 152, 40, 30) {
		t.Errorf("101x152 vs 40x30 must fail")
	}
	if paperMatches(0, 0, 40, 30) {
		t.Errorf("zero physical size must fail")
	}
}

// TestFitToPrintable verifies content is scaled down (aspect kept) only when
// it exceeds the printable area, never truncated.
func TestFitToPrintable(t *testing.T) {
	// fits -> unchanged
	w, h := fitToPrintable(311, 193, 320, 240)
	if w != 311 || h != 193 {
		t.Errorf("fit(311x193 in 320x240) = %dx%d, want unchanged", w, h)
	}
	// width exceeds -> scaled down by width, aspect kept
	w, h = fitToPrintable(311, 193, 240, 400)
	if w != 240 || h != 149 { // 193 * 240/311 = 148.9 -> 149
		t.Errorf("fit(311x193 in 240x400) = %dx%d, want 240x149", w, h)
	}
	// both fit after scaling
	if w > 240 || h > 400 {
		t.Errorf("scaled size must fit printable")
	}
	// zero printable -> unchanged (defensive)
	w, h = fitToPrintable(311, 193, 0, 0)
	if w != 311 || h != 193 {
		t.Errorf("fit with zero printable must keep size")
	}
}
