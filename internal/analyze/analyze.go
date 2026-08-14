// Package analyze extracts text and layout information from a PDF and
// segments each page into independent content blocks (labels).
package analyze

import (
	"math"
	"sort"
	"strings"
)

// TextItem is one piece of text drawn on a page.
// Coordinates are PDF points with the origin at the bottom-left; Y is the baseline.
type TextItem struct {
	S        string
	Font     string
	FontSize float64
	X        float64
	Y        float64
	W        float64
}

// Rect is a drawn rectangle on a page (PDF points, y-up).
type Rect struct {
	X, Y, W, H float64
}

// Block is one detected content block (PDF points, y-up).
type Block struct {
	X, Y, W, H float64
	Text       string
}

// PageInfo holds the parsed content of one page.
type PageInfo struct {
	Num    int
	W, H   float64 // page size in points
	Text   []TextItem
	Runs   []TextRun
	Rects  []Rect
	Blocks []Block
}

// Doc is a parsed PDF.
type Doc struct {
	Path  string
	Pages []*PageInfo
}

// TextRun is a line segment of text with a consistent font (from PDFium).
// Coordinates are PDF points, y-up; Y is the bottom edge of the run.
type TextRun struct {
	Text     string
	X, Y     float64
	W, H     float64
	FontSize float64
}

// FillBlockText fills each block's Text using the page's text runs,
// preserving reading order. Blocks without a hit keep their existing text.
func FillBlockText(p *PageInfo, blocks []Block) {
	for bi := range blocks {
		b := &blocks[bi]
		var inside []TextRun
		for _, r := range p.Runs {
			if r.X >= b.X && r.X+r.W <= b.X+b.W && r.Y >= b.Y && r.Y+r.H <= b.Y+b.H {
				inside = append(inside, r)
			}
		}
		if len(inside) == 0 {
			continue
		}
		sort.Slice(inside, func(i, j int) bool {
			topI, topJ := inside[i].Y+inside[i].H, inside[j].Y+inside[j].H
			if math.Abs(topI-topJ) > 1 {
				return topI > topJ
			}
			return inside[i].X < inside[j].X
		})
		var sb strings.Builder
		lastTop := math.Inf(-1)
		for i, r := range inside {
			top := r.Y + r.H
			if i > 0 && math.Abs(top-lastTop) > 1 {
				sb.WriteByte('\n')
			} else if i > 0 {
				sb.WriteByte(' ')
			}
			sb.WriteString(r.Text)
			lastTop = top
		}
		b.Text = sb.String()
	}
}

// DetectBlocks segments the page into blocks. sensitivity scales the gap
// thresholds (1.0 = automatic default).
func DetectBlocks(p *PageInfo, sensitivity float64) []Block {
	if sensitivity <= 0 {
		sensitivity = 1
	}
	var blocks []Block
	if rects := detectFromRects(p); rects != nil {
		for _, r := range rects {
			blocks = append(blocks, Block{X: r.X, Y: r.Y, W: r.W, H: r.H, Text: textInRect(p, r)})
		}
	}
	if blocks == nil {
		blocks = detectFromText(p, sensitivity)
	}
	if len(blocks) == 0 {
		// Fall back to the whole page.
		blocks = []Block{{X: 0, Y: 0, W: p.W, H: p.H}}
	}
	sortBlocks(blocks)
	return blocks
}

// textInRect joins the text items whose baseline lies inside r.
func textInRect(p *PageInfo, r Rect) string {
	var lines []line
	for _, it := range p.Text {
		if it.X >= r.X && it.X <= r.X+r.W && it.Y >= r.Y && it.Y <= r.Y+r.H {
			placed := false
			for i := range lines {
				tolX := math.Max(it.FontSize, 4)
				if math.Abs(lines[i].y-it.Y) <= math.Max(0.5*it.FontSize, 2) &&
					it.X <= lines[i].x1+tolX && it.X+itemWidth(it) >= lines[i].x0-tolX {
					lines[i].items = append(lines[i].items, it)
					if it.X < lines[i].x0 {
						lines[i].x0 = it.X
					}
					if it.X+itemWidth(it) > lines[i].x1 {
						lines[i].x1 = it.X + itemWidth(it)
					}
					placed = true
					break
				}
			}
			if !placed {
				lines = append(lines, line{y: it.Y, x0: it.X, x1: it.X + itemWidth(it), items: []TextItem{it}})
			}
		}
	}
	sort.Slice(lines, func(i, j int) bool { return lines[i].y > lines[j].y })
	parts := make([]string, 0, len(lines))
	for i := range lines {
		sort.Slice(lines[i].items, func(a, b int) bool { return lines[i].items[a].X < lines[i].items[b].X })
		parts = append(parts, lineText(&lines[i]))
	}
	return strings.Join(parts, "\n")
}

