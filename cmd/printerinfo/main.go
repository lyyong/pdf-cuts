// Command printerinfo dumps the paper forms supported by the installed
// printers (tenths of mm) and which one matches a requested size.
package main

import (
	"fmt"
	"math"
	"os"
	"sort"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	winspool = windows.NewLazySystemDLL("winspool.drv")

	procEnumPrintersW       = winspool.NewProc("EnumPrintersW")
	procOpenPrinterW        = winspool.NewProc("OpenPrinterW")
	procClosePrinter        = winspool.NewProc("ClosePrinter")
	procGetPrinterW         = winspool.NewProc("GetPrinterW")
	procDocumentPropertiesW = winspool.NewProc("DocumentPropertiesW")
	procDeviceCapabilitiesW = winspool.NewProc("DeviceCapabilitiesW")
)

const (
	printerEnumLocal       = 0x00000002
	printerEnumConnections = 0x00000004

	dmInBuffer  = 0x00000001
	dmOutBuffer = 0x00000002

	dcPaperNames = 4 // DC_PAPERNAMES
	dcPaperSize  = 8 // DC_PAPERSIZE
)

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

type devMode struct {
	DeviceName    [32]uint16
	SpecVersion   uint16
	DriverVersion uint16
	Size          uint16
	DriverExtra   uint16
	Fields        uint32
	Orientation   int16
	PaperSize     int16
	PaperLength   int16
	PaperWidth    int16
	Scale         int16
	Copies        int16
	DefaultSource int16
	PrintQuality  int16
	Color         int16
	Duplex        int16
	YResolution   int16
	TTOption      int16
	Collate       int16
	FormName      [32]uint16
}

func printers() []struct{ name, port string } {
	var needed, returned uint32
	procEnumPrintersW.Call(printerEnumLocal|printerEnumConnections, 0, 2, 0, 0,
		uintptr(unsafe.Pointer(&needed)), uintptr(unsafe.Pointer(&returned)))
	if needed == 0 {
		return nil
	}
	buf := make([]byte, needed)
	r, _, _ := procEnumPrintersW.Call(printerEnumLocal|printerEnumConnections, 0, 2,
		uintptr(unsafe.Pointer(&buf[0])), uintptr(needed),
		uintptr(unsafe.Pointer(&needed)), uintptr(unsafe.Pointer(&returned)))
	if r == 0 {
		return nil
	}
	var out []struct{ name, port string }
	for _, pi := range unsafe.Slice((*printerInfo2)(unsafe.Pointer(&buf[0])), returned) {
		if pi.PrinterName != nil {
			p := ""
			if pi.PortName != nil {
				p = windows.UTF16PtrToString(pi.PortName)
			}
			out = append(out, struct{ name, port string }{windows.UTF16PtrToString(pi.PrinterName), p})
		}
	}
	return out
}

// currentDevmode returns the printer's current DEVMODE bytes and its parsed
// public fields.
func currentDevmode(name string) ([]byte, *devMode) {
	namePtr, _ := windows.UTF16PtrFromString(name)
	var h windows.Handle
	r, _, _ := procOpenPrinterW.Call(uintptr(unsafe.Pointer(namePtr)), uintptr(unsafe.Pointer(&h)), 0)
	if r == 0 {
		return nil, nil
	}
	defer procClosePrinter.Call(uintptr(h))
	size, _, _ := procDocumentPropertiesW.Call(0, uintptr(h), uintptr(unsafe.Pointer(namePtr)), 0, 0, 0)
	if size == 0 {
		return nil, nil
	}
	dm := make([]byte, size)
	r, _, _ = procDocumentPropertiesW.Call(0, uintptr(h), uintptr(unsafe.Pointer(namePtr)),
		uintptr(unsafe.Pointer(&dm[0])), uintptr(unsafe.Pointer(&dm[0])), dmInBuffer|dmOutBuffer)
	if r == 0 {
		return nil, nil
	}
	return dm, (*devMode)(unsafe.Pointer(&dm[0]))
}

