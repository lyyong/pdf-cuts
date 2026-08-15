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
	"fyne.io/fyne/v2/storage"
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

	procShellExecuteW = shell32.NewProc("ShellExecuteW")
	procMessageBoxW   = user32.NewProc("MessageBoxW")
)

const (
	swShown               = 1
	seeMaskNocloseprocess = 0x00000040
	mbIconInformation     = 0x40
	mbSystemModal         = 0x1000
)

const (
	displayDPI = 144.0
	printDPI   = 300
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

	// cached high-DPI render for the current page+zoom
	zoomImg     image.Image
	zoomImgZoom float64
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
	paperWEntry *widget.Entry
	paperHEntry *widget.Entry
	paperStatus *widget.Label
}

func main() {
	// Elevated helper mode: pdfcuts.exe -applyforms "<printer>" <w> <h>
	// writes the driver's label-size registry (UAC-triggered by the parent).
	if len(os.Args) > 1 && os.Args[1] == "-applyforms" {
		os.Exit(runApplyForms(os.Args[2:]))
	}
	a := fyneapp.NewWithID("com.pdfcuts.app")
	w := a.NewWindow("PDF 标签切分打印")
	w.Resize(fyne.NewSize(1360, 820))

	svc, err := pdfx.New()
	if err != nil {
		logFile("pdfium init failed: %v", err)
		w.SetContent(startupError(err.Error()))
		w.ShowAndRun()
		return
	}
	ui := &appUI{win: w, svc: svc, sens: 1.0, selBlock: -1, zoom: 1.5}
	w.SetContent(ui.buildUI())

	if len(os.Args) > 1 && strings.HasSuffix(strings.ToLower(os.Args[1]), ".pdf") {
		path := os.Args[1]
		go func() {
			time.Sleep(300 * time.Millisecond)
			fyne.Do(func() { ui.loadFile(path) })
		}()
	}
	w.ShowAndRun()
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

	top := container.NewHBox(
		openBtn, reBtn,
		widget.NewSeparator(),
		widget.NewLabel("打印机:"), a.printerSel, refreshP,
		widget.NewSeparator(),
		slider, a.sensLabel,
		widget.NewSeparator(),
		zoom, a.zoomLabel,
		container.NewHBox(prevBtn, a.pageNav, nextBtn),
	)

	// 打印机纸张尺寸设置（物理标签纸尺寸，和打印内容尺寸不同）
	a.paperWEntry = widget.NewEntry()
	a.paperWEntry.SetPlaceHolder("纸张宽 mm")
	a.paperHEntry = widget.NewEntry()
	a.paperHEntry.SetPlaceHolder("纸张高 mm")
	pref := fyne.CurrentApp().Preferences()
	if w := pref.Float("paperWmm"); w > 0 {
		a.paperWmm = w
		a.paperWEntry.SetText(fmt.Sprintf("%.1f", w))
	}
	if h := pref.Float("paperHmm"); h > 0 {
		a.paperHmm = h
		a.paperHEntry.SetText(fmt.Sprintf("%.1f", h))
	}
	a.paperStatus = widget.NewLabel("")
	applyPaper := widget.NewButtonWithIcon("设置纸张大小", theme.ConfirmIcon(), a.applyPaperSize)
	paperRow := container.NewHBox(
		widget.NewLabel("打印机纸张:"), a.paperWEntry, widget.NewLabel("×"), a.paperHEntry,
		applyPaper, a.paperStatus,
	)
	topBar := container.NewVBox(top, paperRow)

	a.pageImage = canvas.NewImageFromImage(nil)
	a.pageImage.FillMode = canvas.ImageFillOriginal
	a.pageScroll = container.NewVScroll(a.pageImage)
	a.pageScroll.SetMinSize(fyne.NewSize(680, 480))

	a.blockPanel = container.NewVBox()
	panelScroll := container.NewVScroll(a.blockPanel)
	panelScroll.SetMinSize(fyne.NewSize(430, 480))

	a.status = widget.NewLabel("就绪")
	bottom := container.NewBorder(nil, nil, nil, nil, a.status)

	split := container.NewHSplit(a.pageScroll, panelScroll)
	split.SetOffset(0.62)
	return container.NewBorder(topBar, bottom, nil, nil, split)
}