// detectFromRects uses drawn label borders as block boundaries. Returns nil
// when no credible borders are found.
func detectFromRects(p *PageInfo) []Rect {
	var cand []Rect
	for _, r := range p.Rects {
		if r.W < 5 || r.H < 5 {
			continue // noise / decoration
		}
		if r.W >= p.W*0.97 && r.H >= p.H*0.97 {
			continue // full page border
		}
		cand = append(cand, r)
	}
	if len(cand) == 0 {
		return nil
	}
	// Keep only the outermost of nested / duplicated borders.
	sort.Slice(cand, func(i, j int) bool { return cand[i].W*cand[i].H > cand[j].W*cand[j].H })
	var kept []Rect
	for _, r := range cand {
		inside := false
		for _, k := range kept {
			if containsRect(k, r) {
				inside = true
				break
			}
		}
		if !inside {
			kept = append(kept, r)
		}
	}
	if len(kept) == 0 {
		return nil
	}
	// Sanity check: when the page has text, most of it must live inside the
	// detected borders, otherwise the rects are grid lines, not labels.
	if len(p.Text) > 0 {
		inside := 0
		for _, t := range p.Text {
			for _, r := range kept {
				if t.X >= r.X && t.X <= r.X+r.W && t.Y >= r.Y && t.Y <= r.Y+r.H {
					inside++
					break
				}
			}
		}
		if float64(inside)/float64(len(p.Text)) < 0.3 {
			return nil
		}
	}
	return kept
}

func containsRect(outer, inner Rect) bool {
	const tol = 0.5
	return inner.X >= outer.X-tol &&
		inner.Y >= outer.Y-tol &&
		inner.X+inner.W <= outer.X+outer.W+tol &&
		inner.Y+inner.H <= outer.Y+outer.H+tol
}

type line struct {
	x0, x1, y, h float64
	items        []TextItem
}

