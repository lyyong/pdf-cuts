package main

import (
	"fmt"
	"os"

	"pdfcuts/internal/analyze"
	"pdfcuts/internal/pdfx"
)

func main() {
	path := os.Args[1]
	svc, err := pdfx.New()
	if err != nil {
		fmt.Println("ERR init:", err)
		return
	}
	defer svc.Close()
	doc, err := svc.OpenDocument(path)
	if err != nil {
		fmt.Println("ERR open:", err)
		return
	}
	defer doc.Close()

	rects := pdfx.RectsFromFile(path)
	fmt.Printf("pages: %d\n", doc.PageCount())
	for i := 0; i < doc.PageCount(); i++ {
		pd, err := doc.Page(i)
		if err != nil {
			fmt.Println("ERR page:", err)
			return
		}
		pi := &analyze.PageInfo{Num: pd.Num, W: pd.W, H: pd.H, Text: pd.Text, Runs: pd.Runs}
		if rects != nil {
			pi.Rects = rects[i+1]
		}
		blocks := analyze.DetectBlocks(pi, 1.0)
		analyze.FillBlockText(pi, blocks)
		fmt.Printf("page %d: %.0fx%.0fpt text=%d runs=%d rects=%d blocks=%d\n",
			pd.Num, pd.W, pd.H, len(pd.Text), len(pd.Runs), len(pi.Rects), len(blocks))
		for j, b := range blocks {
			fmt.Printf("  [%d] (%.1f,%.1f %.1fx%.1f) = %.1fx%.1fmm text=%q\n",
				j+1, b.X, b.Y, b.W, b.H, b.W*25.4/72, b.H*25.4/72, b.Text)
		}
	}
}
