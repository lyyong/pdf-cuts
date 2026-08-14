package analyze

import (
	"testing"
)

// buildGrid creates a synthetic page with a rows x cols grid of two-line
// labels, separated by clear gaps.
func buildGrid(rows, cols int, labelW, labelH, gapX, gapY, fs float64) *PageInfo {
	p := &PageInfo{W: 595, H: 842}
	for r := range rows {
		for c := range cols {
			x0 := 20 + float64(c)*(labelW+gapX)
			y0 := 20 + float64(r)*(labelH+gapY)
			// two text lines per label
			p.Text = append(p.Text,
				TextItem{S: "TITLE", X: x0 + 5, Y: y0 + labelH - 10, W: 30, FontSize: fs},
				TextItem{S: "LINE", X: x0 + 5, Y: y0 + labelH - 20, W: 25, FontSize: fs},
				TextItem{S: "PRICE", X: x0 + 5, Y: y0 + 8, W: 28, FontSize: fs},
			)
		}
	}
	return p
}

func TestDetectBlocksGrid(t *testing.T) {
	p := buildGrid(3, 2, 80, 40, 20, 30, 10)
	blocks := DetectBlocks(p, 1.0)
	if len(blocks) != 6 {
		t.Fatalf("expected 6 blocks, got %d: %+v", len(blocks), blocks)
	}
	// blocks must be ordered top-left first
	first := blocks[0]
	if first.X < 10 || first.X > 30 {
		t.Errorf("first block X=%v unexpected", first.X)
	}
}

func TestDetectBlocksSingleLabelWithBarcode(t *testing.T) {
	// One label: 3 title lines at top, barcode strip (rect) below.
	p := &PageInfo{W: 595, H: 842}
	p.Text = append(p.Text,
		TextItem{S: "A", X: 20, Y: 90, W: 40, FontSize: 10},
		TextItem{S: "B", X: 20, Y: 80, W: 40, FontSize: 10},
		TextItem{S: "C", X: 20, Y: 70, W: 40, FontSize: 10},
	)
	// barcode strip: border rect + bars, sitting just below the text
	p.Rects = append(p.Rects,
		Rect{X: 10, Y: 40, W: 90, H: 25},
		Rect{X: 15, Y: 45, W: 2, H: 15},
		Rect{X: 20, Y: 45, W: 2, H: 15},
	)
	blocks := DetectBlocks(p, 1.0)
	if len(blocks) != 1 {
		t.Fatalf("expected 1 block, got %d: %+v", len(blocks), blocks)
	}
	b := blocks[0]
	// must cover the whole label including the barcode strip
	if b.Y > 39 || b.Y+b.H < 91 {
		t.Errorf("block (%.1f,%.1f %.1fx%.1f) does not cover label+barcode", b.X, b.Y, b.W, b.H)
	}
	if b.X > 11 || b.X+b.W < 99 {
		t.Errorf("block X range wrong: (%.1f, %.1f)", b.X, b.X+b.W)
	}
}

func TestDetectBlocksEmptyPage(t *testing.T) {
	p := &PageInfo{W: 595, H: 842}
	blocks := DetectBlocks(p, 1.0)
	if len(blocks) != 1 {
		t.Fatalf("expected whole-page fallback, got %d", len(blocks))
	}
	if blocks[0].W != 595 || blocks[0].H != 842 {
		t.Errorf("fallback block wrong size: %+v", blocks[0])
	}
}