func detectFromText(p *PageInfo, sensitivity float64) []Block {
	items := p.Text
	if len(items) == 0 {
		return nil
	}
	medianFS := medianFontSize(items)
	base := medianFS * 1.8 * sensitivity
	if base < 4 {
		base = 4
	}

	// Group items into text lines (same baseline).
	sort.Slice(items, func(i, j int) bool {
		if items[i].Y != items[j].Y {
			return items[i].Y > items[j].Y
		}
		return items[i].X < items[j].X
	})
	var lines []line
	for _, it := range items {
		placed := false
		for i := range lines {
			tolY := math.Max(0.5*medianFS, 2)
			tolX := base * 0.5
			if math.Abs(lines[i].y-it.Y) <= tolY &&
				it.X <= lines[i].x1+tolX && it.X+itemWidth(it) >= lines[i].x0-tolX {
				lines[i].items = append(lines[i].items, it)
				if it.X < lines[i].x0 {
					lines[i].x0 = it.X
				}
				if it.X+itemWidth(it) > lines[i].x1 {
					lines[i].x1 = it.X + itemWidth(it)
				}
				placed = true
				break
			}
		}
		if !placed {
			lines = append(lines, line{y: it.Y, x0: it.X, x1: it.X + itemWidth(it), items: []TextItem{it}})
		}
	}
	for i := range lines {
		ln := &lines[i]
		sort.Slice(ln.items, func(a, b int) bool { return ln.items[a].X < ln.items[b].X })
		ln.x0, ln.x1 = ln.items[0].X, ln.items[0].X+itemWidth(ln.items[0])
		ln.h = 0
		for _, it := range ln.items {
			if it.X < ln.x0 {
				ln.x0 = it.X
			}
			if it.X+itemWidth(it) > ln.x1 {
				ln.x1 = it.X + itemWidth(it)
			}
			if it.FontSize > ln.h {
				ln.h = it.FontSize
			}
		}
	}

	// Cluster lines into columns by horizontal proximity.
	var cols [][2]float64
	for _, ln := range lines {
		merged := false
		for ci := range cols {
			if ln.x1 >= cols[ci][0]-base*0.5 && ln.x0 <= cols[ci][1]+base*0.5 {
				if ln.x0 < cols[ci][0] {
					cols[ci][0] = ln.x0
				}
				if ln.x1 > cols[ci][1] {
					cols[ci][1] = ln.x1
				}
				merged = true
				break
			}
		}
		if !merged {
			cols = append(cols, [2]float64{ln.x0, ln.x1})
		}
	}

	// Build vertical row groups per column: lines of one label in one column
	// merge when their vertical gap is small. Then merge groups across
	// columns whose Y bands overlap (they belong to the same label row).
	type rowGroup struct {
		lines []*line
		yMax  float64 // top (max Y)
		yMin  float64 // bottom
		col   int
	}
	var groups []*rowGroup
	for ci := range cols {
		var cur *rowGroup
		for i := range lines {
			ln := &lines[i]
			if ln.x1 < cols[ci][0] || ln.x0 > cols[ci][1] {
				continue
			}
			if cur == nil {
				cur = &rowGroup{lines: []*line{ln}, yMax: ln.y + ln.h*0.8, yMin: ln.y - ln.h*0.8, col: ci}
				groups = append(groups, cur)
				continue
			}
			gap := cur.yMin - (ln.y + ln.h*0.8)
			if gap < base {
				cur.lines = append(cur.lines, ln)
				if ln.y+ln.h*0.8 > cur.yMax {
					cur.yMax = ln.y + ln.h*0.8
				}
				if ln.y-ln.h*0.8 < cur.yMin {
					cur.yMin = ln.y - ln.h*0.8
				}
			} else {
				cur = &rowGroup{lines: []*line{ln}, yMax: ln.y + ln.h*0.8, yMin: ln.y - ln.h*0.8, col: ci}
				groups = append(groups, cur)
			}
		}
	}

	// Merge groups from different columns with overlapping Y bands.
	merged := true
	for merged {
		merged = false
		for i := range groups {
			for j := i + 1; j < len(groups); j++ {
				a, b := groups[i], groups[j]
				if a == b {
					continue
				}
				if a.yMin <= b.yMax && b.yMin <= a.yMax {
					a.lines = append(a.lines, b.lines...)
					if b.yMax > a.yMax {
						a.yMax = b.yMax
					}
					if b.yMin < a.yMin {
						a.yMin = b.yMin
					}
					groups[j] = a
					merged = true
				}
			}
		}
	}

	// Blocks: one per (merged group, column).
	var blocks []Block
	seen := map[*rowGroup]bool{}
	for gi := range groups {
		g := groups[gi]
		if seen[g] {
			continue
		}
		seen[g] = true
		for ci := range cols {
			var x0, x1, y0, y1 float64
			var text []string
			first := true
			for _, ln := range g.lines {
				if ln.x1 < cols[ci][0] || ln.x0 > cols[ci][1] {
					continue
				}
				if first {
					x0, x1 = ln.x0, ln.x1
					y0, y1 = ln.y-ln.h*0.8, ln.y+ln.h*0.8
					first = false
				} else {
					if ln.x0 < x0 {
						x0 = ln.x0
					}
					if ln.x1 > x1 {
						x1 = ln.x1
					}
					if ln.y-ln.h*0.8 < y0 {
						y0 = ln.y - ln.h*0.8
					}
					if ln.y+ln.h*0.8 > y1 {
						y1 = ln.y + ln.h*0.8
					}
				}
				text = append(text, lineText(ln))
			}
			if first {
				continue
			}
			blocks = append(blocks, Block{
				X:    x0,
				Y:    y0,
				W:    x1 - x0,
				H:    y1 - y0,
				Text: strings.Join(text, "\n"),
			})
		}
	}

	// Absorb adjacent drawn rectangles (e.g. a barcode strip directly below
	// the text) that clearly belong to the same label.
	blocks = absorbRects(blocks, p.Rects, base)

	// Final padding.
	pad := math.Max(0.3*medianFS, 2)
	for i := range blocks {
		blocks[i].X -= pad
		blocks[i].Y -= pad
		blocks[i].W += 2 * pad
		blocks[i].H += 2 * pad
	}
	return blocks
}

