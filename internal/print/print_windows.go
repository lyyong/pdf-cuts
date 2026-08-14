// Package print implements Windows printer enumeration and GDI bitmap printing
// with physical size control (millimetres) and per-job page copies.
package print

import (
	"fmt"
	"image"
	"image/draw"
	"math"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	winspool = windows.NewLazySystemDLL("winspool.drv")
	gdi32    = windows.NewLazySystemDLL("gdi32.dll")

	procEnumPrintersW       = winspool.NewProc("EnumPrintersW")
	procOpenPrinterW        = winspool.NewProc("OpenPrinterW")
	procClosePrinter        = winspool.NewProc("ClosePrinter")
	procGetDefaultPrinterW  = winspool.NewProc("GetDefaultPrinterW")
	procDocumentPropertiesW = winspool.NewProc("DocumentPropertiesW")

	procCreateDCW     = gdi32.NewProc("CreateDCW")
	procDeleteDC      = gdi32.NewProc("DeleteDC")
	procStartDocW     = gdi32.NewProc("StartDocW")
	procStartPage     = gdi32.NewProc("StartPage")
	procEndPage       = gdi32.NewProc("EndPage")
	procEndDoc        = gdi32.NewProc("EndDoc")
	procAbortDoc      = gdi32.NewProc("AbortDoc")
	procGetDeviceCaps = gdi32.NewProc("GetDeviceCaps")
	procStretchDIBits = gdi32.NewProc("StretchDIBits")
)

const (
	printerEnumLocal       = 0x00000002
	printerEnumConnections = 0x00000004

	dmInBuffer  = 0x00000001
	dmOutBuffer = 0x00000002

	logPixelsX = 88
	logPixelsY = 90

	dibRGBColors = 0
	srcCopy      = 0x00CC0020
)

// printerInfo2 mirrors the PRINTER_INFO_2W struct (level 2).
type printerInfo2 struct {
	ServerName      *uint16
	PrinterName     *uint16
	ShareName       *uint16
	PortName        *uint16
	DriverName      *uint16
	Comment         *uint16
	Location        *uint16
	DevMode         uintptr
	SepFile         *uint16
	PrintProcessor  *uint16
	DataType        *uint16
	Parameters      *uint16
	SecurityDesc    uintptr
	Attributes      uint32
	Priority        uint32
	DefaultPriority uint32
	StartTime       uint32
	UntilTime       uint32
	Status          uint32
	CJobs           uint32
	AveragePPM      uint32
}

// devMode mirrors the DEVMODEW struct (public portion, 220 bytes).
// Field offsets follow the Windows header exactly; do not reorder.
type devMode struct {
	DeviceName       [32]uint16
	SpecVersion      uint16
	DriverVersion    uint16
	Size             uint16
	DriverExtra      uint16
	Fields           uint32
	Orientation      int16
	PaperSize        int16
	PaperLength      int16
	PaperWidth       int16
	Scale            int16
	Copies           int16
	DefaultSource    int16
	PrintQuality     int16
	Color            int16
	Duplex           int16
	YResolution      int16
	TTOption         int16
	Collate          int16
	FormName         [32]uint16
	LogPixels        uint16
	BitsPerPel       uint32
	PelsWidth        uint32
	PelsHeight       uint32
	DisplayFlags     uint32
	DisplayFrequency uint32
	ICMMethod        uint32
	ICMIntent        uint32
	MediaType        uint32
	DitherType       uint32
	Reserved1        uint32
	Reserved2        uint32
	PanningWidth     uint32
	PanningHeight    uint32
}

type docInfo struct {
	cbSize   int32
	docName  *uint16
	output   *uint16
	datatype *uint16
	fwType   uint32
}

type bitmapInfoHeader struct {
	biSize          uint32
	biWidth         int32
	biHeight        int32
	biPlanes        uint16
	biBitCount      uint16
	biCompression   uint32
	biSizeImage     uint32
	biXPelsPerMeter int32
	biYPelsPerMeter int32
	biClrUsed       uint32
	biClrImportant  uint32
}

