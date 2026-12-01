@echo off
rem Launch the floating window. Builds first if the exe is missing.
rem Uses start so no console window stays attached.
cd /d "%~dp0"

if not exist "target\release\cc-usage-float.exe" (
  echo cc-usage-float.exe not found, building...
  call "%~dp0build.bat" || exit /b 1
)

start "" "target\release\cc-usage-float.exe"
