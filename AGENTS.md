# Repository Guidelines

## Project Overview

**pdfcuts** — Windows desktop tool (Go 1.26, Fyne GUI) for label-sheet PDFs: open a PDF, auto-detect each label block on every page, preview blocks with overlays, then print any block at an exact millimetre size with N copies via GDI. Targets PDFs like Amazon-style product-label sheets (multiple labels per page, each with text + barcode).

Module path: `pdfcuts` (root package `main`, no `cmd` except the inspect CLI). UI language: Chinese.

## Architecture & Data Flow

```
main.go (Fyne UI + orchestration)
  ├─ internal/pdfx   PDFium WASM wrapper (text/runs/sizes) + rects.go (pdfcpu CTM replay)
  ├─ internal/analyze  pure block-detection engine (no external deps)
  └─ internal/print  raw winspool.drv/gdi32.dll syscalls (GDI printing)
```

Pipeline (file path → printed labels):

1. `pdfx.Service.OpenDocument(path)` loads the PDF into embedded PDFium WASM (wazero runtime, single instance).
2. Per page, `pdfx.Doc.Page(i)` → `PageData{Num, W, H, Text []TextItem, Runs []TextRun}` (PDF points, y-up) via `GetPageTextStructured`.
3. `pdfx.RectsFromFile(path)` independently replays each page's content stream through pdfcpu `api.ExtractContent`, tracking the CTM, and returns drawn `re` rectangles in PDF user space (`map[pageNum]Rect`, **1-indexed**).
4. `analyze.DetectBlocks(pi, sensitivity)` segments the page: drawn borders first (with text-coverage sanity check), whitespace/text clustering fallback, barcode-strip absorption, whole-page fallback. `analyze.FillBlockText` fills display text from text runs.
5. Blocks (pt, y-up) → mm via `×25.4/72`; preview crops via `cropScaled`; overlays composited into the page bitmap by `refreshCanvas` (block coords flipped to display y-down with `py = (H - Y - H) * scale`).
6. Print: `printBlocks` renders the page at 300 DPI, crops the block, then `print.Print(Job{Printer, WidthMM, HeightMM, Copies, Image})` → `OpenPrinterW → DocumentPropertiesW (DEVMODE) → CreateDCW → StartDocW → [per copy] StartPage → StretchDIBits → EndPage → EndDoc`. Before `CreateDCW`: `dmCopies` is reset to 1 (never inherit the driver's saved copy count); if `Job.PaperWidthMM/PaperHeightMM` (physical label size) is set, the DEVMODE form is forced to it (exact built-in form via `DeviceCapabilitiesW DC_PAPERSIZE`, else `DMPAPER_USER` custom). Thermal label drivers feed/scale at the selected form, so the form must be the **loaded label size, not the content size**. If the driver ignores the public paper fields (measured `GetDeviceCaps HORZSIZE/VERTSIZE` ≠ requested), `Print` falls back to writing the driver's private label table directly: Xprinter/Hanin drivers keep the label size in `HKLM\SYSTEM\CurrentControlSet\Control\Print\Printers\<name>\PrinterDriverData` REG_BINARY `FORMS` (18 × 112-byte entries; the ACTIVE entry — entry 0 "USER" when `dmPaperSize=256`, else preset `dmPaperSize-256` — holds the current size, width/length in µm at +68/+72, u32 LE). Writing it needs admin: `Print` returns `ErrNeedAdminLabelSize`, the UI elevates once via `ShellExecuteW runas` (`pdfcuts.exe -applyforms "<printer>" <w> <h>`) and retries. Every job logs diagnostics (DPI, physical paper mm, printable area mm) via `Job.Log` → `logFile` to `app.log`. mm→px uses the printer's real DPI (`GetDeviceCaps`).

**Coordinate convention**: everything internal is PDF points, y-up; y-down conversion happens only at the raster/overlay boundary. Never mix.

## Key Directories

| Path | Purpose |
|---|---|
| `main.go` | Entry point, `appUI` state, Fyne widget tree, load/detect/render/print orchestration, overlay compositing, `logFile`/`showError`/`startupError` helpers |
| `internal/analyze/` | Pure detection: `TextItem`/`Rect`/`Block`/`PageInfo`/`TextRun`, `DetectBlocks`, `detectFromRects`/`detectFromText`/`absorbRects`, `FillBlockText` |
| `internal/pdfx/` | `pdfx.go`: PDFium WASM service (`New`/`OpenDocument`/`Page`/`RenderPage`/`PageSize`); `rects.go`: `RectsFromFile` + content-stream tokenizer/CTM replay (`replayContent`, `ctmMul`) |
| `internal/print/` | Windows printer enumeration + GDI bitmap printing (`Printers`/`DefaultPrinter`/`Print`, `PixelSize`, `toBGRA`); mirrors Win32 structs (`devMode`, `printerInfo2`, `bitmapInfo`) |
| `cmd/inspect/` | CLI diagnostic: `go run ./cmd/inspect <pdf>` prints per-page text/runs/rects counts and detected blocks with mm sizes + text |

## Development Commands

```bat
:: Build (cgo mandatory — Fyne needs gcc; MSYS2 ucrt64 toolchain)
build.cmd                          :: sets PATH/CC/CGO_ENABLED=1, builds pdfcuts.exe

:: Manual build from PowerShell
$env:PATH = "C:\msys64\ucrt64\bin;" + $env:PATH
go build -tags migrated_fynedo -ldflags "-H windowsgui" -o pdfcuts.exe .

:: Tests (no cgo needed — PDFium runs via embedded WASM)
go test ./internal/...

:: Diagnostics
go vet ./...
go run ./cmd/inspect "path\to\labels.pdf"
```

Run: `pdfcuts.exe [file.pdf]` (optional arg auto-opens the file after 300 ms; also supports drag-and-drop onto the exe).

**Dependency fetch on CN network** (github direct is unreliable here):
```
GOSUMDB=off GOPROXY=https://mirrors.aliyun.com/goproxy,https://goproxy.cn,direct go mod tidy
```

## Code Conventions & Common Patterns

- **Error handling**: wrap with `fmt.Errorf("context: %w", err)`; persist to `%USERPROFILE%\.pdfcuts\app.log` via `logFile(...)`; surface to the user with `showError(w, title, msg)` (wide 720×300 wrapped dialog). Startup engine failures use `startupError` **in-window content** — never a dialog + `os.Exit` before `ShowAndRun` (dialogs queued pre-show never render, so failures become invisible "double-click does nothing").
- **Goroutines / UI thread**: Fyne widgets must only be touched on the UI thread. Pattern: blocking work (pdfium render, GDI print) in a goroutine, UI updates wrapped in `fyne.Do(func(){...})`. Build with `-tags migrated_fynedo` (declares Do-migration; suppresses threading warnings).
- **PDFium init gotcha (do not regress)**: `webassembly.Config{Stdout, Stderr}` MUST be `io.Discard`. Explorer/double-click launches give the process invalid std handles; wazero's WASI layer calls `GetFileType` on them and instantiation fails with "The handle is invalid". `pdfx.New` retries 2× with backoff.
- **Naming**: Go standard; UI state lives in the `appUI` struct; per-block UI state in `blockState` (embeds `analyze.Block` + editable `Wmm`/`Hmm`/`Copies`); rendered page cached in `pageView`.
- **Constants**: `displayDPI = 144.0` (base view), `printDPI = 300` (print/preview quality). Zoom re-renders the current page at `displayDPI × zoom` asynchronously (`ensureZoomed` + `viewSource`).
- **Loop style**: `for i := range n` / `for range n` (Go ≥1.22); avoid classic `for i := 0; i < n; i++`.
- **Windows structs** in `internal/print`: field order mirrors the Win32 headers exactly — do not reorder or the layout breaks (DEVMODEW public portion, PRINTER_INFO_2W, DOCINFOW).

## Important Files

- `main.go` — entry point (`main()`), the whole UI; `loadFile` (parse+render all pages), `gotoPage`, `refreshCanvas` (overlay compositing + auto-scroll), `printBlocks`.
- `internal/analyze/analyze.go` — `DetectBlocks` is the core algorithm; `absorbRects` handles barcode strips outside the text block.
- `internal/pdfx/pdfx.go` — PDFium service; `internal/pdfx/rects.go` — `replayContent` (content-stream tokenizer + CTM replay; the fork `ledongthuc/pdf` is NOT used — see comment in rects.go).
- `internal/print/print_windows.go` — `Print`/`PixelSize` (print sizing), `Printers`/`DefaultPrinter` (enumeration).
- `cmd/inspect/main.go` — fastest way to debug detection on a real PDF.
- `cmd/printerinfo/main.go` — printer DEVMODE/forms diagnostic: `go run ./cmd/printerinfo [w h]` dumps each installed printer's current DEVMODE (form, paper size, copies) and all built-in paper forms in mm, marking a match for w×h. Use it to see what an Xprinter driver is configured to and whether it exposes a matching form.
- `build.cmd`, `.gitignore`, `go.mod`.

## Runtime/Tooling Preferences

- **OS**: Windows 11, amd64 only. **Go**: 1.26.3 (module `pdfcuts`).
- **Required toolchain**: MSYS2 mingw-w64 gcc at `C:\msys64\ucrt64\bin` (cgo for Fyne). No other external tools.
- **Output**: single self-contained `pdfcuts.exe` (~67 MB — PDFium WASM embedded via `go:embed` + wazero). No runtime DLLs.
- **Git**: remote is SSH (`git@github.com:lyyong/pdf-cuts.git`) routed through `ssh.github.com:443` via `~/.ssh/config` (GitHub HTTPS is intermittently blocked on this CN network; SSH 443 stays reachable). SSH key: `~/.ssh/id_ed25519` (add the .pub to the GitHub account). If HTTPS is up, plain `https://github.com/lyyong/pdf-cuts.git` also works (no proxy needed anymore — the old `http.proxy=127.0.0.1:10808` is defunct). `main` tracks `origin/main`.
- **App log**: `%USERPROFILE%\.pdfcuts\app.log` (diagnose startup/print failures there).
- No package manager beyond Go modules; no formatter/linter configured beyond `gofmt` (run `gofmt -w` after edits).

## Testing & QA

- **Only real tests**: `internal/analyze/analyze_test.go` — 3 white-box tests of `DetectBlocks`:
  - `TestDetectBlocksGrid` (3×2 synthetic label grid → 6 blocks),
  - `TestDetectBlocksSingleLabelWithBarcode` (text block must absorb the barcode-strip rects),
  - `TestDetectBlocksEmptyPage` (whole-page fallback, exact 595×842).
- **Style**: plain asserts, no testify; synthetic fixtures built inline or via the `buildGrid(rows, cols, labelW, labelH, gapX, gapY, fs)` helper; `t.Fatalf` for counts, `t.Errorf` with tolerant bounds for geometry.
- **Run**: `go test ./internal/...` (cgo NOT required).
- **Known gaps** (add tests when touching these): `print.toBGRA`, `print.paperSizeIndex` (needs a real printer/driver), `pdfx.replayContent`/`ctmMul` (pure, high-value), `main.cropScaled`/`baseName`/`round2`, plus all GDI/UI paths (verify GDI via "Microsoft Print to PDF" with `Job.OutputPath` set to a file, then inspect the output PDF's page size — with `Job.PaperWidthMM/HeightMM` set the PDF page must equal that size, and the content must be `WidthMM × HeightMM` inside it).
- **Thermal-label driver quirk (verified on Xprinter XP-420B)**: the driver keeps the label size in `PrinterDriverData\FORMS` (REG_BINARY, 18 × 112-byte entries, width/length in µm at +68/+72 u32 LE — decoded from the registry table) and **ignores the public DEVMODE paper fields** — `DocumentPropertiesW(DM_IN_BUFFER)` + `CreateDC` still yield the unchanged default form (101×152mm). The ACTIVE entry is chosen by `dmPaperSize`: 256 = "USER" custom entry 0, 256+index = built-in preset (e.g. 267 = "30mm x 50mm"); the driver re-reads the active entry's values at DC/print time, so patching it changes the real label size immediately (DEVMODE public fields stay stale). The app writes the FORMS table (admin needed; `SetPrinterDataEx` is refused with ERROR_ACCESS_DENIED too) via `applyXprinterForms`/`ApplyXprinterForms`, elevating through `-applyforms` when necessary; `cmd/printerinfo` shows the driver's current DEVMODE. The `dmtest`/`modetest` experiment tools that proved this were removed after use.
- Behavioral smoke test for UI: launch with a sample PDF arg; block overlays composited into the page bitmap are pixel-verifiable.
