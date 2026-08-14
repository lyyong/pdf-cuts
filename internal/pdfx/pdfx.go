// Package pdfx wraps the PDFium WebAssembly engine: text extraction with
// exact positions, page rendering and page dimensions.
package pdfx

import (
	"fmt"
	"image"
	"image/draw"
	"io"
	"os"
	"time"

	"github.com/klippa-app/go-pdfium"
	"github.com/klippa-app/go-pdfium/requests"
	"github.com/klippa-app/go-pdfium/responses"
	"github.com/klippa-app/go-pdfium/webassembly"

	"pdfcuts/internal/analyze"
)

// Service owns the PDFium runtime (one WASM worker for the app lifetime).
type Service struct {
	pool pdfium.Pool
	inst pdfium.Pdfium
}

// New initializes the PDFium WebAssembly runtime.
//
// Stdout/Stderr MUST be set to discard: when the app is launched from
// Explorer (double-click) the process has invalid std handles, and wazero's
// WASI layer calls GetFileType on them during module instantiation, which
// fails with "The handle is invalid".
func New() (*Service, error) {
	var lastErr error
	for attempt := range 2 {
		pool, err := webassembly.Init(webassembly.Config{
			MinIdle:  1,
			MaxIdle:  1,
			MaxTotal: 1,
			Stdout:   io.Discard,
			Stderr:   io.Discard,
		})
		if err != nil {
			lastErr = fmt.Errorf("init pdfium: %w", err)
		} else {
			inst, ierr := pool.GetInstance(30 * time.Second)
			if ierr == nil {
				return &Service{pool: pool, inst: inst}, nil
			}
			pool.Close()
			lastErr = fmt.Errorf("get pdfium instance: %w", ierr)
		}
		time.Sleep(time.Duration(attempt+1) * time.Second)
	}
	return nil, lastErr
}

// Close releases the PDFium runtime.
func (s *Service) Close() error {
	if err := s.inst.Close(); err != nil {
		s.pool.Close()
		return err
	}
	return s.pool.Close()
}

// Doc is an open PDF document.
type Doc struct {
	svc       *Service
	ref       *responses.OpenDocument
	pageCount int
}

// OpenDocument loads a PDF from disk.
func (s *Service) OpenDocument(path string) (*Doc, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	ref, err := s.inst.OpenDocument(&requests.OpenDocument{File: &data})
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	count, err := s.inst.FPDF_GetPageCount(&requests.FPDF_GetPageCount{Document: ref.Document})
	if err != nil {
		s.inst.FPDF_CloseDocument(&requests.FPDF_CloseDocument{Document: ref.Document})
		return nil, fmt.Errorf("page count: %w", err)
	}
	return &Doc{svc: s, ref: ref, pageCount: count.PageCount}, nil
}

// PageCount returns the number of pages.
func (d *Doc) PageCount() int { return d.pageCount }

// Close releases the document.
func (d *Doc) Close() {
	d.svc.inst.FPDF_CloseDocument(&requests.FPDF_CloseDocument{Document: d.ref.Document})
}

// PageSize returns the page size in points.
func (d *Doc) PageSize(index int) (w, h float64, err error) {
	resp, err := d.svc.inst.GetPageSize(&requests.GetPageSize{
		Page: requests.Page{ByIndex: &requests.PageByIndex{Document: d.ref.Document, Index: index}},
	})
	if err != nil {
		return 0, 0, err
	}
	return resp.Width, resp.Height, nil
}

// RenderPage renders a page (0-based) at the given DPI. The returned image is
// a private copy, safe to keep.
func (d *Doc) RenderPage(index, dpi int) (image.Image, error) {
	resp, err := d.svc.inst.RenderPageInDPI(&requests.RenderPageInDPI{
		Page: requests.Page{ByIndex: &requests.PageByIndex{Document: d.ref.Document, Index: index}},
		DPI:  dpi,
	})
	if err != nil {
		return nil, err
	}
	defer resp.Cleanup()
	src := resp.Result.RenderedImage
	b := src.Bounds()
	out := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(out, out.Bounds(), src, b.Min, draw.Src)
	return out, nil
}

// PageData holds everything needed for block detection on one page.
type PageData struct {
	Num    int
	W, H   float64 // points
	Text   []analyze.TextItem
	Runs   []analyze.TextRun
	Rects  []analyze.Rect
	Blocks []analyze.Block
}

// Page builds detection data for one page: chars, text runs and borders.
func (d *Doc) Page(index int) (*PageData, error) {
	pw, ph, err := d.PageSize(index)
	if err != nil {
		return nil, err
	}
	st, err := d.svc.inst.GetPageTextStructured(&requests.GetPageTextStructured{
		Page:                   requests.Page{ByIndex: &requests.PageByIndex{Document: d.ref.Document, Index: index}},
		Mode:                   requests.GetPageTextStructuredModeBoth,
		CollectFontInformation: true,
	})
	if err != nil {
		return nil, fmt.Errorf("text page %d: %w", index+1, err)
	}

	pd := &PageData{Num: index + 1, W: pw, H: ph}

	// PDFium CharPosition is in PDF user space: Left/Right are X, Top/Bottom
	// are the box's y-up top/bottom edges (verified against the rasterised
	// page: the barcode digits box at Bottom=47.2 sits inside the barcode
	// strip, which the render places near the page bottom).
	for _, ch := range st.Chars {
		if ch.Text == "\n" || ch.Text == "\r" {
			continue
		}
		fs := charFontSize(ch.FontInformation)
		pos := ch.PointPosition
		pd.Text = append(pd.Text, analyze.TextItem{
			S:        ch.Text,
			X:        pos.Left,
			Y:        pos.Bottom, // y-up baseline
			W:        pos.Right - pos.Left,
			FontSize: fs,
		})
	}
	for _, r := range st.Rects {
		fs := charFontSize(r.FontInformation)
		pos := r.PointPosition
		pd.Runs = append(pd.Runs, analyze.TextRun{
			Text:     r.Text,
			X:        pos.Left,
			Y:        pos.Bottom, // y-up bottom edge
			W:        pos.Right - pos.Left,
			H:        pos.Top - pos.Bottom,
			FontSize: fs,
		})
	}
	return pd, nil
}

func charFontSize(fi *responses.FontInformation) float64 {
	if fi == nil {
		return 10
	}
	if fi.RenderedSize > 0 {
		return fi.RenderedSize
	}
	if fi.Size > 0 {
		return fi.Size
	}
	return 10
}
