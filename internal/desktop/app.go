//go:build windows

package desktop

import (
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"github.com/wailsapp/go-webview2/pkg/edge"
	"github.com/zhyu-gao/cc-usage-float/internal/config"
	"github.com/zhyu-gao/cc-usage-float/internal/state"
	"golang.org/x/sys/windows"
)

const (
	windowTitle     = "用量悬浮窗"
	windowClassName = "CCUsageFloatWindow"
	childClassName  = "CCUsageFloatWebView"
	singleMutexName = `Local\io.ccusage.float`

	gwChild = 5
)

// App 是桌面运行期总控：持有配置/快照状态、Win32 窗口、WebView2 实例、动画与拖动状态。
type App struct {
	state    *state.AppState
	uiAssets fs.FS

	hwnd      uintptr
	childHwnd uintptr
	hInstance uintptr

	mainThreadID uint32
	mutexHandle  uintptr

	chromium    *edge.Chromium
	pageReady   bool
	pendingPush []byte
	baseURL     string
	wvNoSandbox bool
	srvStop     func()

	dispatchMu sync.Mutex
	dispatchQ  []func()

	stopCh   chan struct{}
	stopOnce sync.Once

	// 以下字段仅在主线程访问（回调 / 自定义窗口消息 / WM_TIMER 均在主线程触发）
	drag      *dragSession
	anim      animState
	settingUp bool
}

type dragSession struct {
	stopCh  chan struct{}
	moved   atomic.Bool
	started time.Time
	dx, dy  float64
	sx, sy  float64
}

type animState struct {
	active    bool
	start     Rect
	target    Rect
	t0        time.Time
	duration  time.Duration
	overshoot bool
}

var activeApp *App // 单实例进程内只有一个主窗口

// AcquireSingleInstance 创建命名互斥体；若已有实例在运行则激活已有窗口并返回 false。
func AcquireSingleInstance() (bool, uintptr) {
	name := utf16(singleMutexName)
	isRelaunch := os.Getenv("CCUF_RELAUNCH") == "1"
	deadline := time.Now().Add(5 * time.Second)

	for {
		h, _, callErr := procCreateMutexW.Call(0, 0, uintptr(unsafe.Pointer(name)))
		// 直接使用 LazyProc.Call 的第 3 个返回值（系统调用瞬间捕获的 last error）。
		if h != 0 && callErr != syscall.ERROR_ALREADY_EXISTS {
			return true, h
		}
		if h != 0 {
			_ = windows.CloseHandle(windows.Handle(h))
		}
		if isRelaunch && time.Now().Before(deadline) {
			// 兼容模式降级接力：等待旧进程释放互斥体后接管
			time.Sleep(60 * time.Millisecond)
			continue
		}
		existing := findMainWindow()
		if existing != 0 {
			procPostMessageW.Call(existing, wmAppShowExisting, 0, 0)
		}
		return false, 0
	}
}

func findMainWindow() uintptr {
	cls := utf16(windowClassName)
	hwnd, _, _ := procFindWindowW.Call(uintptr(unsafe.Pointer(cls)), 0)
	if hwnd != 0 {
		return hwnd
	}
	title := utf16(windowTitle)
	hwnd, _, _ = procFindWindowW.Call(0, uintptr(unsafe.Pointer(title)))
	return hwnd
}

// SetProcessDPIAwareness 在创建任何窗口前设置 Per-Monitor V2 DPI 感知，避免多显示器坐标虚拟化。
func SetProcessDPIAwareness() {
	// DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 = (HANDLE)-4
	r, _, _ := procSetProcessDpiAwarenessContext.Call(^uintptr(3))
	if r == 0 {
		if r2, _, _ := procSetProcessDpiAwareness.Call(2); r2 != 0 {
			// SetProcessDPIAware 兜底
			p := user32.NewProc("SetProcessDPIAware")
			p.Call()
		}
	}
}