// absorbRects grows blocks to include drawn rectangles that sit just outside
// them and overlap horizontally (label borders, barcode strips).
func absorbRects(blocks []Block, rects []Rect, base float64) []Block {
	changed := true
	for changed {
		changed = false
		for bi := range blocks {
			for _, r := range rects {
				if r.W < 3 || r.H < 3 {
					continue
				}
				// Already covered?
				if r.X >= blocks[bi].X && r.Y >= blocks[bi].Y &&
					r.X+r.W <= blocks[bi].X+blocks[bi].W && r.Y+r.H <= blocks[bi].Y+blocks[bi].H {
					continue
				}
				overlap := math.Min(blocks[bi].X+blocks[bi].W, r.X+r.W) - math.Max(blocks[bi].X, r.X)
				if overlap < math.Min(blocks[bi].W, r.W)*0.4 {
					continue
				}
				// Vertical gap between block and rect.
				gap := 0.0
				if r.Y+r.H < blocks[bi].Y {
					gap = blocks[bi].Y - (r.Y + r.H)
				} else if r.Y > blocks[bi].Y+blocks[bi].H {
					gap = r.Y - (blocks[bi].Y + blocks[bi].H)
				}
				if gap > base*1.5 {
					continue
				}
				// Only reject rects that dwarf the block on BOTH axes
				// (page frames); barcode strips are wider but shorter.
				if r.W > blocks[bi].W*3 && r.H > blocks[bi].H*2.5 {
					continue
				}
				x0 := math.Min(blocks[bi].X, r.X)
				y0 := math.Min(blocks[bi].Y, r.Y)
				x1 := math.Max(blocks[bi].X+blocks[bi].W, r.X+r.W)
				y1 := math.Max(blocks[bi].Y+blocks[bi].H, r.Y+r.H)
				blocks[bi].X, blocks[bi].Y, blocks[bi].W, blocks[bi].H = x0, y0, x1-x0, y1-y0
				changed = true
			}
		}
	}
	return blocks
}

// itemWidth returns a usable text width, approximating when the extractor
// reports zero width.
func itemWidth(it TextItem) float64 {
	if it.W > 0 {
		return it.W
	}
	return it.FontSize * 0.55
}

// intervalOverlap reports whether the new line horizontally overlaps the
// existing lines of a row group.
func intervalOverlap(group []*line, ln *line) bool {
	for _, g := range group {
		if ln.x1 >= g.x0 && ln.x0 <= g.x1 {
			return true
		}
	}
	return false
}

func lineText(ln *line) string {
	var sb strings.Builder
	thr := math.Max(1.15*ln.h, 5) // word gap threshold
	for i, it := range ln.items {
		if i > 0 {
			prev := ln.items[i-1]
			gap := it.X - (prev.X + itemWidth(prev))
			if gap > thr {
				sb.WriteByte(' ')
			}
		}
		sb.WriteString(it.S)
	}
	return sb.String()
}

func medianFontSize(items []TextItem) float64 {
	fs := make([]float64, 0, len(items))
	for _, it := range items {
		fs = append(fs, it.FontSize)
	}
	sort.Float64s(fs)
	return fs[len(fs)/2]
}

func sortBlocks(blocks []Block) {
	sort.Slice(blocks, func(i, j int) bool {
		ti := blocks[i].Y + blocks[i].H // top edge
		tj := blocks[j].Y + blocks[j].H
		if math.Abs(ti-tj) > 1 {
			return ti > tj
		}
		return blocks[i].X < blocks[j].X
	})
}
