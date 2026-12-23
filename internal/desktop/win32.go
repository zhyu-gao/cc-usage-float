//go:build windows

package desktop

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32   = windows.NewLazySystemDLL("user32.dll")
	kernel32 = windows.NewLazySystemDLL("kernel32.dll")
	gdi32    = windows.NewLazySystemDLL("gdi32.dll")
	dwmapi   = windows.NewLazySystemDLL("dwmapi.dll")
	shcore   = windows.NewLazySystemDLL("shcore.dll")
	ole32    = windows.NewLazySystemDLL("ole32.dll")

	procRegisterClassExW              = user32.NewProc("RegisterClassExW")
	procCreateWindowExW               = user32.NewProc("CreateWindowExW")
	procDestroyWindow                 = user32.NewProc("DestroyWindow")
	procDefWindowProcW                = user32.NewProc("DefWindowProcW")
	procGetMessageW                   = user32.NewProc("GetMessageW")
	procTranslateMessage              = user32.NewProc("TranslateMessage")
	procDispatchMessageW              = user32.NewProc("DispatchMessageW")
	procPostMessageW                  = user32.NewProc("PostMessageW")
	procPostThreadMessageW            = user32.NewProc("PostThreadMessageW")
	procPostQuitMessage               = user32.NewProc("PostQuitMessage")
	procShowWindow                    = user32.NewProc("ShowWindow")
	procIsWindowVisible               = user32.NewProc("IsWindowVisible")
	procSetWindowPos                  = user32.NewProc("SetWindowPos")
	procGetWindowRect                 = user32.NewProc("GetWindowRect")
	procGetClientRect                 = user32.NewProc("GetClientRect")
	procSetWindowTextW                = user32.NewProc("SetWindowTextW")
	procSetForegroundWindow           = user32.NewProc("SetForegroundWindow")
	procSetFocus                      = user32.NewProc("SetFocus")
	procGetWindow                     = user32.NewProc("GetWindow")
	procGetCursorPos                  = user32.NewProc("GetCursorPos")
	procGetAsyncKeyState              = user32.NewProc("GetAsyncKeyState")
	procMonitorFromPoint              = user32.NewProc("MonitorFromPoint")
	procMonitorFromRect               = user32.NewProc("MonitorFromRect")
	procGetMonitorInfoW               = user32.NewProc("GetMonitorInfoW")
	procEnumDisplayMonitors           = user32.NewProc("EnumDisplayMonitors")
	procGetDpiForWindow               = user32.NewProc("GetDpiForWindow")
	procSetProcessDpiAwarenessContext = user32.NewProc("SetProcessDpiAwarenessContext")
	procSetThreadDpiAwarenessContext  = user32.NewProc("SetThreadDpiAwarenessContext")
	procLoadCursorW                   = user32.NewProc("LoadCursorW")
	procLoadIconW                     = user32.NewProc("LoadIconW")
	procLoadImageW                    = user32.NewProc("LoadImageW")
	procSetWindowLongPtrW             = user32.NewProc("SetWindowLongPtrW")
	procGetWindowLongPtrW             = user32.NewProc("GetWindowLongPtrW")
	procSetTimer                      = user32.NewProc("SetTimer")
	procKillTimer                     = user32.NewProc("KillTimer")
	procRegisterHotKey                = user32.NewProc("RegisterHotKey")
	procUnregisterHotKey              = user32.NewProc("UnregisterHotKey")
	procCreatePopupMenu               = user32.NewProc("CreatePopupMenu")
	procAppendMenuW                   = user32.NewProc("AppendMenuW")
	procTrackPopupMenu                = user32.NewProc("TrackPopupMenu")
	procDestroyMenu                   = user32.NewProc("DestroyMenu")
	procMessageBoxW                   = user32.NewProc("MessageBoxW")
	procFindWindowW                   = user32.NewProc("FindWindowW")
	procMoveWindow                    = user32.NewProc("MoveWindow")
	procInvalidateRect                = user32.NewProc("InvalidateRect")

	procGetModuleHandleW   = kernel32.NewProc("GetModuleHandleW")
	procCreateMutexW       = kernel32.NewProc("CreateMutexW")
	procGetCurrentThreadId = kernel32.NewProc("GetCurrentThreadId")

	procCreateRectRgn = gdi32.NewProc("CreateRectRgn")
	procDeleteObject  = gdi32.NewProc("DeleteObject")

	procDwmEnableBlurBehindWindow = dwmapi.NewProc("DwmEnableBlurBehindWindow")
	procDwmSetWindowAttribute     = dwmapi.NewProc("DwmSetWindowAttribute")

	procSetProcessDpiAwareness = shcore.NewProc("SetProcessDpiAwareness")
	procCoInitializeEx         = ole32.NewProc("CoInitializeEx")
)