// Run 启动主消息循环（必须在已 runtime.LockOSThread() 的 goroutine 上调用）。
func Run(embeddedPricing string, uiAssets fs.FS) error {
	procCoInitializeEx.Call(0, 2) // COINIT_APARTMENTTHREADED
	SetProcessDPIAwareness()

	primary, mutexHandle := AcquireSingleInstance()
	if !primary {
		return nil
	}
	if os.Getenv("CCUF_RELAUNCH") == "1" {
		// 给旧进程及其 WebView2 浏览器进程留出完全退出时间，避免复用正在关闭的浏览器进程
		time.Sleep(350 * time.Millisecond)
	}

	a := &App{
		state:        state.NewAppState(embeddedPricing),
		uiAssets:     uiAssets,
		mainThreadID: uint32(windows.GetCurrentThreadId()),
		mutexHandle:  mutexHandle,
		stopCh:       make(chan struct{}),
	}
	activeApp = a

	if err := a.setupWindow(); err != nil {
		return err
	}

	baseURL, stopSrv, err := startAssetServer(a.uiAssets)
	if err != nil {
		procDestroyWindow.Call(a.hwnd)
		return err
	}
	a.srvStop = stopSrv

	if err := a.initWebView(baseURL); err != nil {
		stopSrv()
		return err
	}

	// 注册右键菜单不需要额外消息泵绑定（JS 右键触发 menu_show -> WM_APP_SHOW_MENU）。
	a.state.SetOnPush(func(payload []byte) {
		a.pushStateToJS(payload)
	})

	// 展示窗口（不抢焦点，与 Rust .focused(false) 一致）
	procShowWindow.Call(a.hwnd, swShowNoActivate)
	if a.chromium != nil {
		if err := a.chromium.Show(); err != nil {
			debugLogf("after ShowWindow ch.Show() err=%v", err)
		}
	}
	debugLogf("window shown, bounds=%+v", a.currentBounds())
	// 窗口尺寸已稳定，无需再发消息

	// 首次异步刷新，保证 getInitialState 尽快拿到缓存快照
	go a.state.RefreshAll()

	if os.Getenv("CCUF_EXPAND") == "1" {
		a.applyShape(true, false)
	}

	if cmd := os.Getenv("CCUF_MENU_CMD"); cmd != "" {
		time.AfterFunc(1500*time.Millisecond, func() {
			a.dispatch(func() { a.handleMenuAction(cmd) })
		})
	}

	if r, _, _ := procRegisterHotKey.Call(a.hwnd, hotkeyIDUsageToggle, modControl|modAlt|modNoRepeat, vkU); r == 0 {
		fmt.Fprintln(os.Stderr, "全局快捷键 Ctrl+Alt+U 注册失败（可能被其它程序占用）")
	}

	a.state.StartRefreshLoop(a.stopCh)

	// 标准 Win32 消息泵（主线程）
	var msg winMsg
	for {
		r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if int32(r) <= 0 { // 0 = WM_QUIT；-1 = 错误
			break
		}
		ensurePerMonitorDPI()
		if msg.Hwnd == 0 && msg.Message == wmAppDispatch {
			a.flushDispatch()
			continue
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&msg)))
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&msg)))
	}

	a.cleanup()
	return nil
}

func (a *App) cleanup() {
	a.stopOnce.Do(func() { close(a.stopCh) })
	if a.srvStop != nil {
		a.srvStop()
	}
	if a.mutexHandle != 0 {
		_ = windows.CloseHandle(windows.Handle(a.mutexHandle))
		a.mutexHandle = 0
	}
}

func (a *App) requestQuit() {
	a.cancelAnimation()
	procDestroyWindow.Call(a.hwnd)
}

func registerWindowClass(className string, wndProc uintptr, hInst uintptr, hCursor uintptr, hIcon uintptr) {
	cn := utf16(className)
	wc := wndClassExW{
		CbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
		Style:         0x0002 | 0x0001, // CS_HREDRAW | CS_VREDRAW
		LpfnWndProc:   wndProc,
		HInstance:     hInst,
		HIcon:         hIcon,
		HCursor:       hCursor,
		HbrBackground: 0, // 无背景刷，配合 DwmEnableBlurBehindWindow 实现逐像素透明
		LpszClassName: cn,
		HIconSm:       hIcon,
	}
	procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
}

