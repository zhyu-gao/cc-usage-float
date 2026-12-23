@echo off
rem Launch the floating window. Build first if out\cc-usage-float.exe does not exist.
cd /d "%~dp0"

if not exist "out\cc-usage-float.exe" (
  echo out\cc-usage-float.exe not found, building...
  call "%~dp0build.bat" || exit /b 1
)

start "" "%~dp0out\cc-usage-float.exe"
