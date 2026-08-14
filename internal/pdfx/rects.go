package pdfx

import (
	"io"
	"os"
	"strconv"

	"github.com/pdfcpu/pdfcpu/pkg/api"

	"pdfcuts/internal/analyze"
)

// RectsFromFile extracts drawn rectangles per page in PDF user space (y-up).
// The ledongthuc/pdf reader returns raw content-stream coordinates without
// applying the transformation matrix, so we instead replay the page content
// through pdfcpu's extractor, tracking the CTM, and transform every 're'
// rectangle ourselves.
func RectsFromFile(path string) map[int][]analyze.Rect {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()

	out := map[int][]analyze.Rect{}
	err = api.ExtractContent(f, []string{"1-"}, func(rd io.Reader, pageNr int) error {
		src, err := io.ReadAll(rd)
		if err != nil {
			return err
		}
		out[pageNr] = replayContent(src)
		return nil
	}, nil)
	if err != nil {
		return nil
	}
	return out
}

// ctm is a PDF transformation matrix [a b c d e f].
type ctm [6]float64

var ctmIdentity = ctm{1, 0, 0, 1, 0, 0}

func ctmMul(m1, m2 ctm) ctm {
	return ctm{
		m1[0]*m2[0] + m1[1]*m2[2],
		m1[0]*m2[1] + m1[1]*m2[3],
		m1[2]*m2[0] + m1[3]*m2[2],
		m1[2]*m2[1] + m1[3]*m2[3],
		m1[4]*m2[0] + m1[5]*m2[2] + m2[4],
		m1[4]*m2[1] + m1[5]*m2[3] + m2[5],
	}
}

func (m ctm) apply(x, y float64) (float64, float64) {
	return m[0]*x + m[2]*y + m[4], m[1]*x + m[3]*y + m[5]
}

// replayContent tokenises a content stream, tracks the CTM and returns all
// 're' rectangles transformed into PDF user space.
func replayContent(src []byte) []analyze.Rect {
	var rects []analyze.Rect
	var stack []ctm
	m := ctmIdentity
	var nums []float64

	i := 0
	for i < len(src) {
		c := src[i]
		switch {
		case c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == 0x0c:
			i++
		case c == '%': // comment to end of line
			for i < len(src) && src[i] != '\n' {
				i++
			}
		case c == '/': // name
			i++
			for i < len(src) && !isDelim(src[i]) {
				i++
			}
		case c == '(' || c == ')' || c == '<' || c == '>' || c == '[' || c == ']' || c == '{' || c == '}':
			nums = nums[:0] // literal / array contents are never op operands
			i++             // skip literals/arrays/dicts (not needed here)
		case c >= '0' && c <= '9' || c == '-' || c == '+' || c == '.':
			j := i
			for j < len(src) && (src[j] >= '0' && src[j] <= '9' || src[j] == '.' || src[j] == '-' || src[j] == '+' || src[j] == 'e' || src[j] == 'E') {
				j++
			}
			if v, err := strconv.ParseFloat(string(src[i:j]), 64); err == nil {
				nums = append(nums, v)
			}
			i = j
		default:
			j := i
			for j < len(src) && !isDelim(src[j]) {
				j++
			}
			op := string(src[i:j])
			switch op {
			case "q":
				stack = append(stack, m)
			case "Q":
				if n := len(stack); n > 0 {
					m = stack[n-1]
					stack = stack[:n-1]
				}
			case "cm":
				if len(nums) >= 6 {
					m = ctmMul(ctm{nums[0], nums[1], nums[2], nums[3], nums[4], nums[5]}, m)
				}
			case "re":
				if len(nums) >= 4 {
					x, y, w, h := nums[0], nums[1], nums[2], nums[3]
					x1, y1 := m.apply(x, y)
					x2, y2 := m.apply(x+w, y+h)
					rects = append(rects, analyze.Rect{
						X: minf(x1, x2), Y: minf(y1, y2),
						W: maxf(x1, x2) - minf(x1, x2),
						H: maxf(y1, y2) - minf(y1, y2),
					})
				}
			}
			nums = nums[:0] // every op consumes its operands (postfix syntax)
			if j > i {
				i = j
			} else {
				i++ // never stall on an unrecognised delimiter
			}
		}
	}
	return rects
}

func isDelim(c byte) bool {
	switch c {
	case ' ', '\t', '\r', '\n', 0x0c, '(', ')', '<', '>', '[', ']', '{', '}', '/', '%':
		return true
	}
	return false
}

func minf(a, b float64) float64 {
	if a < b {
		return a
	}
	return b
}

func maxf(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}