func (a *App) setupWindow() error {
	a.settingUp = true
	defer func() { a.settingUp = false }()

	hInst, _, _ := procGetModuleHandleW.Call(0)
	a.hInstance = hInst

	hCursor, _, _ := procLoadCursorW.Call(0, uintptr(unsafe.Pointer(makeIntResource(idcArrow))))
	// 按 rsrc 生成的图标资源 ID（通常为 1 或 2）查找，找不到时退回系统默认图标
	var hIcon uintptr
	for id := uintptr(1); id <= 3 && hIcon == 0; id++ {
		hIcon, _, _ = procLoadImageW.Call(hInst, uintptr(unsafe.Pointer(makeIntResource(id))), imageIcon, 0, 0, lrDefaultSize)
	}
	if hIcon == 0 {
		hIcon, _, _ = procLoadIconW.Call(0, uintptr(unsafe.Pointer(makeIntResource(idiApplication))))
	}

	registerWindowClass(windowClassName, windows.NewCallback(mainWndProc), hInst, hCursor, hIcon)
	registerWindowClass(childClassName, windows.NewCallback(childWndProc), hInst, hCursor, hIcon)

	cfg := a.state.ConfigSnapshot()
	exStyle := uintptr(wsExToolWindow)
	style := uintptr(wsPopup) // 不加 WS_VISIBLE：WebView2 就绪前保持隐藏，避免闪白框

	initX, initY := 0, 0
	pa := primaryWorkArea()
	if cfg.X != nil && cfg.Y != nil {
		initX, initY = *cfg.X, *cfg.Y
	} else {
		initX = pa.X + pa.W - CollapsedW - 24
		initY = pa.Y + 120
	}

	titlePtr := utf16(windowTitle)
	clsPtr := utf16(windowClassName)
	hwnd, _, err := procCreateWindowExW.Call(
		exStyle,
		uintptr(unsafe.Pointer(clsPtr)),
		uintptr(unsafe.Pointer(titlePtr)),
		style,
		uintptr(initX), uintptr(initY),
		CollapsedW, CollapsedH,
		0, 0, hInst, 0,
	)
	if hwnd == 0 {
		return fmt.Errorf("创建主窗口失败: %v", err)
	}
	a.hwnd = hwnd

	// DWM 毛玻璃全透明（空模糊区域），与 Tauri/tao 的 transparent 方案一致
	region, _, _ := procCreateRectRgn.Call(0, 0, ^uintptr(0), ^uintptr(0))
	bb := dwmBlurBehind{
		DwFlags:                dwmBBEnable | dwmBBBlurRegion,
		FEnable:                1,
		HRgnBlur:               region,
		FTransitionOnMaximized: 0,
	}
	procDwmEnableBlurBehindWindow.Call(a.hwnd, uintptr(unsafe.Pointer(&bb)))
	if region != 0 {
		procDeleteObject.Call(region)
	}
	pref := int32(dwmwcpDoNotRound)
	procDwmSetWindowAttribute.Call(a.hwnd, dwmwaWindowCornerPreference, uintptr(unsafe.Pointer(&pref)), 4)

	a.setAlwaysOnTopNative(cfg.AlwaysOnTop)

	// 子窗口承载 WebView2（WS_CHILD | WS_CLIPSIBLINGS），尺寸随主窗口客户区同步
	childHwnd, err := a.createWebViewChild(CollapsedW, CollapsedH)
	if err != nil {
		return err
	}
	a.childHwnd = childHwnd

	// 计算初始落位（贴边 / 历史坐标 / 主屏右上），并同步持久化
	expanded := false
	mini := cfg.Edge != nil && cfg.AutoHide
	target := a.shapeBounds(cfg, expanded, mini)
	scale := a.scaleFactor()
	inset := int(math.Round(float64(EdgeInset) * scale))

	anchor := primaryWorkArea()
	if cfg.X != nil && cfg.Y != nil {
		anchor = workAreaAt(*cfg.X+target.W/2, *cfg.Y+target.H/2)
	}

	switch {
	case strEqPtr(cfg.Edge, "top"):
		target.Y = anchor.Y
		if cfg.X != nil {
			target.X = *cfg.X
		} else {
			target.X = anchor.X + (anchor.W-target.W)/2
		}
		target.X = clampX(target.X, target.W, anchor, inset)
	case strEqPtr(cfg.Edge, "left"):
		target.X = anchor.X - inset
		y := anchor.Y + 120
		if cfg.Y != nil {
			y = *cfg.Y
		}
		target.Y = clampY(y, target.H, anchor)
	case strEqPtr(cfg.Edge, "right"):
		target.X = anchor.X + anchor.W - target.W + inset
		y := anchor.Y + 120
		if cfg.Y != nil {
			y = *cfg.Y
		}
		target.Y = clampY(y, target.H, anchor)
	default:
		area := primaryWorkArea()
		if cfg.X != nil && cfg.Y != nil {
			target.X = *cfg.X
			target.Y = *cfg.Y
		} else {
			target.X = area.X + area.W - target.W - int(math.Round(24*scale))
			target.Y = area.Y + int(math.Round(120*scale))
		}
		target = clampToDisplay(target)
	}

	a.setBounds(target)
	a.state.ApplyShapeState(expanded, mini)
	a.state.UpdateConfig(func(c *config.Config) {
		x, y := target.X, target.Y
		c.X, c.Y = &x, &y
	})

	// 同步一次子窗口尺寸
	var cr winRect
	procGetClientRect.Call(a.hwnd, uintptr(unsafe.Pointer(&cr)))
	procMoveWindow.Call(a.childHwnd, 0, 0, uintptr(cr.Right-cr.Left), uintptr(cr.Bottom-cr.Top), 0)
	return nil
}

