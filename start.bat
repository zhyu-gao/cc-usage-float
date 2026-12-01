@echo off
chcp 65001 >nul
rem 启动悬浮窗。产物不存在时先调 build.bat 构建一次。
rem 用 start 拉起，控制台窗口不会一直挂着。
cd /d "%~dp0"

if not exist "target\release\cc-usage-float.exe" (
  echo 未找到 target\release\cc-usage-float.exe，先构建...
  call "%~dp0build.bat" || exit /b 1
)

start "" "target\release\cc-usage-float.exe"
