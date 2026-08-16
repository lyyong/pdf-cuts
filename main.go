package main

import (
	"errors"
	"fmt"
	"image"
	"image/color"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"fyne.io/fyne/v2"
	fyneapp "fyne.io/fyne/v2/app"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"golang.org/x/image/draw"
	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"

	"pdfcuts/internal/analyze"
	"pdfcuts/internal/pdfx"
	"pdfcuts/internal/print"
)

var (
	shell32 = windows.NewLazySystemDLL("shell32.dll")
	user32  = windows.NewLazySystemDLL("user32.dll")
	comdlg  = windows.NewLazySystemDLL("comdlg32.dll")

	procShellExecuteW    = shell32.NewProc("ShellExecuteW")
	procMessageBoxW      = user32.NewProc("MessageBoxW")
	procGetOpenFileNameW = comdlg.NewProc("GetOpenFileNameW")
	procGetSystemMetrics = user32.NewProc("GetSystemMetrics")
)

const (
	swShown               = 1
	seeMaskNocloseprocess = 0x00000040
	mbIconInformation     = 0x40
	mbSystemModal         = 0x1000

	smCxScreen = 0
	smCyScreen = 1
)

// GetOpenFileNameW flags (commdlg.h).
const (
	ofnHideReadOnly  = 0x00000004
	ofnNoChangeDir   = 0x00000008
	ofnPathMustExist = 0x00000800
	ofnFileMustExist = 0x00001000
	ofnLongNames     = 0x00200000
	ofnExplorer      = 0x00080000
)

// openFileNameW mirrors the OPENFILENAMEW struct (field order is fixed by the
// Windows header — do not reorder).
type openFileNameW struct {
	lStructSize       uint32
	hwndOwner         uintptr
	hInstance         uintptr
	lpstrFilter       *uint16
	lpstrCustomFilter *uint16
	nMaxCustFilter    uint32
	nFilterIndex      uint32
	lpstrFile         *uint16
	nMaxFile          uint32
	lpstrFileTitle    *uint16
	nMaxFileTitle     uint32
	lpstrInitialDir   *uint16
	lpstrTitle        *uint16
	Flags             uint32
	nFileOffset       uint16
	nFileExtension    uint16
	lpstrDefExt       *uint16
	lCustData         uintptr
	lpfnHook          uintptr
	lpTemplateName    *uint16
}

// nativeOpenFileDialog shows the Windows system file-open dialog and returns
// the selected path (empty string when cancelled).
func nativeOpenFileDialog(title string) string {
	filter, _ := windows.UTF16PtrFromString("PDF 文件 (*.pdf)\x00*.pdf\x00所有文件 (*.*)\x00*.*\x00\x00")
	titlePtr, _ := windows.UTF16PtrFromString(title)

	buf := make([]uint16, 4096)
	ofn := openFileNameW{
		lStructSize: uint32(unsafe.Sizeof(openFileNameW{})),
		lpstrFilter: filter,
		lpstrFile:   &buf[0],
		nMaxFile:    uint32(len(buf)),
		lpstrTitle:  titlePtr,
		Flags: ofnExplorer | ofnLongNames | ofnHideReadOnly |
			ofnPathMustExist | ofnFileMustExist | ofnNoChangeDir,
	}
	r, _, _ := procGetOpenFileNameW.Call(uintptr(unsafe.Pointer(&ofn)))
	if r == 0 {
		return ""
	}
	return windows.UTF16ToString(buf)
}

const (
	displayDPI = 144.0
	printDPI   = 300
)

// Paper-size presets shown in the left sidebar (mm).
const (
	preset40x30  = "40×30 mm"
	preset100x80 = "100×80 mm"
	presetCustom = "自定义"
)

// runApplyForms is the elevated helper: writes the printer's label size to
// the driver's FORMS registry table, then reports the result in a message box.
func runApplyForms(args []string) int {
	if len(args) < 3 {
		return 1
	}
	printer := args[0]
	w, _ := strconv.ParseFloat(args[1], 64)
	h, _ := strconv.ParseFloat(args[2], 64)
	if err := print.ApplyXprinterForms(printer, w, h); err != nil {
		messageBox("设置标签尺寸失败", fmt.Sprintf("打印机 %s 设置 %.1f×%.1fmm 失败：\n%v", printer, w, h, err))
		return 1
	}
	messageBox("设置成功", fmt.Sprintf("已将 %s 的标签尺寸设置为 %.1f×%.1fmm，可以重新打印了。", printer, w, h))
	return 0
}

// messageBox shows a modal information dialog (used by the elevated helper,
// which does not create a Fyne window).
func messageBox(title, text string) {
	t, _ := windows.UTF16PtrFromString(title)
	tt, _ := windows.UTF16PtrFromString(text)
	procMessageBoxW.Call(0, uintptr(unsafe.Pointer(tt)), uintptr(unsafe.Pointer(t)), mbIconInformation|mbSystemModal)
}

// systemMetrics reads a Windows GetSystemMetrics index (physical pixels).
func systemMetrics(idx int) int {
	r, _, _ := procGetSystemMetrics.Call(uintptr(idx))
	return int(r)
}