func (a *App) createWebViewChild(w, h int) (uintptr, error) {
	childStyle := uintptr(wsChild | wsClipsiblings | wsVisible | wsClipChildren)
	ccls := utf16(childClassName)
	ctitle := utf16("")
	childHwnd, _, err := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(ccls)),
		uintptr(unsafe.Pointer(ctitle)),
		childStyle,
		0, 0, uintptr(w), uintptr(h),
		a.hwnd, 0, a.hInstance, 0,
	)
	if childHwnd == 0 {
		return 0, fmt.Errorf("创建 WebView 子窗口失败: %v", err)
	}
	return childHwnd, nil
}

// ---------------------------------------------------------------- WndProc

func mainWndProc(hwnd, msg, wp, lp uintptr) uintptr {
	ensurePerMonitorDPI()
	a := activeApp
	if a == nil || a.hwnd == 0 {
		return defWindowProc(hwnd, msg, wp, lp)
	}

	switch uint32(msg) {
	case wmNccalcsize:
		if wp != 0 {
			return 0
		}
	case wmNchittest:
		return htClient
	case wmEraseBkgnd:
		return 1
	case wmSize:
		if a.childHwnd != 0 {
			w := uintptr(uint16(uint32(lp) & 0xFFFF))
			h := uintptr(uint16(uint32(lp) >> 16))
			procMoveWindow.Call(a.childHwnd, 0, 0, w, h, 1)
			if a.chromium != nil {
				a.chromium.Resize()
			}
		}
		return 0
	case wmMove, wmMoving, wmWindowPosChanged:
		if a.chromium != nil {
			_ = a.chromium.NotifyParentWindowPositionChanged()
		}
	case wmTimer:
		if wp == timerIDAnimation {
			a.stepAnimation()
			return 0
		}
		if wp == timerIDReflow {
			procKillTimer.Call(a.hwnd, timerIDReflow)
			a.reflowEdge()
			return 0
		}
	case wmHotkey:
		if wp == hotkeyIDUsageToggle {
			a.toggleVisibility()
			return 0
		}
	case wmAppDispatch:
		a.flushDispatch()
		return 0
	case wmAppDragPos:
		if a.drag != nil {
			x := int(int32(uint32(wp)))
			y := int(int32(uint32(lp)))
			procSetWindowPos.Call(a.hwnd, 0, uintptr(x), uintptr(y), 0, 0, swpNoSize|swpNoZOrder|swpNoActivate)
		}
		return 0
	case wmAppDragEnd:
		a.dragEnd()
		return 0
	case wmAppShowExisting:
		a.showExisting()
		return 0
	case wmAppShowMenu:
		a.showContextMenu()
		return 0
	case wmDpiChanged, wmDisplayChange:
		// 不在 WndProc 内同步重排（SetWindowPos 跨 DPI 屏时会同步嵌套发送 WM_DPICHANGED，
		// 此时 GetDpiForWindow 处于过渡期且重入 setBounds 会互相覆盖）。用 50ms 防抖定时器在消息顶层执行。
		if !a.settingUp {
			procSetTimer.Call(a.hwnd, timerIDReflow, 50, 0)
		}
		return 0
	case wmClose:
		procDestroyWindow.Call(a.hwnd)
		return 0
	case wmDestroy:
		procUnregisterHotKey.Call(a.hwnd, hotkeyIDUsageToggle)
		a.stopOnce.Do(func() { close(a.stopCh) })
		procPostQuitMessage.Call(0)
		return 0
	}
	return defWindowProc(hwnd, msg, wp, lp)
}