// applyPaperSize sets the printer's physical label size from the paper inputs
// and applies it to the driver (elevating via UAC once when needed).
func (a *appUI) applyPaperSize() {
	if a.printer == "" {
		dialog.ShowInformation("提示", "请先选择打印机", a.win)
		return
	}
	w, err1 := strconv.ParseFloat(strings.TrimSpace(a.paperWEntry.Text), 64)
	h, err2 := strconv.ParseFloat(strings.TrimSpace(a.paperHEntry.Text), 64)
	if err1 != nil || err2 != nil || w <= 0 || h <= 0 {
		dialog.ShowInformation("提示", "请输入有效的纸张宽度和高度（mm）", a.win)
		return
	}
	a.paperWmm, a.paperHmm = w, h
	fyne.CurrentApp().Preferences().SetFloat("paperWmm", w)
	fyne.CurrentApp().Preferences().SetFloat("paperHmm", h)
	a.paperStatus.SetText("正在设置...")
	err := print.ApplyXprinterForms(a.printer, w, h)
	if err != nil && errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		args := fmt.Sprintf("-applyforms %q %d %d", a.printer, int(math.Round(w)), int(math.Round(h)))
		if e := elevateApplyForms(args); e != nil {
			a.paperStatus.SetText("设置失败")
			showError(a.win, "设置纸张尺寸失败", fmt.Sprintf("自动提权失败：%v\n原错误：%v", e, err))
			return
		}
	} else if err != nil {
		a.paperStatus.SetText("设置失败")
		showError(a.win, "设置纸张尺寸失败", err.Error())
		return
	}
	// verify the driver actually adopted the size
	if pw, ph, verr := print.PhysicalPaper(a.printer); verr == nil && (pw != int(math.Round(w)) || ph != int(math.Round(h))) {
		a.paperStatus.SetText(fmt.Sprintf("驱动仍为 %d×%dmm", pw, ph))
		dialog.ShowInformation("注意", fmt.Sprintf("已写入驱动配置，但当前实际纸张仍为 %d×%dmm。\n请检查标签纸尺寸是否匹配、传感器/间隙设置是否正确。", pw, ph), a.win)
		return
	}
	a.paperStatus.SetText(fmt.Sprintf("已设置 %.1f×%.1fmm", w, h))
	dialog.ShowInformation("设置成功", fmt.Sprintf("打印机 %s 纸张尺寸已设置为 %.1f×%.1fmm", a.printer, w, h), a.win)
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
	d := dialog.NewFileOpen(func(rc fyne.URIReadCloser, err error) {
		if err != nil || rc == nil {
			return
		}
		defer rc.Close()
		a.loadFile(rc.URI().Path())
	}, a.win)
	d.SetFilter(storage.NewExtensionFileFilter([]string{".pdf"}))
	d.Show()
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
// for the current page and zoom. A zoomed high-DPI render is produced lazily.
func (a *appUI) viewSource() (image.Image, float64, bool) {
	pv := a.pages[a.curPage]
	if a.zoom == 1 {
		return pv.image, pv.scale, true
	}
	if a.zoomImg != nil && a.zoomImgPage == a.curPage && a.zoomImgZoom == a.zoom {
		return a.zoomImg, displayDPI * a.zoom / 72, true
	}
	return pv.image, pv.scale, false
}

// ensureZoomed kicks off an async high-DPI render for the current page+zoom.
func (a *appUI) ensureZoomed() {
	if a.zoom == 1 || len(a.pages) == 0 {
		return
	}
	if a.zoomImg != nil && a.zoomImgPage == a.curPage && a.zoomImgZoom == a.zoom {
		return
	}
	page, zoom := a.curPage, a.zoom
	a.status.SetText("正在高清渲染...")
	go func() {
		dpi := int(displayDPI * zoom)
		img, err := a.doc.RenderPage(page, dpi)
		fyne.Do(func() {
			if err != nil {
				logFile("zoom render page %d: %v", page+1, err)
				a.status.SetText(fmt.Sprintf("高清渲染失败: %v", err))
				return
			}
			a.zoomImg = img
			a.zoomImgZoom = zoom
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
	src, scale, ready := a.viewSource()
	if !ready {
		a.ensureZoomed()
	}
	b := src.Bounds()
	comp := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(comp, comp.Bounds(), src, b.Min, draw.Src)

	for i := range a.blocks {
		blk := a.blocks[i]
		px := int(blk.X * scale)
		py := int((pv.page.H - blk.Y - blk.H) * scale)
		pw := int(blk.W * scale)
		ph := int(blk.H * scale)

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

	a.pageImage.Image = comp
	a.pageImage.Resize(fyne.NewSize(float32(comp.Bounds().Dx()), float32(comp.Bounds().Dy())))
	a.pageImage.Refresh()
	// auto-scroll so the selected block is visible
	if a.selBlock >= 0 && a.selBlock < len(a.blocks) {
		blk := a.blocks[a.selBlock]
		by := int((pv.page.H - blk.Y - blk.H) * scale)
		off := float32(by) - 20
		if off < 0 {
			off = 0
		}
		a.pageScroll.Offset = fyne.NewPos(0, off)
	}
	a.pageScroll.Refresh()
}

func fillRect(img *image.RGBA, x, y, w, h int, c color.Color) {
	for yy := y; yy < y+h && yy < img.Bounds().Dy(); yy++ {
		for xx := x; xx < x+w && xx < img.Bounds().Dx(); xx++ {
			if yy >= 0 && xx >= 0 {
				img.Set(xx, yy, c)
			}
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
		a.blockPanel.Add(widget.NewLabel("打开 PDF 后自动识别小块\n在左侧页面中查看切分结果"))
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