// fitWindowToScreen sizes the window to fit the primary screen (converted to
// Fyne logical units via the system scale) and centres it. Without this, a
// window taller than the screen is centred off-screen and the top toolbar
// disappears.
func fitWindowToScreen(w fyne.Window, defW, defH float32) {
	scale := fyne.CurrentApp().Driver().Device().SystemScaleForWindow(w)
	if scale < 0.1 {
		scale = 1
	}
	sw := float32(systemMetrics(smCxScreen)) / scale
	sh := float32(systemMetrics(smCyScreen)) / scale
	ww, wh := defW, defH
	if sw > 100 && sw < ww {
		ww = sw - 20
	}
	if sh > 100 && sh < wh {
		wh = sh - 70 // leave room for the taskbar
	}
	logFile("fitWindowToScreen: screen=%vx%v scale=%v canvasScale=%v window=%vx%v", sw, sh, scale,
		w.Canvas().Scale(), ww, wh)
	w.Resize(fyne.NewSize(ww, wh))
	w.CenterOnScreen()
}

// fitWindowLater runs fitWindowToScreen after the GLFW window is created:
// SystemScaleForWindow dereferences the window's viewport, which is nil until
// ShowAndRun starts, so calling it earlier blocks startup.
func fitWindowLater(w fyne.Window, defW, defH float32) {
	go func() {
		time.Sleep(300 * time.Millisecond)
		fyne.Do(func() { fitWindowToScreen(w, defW, defH) })
	}()
}

// elevateApplyForms relaunches the app elevated (UAC) in -applyforms mode to
// write the driver's label-size registry table, waiting for it to finish.
func elevateApplyForms(args string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	op, _ := windows.UTF16PtrFromString("runas")
	file, _ := windows.UTF16PtrFromString(exe)
	par, _ := windows.UTF16PtrFromString(args)
	r, _, _ := procShellExecuteW.Call(0, uintptr(unsafe.Pointer(op)), uintptr(unsafe.Pointer(file)),
		uintptr(unsafe.Pointer(par)), 0, seeMaskNocloseprocess)
	if uintptr(r) <= 32 {
		return fmt.Errorf("提权失败或被取消 (code %d)", uintptr(r))
	}
	windows.WaitForSingleObject(windows.Handle(r), windows.INFINITE)
	windows.CloseHandle(windows.Handle(r))
	return nil
}

// printWithLabelApply prints job; if the driver ignores the public paper
// fields and the label-size registry write needs admin (Xprinter-style),
// elevate once via UAC and retry.
func (a *appUI) printWithLabelApply(job print.Job, bi int) error {
	err := print.Print(job)
	if err == nil || !errors.Is(err, print.ErrNeedAdminLabelSize) {
		return err
	}
	logFile("print block %d: label-size apply needs admin, elevating", bi+1)
	args := fmt.Sprintf("-applyforms %q %d %d",
		job.Printer, int(math.Round(job.PaperWidthMM)), int(math.Round(job.PaperHeightMM)))
	if e := elevateApplyForms(args); e != nil {
		return fmt.Errorf("%v（自动提权失败：%v）", err, e)
	}
	return print.Print(job)
}