func childWndProc(hwnd, msg, wp, lp uintptr) uintptr {
	a := activeApp
	if a != nil {
		switch uint32(msg) {
		case wmSetFocus:
			child, _, _ := procGetWindow.Call(hwnd, gwChild)
			if child != 0 {
				procSetFocus.Call(child)
			}
			if a.chromium != nil {
				a.chromium.Focus()
			}
			return 0
		case wmSize:
			if a.chromium != nil {
				a.chromium.Resize()
			}
			return 0
		case wmEraseBkgnd:
			return 1
		}
	}
	return defWindowProc(hwnd, msg, wp, lp)
}

// ---------------------------------------------------------------- 展开 / 贴边 / 吸附 / 动画

func (a *App) applyShape(expanded bool, animate bool) {
	cfg := a.state.ConfigSnapshot()
	mini := cfg.Edge != nil && cfg.AutoHide && !expanded
	a.state.ApplyShapeState(expanded, mini)

	target := a.shapeBounds(cfg, expanded, mini)
	if animate {
		a.startAnimation(target, 220*time.Millisecond, true)
	} else {
		a.setBounds(target)
	}
	a.state.PushState(nil)
}

func (a *App) snapToEdge(animate bool) *string {
	cfg := a.state.ConfigSnapshot()
	if !cfg.SnapEnabled {
		return nil
	}
	b := a.currentBounds()
	area := a.workAreaOfBounds()
	scale := a.scaleFactor()
	dist := int(math.Round(float64(SnapDistance) * scale))

	best := dist + 1
	var edgeName string
	found := false
	for _, item := range []struct {
		name string
		d    int
	}{
		{"left", b.X - area.X},
		{"right", area.X + area.W - (b.X + b.W)},
		{"top", b.Y - area.Y},
	} {
		if item.d <= dist && item.d < best {
			best = item.d
			edgeName = item.name
			found = true
		}
	}
	if !found {
		return nil
	}

	expanded := a.state.Expanded()
	mini := cfg.AutoHide && !expanded
	cfg2 := cfg
	cfg2.Edge = &edgeName

	target := a.shapeBounds(cfg2, expanded, mini)
	a.state.ApplyShapeState(expanded, mini)
	a.state.UpdateConfig(func(c *config.Config) {
		e := edgeName
		x, y := target.X, target.Y
		c.Edge = &e
		c.X, c.Y = &x, &y
	})

	if animate {
		a.startAnimation(target, 180*time.Millisecond, true)
	} else {
		a.setBounds(target)
	}
	return &edgeName
}