type bitmapInfo struct {
	bmiHeader bitmapInfoHeader
}

// Printers returns the names of all local and network printers.
func Printers() ([]string, error) {
	var needed, returned uint32
	r, _, e := procEnumPrintersW.Call(
		printerEnumLocal|printerEnumConnections,
		0, 2,
		0, 0,
		uintptr(unsafe.Pointer(&needed)),
		uintptr(unsafe.Pointer(&returned)),
	)
	if r == 0 && e != windows.ERROR_INSUFFICIENT_BUFFER {
		return nil, fmt.Errorf("EnumPrinters: %w", e)
	}
	if needed == 0 {
		return nil, nil
	}
	buf := make([]byte, needed)
	r, _, e = procEnumPrintersW.Call(
		printerEnumLocal|printerEnumConnections,
		0, 2,
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(needed),
		uintptr(unsafe.Pointer(&needed)),
		uintptr(unsafe.Pointer(&returned)),
	)
	if r == 0 {
		return nil, fmt.Errorf("EnumPrinters: %w", e)
	}
	infos := unsafe.Slice((*printerInfo2)(unsafe.Pointer(&buf[0])), returned)
	names := make([]string, 0, len(infos))
	for _, pi := range infos {
		if pi.PrinterName != nil {
			names = append(names, windows.UTF16PtrToString(pi.PrinterName))
		}
	}
	return names, nil
}

// DefaultPrinter returns the system default printer name.
func DefaultPrinter() (string, error) {
	var n uint32
	r, _, e := procGetDefaultPrinterW.Call(0, uintptr(unsafe.Pointer(&n)))
	if r == 0 && e != windows.ERROR_INSUFFICIENT_BUFFER {
		return "", fmt.Errorf("GetDefaultPrinter: %w", e)
	}
	buf := make([]uint16, n)
	r, _, e = procGetDefaultPrinterW.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&n)))
	if r == 0 {
		return "", fmt.Errorf("GetDefaultPrinter: %w", e)
	}
	return windows.UTF16ToString(buf), nil
}

// Job describes one print job: an image printed at an exact physical size.
type Job struct {
	Printer  string
	DocName  string
	WidthMM  float64
	HeightMM float64
	Copies   int
	Image    image.Image
	// OutputPath redirects the print job to a file (used for testing with
	// "Microsoft Print to PDF"; empty means normal printing).
	OutputPath string
}

// PixelSize converts a physical size in mm to device pixels at the given DPI.
func PixelSize(widthMM, heightMM float64, dpiX, dpiY int) (int, int) {
	w := int(math.Round(widthMM / 25.4 * float64(dpiX)))
	h := int(math.Round(heightMM / 25.4 * float64(dpiY)))
	if w < 1 {
		w = 1
	}
	if h < 1 {
		h = 1
	}
	return w, h
}

