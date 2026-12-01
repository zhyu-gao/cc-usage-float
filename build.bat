@echo off
rem Build the Rust/Tauri app.
rem No MSVC on this machine: gnu target + rust-lld; dlltool/as/windres come from
rem the portable binutils below. Adjust the PATH line on other machines.
set PATH=D://tools//sdks//mingw64-binutils//ucrt64//bin;%USERPROFILE%//.cargo//bin;%PATH%/r/n
cd /d "%~dp0"
cargo build --release %*
if errorlevel 1 exit /b 1
echo.
echo Output: %~dp0target\release\cc-usage-float.exe