const (
	wsPopup        = 0x80000000
	wsVisible      = 0x10000000
	wsChild        = 0x40000000
	wsClipChildren = 0x02000000
	wsClipsiblings = 0x04000000

	wsExToolWindow = 0x00000080
	wsExTopmost    = 0x00000008

	gwlStyle   = -16
	gwlExStyle = -20

	swHide           = 0
	swShow           = 5
	swShowNoActivate = 4
	swRestore        = 9

	swpNoSize       = 0x0001
	swpNoMove       = 0x0002
	swpNoZOrder     = 0x0004
	swpNoActivate   = 0x0010
	swpFrameChanged = 0x0020

	hWndTopmost   = ^uintptr(0) // -1
	hWndNotopmost = ^uintptr(1) // -2

	cwUseDefault = 0x80000000

	idcArrow       = 32512
	idiApplication = 32512
	imageIcon      = 1
	lrDefaultSize  = 0x0040

	dwmBBEnable                 = 0x1
	dwmBBBlurRegion             = 0x2
	dwmwaWindowCornerPreference = 33
	dwmwcpDoNotRound            = 1

	monitorDefaultToPrimary = 1
	monitorDefaultToNearest = 2

	tpmReturnCmd   = 0x0100
	tpmRightButton = 0x0002

	mfString    = 0x0000
	mfPopup     = 0x0010
	mfChecked   = 0x0008
	mfSeparator = 0x0800

	mbOk          = 0x0000
	mbIconWarning = 0x0030
	mbIconError   = 0x0010
	mbIconInfo    = 0x0040

	wmNull             = 0x0000
	wmDestroy          = 0x0002
	wmMove             = 0x0003
	wmSize             = 0x0005
	wmActivate         = 0x0006
	wmSetFocus         = 0x0007
	wmClose            = 0x0010
	wmQuit             = 0x0012
	wmEraseBkgnd       = 0x0014
	wmWindowPosChanged = 0x0047
	wmCommand          = 0x0111
	wmSysCommand       = 0x0112
	wmTimer            = 0x0113
	wmDisplayChange    = 0x007E
	wmNccalcsize       = 0x0083
	wmNchittest        = 0x0084
	wmHotkey           = 0x0312
	wmMoving           = 0x0216
	wmDpiChanged       = 0x02E0

	wmApp             = 0x8000
	wmAppDispatch     = wmApp + 1
	wmAppDragPos      = wmApp + 2
	wmAppDragEnd      = wmApp + 3
	wmAppShowExisting = wmApp + 4
	wmAppShowMenu     = wmApp + 5

	scClose = 0xF060

	hotkeyIDUsageToggle = 1
	modAlt              = 0x0001
	modControl          = 0x0002
	modNoRepeat         = 0x4000
	vkU                 = 0x55
	vkLButton           = 0x01

	htClient = 1

	errorAlreadyExists = 183

	timerIDAnimation = 101
	timerIDReflow    = 102
)

type winPoint struct {
	X, Y int32
}

type winRect struct {
	Left, Top, Right, Bottom int32
}

type wndClassExW struct {
	CbSize        uint32
	Style         uint32
	LpfnWndProc   uintptr
	CbClsExtra    int32
	CbWndExtra    int32
	HInstance     uintptr
	HIcon         uintptr
	HCursor       uintptr
	HbrBackground uintptr
	LpszMenuName  *uint16
	LpszClassName *uint16
	HIconSm       uintptr
}

type monitorInfo struct {
	CbSize    uint32
	RcMonitor winRect
	RcWork    winRect
	DwFlags   uint32
}

type winMsg struct {
	Hwnd     uintptr
	Message  uint32
	WParam   uintptr
	LParam   uintptr
	Time     uint32
	Pt       winPoint
	LPrivate uint32
}

type dwmBlurBehind struct {
	DwFlags                uint32
	FEnable                int32
	HRgnBlur               uintptr
	FTransitionOnMaximized int32
}

func utf16(s string) *uint16 { return windows.StringToUTF16Ptr(s) }

//go:nocheckptr
func makeIntResource(id uintptr) *uint16 {
	p := unsafe.Pointer(nil)
	*(*uintptr)(unsafe.Pointer(&p)) = id
	return (*uint16)(p)
}

func defWindowProc(hwnd, msg, wp, lp uintptr) uintptr {
	r, _, _ := procDefWindowProcW.Call(hwnd, msg, wp, lp)
	return r
}

func messageBox(hwnd uintptr, text, caption string, style uintptr) {
	procMessageBoxW.Call(hwnd, uintptr(unsafe.Pointer(utf16(text))), uintptr(unsafe.Pointer(utf16(caption))), style)
}

// ensurePerMonitorDPI 将当前线程 DPI 上下文恢复为 Per-Monitor V2。
// WebView2 在 Embed / Navigate 等调用中会修改线程 DPI 上下文且不恢复，若不重置，
// 后续 GetDpiForWindow / GetWindowRect 会在 125%/150% 屏上返回 96 DPI（缩放 1.0）的虚拟化值。
func ensurePerMonitorDPI() {
	if procSetThreadDpiAwarenessContext.Find() == nil {
		procSetThreadDpiAwarenessContext.Call(^uintptr(3)) // DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 = -4
	}
}