// Print sends job to the printer: copies are separate pages in one print job.
func Print(job Job) error {
	if job.Copies < 1 {
		job.Copies = 1
	}
	namePtr, err := windows.UTF16PtrFromString(job.Printer)
	if err != nil {
		return err
	}
	docNamePtr, err := windows.UTF16PtrFromString(job.DocName)
	if err != nil {
		return err
	}

	var h windows.Handle
	r, _, e := procOpenPrinterW.Call(uintptr(unsafe.Pointer(namePtr)), uintptr(unsafe.Pointer(&h)), 0)
	if r == 0 {
		return fmt.Errorf("OpenPrinter(%s): %w", job.Printer, e)
	}
	defer procClosePrinter.Call(uintptr(h))

	// Fetch the printer's current DEVMODE (needed for CreateDC so the driver
	// gets its real configuration: paper, tray, resolution).
	size, _, _ := procDocumentPropertiesW.Call(0, uintptr(h), uintptr(unsafe.Pointer(namePtr)), 0, 0, 0)
	if size == 0 {
		return fmt.Errorf("DocumentProperties: could not query DEVMODE size")
	}
	dm := make([]byte, size)
	r, _, e = procDocumentPropertiesW.Call(0, uintptr(h), uintptr(unsafe.Pointer(namePtr)),
		uintptr(unsafe.Pointer(&dm[0])), uintptr(unsafe.Pointer(&dm[0])), dmInBuffer|dmOutBuffer)
	if r == 0 {
		return fmt.Errorf("DocumentProperties: %w", e)
	}

	hdc, _, _ := procCreateDCW.Call(0, uintptr(unsafe.Pointer(namePtr)), 0, uintptr(unsafe.Pointer(&dm[0])))
	if hdc == 0 {
		return fmt.Errorf("CreateDC(%s) failed", job.Printer)
	}
	defer procDeleteDC.Call(hdc)

	dpiX := int(getDeviceCaps(hdc, logPixelsX))
	dpiY := int(getDeviceCaps(hdc, logPixelsY))
	if dpiX < 1 || dpiY < 1 {
		return fmt.Errorf("GetDeviceCaps returned invalid DPI (%d x %d)", dpiX, dpiY)
	}

	dstW, dstH := PixelSize(job.WidthMM, job.HeightMM, dpiX, dpiY)
	bgra, imgW, imgH := toBGRA(job.Image)

	di := docInfo{
		cbSize:  int32(unsafe.Sizeof(docInfo{})),
		docName: docNamePtr,
	}
	if job.OutputPath != "" {
		outPtr, err := windows.UTF16PtrFromString(job.OutputPath)
		if err != nil {
			return err
		}
		di.output = outPtr
	}
	jobID, _, e := procStartDocW.Call(hdc, uintptr(unsafe.Pointer(&di)))
	if jobID == 0 {
		return fmt.Errorf("StartDoc: %w", e)
	}

	for range job.Copies {
		if r, _, e = procStartPage.Call(hdc); r == 0 {
			procAbortDoc.Call(hdc)
			return fmt.Errorf("StartPage: %w", e)
		}
		ok := dib(hdc, bgra, imgW, imgH, dstW, dstH)
		procEndPage.Call(hdc)
		if !ok {
			procAbortDoc.Call(hdc)
			return fmt.Errorf("StretchDIBits failed (size %d x %d at %d dpi)", dstW, dstH, dpiX)
		}
	}

	if r, _, e = procEndDoc.Call(hdc); r == 0 {
		return fmt.Errorf("EndDoc: %w", e)
	}
	return nil
}

func getDeviceCaps(hdc uintptr, index int) uint32 {
	r, _, _ := procGetDeviceCaps.Call(hdc, uintptr(index))
	return uint32(r)
}

func dib(hdc uintptr, pix []byte, srcW, srcH, dstW, dstH int) bool {
	bi := bitmapInfo{bmiHeader: bitmapInfoHeader{
		biSize:        uint32(unsafe.Sizeof(bitmapInfoHeader{})),
		biWidth:       int32(srcW),
		biHeight:      -int32(srcH), // top-down DIB
		biPlanes:      1,
		biBitCount:    32,
		biCompression: 0, // BI_RGB
	}}
	r, _, _ := procStretchDIBits.Call(
		hdc,
		0, 0, uintptr(dstW), uintptr(dstH),
		0, 0, uintptr(srcW), uintptr(srcH),
		uintptr(unsafe.Pointer(&pix[0])),
		uintptr(unsafe.Pointer(&bi)),
		dibRGBColors,
		srcCopy,
	)
	return int(r) != 0 // GDI_ERROR == -1, 0 = error; anything else ok
}

// toBGRA composites img onto white and converts to 32bpp BGRA, top-down.
func toBGRA(img image.Image) ([]byte, int, int) {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	rgba := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(rgba, rgba.Bounds(), image.White, image.Point{}, draw.Src)
	draw.Draw(rgba, rgba.Bounds(), img, b.Min, draw.Over)

	pix := make([]byte, w*h*4)
	for i := range w * h {
		off := i * 4
		pix[off+0] = rgba.Pix[off+2] // B
		pix[off+1] = rgba.Pix[off+1] // G
		pix[off+2] = rgba.Pix[off+0] // R
		pix[off+3] = rgba.Pix[off+3] // A
	}
	return pix, w, h
}
