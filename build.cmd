@echo off
rem Build pdfcuts.exe (GUI, no console window).
rem Requires Go 1.22+ and the MSYS2 mingw-w64 gcc toolchain.
rem Install gcc with:  pacman -S --needed mingw-w64-ucrt-x86_64-gcc
setlocal

set "MINGW=C:\msys64\ucrt64"
if not exist "%MINGW%\bin\gcc.exe" (
    echo [ERROR] gcc not found at %MINGW%\bin\gcc.exe
    echo Install MSYS2 ^(https://www.msys2.org^) then run:
    echo   C:\msys64\usr\bin\pacman.exe -S --needed mingw-w64-ucrt-x86_64-gcc
    exit /b 1
)

set "PATH=%MINGW%\bin;%PATH%"
set "CC=%MINGW%\bin\gcc.exe"
set "CGO_ENABLED=1"

go build -tags migrated_fynedo -ldflags "-H windowsgui" -o pdfcuts.exe .
if errorlevel 1 (
    echo [ERROR] build failed
    exit /b 1
)
echo [OK] built pdfcuts.exe
echo Run it with:  pdfcuts.exe  "C:\path\to\labels.pdf"
