# PDF 标签切分打印 (pdfcuts)

Windows 桌面工具:打开标签类 PDF(如产品标签/条码标签纸),**自动识别并切分每一页中的小标签块**,在界面中预览,然后按你设定的**毫米尺寸**和**份数**逐块打印到任意 Windows 打印机。

技术栈:Go + [Fyne](https://fyne.io) GUI,内嵌 [PDFium](https://pdfium.googlesource.com/pdfium/)(WebAssembly)做 PDF 解析与渲染,GDI 直接打印(winspool/gdi32),无任何外部运行依赖。

## 功能

- 打开 PDF(文件对话框 / 拖拽到 exe / 命令行参数)后自动切分每页的小块
- 页面视图:块框 + 编号叠加显示,支持 **1.0–3.0× 缩放**(高清重渲染)、自动滚动到选中小块
- 右侧逐块卡片:预览图、识别尺寸(mm)、可编辑的**打印宽度/高度(mm)**、**份数**
- 打印机自动枚举(本机+网络),默认打印机自动选中,可随时刷新
- 打印按精确物理尺寸输出:mm → 像素按打印机真实 DPI 换算;份数 = 同一打印任务内多页
- 切分灵敏度滑杆(0.5–2.5)可即时调整切分结果
- 错误与运行日志写入 `%USERPROFILE%\.pdfcuts\app.log`

## 运行

### 直接使用(无需构建)

```
pdfcuts.exe                       # 打开程序后点"选择 PDF"
pdfcuts.exe "C:\path\to\labels.pdf"   # 启动即加载该 PDF
```

发布版为单文件 `pdfcuts.exe`(~67 MB,已内嵌 PDFium WASM),Windows 10/11 64 位直接运行,无需安装任何东西。

### 从源码构建

依赖:

- Go 1.22+(开发环境为 1.26)
- MSYS2 mingw-w64 gcc(Fyne 需要 cgo):

```
C:\msys64\usr\bin\pacman.exe -S --needed mingw-w64-ucrt-x86_64-gcc
```

构建:

```
build.cmd
```

或手动(PowerShell):

```powershell
$env:PATH = "C:\msys64\ucrt64\bin;" + $env:PATH
go build -tags migrated_fynedo -ldflags "-H windowsgui" -o pdfcuts.exe .
```

国内网络拉取依赖时,如遇 github 直连超时:

```powershell
$env:GOSUMDB = "off"
$env:GOPROXY = "https://mirrors.aliyun.com/goproxy,https://goproxy.cn,direct"
go mod tidy
```

## 使用指南

1. 顶部工具栏:**选择 PDF** 打开文件;加载后左侧显示页面,自动切分出的块以蓝色框 + 编号标出(选中的块为橙色)。
2. 顶部**切分灵敏度**滑杆:数值越大,越倾向把小字块合并成一个大块;切分不理想时拖动即可实时重新切分。
3. **缩放**滑杆(1.0–3.0×)放大查看细节;**上一页/下一页**切换页面。
4. 右侧每个块卡片:预览图、识别尺寸、三个可编辑项——
   - **打印宽度 (mm)** / **打印高度 (mm)**:默认等于识别尺寸,可按标签纸实际规格修改;
   - **份数**:该块打印几份。
5. 选择打印机(工具栏下拉框,默认已选系统默认打印机),点卡片上的 **打印此小块**。
6. 日志与错误提示见状态栏;失败详情写入 `%USERPROFILE%\.pdfcuts\app.log`。

## 工作原理

**切分(自动识别小块)**:

1. 从 PDF 提取每个字符/文本段的精确坐标(PDFium),以及页面中绘制的矩形边框(pdfcpu 内容流重放 + CTM 变换)。
2. 优先用**标签边框矩形**定位;无可靠边框时按**空白间隙做文本聚类**(行分组 → 列分组 → 行列交叉成块),并吸收紧邻的条码区矩形。
3. 找不到任何内容时整页作为一个块。块尺寸(pt)→ mm:`× 25.4 / 72`。

**打印**:渲染页面 300 DPI → 裁剪目标块 → GDI 打印链路(`OpenPrinter → StartDoc → StartPage → StretchDIBits → EndDoc`)。目标像素数 = `mm / 25.4 × 打印机DPI`,保证输出物理尺寸精确;份数作为同一任务的多个页面输出。

## 目录结构

```
main.go                  Fyne 界面 + 编排(加载/切分/展示/打印)
internal/analyze/        纯切分算法(无外部依赖)+ 单元测试
internal/pdfx/           PDFium(WebAssembly)封装:文本/渲染/页面尺寸;矩形边框提取
internal/print/          Windows GDI 打印(winspool/gdi32)
cmd/inspect/             诊断 CLI:go run ./cmd/inspect <pdf> 打印切分结果
build.cmd                一键构建脚本
```

## 开发

```powershell
go test ./internal/...            # 切分算法单测(无需 cgo)
go run ./cmd/inspect "x.pdf"      # 查看某 PDF 的切分明细(块数/坐标/mm/文本)
```

代码规范与约定详见 [AGENTS.md](AGENTS.md)。

## 常见问题

| 问题 | 处理 |
|---|---|
| 双击 exe 无反应 | 查看 `%USERPROFILE%\.pdfcuts\app.log`;多为 PDF 引擎(WASM)初始化失败,重试或关闭高占用内存程序后重开 |
| 构建报 "build constraints exclude all Go files" | gcc 不在 PATH:运行 `build.cmd`,或手动把 `C:\msys64\ucrt64\bin` 加入 PATH |
| 切分不理想 | 调高/调低"切分灵敏度";若仍不准,把 PDF 发来按样本调优算法 |
| 打印尺寸与标签纸不符 | 在块卡片中直接改打印宽度/高度(mm) |

## 许可证

[MIT](LICENSE)
