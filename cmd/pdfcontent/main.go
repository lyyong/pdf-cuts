package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"
)

func main() {
	dir, _ := os.MkdirTemp("", "pdfctx")
	defer os.RemoveAll(dir)
	api.ExtractContentFile(os.Args[1], dir, []string{"1"}, model.NewDefaultConfiguration())
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		b, _ := os.ReadFile(filepath.Join(dir, e.Name()))
		lines := strings.Split(string(b), "\n")
		minX, maxX := 1e9, -1e9
		nFilled := 0
		for _, l := range lines {
			l = strings.TrimSpace(l)
			if strings.Contains(l, " re ") && (strings.HasSuffix(l, "f*") || strings.HasSuffix(l, "f") || strings.HasSuffix(l, "S")) {
				parts := strings.Fields(l)
				// format: n X Y W H re f*   OR   X Y W H re f
				x, _ := strconv.ParseFloat(parts[len(parts)-6], 64)
				w, _ := strconv.ParseFloat(parts[len(parts)-4], 64)
				h, _ := strconv.ParseFloat(parts[len(parts)-3], 64)
				if x < minX {
					minX = x
				}
				if x+w > maxX {
					maxX = x + w
				}
				nFilled++
				if w > 5 {
					fmt.Printf("wide: x=%.1f w=%.1f h=%.1f\n", x, w, h)
				}
			}
		}
		fmt.Printf("painted rects: %d, x extent [%.1f..%.1f] = %.1fpt = %.1fmm\n",
			nFilled, minX, maxX, maxX-minX, (maxX-minX)*25.4/72)
	}
}