func (a *App) dock(edgeName *string) {
	expanded := a.state.Expanded()
	cfg := a.state.ConfigSnapshot()
	edgeCopy := cloneStrPtr(edgeName)
	cfg.Edge = edgeCopy
	mini := edgeCopy != nil && cfg.AutoHide && !expanded
	a.state.ApplyShapeState(expanded, mini)
	a.state.UpdateConfig(func(c *config.Config) { c.Edge = cloneStrPtr(edgeCopy) })

	target := a.shapeBounds(cfg, expanded, mini)
	if edgeCopy != nil && *edgeCopy == "top" {
		area := a.workAreaOfBounds()
		target.X = area.X + (area.W-target.W)/2
	}
	a.state.UpdateConfig(func(c *config.Config) {
		x, y := target.X, target.Y
		c.X, c.Y = &x, &y
	})

	a.startAnimation(target, 220*time.Millisecond, true)
	a.state.PushState(nil)
}

func (a *App) reflowEdge() {
	cfg := a.state.ConfigSnapshot()
	if cfg.Edge == nil {
		return
	}
	expanded := a.state.Expanded()
	mini := a.state.IsMini()
	target := a.shapeBounds(cfg, expanded, mini)
	a.setBounds(target)
	if !mini {
		a.state.UpdateConfig(func(c *config.Config) {
			x, y := target.X, target.Y
			c.X, c.Y = &x, &y
		})
	}
}

func (a *App) startAnimation(target Rect, duration time.Duration, overshoot bool) {
	a.cancelAnimation()
	a.anim = animState{
		active:    true,
		start:     a.currentBounds(),
		target:    target,
		t0:        time.Now(),
		duration:  duration,
		overshoot: overshoot,
	}
	procSetTimer.Call(a.hwnd, timerIDAnimation, 16, 0)
}

func (a *App) cancelAnimation() {
	if a.anim.active {
		procKillTimer.Call(a.hwnd, timerIDAnimation)
		a.anim.active = false
	}
}

func (a *App) stepAnimation() {
	if !a.anim.active {
		procKillTimer.Call(a.hwnd, timerIDAnimation)
		return
	}
	p := float64(time.Since(a.anim.t0)) / float64(a.anim.duration)
	if p >= 1 {
		a.setBounds(a.anim.target)
		a.cancelAnimation()
		return
	}
	var e float64
	if a.anim.overshoot {
		e = easeOutBack(p)
	} else {
		q := 1 - p
		e = 1 - q*q*q
	}
	s, t := a.anim.start, a.anim.target
	a.setBounds(Rect{
		X: lerpInt(s.X, t.X, e),
		Y: lerpInt(s.Y, t.Y, e),
		W: lerpInt(s.W, t.W, e),
		H: lerpInt(s.H, t.H, e),
	})
}

// ShowFatalError 在无法启动主窗口时弹出错误提示（避免 GUI 程序静默退出无任何反馈）。
func ShowFatalError(text string) {
	messageBox(0, text, "CC Usage Float", mbOk|mbIconError)
}

// ---------------------------------------------------------------- 拖动

