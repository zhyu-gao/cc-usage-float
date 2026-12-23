@echo off
setlocal
rem Build the Go version of CC Usage Float.
rem Pure Go build (CGO_ENABLED=0): no MSVC, MinGW or gcc required.
rem Output: out\cc-usage-float.exe (single-file exe with embedded pricing table, UI and WebView2Loader).

cd /d "%~dp0"

rem Locate Go compiler: PATH first, then common SDK locations.
where go >nul 2>nul
if errorlevel 1 (
  if exist "D:\tools\sdks\go\bin\go.exe" (
    set "PATH=D:\tools\sdks\go\bin;%PATH%"
  ) else if exist "%LOCALAPPDATA%\Programs\Go\bin\go.exe" (
    set "PATH=%LOCALAPPDATA%\Programs\Go\bin;%PATH%"
  ) else if exist "C:\Program Files\Go\bin\go.exe" (
    set "PATH=C:\Program Files\Go\bin;%PATH%"
  )
)

where go >nul 2>nul
if errorlevel 1 (
  echo [ERROR] go.exe not found. Install Go from https://go.dev/dl/ or add its bin folder to PATH.
  exit /b 1
)

set "CGO_ENABLED=0"

rem Optional: build.bat --regen-resource regenerates rsrc_windows_amd64.syso from icon + manifest.
if "%~1"=="--regen-resource" (
  echo Regenerating Windows resource .syso...
  go run github.com/akavel/rsrc@v0.10.2 -ico icons/icon.ico -manifest app.manifest -arch amd64 -o rsrc_windows_amd64.syso || exit /b 1
  shift
)

rem Collect remaining args explicitly because "shift" does not update %* in cmd.exe.
set "GO_ARGS="
:collect_args
if "%~1"=="" goto after_args
set "GO_ARGS=%GO_ARGS% %~1"
shift
goto collect_args
:after_args

if not exist "out" mkdir "out"
go build -trimpath -ldflags "-s -w -H windowsgui" -o "out\cc-usage-float.exe" .%GO_ARGS% || exit /b 1

echo.
echo Build succeeded: %~dp0out\cc-usage-float.exe