// logFile appends a line to %USERPROFILE%/.pdfcuts/app.log.
func logFile(format string, args ...any) {
	dir, err := os.UserHomeDir()
	if err != nil {
		return
	}
	dir = filepath.Join(dir, ".pdfcuts")
	os.MkdirAll(dir, 0o755)
	f, err := os.OpenFile(filepath.Join(dir, "app.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "%s  %s\n", time.Now().Format("2006-01-02 15:04:05"), fmt.Sprintf(format, args...))
}

func logPath() string {
	dir, err := os.UserHomeDir()
	if err != nil {
		return "~/.pdfcuts/app.log"
	}
	return filepath.Join(dir, ".pdfcuts", "app.log")
}

// showError displays a wide error dialog with wrapped text.
func showError(w fyne.Window, title, msg string) {
	label := widget.NewLabel(msg)
	label.Wrapping = fyne.TextWrapWord
	d := dialog.NewCustom(title, "关闭", container.NewVBox(label), w)
	d.Resize(fyne.NewSize(720, 300))
	d.Show()
}

// startupError builds an always-visible error screen (used when the PDF
// engine cannot start; dialogs before ShowAndRun would never display).
func startupError(msg string) fyne.CanvasObject {
	label := widget.NewLabel("PDF 引擎启动失败:\n\n" + msg + "\n\n请关闭其他占用内存的程序后重试。\n若问题持续,可查看日志文件:\n" + logPath())
	label.Wrapping = fyne.TextWrapWord
	quit := widget.NewButton("退出", func() { os.Exit(1) })
	return container.NewBorder(nil, nil, nil, nil,
		container.NewVBox(
			label,
			container.NewHBox(layout.NewSpacer(), quit, layout.NewSpacer()),
		))
}

// blockState is the UI state for one detected block.
type blockState struct {
	analyze.Block
	Text    string
	Preview image.Image
	Wmm     float64
	Hmm     float64
	Copies  int
}

type pageView struct {
	page  *pdfx.PageData
	image image.Image // rendered at displayDPI (base view)
	scale float64     // px per pt at base view
}

type appUI struct {
	win  fyne.Window
	svc  *pdfx.Service
	doc  *pdfx.Doc
	path string

	pages    []*pageView
	curPage  int
	selBlock int
	sens     float64
	blocks   []blockState
	printer  string
	printing bool
	zoom     float64

	// cached high-DPI render for the current page+render DPI
	zoomImg     image.Image
	zoomImgDPI  int
	zoomImgPage int

	pageImage  *canvas.Image
	pageScroll *container.Scroll
	pageNav    *widget.Label
	blockPanel *fyne.Container
	status     *widget.Label
	printerSel *widget.Select
	sensLabel  *widget.Label
	zoomLabel  *widget.Label

	// app-level printer paper size (physical label size, mm; 0 = unset)
	paperWmm    float64
	paperHmm    float64
	paperPreset *widget.Select
	paperWEntry *widget.Entry
	paperHEntry *widget.Entry
	paperStatus *widget.Label

	// guard against OnChanged loops when paper entries/preset are set
	// programmatically
	suppressPaperEvent bool
}

func main() {
	// Elevated helper mode: pdfcuts.exe -applyforms "<printer>" <w> <h>
	// writes the driver's label-size registry (UAC-triggered by the parent).
	if len(os.Args) > 1 && os.Args[1] == "-applyforms" {
		os.Exit(runApplyForms(os.Args[2:]))
	}
	logFile("main: start")
	a := fyneapp.NewWithID("com.pdfcuts.app")
	// Label printing is a light-theme workflow; forcing light avoids a dark
	// (looking empty) window when Windows is in dark mode.
	a.Settings().SetTheme(theme.LightTheme())
	w := a.NewWindow("PDF 标签切分打印")
	logFile("main: window created")

	svc, err := pdfx.New()
	if err != nil {
		logFile("pdfium init failed: %v", err)
		w.SetContent(startupError(err.Error()))
		fitWindowLater(w, 1360, 820)
		w.ShowAndRun()
		return
	}
	logFile("main: pdfium ok")
	ui := &appUI{win: w, svc: svc, sens: 1.0, selBlock: -1, zoom: 1.0}
	w.SetContent(ui.buildUI())
	fitWindowLater(w, 1360, 820)
	go func() { // diagnose actual canvas size after the fit settles
		time.Sleep(2 * time.Second)
		fyne.Do(func() {
			logFile("canvas size after fit: %v scale=%v", w.Canvas().Size(), w.Canvas().Scale())
		})
	}()
	logFile("main: ui ready, entering loop")

	if len(os.Args) > 1 && strings.HasSuffix(strings.ToLower(os.Args[1]), ".pdf") {
		path := os.Args[1]
		go func() {
			time.Sleep(300 * time.Millisecond)
			fyne.Do(func() { ui.loadFile(path) })
		}()
	}

	w.ShowAndRun()
	logFile("main: loop exited")
}

func (a *appUI) buildUI() fyne.CanvasObject {
	a.printerSel = widget.NewSelect(nil, func(s string) { a.printer = s })
	a.printerSel.PlaceHolder = "选择打印机"
	a.refreshPrinters()

	a.sensLabel = widget.NewLabel(fmt.Sprintf("切分灵敏度: %.1f", a.sens))
	slider := widget.NewSlider(0.5, 2.5)
	slider.Step = 0.1
	slider.Value = a.sens
	slider.OnChanged = func(v float64) {
		a.sens = v
		a.sensLabel.SetText(fmt.Sprintf("切分灵敏度: %.1f", v))
		a.redetectCurrent()
	}

	a.zoomLabel = widget.NewLabel(fmt.Sprintf("缩放: %.1fx", a.zoom))
	zoom := widget.NewSlider(1.0, 3.0)
	zoom.Step = 0.1
	zoom.Value = a.zoom
	zoom.OnChanged = func(v float64) {
		a.zoom = v
		a.zoomLabel.SetText(fmt.Sprintf("缩放: %.1fx", v))
		a.refreshCanvas()
	}

	openBtn := widget.NewButtonWithIcon("选择 PDF", theme.FileIcon(), a.openFile)
	reBtn := widget.NewButtonWithIcon("重新切分", theme.ViewRefreshIcon(), func() {
		a.redetectCurrent()
	})
	refreshP := widget.NewButtonWithIcon("刷新打印机", theme.ViewRefreshIcon(), a.refreshPrinters)

	prevBtn := widget.NewButtonWithIcon("上一页", theme.NavigateBackIcon(), func() { a.gotoPage(a.curPage - 1) })
	nextBtn := widget.NewButtonWithIcon("下一页", theme.NavigateNextIcon(), func() { a.gotoPage(a.curPage + 1) })
	a.pageNav = widget.NewLabel("未加载 PDF")

	top := container.NewHScroll(container.NewHBox(
		openBtn, reBtn,
		widget.NewSeparator(),
		widget.NewLabel("打印机:"), a.printerSel, refreshP,
		widget.NewSeparator(),
		slider, a.sensLabel,
		widget.NewSeparator(),
		zoom, a.zoomLabel,
		container.NewHBox(prevBtn, a.pageNav, nextBtn),
	))

	a.pageImage = canvas.NewImageFromImage(nil)
	a.pageImage.FillMode = canvas.ImageFillOriginal
	// ScrollBoth so the full page can be panned at any zoom level.
	a.pageScroll = container.NewScroll(a.pageImage)
	a.pageScroll.SetMinSize(fyne.NewSize(560, 300))

	a.blockPanel = container.NewVBox()
	// Wrap the block list in a faster-scroll: wheel/trackpad deltas move it 1.2×.
	blockScroll := newFasterScroll(a.blockPanel, 1.2)

	a.status = widget.NewLabel("就绪")
	bottom := container.NewBorder(nil, nil, nil, nil, a.status)

	split := container.NewHSplit(a.pageScroll, a.buildRightPanel(blockScroll))
	split.SetOffset(0.62)
	a.refreshBlockPanel()
	a.watchPreviewSize()
	return container.NewBorder(top, bottom, nil, nil, split)
}

// watchPreviewSize re-fits the page preview when the window is resized or
// maximized (Fyne has no window-resize callback, so we poll the scroll width).
func (a *appUI) watchPreviewSize() {
	go func() {
		time.Sleep(time.Second) // let the window settle before watching
		var last float32
		for {
			time.Sleep(400 * time.Millisecond)
			fyne.Do(func() {
				if len(a.pages) == 0 {
					return
				}
				w := a.pageScroll.Size().Width
				if last != 0 && math.Abs(float64(w-last)) > 10 {
					// Fyne has no window-resize callback; a size change here means
					// the split re-laid out, so re-fit the page to the new width.
					a.refreshCanvas()
				}
				last = w
			})
		}
	}()
}

// fasterScroll wraps a scroll container and multiplies wheel/trackpad deltas
// so its content scrolls faster than the default 1:1 speed. The Scroll is
// embedded by VALUE and ExtendBaseWidget is pointed at the wrapper so every
// internal refresh (content position + scrollbar thumb) targets the renderer
// that is actually painted — a pointer embed would refresh a dead renderer
// and leave the scrollbar stuck.
type fasterScroll struct {
	container.Scroll
	factor float32
}

func newFasterScroll(content fyne.CanvasObject, factor float32) *fasterScroll {
	s := &fasterScroll{factor: factor}
	s.Scroll.Direction = container.ScrollVerticalOnly
	s.Scroll.Content = content
	s.Scroll.SetMinSize(fyne.NewSize(400, 300))
	s.Scroll.ExtendBaseWidget(s)
	return s
}

func (s *fasterScroll) Scrolled(ev *fyne.ScrollEvent) {
	ev.Scrolled = fyne.NewDelta(ev.Scrolled.DX*s.factor, ev.Scrolled.DY*s.factor)
	s.Scroll.Scrolled(ev)
}

// buildRightPanel builds the right column: the paper-size controls (fixed at
// the top) above the scrollable block list.
func (a *appUI) buildRightPanel(blockScroll fyne.CanvasObject) fyne.CanvasObject {
	return container.NewBorder(a.buildPaperBox(), nil, nil, nil, blockScroll)
}

// buildPaperBox builds the fixed paper-size controls (presets + custom input,
// applied immediately). It stays pinned above the block list while the list
// scrolls.
func (a *appUI) buildPaperBox() fyne.CanvasObject {
	paperTitle := widget.NewLabelWithStyle("打印纸张（标签尺寸）", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})

	a.paperPreset = widget.NewSelect([]string{preset40x30, preset100x80, presetCustom}, a.paperPresetChanged)

	a.paperWEntry = widget.NewEntry()
	a.paperWEntry.SetPlaceHolder("宽 mm")
	a.paperWEntry.OnChanged = func(string) { a.paperEntryChanged() }
	a.paperHEntry = widget.NewEntry()
	a.paperHEntry.SetPlaceHolder("高 mm")
	a.paperHEntry.OnChanged = func(string) { a.paperEntryChanged() }

	a.paperStatus = widget.NewLabel("")
	a.paperStatus.Wrapping = fyne.TextWrapWord

	// Restore the last-used size, defaulting to the 40×30 preset.
	pref := fyne.CurrentApp().Preferences()
	w := pref.Float("paperWmm")
	h := pref.Float("paperHmm")
	if w <= 0 || h <= 0 {
		w, h = 40, 30
	}
	a.setPaperFields(w, h)

	paperGrid := container.NewGridWithColumns(2,
		widget.NewLabel("宽 (mm):"), a.paperWEntry,
		widget.NewLabel("高 (mm):"), a.paperHEntry,
	)
	return container.NewVBox(paperTitle, a.paperPreset, paperGrid, a.paperStatus)
}

// setPaperFields updates the entries, preset selection and effective values
// for the given paper size. Used by the preset dropdown and initial restore
// (it rewrites both entry texts, so it must NOT run on every keystroke).
func (a *appUI) setPaperFields(w, h float64) {
	a.suppressPaperEvent = true
	a.paperWEntry.SetText(fmt.Sprintf("%.1f", w))
	a.paperHEntry.SetText(fmt.Sprintf("%.1f", h))
	a.syncPreset(w, h)
	a.suppressPaperEvent = false
	a.applyPaperValues(w, h)
}

// syncPreset selects the matching preset (or 自定义) for a paper size.
func (a *appUI) syncPreset(w, h float64) {
	switch {
	case w == 40 && h == 30:
		a.paperPreset.SetSelected(preset40x30)
	case w == 100 && h == 80:
		a.paperPreset.SetSelected(preset100x80)
	default:
		a.paperPreset.SetSelected(presetCustom)
	}
}

func (a *appUI) paperPresetChanged(s string) {
	if a.suppressPaperEvent {
		return
	}
	switch s {
	case preset40x30:
		a.setPaperFields(40, 30)
	case preset100x80:
		a.setPaperFields(100, 80)
	}
}

func (a *appUI) paperEntryChanged() {
	if a.suppressPaperEvent {
		return
	}
	w, err1 := strconv.ParseFloat(strings.TrimSpace(a.paperWEntry.Text), 64)
	h, err2 := strconv.ParseFloat(strings.TrimSpace(a.paperHEntry.Text), 64)
	if err1 != nil || err2 != nil || w <= 0 || h <= 0 {
		return // wait for a complete, valid pair
	}
	// Do not rewrite the entries here (the user may still be typing); only
	// sync the dropdown and the effective print values.
	a.suppressPaperEvent = true
	a.syncPreset(w, h)
	a.suppressPaperEvent = false
	a.applyPaperValues(w, h)
}

// applyPaperValues stores the effective paper size (used by print jobs) and
// persists it. The driver's private label-size table is written at print time
// if needed (with UAC elevation), so no separate apply button is required.
func (a *appUI) applyPaperValues(w, h float64) {
	a.paperWmm = w
	a.paperHmm = h
	fyne.CurrentApp().Preferences().SetFloat("paperWmm", w)
	fyne.CurrentApp().Preferences().SetFloat("paperHmm", h)
	a.paperStatus.SetText(fmt.Sprintf("已生效 %.1f×%.1f mm", w, h))
}

func (a *appUI) refreshPrinters() {
	names, err := print.Printers()
	if err != nil {
		a.status.SetText("枚举打印机失败: " + err.Error())
		return
	}
	a.printerSel.Options = names
	if len(names) > 0 {
		def, _ := print.DefaultPrinter()
		if def == "" {
			def = names[0]
		}
		a.printer = def
		a.printerSel.SetSelected(def)
	}
}

func (a *appUI) openFile() {
	// Use the Windows system file dialog instead of Fyne's in-window one.
	if path := nativeOpenFileDialog("选择 PDF 文件"); path != "" {
		a.loadFile(path)
	}
}

func (a *appUI) loadFile(path string) {
	a.status.SetText("正在解析 " + path + " ...")
	if a.doc != nil {
		a.doc.Close()
		a.doc = nil
	}
	doc, err := a.svc.OpenDocument(path)
	if err != nil {
		logFile("open %s: %v", path, err)
		showError(a.win, "打开 PDF 失败", err.Error())
		a.status.SetText("打开失败")
		return
	}
	a.doc = doc
	a.path = path
	a.pages = nil
	a.blocks = nil
	a.curPage = 0
	a.selBlock = -1
	a.zoomImg = nil

	rects := pdfx.RectsFromFile(path)
	for i := 0; i < doc.PageCount(); i++ {
		pd, err := doc.Page(i)
		if err != nil {
			logFile("page %d: %v", i+1, err)
			showError(a.win, "解析失败", fmt.Sprintf("第 %d 页解析失败:\n%v", i+1, err))
			a.doc.Close()
			a.doc = nil
			a.pages = nil
			return
		}
		if rects != nil {
			pd.Rects = rects[i+1]
		}
		img, err := doc.RenderPage(i, int(displayDPI))
		if err != nil {
			logFile("render page %d: %v", i+1, err)
			showError(a.win, "渲染失败", fmt.Sprintf("第 %d 页渲染失败:\n%v", i+1, err))
			a.doc.Close()
			a.doc = nil
			a.pages = nil
			return
		}
		a.pages = append(a.pages, &pageView{page: pd, image: img, scale: displayDPI / 72})
	}
	a.gotoPage(0)
	a.status.SetText(fmt.Sprintf("已加载 %s（%d 页）", path, doc.PageCount()))
}

func (a *appUI) detectPage(pv *pageView, sens float64) []blockState {
	pi := &analyze.PageInfo{Num: pv.page.Num, W: pv.page.W, H: pv.page.H, Text: pv.page.Text, Runs: pv.page.Runs, Rects: pv.page.Rects}
	blocks := analyze.DetectBlocks(pi, sens)
	analyze.FillBlockText(pi, blocks)
	out := make([]blockState, 0, len(blocks))
	for _, b := range blocks {
		out = append(out, blockState{
			Block:  b,
			Text:   b.Text,
			Wmm:    round2(b.W * 25.4 / 72),
			Hmm:    round2(b.H * 25.4 / 72),
			Copies: 1,
		})
	}
	for i := range out {
		out[i].Preview = cropScaled(pv.image,
			out[i].X, pv.page.H-out[i].Y-out[i].H, out[i].W, out[i].H, pv.scale, 420)
	}
	return out
}

func (a *appUI) redetectCurrent() {
	if len(a.pages) == 0 {
		return
	}
	a.blocks = a.detectPage(a.pages[a.curPage], a.sens)
	if a.selBlock >= len(a.blocks) {
		a.selBlock = len(a.blocks) - 1
	}
	a.refreshCanvas()
	a.refreshBlockPanel()
}

func (a *appUI) gotoPage(n int) {
	if len(a.pages) == 0 {
		return
	}
	if n < 0 {
		n = 0
	}
	if n >= len(a.pages) {
		n = len(a.pages) - 1
	}
	a.curPage = n
	a.selBlock = -1
	a.blocks = a.detectPage(a.pages[n], a.sens)
	if len(a.blocks) > 0 {
		a.selBlock = 0
	}
	a.refreshCanvas()
	a.refreshBlockPanel()
	a.pageNav.SetText(fmt.Sprintf("第 %d / %d 页", n+1, len(a.pages)))
}

// viewSource returns the best available rendered image and its px-per-pt scale
// for the current page and zoom. If a higher-DPI render is needed it is
// kicked off asynchronously and the base image is returned meanwhile.
func (a *appUI) viewSource() (image.Image, float64, bool) {
	pv := a.pages[a.curPage]
	dpi := a.renderDPI()
	if a.zoomImg != nil && a.zoomImgPage == a.curPage && a.zoomImgDPI == dpi {
		return a.zoomImg, float64(dpi) / 72, true
	}
	if dpi <= int(displayDPI) {
		return pv.image, pv.scale, true // base render is sharp enough
	}
	a.ensureZoomed()
	return pv.image, pv.scale, false
}

// ensureZoomed kicks off an async render at the DPI needed for the current
// page and zoom (fit-based, so zoom==1 needs no extra render).
func (a *appUI) ensureZoomed() {
	if len(a.pages) == 0 {
		return
	}
	dpi := a.renderDPI()
	if dpi <= int(displayDPI) {
		return // the base render is already sharp enough
	}
	if a.zoomImg != nil && a.zoomImgPage == a.curPage && a.zoomImgDPI == dpi {
		return
	}
	page := a.curPage
	a.status.SetText("正在高清渲染...")
	go func() {
		img, err := a.doc.RenderPage(page, dpi)
		fyne.Do(func() {
			if err != nil {
				logFile("zoom render page %d: %v", page+1, err)
				a.status.SetText(fmt.Sprintf("高清渲染失败: %v", err))
				return
			}
			a.zoomImg = img
			a.zoomImgDPI = dpi
			a.zoomImgPage = page
			a.refreshCanvas()
		})
	}()
}

// refreshCanvas composites the block overlays directly into the page bitmap,
// so the scroll always shows one explicit-size image (no layout pitfalls).
func (a *appUI) refreshCanvas() {
	if len(a.pages) == 0 {
		a.pageImage.Image = nil
		a.pageImage.Refresh()
		return
	}
	pv := a.pages[a.curPage]
	src, srcScale, ready := a.viewSource()
	if !ready {
		a.ensureZoomed()
	}
	b := src.Bounds()
	comp := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(comp, comp.Bounds(), src, b.Min, draw.Src)

	for i := range a.blocks {
		blk := a.blocks[i]
		px := int(blk.X * srcScale)
		py := int((pv.page.H - blk.Y - blk.H) * srcScale)
		pw := int(blk.W * srcScale)
		ph := int(blk.H * srcScale)

		col := color.RGBA{R: 0, G: 120, B: 255, A: 255}
		if i == a.selBlock {
			col = color.RGBA{R: 255, G: 80, B: 0, A: 255}
		}
		fill := color.RGBA{col.R, col.G, col.B, 36}
		fillRect(comp, px, py, pw, ph, fill)
		for t := range 3 {
			outlineRect(comp, px+t, py+t, pw-2*t, ph-2*t, col)
		}
		drawBadge(comp, px, py, i+1, col)
	}

	// Scale the composited page to the final display size: zoom==1 fits the
	// page width to the preview viewport, higher zooms enlarge it.
	targetScale := a.fitScale() * a.zoom
	tw := int(math.Round(pv.page.W * targetScale))
	th := int(math.Round(pv.page.H * targetScale))
	if tw < 1 {
		tw = 1
	}
	if th < 1 {
		th = 1
	}
	var display image.Image = comp
	if comp.Bounds().Dx() != tw || comp.Bounds().Dy() != th {
		out := image.NewRGBA(image.Rect(0, 0, tw, th))
		draw.CatmullRom.Scale(out, out.Bounds(), comp, comp.Bounds(), draw.Over, nil)
		display = out
	}
	a.pageImage.Image = display
	a.pageImage.Resize(fyne.NewSize(float32(tw), float32(th)))
	a.pageImage.Refresh()
	// auto-scroll so the selected block is visible (both axes, display coords)
	if a.selBlock >= 0 && a.selBlock < len(a.blocks) {
		blk := a.blocks[a.selBlock]
		bx := int(blk.X * targetScale)
		by := int((pv.page.H - blk.Y - blk.H) * targetScale)
		offX := float32(bx) - 20
		offY := float32(by) - 20
		if offX < 0 {
			offX = 0
		}
		if offY < 0 {
			offY = 0
		}
		a.pageScroll.Offset = fyne.NewPos(offX, offY)
	}
	a.pageScroll.Refresh()
}

// fitScale returns the px-per-pt scale that fits the current page width to
// the preview viewport; this is the zoom==1 base.
func (a *appUI) fitScale() float64 {
	pv := a.pages[a.curPage]
	vw := float64(a.pageScroll.Size().Width)
	if vw < 50 {
		vw = 680 // viewport not laid out yet
	}
	return vw / pv.page.W
}

// renderDPI returns the DPI at which the current page must be rendered so the
// displayed image matches fitScale × zoom (minimum 60 DPI for legible text).
func (a *appUI) renderDPI() int {
	dpi := int(math.Round(a.fitScale() * 72 * a.zoom))
	if dpi < 60 {
		dpi = 60
	}
	return dpi
}

// fillRect paints a rectangle over the existing pixels using alpha blending,
// so the page content (text/barcode) stays visible beneath the tint. A fully
// opaque color (A == 255) simply replaces the pixels (used by drawBadge).
func fillRect(img *image.RGBA, x, y, w, h int, c color.RGBA) {
	a := int(c.A)
	if a == 0 {
		return
	}
	for yy := y; yy < y+h && yy < img.Bounds().Dy(); yy++ {
		for xx := x; xx < x+w && xx < img.Bounds().Dx(); xx++ {
			if yy < 0 || xx < 0 {
				continue
			}
			o := img.PixOffset(xx, yy)
			r := int(img.Pix[o])
			g := int(img.Pix[o+1])
			b := int(img.Pix[o+2])
			img.Pix[o] = uint8((int(c.R)*a + r*(255-a)) / 255)
			img.Pix[o+1] = uint8((int(c.G)*a + g*(255-a)) / 255)
			img.Pix[o+2] = uint8((int(c.B)*a + b*(255-a)) / 255)
			img.Pix[o+3] = 255
		}
	}
}

func outlineRect(img *image.RGBA, x, y, w, h int, c color.Color) {
	edge(img, x, y, x+w, y, c)
	edge(img, x, y+h, x+w, y+h, c)
	edge(img, x, y, x, y+h, c)
	edge(img, x+w, y, x+w, y+h, c)
}

func edge(img *image.RGBA, x0, y0, x1, y1 int, c color.Color) {
	for x := x0; x <= x1; x++ {
		if x >= 0 && x < img.Bounds().Dx() && y0 >= 0 && y0 < img.Bounds().Dy() {
			img.Set(x, y0, c)
		}
	}
	for y := y0; y <= y1; y++ {
		if y >= 0 && y < img.Bounds().Dy() && x1 >= 0 && x1 < img.Bounds().Dx() {
			img.Set(x1, y, c)
		}
	}
}

func drawBadge(img *image.RGBA, x, y, num int, col color.RGBA) {
	text := strconv.Itoa(num)
	face := basicfont.Face7x13
	w := font.MeasureString(face, text).Ceil() + 8
	h := 16
	if y < 0 {
		y = 0
	}
	if x < 0 {
		x = 0
	}
	if x+w > img.Bounds().Dx() {
		x = img.Bounds().Dx() - w
	}
	fillRect(img, x, y, w, h, col)
	d := &font.Drawer{
		Dst:  img,
		Src:  image.White,
		Face: face,
		Dot:  fixed.P(x+4, y+12),
	}
	d.DrawString(text)
}

// refreshBlockPanel rebuilds the right-hand block detail panel.
func (a *appUI) refreshBlockPanel() {
	a.blockPanel.Objects = nil
	if len(a.pages) == 0 || len(a.blocks) == 0 {
		a.blockPanel.Add(widget.NewLabel("打开 PDF 后自动识别小块\n在中间页面预览中查看切分结果"))
		a.win.Canvas().Refresh(a.blockPanel)
		return
	}
	if a.selBlock < 0 {
		a.selBlock = 0
	}
	a.blockPanel.Add(widget.NewLabelWithStyle(
		fmt.Sprintf("第 %d 页 · 共 %d 个小块", a.curPage+1, len(a.blocks)),
		fyne.TextAlignLeading, fyne.TextStyle{Bold: true}))

	for i := range a.blocks {
		a.blockPanel.Add(a.blockCard(i, &a.blocks[i]))
	}
	a.win.Canvas().Refresh(a.blockPanel)
}

func (a *appUI) blockCard(i int, b *blockState) fyne.CanvasObject {
	title := widget.NewLabelWithStyle(fmt.Sprintf("小块 %d（第 %d 页）", i+1, a.curPage+1),
		fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	if i == a.selBlock {
		title.TextStyle = fyne.TextStyle{Bold: true, Italic: true}
	}

	img := canvas.NewImageFromImage(b.Preview)
	img.FillMode = canvas.ImageFillContain
	img.SetMinSize(fyne.NewSize(280, 180))

	wmm := widget.NewEntry()
	wmm.SetText(fmt.Sprintf("%.1f", b.Wmm))
	wmm.OnChanged = func(s string) {
		if v, err := strconv.ParseFloat(strings.TrimSpace(s), 64); err == nil && v > 0 {
			b.Wmm = v
		}
	}
	hmm := widget.NewEntry()
	hmm.SetText(fmt.Sprintf("%.1f", b.Hmm))
	hmm.OnChanged = func(s string) {
		if v, err := strconv.ParseFloat(strings.TrimSpace(s), 64); err == nil && v > 0 {
			b.Hmm = v
		}
	}
	copies := widget.NewEntry()
	copies.SetText(strconv.Itoa(b.Copies))
	copies.OnChanged = func(s string) {
		if v, err := strconv.Atoi(strings.TrimSpace(s)); err == nil && v > 0 {
			b.Copies = v
		}
	}

	info := widget.NewRichTextFromMarkdown(fmt.Sprintf("识别尺寸 **%.1f × %.1f mm**", b.W*25.4/72, b.H*25.4/72))
	info.Wrapping = fyne.TextWrapWord

	text := widget.NewLabel(b.Text)
	text.Wrapping = fyne.TextWrapWord

	printB := widget.NewButton("打印此小块", func() {
		if a.printer == "" {
			dialog.ShowInformation("提示", "请先选择打印机", a.win)
			return
		}
		a.printBlocks([]int{i})
	})
	printB.Importance = widget.HighImportance

	sel := widget.NewButton("选中", func() {
		a.selBlock = i
		a.refreshCanvas()
	})
	sel.Importance = widget.LowImportance

	form := container.NewGridWithColumns(2,
		widget.NewLabel("打印宽度 (mm):"), wmm,
		widget.NewLabel("打印高度 (mm):"), hmm,
		widget.NewLabel("份数:"), copies,
	)
	return container.NewVBox(
		title,
		container.NewHBox(sel, info),
		img,
		form,
		printB,
		widget.NewSeparator(),
		text,
		widget.NewSeparator(),
	)
}

func (a *appUI) printBlocks(idxs []int) {
	if a.printing {
		return
	}
	a.printing = true
	a.status.SetText("正在打印...")
	d := dialog.NewProgressInfinite("打印", "正在生成并发送打印任务...", a.win)
	d.Show()
	go func() {
		defer d.Hide()
		var errs []string
		for _, bi := range idxs {
			if bi < 0 || bi >= len(a.blocks) {
				continue
			}
			b := a.blocks[bi]
			img, err := a.doc.RenderPage(a.curPage, printDPI)
			if err != nil {
				logFile("print render: %v", err)
				errs = append(errs, fmt.Sprintf("块%d: 渲染失败 %v", bi+1, err))
				continue
			}
			scale := printDPI / 72.0
			crop := cropScaled(img, b.X, a.pages[a.curPage].page.H-b.Y-b.H, b.W, b.H, scale, 0)
			job := print.Job{
				Printer:  a.printer,
				DocName:  fmt.Sprintf("%s 小块%d", baseName(a.path), bi+1),
				WidthMM:  b.Wmm,
				HeightMM: b.Hmm,
				Copies:   b.Copies,
				Image:    crop,
				Log:      logFile,
				Binarize: true,
			}
			if a.paperWmm > 0 && a.paperHmm > 0 {
				job.PaperWidthMM = a.paperWmm
				job.PaperHeightMM = a.paperHmm
			}
			err = a.printWithLabelApply(job, bi)
			if err != nil {
				logFile("print block %d: %v", bi+1, err)
				errs = append(errs, fmt.Sprintf("块%d: %v", bi+1, err))
			}
		}
		a.printing = false
		if len(errs) > 0 {
			fyne.Do(func() {
				a.status.SetText("打印出错")
				showError(a.win, "打印失败", strings.Join(errs, "\n"))
			})
			return
		}
		fyne.Do(func() {
			a.status.SetText(fmt.Sprintf("已发送 %d 个打印任务到 %s", len(idxs), a.printer))
			dialog.ShowInformation("打印完成", fmt.Sprintf("已向 %s 发送 %d 个打印任务", a.printer, len(idxs)), a.win)
		})
	}()
}

// cropScaled crops a region given in PDF points (y-up) from a rendered page
// and scales it to fit maxW pixels (0 = keep pixel size).
func cropScaled(page image.Image, x, y, w, h, scale, maxW float64) image.Image {
	sx := int(x * scale)
	sy := int(y * scale)
	sw := int(w * scale)
	sh := int(h * scale)
	if sx < 0 {
		sx = 0
	}
	if sy < 0 {
		sy = 0
	}
	b := page.Bounds()
	if sx+sw > b.Dx() {
		sw = b.Dx() - sx
	}
	if sy+sh > b.Dy() {
		sh = b.Dy() - sy
	}
	if sw <= 0 || sh <= 0 {
		return image.NewRGBA(image.Rect(0, 0, 1, 1))
	}
	crop := image.NewRGBA(image.Rect(0, 0, sw, sh))
	draw.Draw(crop, crop.Bounds(), page, image.Pt(sx, sy), draw.Src)
	if maxW > 0 && float64(sw) > maxW {
		dw := int(maxW)
		dh := int(float64(sh) * maxW / float64(sw))
		out := image.NewRGBA(image.Rect(0, 0, dw, dh))
		draw.CatmullRom.Scale(out, out.Bounds(), crop, crop.Bounds(), draw.Over, nil)
		return out
	}
	return crop
}

func baseName(p string) string {
	i := strings.LastIndexAny(p, `/\`)
	if i >= 0 {
		return p[i+1:]
	}
	return p
}

func round2(v float64) float64 {
	return float64(int(v*100+0.5)) / 100
}
