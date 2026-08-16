package main

import (
	"fmt"
	"os"
	"sort"

	"pdfcuts/internal/pdfx"
)

func main() {
	svc, _ := pdfx.New()
	doc, err := svc.OpenDocument(os.Args[1])
	if err != nil {
		fmt.Println(err)
		return
	}
	defer doc.Close()
	pg, _ := doc.Page(0)
	// label1: x 15.5-126, text at various y; group by line (y rounded)
	type item struct {
		x, y, w float64
		s       string
	}
	var items []item
	for _, t := range pg.Text {
		if t.X >= 13 && t.X < 128 {
			items = append(items, item{t.X, t.Y, t.W, t.S})
		}
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].y == items[j].y {
			return items[i].x < items[j].x
		}
		return items[i].y > items[j].y
	})
	for _, it := range items {
		fmt.Printf("y=%6.1f x=%6.1f..%6.1f  %q\n", it.y, it.x, it.x+it.w, it.s)
	}
}