func (a *App) dragStart() {
	a.cancelAnimation()

	var cur winPoint
	if r, _, _ := procGetCursorPos.Call(uintptr(unsafe.Pointer(&cur))); r == 0 {
		return
	}
	b := a.currentBounds()
	sx, sy := float64(cur.X), float64(cur.Y)

	sess := &dragSession{
		stopCh:  make(chan struct{}),
		started: time.Now(),
		dx:      sx - float64(b.X),
		dy:      sy - float64(b.Y),
		sx:      sx,
		sy:      sy,
	}
	if a.drag != nil {
		close(a.drag.stopCh)
	}
	a.drag = sess

	hwnd := a.hwnd
	go func(s *dragSession) {
		for {
			select {
			case <-s.stopCh:
				return
			default:
			}
			var c winPoint
			procGetCursorPos.Call(uintptr(unsafe.Pointer(&c)))
			if math.Abs(float64(c.X)-s.sx) > 3 || math.Abs(float64(c.Y)-s.sy) > 3 {
				s.moved.Store(true)
			}

			// 左键已松开但 JS 未发 mouseup（例如拖出窗口外松手）时自动结束拖动
			keyState, _, _ := procGetAsyncKeyState.Call(vkLButton)
			if keyState&0x8000 == 0 {
				procPostMessageW.Call(hwnd, wmAppDragEnd, 0, 0)
				return
			}

			if s.moved.Load() {
				x := int32(math.Round(float64(c.X) - s.dx))
				y := int32(math.Round(float64(c.Y) - s.dy))
				procPostMessageW.Call(hwnd, wmAppDragPos, uintptr(uint32(x)), uintptr(uint32(y)))
			}
			time.Sleep(12 * time.Millisecond)
		}
	}(sess)
}

func (a *App) dragEnd() {
	h := a.drag
	if h == nil {
		return
	}
	a.drag = nil
	close(h.stopCh)

	moved := h.moved.Load()
	timedOut := time.Since(h.started) > 20*time.Second

	if !moved || timedOut {
		a.applyShape(!a.state.Expanded(), true)
		return
	}

	a.state.UpdateConfig(func(c *config.Config) { c.Edge = nil })

	if a.snapToEdge(true) == nil {
		// 没吸上边：退出胶囊态，按当前 expanded 状态维持展开或收起尺寸
		a.state.SetMiniFlag(false)
		expanded := a.state.Expanded()
		lw, lh := logicalSize(nil, expanded, false)
		scale := a.scaleFactor()
		b := a.currentBounds()
		area := workAreaAt(b.X+b.W/2, b.Y+b.H/2)
		target := freeDragTarget(b, area, scale, lw, lh)
		a.setBounds(target)
		a.state.UpdateConfig(func(c *config.Config) {
			x, y := target.X, target.Y
			c.X, c.Y = &x, &y
		})
	}
	a.state.PushState(nil)
}

// ---------------------------------------------------------------- 可见性

func (a *App) toggleVisibility() {
	if v, _, _ := procIsWindowVisible.Call(a.hwnd); v != 0 {
		if a.chromium != nil {
			_ = a.chromium.Hide()
		}
		procShowWindow.Call(a.hwnd, swHide)
	} else {
		a.showExisting()
	}
}

func (a *App) showExisting() {
	a.setAlwaysOnTopNative(a.state.AlwaysOnTop())
	procShowWindow.Call(a.hwnd, swRestore)
	procShowWindow.Call(a.hwnd, swShow)
	if a.chromium != nil {
		_ = a.chromium.Show()
	}
	procSetForegroundWindow.Call(a.hwnd)
	if a.childHwnd != 0 {
		procSetFocus.Call(a.childHwnd)
	}
	if a.chromium != nil {
		a.chromium.Focus()
	}
}

func cloneStrPtr(p *string) *string {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

var (
	debugLogMu sync.Mutex
	debugLogF  *os.File
)

// debugLogf 在 CCUF_DEBUG=1 时追加日志到临时目录文件，用于排查 WebView2 / 消息桥问题。
func debugLogf(format string, args ...any) {
	if os.Getenv("CCUF_DEBUG") != "1" {
		return
	}
	debugLogMu.Lock()
	defer debugLogMu.Unlock()
	if debugLogF == nil {
		p := filepath.Join(os.TempDir(), "cc-usage-float-debug.log")
		f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			return
		}
		debugLogF = f
	}
	fmt.Fprintf(debugLogF, "%s %s\n", time.Now().Format("15:04:05.000"), fmt.Sprintf(format, args...))
}
