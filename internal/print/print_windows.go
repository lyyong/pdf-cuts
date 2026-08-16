// Package print implements Windows printer enumeration and GDI bitmap printing
// with physical size control (millimetres) and per-job page copies.
package print

import (
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/draw"
	"math"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

var (
	winspool = windows.NewLazySystemDLL("winspool.drv")
	gdi32    = windows.NewLazySystemDLL("gdi32.dll")

	procEnumPrintersW       = winspool.NewProc("EnumPrintersW")
	procOpenPrinterW        = winspool.NewProc("OpenPrinterW")
	procClosePrinter        = winspool.NewProc("ClosePrinter")
	procGetDefaultPrinterW  = winspool.NewProc("GetDefaultPrinterW")
	procGetPrinterW         = winspool.NewProc("GetPrinterW")
	procDocumentPropertiesW = winspool.NewProc("DocumentPropertiesW")
	procDeviceCapabilitiesW = winspool.NewProc("DeviceCapabilitiesW")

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

	// DEVMODE dmFields bit flags and paper/orientation values (wingdi.h).
	dmOrientation    = 0x00000001
	dmPaperSize      = 0x00000002
	dmPaperLength    = 0x00000004
	dmPaperWidth     = 0x00000008
	dmCopies         = 0x00000100
	dmCollate        = 0x00008000
	dmOrientPortrait = 1
	dmPaperUser      = 256 // DMPAPER_USER: custom paper size

	dcPaperSize = 8 // DeviceCapabilitiesW DC_PAPERSIZE (tenths of mm)

	logPixelsX = 88
	logPixelsY = 90

	horzSize = 4  // GetDeviceCaps: physical width in mm
	vertSize = 6  // GetDeviceCaps: physical height in mm
	horzRes  = 8  // GetDeviceCaps: printable width in px
	vertRes  = 10 // GetDeviceCaps: printable height in px

	physicalWidth  = 110 // GetDeviceCaps: physical page width in px
	physicalHeight = 111 // GetDeviceCaps: physical page height in px
	physicalOffX   = 112 // GetDeviceCaps: printable origin offset from page left
	physicalOffY   = 113 // GetDeviceCaps: printable origin offset from page top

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
	// PaperWidthMM/PaperHeightMM is the PHYSICAL label (paper) size. Thermal
	// label printers feed and scale at the driver's selected form size, so the
	// form must be the loaded label size, not the content size — setting it to
	// the content size makes the printer misfeed (blank labels / content on
	// the wrong label). When >0 the driver's form is forced to this size and
	// the content (WidthMM x HeightMM) is drawn inside it; when 0 the driver's
	// current form is kept.
	PaperWidthMM  float64
	PaperHeightMM float64
	// Binarize thresholds the image to pure black/white before sending it to
	// the printer. Label printers are effectively 1-bit, and anti-aliased
	// (grayscale) text edges from a 300 DPI render print blurry; thresholding
	// keeps text and barcodes crisp.
	Binarize bool
	// Log receives per-job diagnostics (DPI, form the driver actually used...)
	// so size-mismatch problems are diagnosable from the app log.
	Log func(format string, args ...any)
}

func (j Job) logf(format string, args ...any) {
	if j.Log != nil {
		j.Log(format, args...)
	}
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

// printerPort returns the PRINTER_INFO_2W port name (needed by
// DeviceCapabilitiesW) for printer handle h.
func printerPort(h windows.Handle) string {
	var needed uint32
	r, _, _ := procGetPrinterW.Call(uintptr(h), 2, 0, 0, uintptr(unsafe.Pointer(&needed)))
	if r == 0 || needed == 0 {
		return ""
	}
	buf := make([]byte, needed)
	r, _, _ = procGetPrinterW.Call(uintptr(h), 2, uintptr(unsafe.Pointer(&buf[0])),
		uintptr(needed), uintptr(unsafe.Pointer(&needed)))
	if r == 0 {
		return ""
	}
	pi := (*printerInfo2)(unsafe.Pointer(&buf[0]))
	if pi.PortName == nil {
		return ""
	}
	return windows.UTF16PtrToString(pi.PortName)
}

// paperSizeIndex finds the driver's built-in paper form (1-based DMPAPER_
// index, DC_PAPERSIZE array is in the same order) whose size in tenths of mm
// exactly matches widthMM x heightMM. Returns 0 when there is no exact match
// (caller should fall back to DMPAPER_USER custom size).
func paperSizeIndex(name, port string, widthMM, heightMM float64) int {
	tw := int32(math.Round(widthMM * 10))
	th := int32(math.Round(heightMM * 10))
	namePtr, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return 0
	}
	var portPtr *uint16
	if port != "" {
		if p, err := windows.UTF16PtrFromString(port); err == nil {
			portPtr = p
		}
	}
	n, _, _ := procDeviceCapabilitiesW.Call(uintptr(unsafe.Pointer(namePtr)), uintptr(unsafe.Pointer(portPtr)),
		dcPaperSize, 0, 0)
	// Failure returns DWORD -1 (0xFFFFFFFF). Mask to the low 32 bits: the
	// upper half of RAX is unspecified on x64.
	if n == 0 || n&0xFFFFFFFF == 0xFFFFFFFF {
		return 0
	}
	buf := make([]byte, int(n)*4) // each paper: SHORT width + SHORT height
	r, _, _ := procDeviceCapabilitiesW.Call(uintptr(unsafe.Pointer(namePtr)), uintptr(unsafe.Pointer(portPtr)),
		dcPaperSize, uintptr(unsafe.Pointer(&buf[0])), 0)
	if r != n {
		return 0
	}
	for i := range int(n) {
		p := *(*[2]int16)(unsafe.Pointer(&buf[i*4]))
		if int32(p[0]) == tw && int32(p[1]) == th {
			return i + 1
		}
	}
	return 0
}

// setPaperSize edits the DEVMODE so the driver selects a form of exactly
// widthMM x heightMM (tenths of mm): paperIndex = 1-based DMPAPER_ index
// from paperSizeIndex (0 = custom DMPAPER_USER size via PaperWidth/Length).
func setPaperSize(dm *devMode, widthMM, heightMM float64, paperIndex int) {
	if widthMM <= 0 || heightMM <= 0 {
		return
	}
	dm.Fields |= dmOrientation | dmPaperSize | dmPaperLength | dmPaperWidth
	dm.Orientation = dmOrientPortrait
	dm.PaperWidth = int16(math.Round(widthMM * 10))
	dm.PaperLength = int16(math.Round(heightMM * 10))
	if paperIndex > 0 {
		dm.PaperSize = int16(paperIndex) // exact built-in form
	} else {
		dm.PaperSize = dmPaperUser // custom size via PaperWidth/PaperLength
	}
}

// ErrNeedAdminLabelSize is returned by Print when the driver requires its
// private FORMS label-size registry table to be written but the process lacks
// admin rights. Callers can elevate and retry (see ApplyXprinterForms).
var ErrNeedAdminLabelSize = errors.New("admin rights required to set the label size")

// activeFormEntry returns the FORMS table entry the driver currently uses:
// 0 for the "USER" custom form, or the selected preset index. The driver
// encodes the selection in the DEVMODE as dmPaperSize = DMPAPER_USER + index.
func activeFormEntry(printer string) int {
	namePtr, err := windows.UTF16PtrFromString(printer)
	if err != nil {
		return 0
	}
	var h windows.Handle
	r, _, _ := procOpenPrinterW.Call(uintptr(unsafe.Pointer(namePtr)), uintptr(unsafe.Pointer(&h)), 0)
	if r == 0 {
		return 0
	}
	defer procClosePrinter.Call(uintptr(h))
	size, _, _ := procDocumentPropertiesW.Call(0, uintptr(h), uintptr(unsafe.Pointer(namePtr)), 0, 0, 0)
	if size == 0 {
		return 0
	}
	dm := make([]byte, size)
	r, _, _ = procDocumentPropertiesW.Call(0, uintptr(h), uintptr(unsafe.Pointer(namePtr)),
		uintptr(unsafe.Pointer(&dm[0])), uintptr(unsafe.Pointer(&dm[0])), dmInBuffer|dmOutBuffer)
	if r == 0 {
		return 0
	}
	d := (*devMode)(unsafe.Pointer(&dm[0]))
	if ps := int(d.PaperSize); ps > dmPaperUser && ps <= dmPaperUser+64 {
		return ps - dmPaperUser
	}
	return 0
}

// patchFormsBlob updates one entry of an Xprinter/Hanin label-driver FORMS
// table: 112-byte entries, name (UTF-16) at +4, label width/length in
// micrometres at +68/+72 (u32 LE). entry 0 is "USER", entries 1+ are the
// driver's built-in presets. The driver reads the ACTIVE entry at print time.
func patchFormsBlob(v []byte, widthMM, heightMM float64, entry int) ([]byte, error) {
	if len(v) < 76 || len(v)%112 != 0 {
		return nil, fmt.Errorf("unexpected FORMS layout (%d bytes)", len(v))
	}
	if entry < 0 || entry*112+76 > len(v) {
		return nil, fmt.Errorf("FORM entry %d out of range", entry)
	}
	if entry == 0 {
		name := windows.UTF16ToString(unsafe.Slice((*uint16)(unsafe.Pointer(&v[4])), 32))
		if name != "USER" {
			return nil, fmt.Errorf("unexpected FORMS entry 0 name %q (not USER)", name)
		}
	}
	out := append([]byte(nil), v...)
	off := entry * 112
	binary.LittleEndian.PutUint32(out[off+68:], uint32(math.Round(widthMM*1000)))
	binary.LittleEndian.PutUint32(out[off+72:], uint32(math.Round(heightMM*1000)))
	return out, nil
}

// applyXprinterForms sets the printer's label size through the driver's
// private FORMS registry table (HKLM — needs admin rights), patching whichever
// entry the driver currently uses (USER custom or the selected preset).
func applyXprinterForms(printer string, widthMM, heightMM float64) error {
	path := `SYSTEM\CurrentControlSet\Control\Print\Printers\` + printer + `\PrinterDriverData`
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, path, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return fmt.Errorf("open printer driver data (admin needed?): %w", err)
	}
	defer k.Close()
	v, _, err := k.GetBinaryValue("FORMS")
	if err != nil {
		return fmt.Errorf("read FORMS: %w", err)
	}
	out, err := patchFormsBlob(v, widthMM, heightMM, activeFormEntry(printer))
	if err != nil {
		return err
	}
	if err := k.SetBinaryValue("FORMS", out); err != nil {
		return fmt.Errorf("write FORMS: %w", err)
	}
	return nil
}

// ApplyXprinterForms sets the printer's label size via its FORMS registry
// table. Used by the elevated helper process (needs admin rights).
func ApplyXprinterForms(printer string, widthMM, heightMM float64) error {
	return applyXprinterForms(printer, widthMM, heightMM)
}

// PhysicalPaper returns the printer's current physical paper size in mm as
// reported by GetDeviceCaps(HORZSIZE/VERTSIZE) after CreateDC (the driver
// reads its active FORMS entry at DC creation, so this reflects the real
// label size, not the stale DEVMODE metadata).
func PhysicalPaper(printer string) (int, int, error) {
	namePtr, err := windows.UTF16PtrFromString(printer)
	if err != nil {
		return 0, 0, err
	}
	var h windows.Handle
	r, _, e := procOpenPrinterW.Call(uintptr(unsafe.Pointer(namePtr)), uintptr(unsafe.Pointer(&h)), 0)
	if r == 0 {
		return 0, 0, fmt.Errorf("OpenPrinter(%s): %w", printer, e)
	}
	defer procClosePrinter.Call(uintptr(h))
	size, _, _ := procDocumentPropertiesW.Call(0, uintptr(h), uintptr(unsafe.Pointer(namePtr)), 0, 0, 0)
	if size == 0 {
		return 0, 0, fmt.Errorf("DocumentProperties: could not query DEVMODE size")
	}
	dm := make([]byte, size)
	r, _, e = procDocumentPropertiesW.Call(0, uintptr(h), uintptr(unsafe.Pointer(namePtr)),
		uintptr(unsafe.Pointer(&dm[0])), uintptr(unsafe.Pointer(&dm[0])), dmInBuffer|dmOutBuffer)
	if r == 0 {
		return 0, 0, fmt.Errorf("DocumentProperties: %w", e)
	}
	hdc, _, _ := procCreateDCW.Call(0, uintptr(unsafe.Pointer(namePtr)), 0, uintptr(unsafe.Pointer(&dm[0])))
	if hdc == 0 {
		return 0, 0, fmt.Errorf("CreateDC(%s) failed", printer)
	}
	defer procDeleteDC.Call(hdc)
	return int(getDeviceCaps(hdc, horzSize)), int(getDeviceCaps(hdc, vertSize)), nil
}

// paperMatches reports whether the driver's physical size (mm) equals the
// requested size within tolerance.
func paperMatches(physW, physH int, widthMM, heightMM float64) bool {
	pw, ph := int(math.Round(widthMM)), int(math.Round(heightMM))
	return physW > 0 && physH > 0 &&
		math.Abs(float64(physW)-float64(pw)) <= 3 &&
		math.Abs(float64(physH)-float64(ph)) <= 3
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
	dmd := (*devMode)(unsafe.Pointer(&dm[0]))

	// Never inherit the driver's stored copy count / collation: copies are
	// produced by our own StartPage loop below. A stale dmCopies (e.g. 5) in
	// the saved DEVMODE makes the driver replicate each page.
	dmd.Fields |= dmCopies | dmCollate
	dmd.Copies = 1
	dmd.Collate = 0

	// Paper/form selection. Thermal label printers feed and scale at the
	// selected form size, so the form must be the PHYSICAL label size
	// (PaperWidthMM/HeightMM), not the content size (WidthMM/HeightMM).
	// Forcing a content-size form that differs from the loaded labels makes
	// the printer misfeed (extra blank labels, content on the wrong label,
	// driver-side rescaling). When no paper size is given, keep the driver's
	// current form and draw the content at its exact mm size inside it.
	forcePaper := job.PaperWidthMM > 0 && job.PaperHeightMM > 0
	paperW, paperH := job.WidthMM, job.HeightMM
	if forcePaper {
		paperW, paperH = job.PaperWidthMM, job.PaperHeightMM
		port := printerPort(h)
		idx := paperSizeIndex(job.Printer, port, paperW, paperH)
		setPaperSize(dmd, paperW, paperH, idx)
		r, _, e = procDocumentPropertiesW.Call(0, uintptr(h), uintptr(unsafe.Pointer(namePtr)),
			uintptr(unsafe.Pointer(&dm[0])), uintptr(unsafe.Pointer(&dm[0])), dmInBuffer|dmOutBuffer)
		if r == 0 {
			return fmt.Errorf("DocumentProperties(apply paper size): %w", e)
		}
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

	// Diagnostics: report what the driver actually used so paper/form
	// mismatches are visible in app.log.
	physW := int(getDeviceCaps(hdc, horzSize))
	physH := int(getDeviceCaps(hdc, vertSize))
	printW := int(getDeviceCaps(hdc, horzRes))
	printH := int(getDeviceCaps(hdc, vertRes))
	printWmm := float64(printW) / float64(dpiX) * 25.4
	printHmm := float64(printH) / float64(dpiY) * 25.4
	job.logf("print job: printer=%q dpi=%dx%d paper(physical)=%dx%dmm printable=%.1fx%.1fmm "+
		"content=%.1fx%.1fmm formRequested=%v paper=%.1fx%.1fmm copies=%d",
		job.Printer, dpiX, dpiY, physW, physH, printWmm, printHmm,
		job.WidthMM, job.HeightMM, forcePaper, paperW, paperH, job.Copies)
	if physH > 0 && float64(physH) > job.HeightMM*1.5+5 {
		job.logf("print job: WARNING driver paper height %dmm is much larger than content height %.1fmm — "+
			"the driver form does not match the loaded labels; set the label size in the driver "+
			"printer preferences or enter it in the app's paper-size fields", physH, job.HeightMM)
	}
	if printWmm+1 < job.WidthMM {
		job.logf("print job: WARNING printable width %.1fmm < content width %.1fmm — content will be clipped", printWmm, job.WidthMM)
	}

	// Fail fast when the requested paper size was not adopted. Xprinter-style
	// label drivers ignore the public DEVMODE paper fields and keep the label
	// size in their private FORMS registry table — try writing it directly.
	if forcePaper && physW > 0 && physH > 0 &&
		!paperMatches(physW, physH, paperW, paperH) {
		pw, ph := int(math.Round(paperW)), int(math.Round(paperH))
		applied := false
		if err := applyXprinterForms(job.Printer, paperW, paperH); err != nil {
			job.logf("print job: FORMS registry apply failed: %v", err)
			if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
				return fmt.Errorf("%w: %v", ErrNeedAdminLabelSize, err)
			}
			// No FORMS table → not an Xprinter-style label driver (e.g.
			// Microsoft Print to PDF). Best effort: keep the driver's current
			// form and draw the content at its exact size centred on it.
			job.logf("print job: WARNING %q has no FORMS label-size table — paper stays "+
				"%dx%dmm; content is drawn at exact size centred. Set the paper in the "+
				"printer preferences if %dx%dmm is required.", job.Printer, physW, physH, pw, ph)
		} else {
			applied = true
			job.logf("print job: label size set via FORMS registry to %dx%dmm", pw, ph)
			procDeleteDC.Call(hdc)
			r, _, e = procDocumentPropertiesW.Call(0, uintptr(h), uintptr(unsafe.Pointer(namePtr)),
				uintptr(unsafe.Pointer(&dm[0])), uintptr(unsafe.Pointer(&dm[0])), dmInBuffer|dmOutBuffer)
			if r == 0 {
				return fmt.Errorf("DocumentProperties(re-fetch after label-size apply): %w", e)
			}
			hdc, _, _ = procCreateDCW.Call(0, uintptr(unsafe.Pointer(namePtr)), 0, uintptr(unsafe.Pointer(&dm[0])))
			if hdc == 0 {
				return fmt.Errorf("CreateDC(%s) failed after label-size apply", job.Printer)
			}
			defer procDeleteDC.Call(hdc)
			physW = int(getDeviceCaps(hdc, horzSize))
			physH = int(getDeviceCaps(hdc, vertSize))
			printW = int(getDeviceCaps(hdc, horzRes))
			printH = int(getDeviceCaps(hdc, vertRes))
			printWmm = float64(printW) / float64(dpiX) * 25.4
			printHmm = float64(printH) / float64(dpiY) * 25.4
		}
		if applied && !paperMatches(physW, physH, paperW, paperH) {
			return fmt.Errorf("已自动写入打印机标签尺寸 %d×%dmm，但驱动仍使用 %d×%dmm。\n\n"+
				"请在 Windows 打印机首选项中手动将标签尺寸设为 %d×%dmm（和实际标签一致），\n"+
				"然后在程序里把\"纸张宽度/高度\"留空重新打印。",
				pw, ph, physW, physH, pw, ph)
		}
	}

	dstW, dstH := PixelSize(job.WidthMM, job.HeightMM, dpiX, dpiY)

	// Scale the content down (keep aspect ratio) when it exceeds the printable
	// area so it is never truncated, then centre it on the PHYSICAL page: the
	// DC origin sits at the printable-area corner, which is PHYSICALOFFSETX/Y
	// from the physical page corner, so device coords of the physical centre
	// are (phys/2 - offset).
	dstW, dstH = fitToPrintable(dstW, dstH, printW, printH)
	// Physical-page geometry in device px. Offsets can be negative, and
	// GetDeviceCaps returns them as DWORD — sign-extend via int32.
	pgW := int(int32(getDeviceCaps(hdc, physicalWidth)))
	pgH := int(int32(getDeviceCaps(hdc, physicalHeight)))
	offX := int(int32(getDeviceCaps(hdc, physicalOffX)))
	offY := int(int32(getDeviceCaps(hdc, physicalOffY)))
	dstX := (pgW-dstW)/2 - offX
	dstY := (pgH-dstH)/2 - offY
	if dstX < 0 {
		dstX = 0
	}
	if dstY < 0 {
		dstY = 0
	}
	if dstX+dstW > printW {
		dstX = printW - dstW
	}
	if dstY+dstH > printH {
		dstY = printH - dstH
	}
	if dstX < 0 {
		dstX = 0
	}
	if dstY < 0 {
		dstY = 0
	}
	job.logf("print job: content %dx%dpx centred on %dx%dmm label at %d,%d (printable %dx%d offset %d,%d)",
		dstW, dstH, physW, physH, dstX, dstY, printW, printH, offX, offY)

	bgra, imgW, imgH := toBGRA(job.Image, job.Binarize)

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
		ok := dib(hdc, bgra, imgW, imgH, dstX, dstY, dstW, dstH)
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

func dib(hdc uintptr, pix []byte, srcW, srcH, dstX, dstY, dstW, dstH int) bool {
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
		uintptr(dstX), uintptr(dstY), uintptr(dstW), uintptr(dstH),
		0, 0, uintptr(srcW), uintptr(srcH),
		uintptr(unsafe.Pointer(&pix[0])),
		uintptr(unsafe.Pointer(&bi)),
		dibRGBColors,
		srcCopy,
	)
	return int(r) != 0 // GDI_ERROR == -1, 0 = error; anything else ok
}

// toBGRA composites img onto white and converts to 32bpp BGRA, top-down.
// When binarize is true the composite is first thresholded to pure black and
// white (see otsuThreshold) so text and barcode edges stay crisp on 1-bit
// thermal label printers.
func toBGRA(img image.Image, binarize bool) ([]byte, int, int) {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	rgba := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(rgba, rgba.Bounds(), image.White, image.Point{}, draw.Src)
	draw.Draw(rgba, rgba.Bounds(), img, b.Min, draw.Over)

	if binarize {
		thr := otsuThreshold(rgba)
		for i := 0; i < len(rgba.Pix); i += 4 {
			g := lum(rgba.Pix[i], rgba.Pix[i+1], rgba.Pix[i+2])
			if g <= thr {
				rgba.Pix[i], rgba.Pix[i+1], rgba.Pix[i+2] = 0, 0, 0
			} else {
				rgba.Pix[i], rgba.Pix[i+1], rgba.Pix[i+2] = 255, 255, 255
			}
			rgba.Pix[i+3] = 255
		}
	}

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

// centerOffset returns the top-left offset that centres a dst-sized item
// inside an area-sized printable region, clamped to 0 when it does not fit.
func centerOffset(dst, area int) int {
	if dst < area {
		return (area - dst) / 2
	}
	return 0
}

// fitToPrintable scales dst down to fit inside the printable area (preserving
// aspect ratio) so content is never truncated; unknown (<=0) areas are kept.
func fitToPrintable(dstW, dstH, printW, printH int) (int, int) {
	if printW > 0 && printH > 0 && (dstW > printW || dstH > printH) {
		fit := math.Min(float64(printW)/float64(dstW), float64(printH)/float64(dstH))
		return int(math.Round(float64(dstW) * fit)), int(math.Round(float64(dstH) * fit))
	}
	return dstW, dstH
}

// lum returns the perceptual luminance of an RGB pixel (0..255).
func lum(r, g, b byte) byte {
	return byte((int(r)*299 + int(g)*587 + int(b)*114) / 1000)
}

// otsuThreshold computes a global black/white threshold using Otsu's method
// over the grayscale histogram. For a uniform (all-white) image it returns
// 128, which keeps an empty region white.
func otsuThreshold(img *image.RGBA) uint8 {
	var hist [256]int
	for i := 0; i < len(img.Pix); i += 4 {
		hist[lum(img.Pix[i], img.Pix[i+1], img.Pix[i+2])]++
	}
	total := 0
	sum := 0
	for g, n := range hist {
		total += n
		sum += g * n
	}
	if total == 0 {
		return 128
	}
	sumB := 0
	wB := 0
	bestVar := 0.0
	best := 128
	for t := range 256 {
		wB += hist[t]
		if wB == 0 {
			continue
		}
		wF := total - wB
		if wF == 0 {
			break
		}
		sumB += t * hist[t]
		mB := float64(sumB) / float64(wB)
		mF := float64(sum-sumB) / float64(wF)
		between := float64(wB) * float64(wF) * (mB - mF) * (mB - mF)
		if between > bestVar {
			bestVar = between
			best = t
		}
	}
	return uint8(best)
}
