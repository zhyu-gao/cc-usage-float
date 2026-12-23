//go:build windows

package desktop

import (
	"sync"
	"syscall"
	"unsafe"

	"github.com/zhyu-gao/cc-usage-float/internal/config"
)

func workAreaAt(x, y int) Rect {
	// 注意：MonitorFromPoint 的 POINT 参数是【按值传递】（POINT 共 8 字节，在 x64 ABI 中打包进同一个寄存器，
	// 低 32 位是 X、高 32 位是 Y），不能传 &pt 指针！
	packedPt := uintptr(uint64(uint32(int32(x))) | (uint64(uint32(int32(y))) << 32))
	hmon, _, _ := procMonitorFromPoint.Call(packedPt, monitorDefaultToNearest)
	if hmon != 0 {
		var info monitorInfo
		info.CbSize = uint32(unsafe.Sizeof(info))
		r, _, _ := procGetMonitorInfoW.Call(hmon, uintptr(unsafe.Pointer(&info)))
		if r != 0 {
			rc := info.RcWork
			return Rect{X: int(rc.Left), Y: int(rc.Top), W: int(rc.Right - rc.Left), H: int(rc.Bottom - rc.Top)}
		}
	}
	return Rect{X: 0, Y: 0, W: 1920, H: 1040}
}

func primaryWorkArea() Rect {
	hmon, _, _ := procMonitorFromPoint.Call(0, monitorDefaultToPrimary) // 坐标 (0,0)，MONITOR_DEFAULTTOPRIMARY
	if hmon != 0 {
		var info monitorInfo
		info.CbSize = uint32(unsafe.Sizeof(info))
		r, _, _ := procGetMonitorInfoW.Call(hmon, uintptr(unsafe.Pointer(&info)))
		if r != 0 {
			rc := info.RcWork
			return Rect{X: int(rc.Left), Y: int(rc.Top), W: int(rc.Right - rc.Left), H: int(rc.Bottom - rc.Top)}
		}
	}
	return workAreaAt(0, 0)
}

// EnumDisplayMonitors 同步回调只在调用线程内执行；用包级临时切片收集，避免 uintptr<->unsafe.Pointer 转换。
var (
	enumMu    sync.Mutex
	enumAreas []Rect
)

var monitorEnumProc = syscall.NewCallback(func(hmon uintptr, hdc uintptr, rect *winRect, lparam uintptr) uintptr {
	var info monitorInfo
	info.CbSize = uint32(unsafe.Sizeof(info))
	r, _, _ := procGetMonitorInfoW.Call(hmon, uintptr(unsafe.Pointer(&info)))
	if r != 0 {
		rc := info.RcWork
		enumAreas = append(enumAreas, Rect{X: int(rc.Left), Y: int(rc.Top), W: int(rc.Right - rc.Left), H: int(rc.Bottom - rc.Top)})
	}
	return 1
})

func allWorkAreas() []Rect {
	enumMu.Lock()
	defer enumMu.Unlock()
	enumAreas = enumAreas[:0]
	procEnumDisplayMonitors.Call(0, 0, monitorEnumProc, 0)
	out := make([]Rect, len(enumAreas))
	copy(out, enumAreas)
	return out
}

func (a *App) currentBounds() Rect {
	var r winRect
	procGetWindowRect.Call(a.hwnd, uintptr(unsafe.Pointer(&r)))
	return Rect{X: int(r.Left), Y: int(r.Top), W: int(r.Right - r.Left), H: int(r.Bottom - r.Top)}
}

func (a *App) scaleFactor() float64 {
	ensurePerMonitorDPI()
	if procGetDpiForWindow.Find() == nil {
		r, _, _ := procGetDpiForWindow.Call(a.hwnd)
		if r != 0 {
			return float64(r) / 96.0
		}
	}
	return 1.0
}

func (a *App) workAreaOfBounds() Rect {
	b := a.currentBounds()
	return workAreaAt(b.X+b.W/2, b.Y+b.H/2)
}

func clampToDisplay(r Rect) Rect {
	areas := allWorkAreas()
	for _, area := range areas {
		if r.X >= area.X-MinVisible &&
			r.X <= area.X+area.W-MinVisible &&
			r.Y >= area.Y-EdgeInset-2 &&
			r.Y <= area.Y+area.H-MinVisible {
			return r
		}
	}
	area := primaryWorkArea()
	r.X = area.X + area.W - r.W - 24
	r.Y = area.Y + 120
	return r
}

func (a *App) shapeBounds(cfg config.Config, expanded, mini bool) Rect {
	scale := a.scaleFactor()
	cur := a.currentBounds()
	area := workAreaAt(cur.X+cur.W/2, cur.Y+cur.H/2)
	return shapeBoundsCalc(cfg.Edge, cur, area, scale, expanded, mini)
}

func (a *App) setBounds(r Rect) {
	w := r.W
	if w < 1 {
		w = 1
	}
	h := r.H
	if h < 1 {
		h = 1
	}
	procSetWindowPos.Call(a.hwnd, 0, uintptr(r.X), uintptr(r.Y), uintptr(w), uintptr(h), swpNoZOrder|swpNoActivate)
}

func (a *App) setAlwaysOnTopNative(onTop bool) {
	zOrder := hWndNotopmost
	exStyle := a.getWindowLong(gwlExStyle)
	if onTop {
		zOrder = hWndTopmost
		exStyle |= wsExTopmost
	} else {
		exStyle &^= wsExTopmost
	}
	a.setWindowLong(gwlExStyle, exStyle)
	procSetWindowPos.Call(a.hwnd, zOrder, 0, 0, 0, 0, swpNoMove|swpNoSize|swpNoActivate|swpFrameChanged)
}

func (a *App) getWindowLong(index int32) uintptr {
	r, _, _ := procGetWindowLongPtrW.Call(a.hwnd, uintptr(int64(index)))
	return r
}

func (a *App) setWindowLong(index int32, val uintptr) uintptr {
	r, _, _ := procSetWindowLongPtrW.Call(a.hwnd, uintptr(int64(index)), val)
	return r
}