func forms(name string, dm []byte) ([][2]int32, []string) {
	namePtr, _ := windows.UTF16PtrFromString(name)
	var dmPtr uintptr
	if len(dm) > 0 {
		dmPtr = uintptr(unsafe.Pointer(&dm[0]))
	}
	n, _, _ := procDeviceCapabilitiesW.Call(uintptr(unsafe.Pointer(namePtr)), 0, dcPaperSize, 0, dmPtr)
	if n == 0 || n&0xFFFFFFFF == 0xFFFFFFFF {
		return nil, nil
	}
	buf := make([]byte, int(n)*4)
	r, _, _ := procDeviceCapabilitiesW.Call(uintptr(unsafe.Pointer(namePtr)), 0,
		dcPaperSize, uintptr(unsafe.Pointer(&buf[0])), dmPtr)
	if r != n {
		return nil, nil
	}
	sizes := make([][2]int32, int(n))
	for i := range sizes {
		p := *(*[2]int16)(unsafe.Pointer(&buf[i*4]))
		sizes[i] = [2]int32{int32(p[0]), int32(p[1])}
	}
	nn, _, _ := procDeviceCapabilitiesW.Call(uintptr(unsafe.Pointer(namePtr)), 0, dcPaperNames, 0, dmPtr)
	if nn == 0 || nn&0xFFFFFFFF == 0xFFFFFFFF {
		return sizes, nil
	}
	nbuf := make([]uint16, int(nn)*64)
	r, _, _ = procDeviceCapabilitiesW.Call(uintptr(unsafe.Pointer(namePtr)), 0,
		dcPaperNames, uintptr(unsafe.Pointer(&nbuf[0])), dmPtr)
	if r != nn {
		return sizes, nil
	}
	names := make([]string, 0, int(nn))
	off := 0
	for range int(nn) {
		end := off
		for end < len(nbuf) && nbuf[end] != 0 {
			end++
		}
		names = append(names, windows.UTF16ToString(nbuf[off:end]))
		off = end + 1
	}
	return sizes, names
}

func main() {
	wantW, wantH := 0.0, 0.0
	if len(os.Args) >= 3 {
		fmt.Sscanf(os.Args[1], "%f", &wantW)
		fmt.Sscanf(os.Args[2], "%f", &wantH)
	}
	for _, pr := range printers() {
		fmt.Printf("== %s (port %s)\n", pr.name, pr.port)
		dm, dmd := currentDevmode(pr.name)
		if dmd != nil {
			orient := "portrait"
			if dmd.Orientation == 2 {
				orient = "landscape"
			}
			form := windows.UTF16ToString(dmd.FormName[:])
			fmt.Printf("   current DEVMODE: form=%q paperSizeIndex=%d width=%dmm length=%dmm orient=%s copies=%d\n",
				form, dmd.PaperSize, dmd.PaperWidth/10, dmd.PaperLength/10, orient, dmd.Copies)
		}
		sizes, names := forms(pr.name, dm)
		if len(sizes) == 0 {
			fmt.Println("   (no DC_PAPERSIZE data)")
			continue
		}
		type kv struct {
			w, h int32
			name string
		}
		var list []kv
		for i := range sizes {
			nm := ""
			if i < len(names) {
				nm = names[i]
			}
			list = append(list, kv{sizes[i][0], sizes[i][1], nm})
		}
		sort.Slice(list, func(a, b int) bool { return list[a].h < list[b].h })
		for _, f := range list {
			match := ""
			if wantW > 0 && (math.Abs(float64(f.w)-wantW*10) < 5 && math.Abs(float64(f.h)-wantH*10) < 5) {
				match = "  <== MATCH"
			}
			fmt.Printf("   %5.1f x %5.1f mm  %q%s\n", float64(f.w)/10, float64(f.h)/10, f.name, match)
		}
	}
}
