package print

import (
	"encoding/binary"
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
