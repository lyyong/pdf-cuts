package main

import (
	"fmt"
	"os"
	"sort"

	"pdfcuts/internal/pdfx"
)

func main() {
	rects := pdfx.RectsFromFile(os.Args[1])
	for p := 1; p <= len(rects); p++ {
		rs := rects[p]
		fmt.Printf("page %d: %d rects\n", p, len(rs))
		// label1 x range 15.5-126
		minX, maxX, minY, maxY := 1e9, -1e9, 1e9, -1e9
		n := 0
		for _, r := range rs {
			if r.X >= 10 && r.X < 130 {
				if r.X < minX {
					minX = r.X
				}
				if r.X+r.W > maxX {
					maxX = r.X + r.W
				}
				if r.Y < minY {
					minY = r.Y
				}
				if r.Y+r.H > maxY {
					maxY = r.Y + r.H
				}
				n++
			}
		}
		fmt.Printf("label1 rects(n=%d): x=[%.1f..%.1f] y=[%.1f..%.1f] 宽=%.1fpt=%.1fmm\n",
			n, minX, maxX, minY, maxY, maxX-minX, (maxX-minX)*25.4/72)
		// show wide rects (>10pt) as clusters
		var wide []float64
		for _, r := range rs {
			if r.X >= 10 && r.X < 130 && r.W > 10 {
				wide = append(wide, r.W)
			}
		}
		sort.Float64s(wide)
		fmt.Printf("label1 wide rects(>10pt): %v\n", wide)
	}
}
