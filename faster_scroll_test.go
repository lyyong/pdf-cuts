package main

import (
	"math"
	"testing"

	"fyne.io/fyne/v2"
	fyneapp "fyne.io/fyne/v2/app"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/widget"
)

// TestFasterScroll verifies the wheel delta is multiplied by the factor and
// that the underlying scroll offset actually moves (so the scrollbar follows).
func TestFasterScroll(t *testing.T) {
	_ = fyneapp.NewWithID("pdfcuts-test") // theme/app context for widget MinSize

	content := container.NewVBox()
	for range 30 {
		content.Add(widget.NewLabel("label"))
	}
	if content.MinSize().Height <= 200 {
		t.Fatalf("test content not scrollable: min height %v", content.MinSize().Height)
	}

	// factor 1.2: one wheel notch (dy=-1) must move the offset 1.2 px
	fs := newFasterScroll(content, 1.2)
	fs.Resize(fyne.NewSize(200, 200))
	fs.Scrolled(&fyne.ScrollEvent{Scrolled: fyne.NewDelta(0, -1)})
	if fs.Scroll.Offset.Y <= 0 {
		t.Fatalf("offset did not move after scroll: %v", fs.Scroll.Offset)
	}
	if got := float64(fs.Scroll.Offset.Y); math.Abs(got-1.2) > 0.001 {
		t.Errorf("offset Y = %v, want 1.2 (factor applied)", got)
	}

	// factor 1.0 baseline
	fs1 := newFasterScroll(content, 1.0)
	fs1.Resize(fyne.NewSize(200, 200))
	fs1.Scrolled(&fyne.ScrollEvent{Scrolled: fyne.NewDelta(0, -1)})
	if got := float64(fs1.Scroll.Offset.Y); math.Abs(got-1.0) > 0.001 {
		t.Errorf("baseline offset Y = %v, want 1.0", got)
	}

	// cumulative: three notches at 1.2x == 3.6
	fs3 := newFasterScroll(content, 1.2)
	fs3.Resize(fyne.NewSize(200, 200))
	for range 3 {
		fs3.Scrolled(&fyne.ScrollEvent{Scrolled: fyne.NewDelta(0, -1)})
	}
	if got := float64(fs3.Scroll.Offset.Y); math.Abs(got-3.6) > 0.001 {
		t.Errorf("3-notch offset Y = %v, want 3.6", got)
	}
}
