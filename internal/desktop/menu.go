//go:build windows

package desktop

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"unsafe"

	"github.com/zhyu-gao/cc-usage-float/internal/config"
	"github.com/zhyu-gao/cc-usage-float/internal/modelsdev"
)

type menuBuilder struct {
	hMenu  uintptr
	idMap  map[uint32]string
	nextID uint32
}

func newMenuBuilder(isPopup bool) *menuBuilder {
	h, _, _ := procCreatePopupMenu.Call()
	return &menuBuilder{hMenu: h, idMap: make(map[uint32]string), nextID: 1}
}

func (m *menuBuilder) allocID(action string) uint32 {
	id := m.nextID
	m.nextID++
	m.idMap[id] = action
	return id
}

func (m *menuBuilder) addItem(action, label string, checked bool) {
	flags := uintptr(mfString)
	if checked {
		flags |= mfChecked
	}
	id := m.allocID(action)
	p := utf16(label)
	procAppendMenuW.Call(m.hMenu, flags, uintptr(id), uintptr(unsafe.Pointer(p)))
}

func (m *menuBuilder) addSeparator() {
	procAppendMenuW.Call(m.hMenu, mfSeparator, 0, 0)
}

func (m *menuBuilder) addSubmenu(label string, sub *menuBuilder) {
	p := utf16(label)
	procAppendMenuW.Call(m.hMenu, mfString|mfPopup, sub.hMenu, uintptr(unsafe.Pointer(p)))
}

func strEqPtr(p *string, val string) bool {
	return p != nil && *p == val
}

func (a *App) showContextMenu() {
	cfg := a.state.ConfigSnapshot()
	expanded := a.state.Expanded()
	autostartOn := isAutostartEnabled()

	root := newMenuBuilder(true)
	defer procDestroyMenu.Call(root.hMenu)

	toggleLabel := "展开"
	if expanded {
		toggleLabel = "收起"
	}
	root.addItem("win_toggle", toggleLabel, false)
	root.addItem("win_ontop", "窗口置顶", cfg.AlwaysOnTop)
	root.addItem("autostart", "开机自启动", autostartOn)
	root.addSeparator()

	dockMenu := newMenuBuilder(true)
	dockMenu.addItem("snap", "磁吸屏幕边缘", cfg.SnapEnabled)
	dockMenu.addItem("autohide", "贴边后缩成胶囊", cfg.AutoHide)
	dockMenu.addSeparator()
	dockMenu.addItem("dock_top", "贴到顶部（刘海位）", strEqPtr(cfg.Edge, "top"))
	dockMenu.addItem("dock_left", "贴到左边缘", strEqPtr(cfg.Edge, "left"))
	dockMenu.addItem("dock_right", "贴到右边缘", strEqPtr(cfg.Edge, "right"))
	dockMenu.addItem("dock_none", "取消贴边", cfg.Edge == nil)
	root.addSubmenu("贴边", dockMenu)

	intervalMenu := newMenuBuilder(true)
	for _, sec := range []uint32{10, 30, 60, 300} {
		label := fmt.Sprintf("%d 秒", sec)
		if sec >= 60 {
			label = fmt.Sprintf("%d 分钟", sec/60)
		}
		intervalMenu.addItem(fmt.Sprintf("refresh_%d", sec), label, uint32(cfg.RefreshSeconds) == sec)
	}
	root.addSubmenu("刷新间隔", intervalMenu)

	opacityMenu := newMenuBuilder(true)
	for _, pct := range []int{100, 90, 80, 70} {
		diff := int(cfg.Opacity*100) - pct
		if diff < 0 {
			diff = -diff
		}
		opacityMenu.addItem(fmt.Sprintf("opacity_%d", pct), fmt.Sprintf("%d%%", pct), diff < 1)
	}
	root.addSubmenu("透明度", opacityMenu)

	root.addSeparator()
	root.addItem("refresh_now", "立即刷新", false)
	root.addItem("open_pricing", "打开定价文件…", false)
	root.addItem("sync_pricing", "重新同步定价…", false)
	root.addItem("open_config", "打开配置目录", false)
	root.addSeparator()
	root.addItem("quit", "退出", false)

	var pt winPoint
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	procSetForegroundWindow.Call(a.hwnd)

	cmd, _, _ := procTrackPopupMenu.Call(
		root.hMenu,
		tpmRightButton|tpmReturnCmd,
		uintptr(int32(pt.X)),
		uintptr(int32(pt.Y)),
		0,
		a.hwnd,
		0,
	)
	procPostMessageW.Call(a.hwnd, wmNull, 0, 0)

	if action, ok := root.idMap[uint32(cmd)]; ok && cmd != 0 {
		a.handleMenuAction(action)
	}
}

func openInExplorer(path string) {
	cmd := exec.Command("explorer.exe", path)
	if err := cmd.Start(); err == nil {
		_ = cmd.Process.Release()
	}
}

func (a *App) handleMenuAction(id string) {
	switch id {
	case "win_toggle":
		a.applyShape(!a.state.Expanded(), true)
	case "win_ontop":
		v := !a.state.AlwaysOnTop()
		a.setAlwaysOnTopNative(v)
		a.state.SetAlwaysOnTopState(v)
	case "autostart":
		enabled := isAutostartEnabled()
		var err error
		if enabled {
			err = autostartDisable()
		} else {
			err = autostartEnable()
		}
		if err != nil || isAutostartEnabled() == enabled {
			msg := "设置开机自启动失败"
			if enabled {
				msg = "取消开机自启动失败"
			}
			messageBox(a.hwnd, msg, "开机自启动", mbOk|mbIconWarning)
		}
	case "snap":
		a.state.UpdateConfig(func(c *config.Config) { c.SnapEnabled = !c.SnapEnabled })
	case "autohide":
		a.state.UpdateConfig(func(c *config.Config) { c.AutoHide = !c.AutoHide })
		a.applyShape(a.state.Expanded(), true)
	case "dock_top":
		e := "top"
		a.dock(&e)
	case "dock_left":
		e := "left"
		a.dock(&e)
	case "dock_right":
		e := "right"
		a.dock(&e)
	case "dock_none":
		a.dock(nil)
	case "refresh_now":
		go a.state.RefreshAll()
	case "open_pricing":
		openInExplorer(a.state.PricingFile())
	case "open_config":
		openInExplorer(filepath.Dir(a.state.ConfigFile()))
	case "sync_pricing":
		file := a.state.PricingFile()
		go func() {
			count, err := modelsdev.Sync(file)
			if err == nil {
				a.state.ReloadPricing()
				a.state.RefreshAll()
				a.dispatch(func() {
					messageBox(a.hwnd, fmt.Sprintf("定价表已更新，共 %d 个模型", count), "定价同步", mbOk|mbIconInfo)
				})
			} else {
				a.dispatch(func() {
					messageBox(a.hwnd, "定价同步失败："+err.Error(), "定价同步", mbOk|mbIconError)
				})
			}
		}()
	case "quit":
		a.requestQuit()
	default:
		if strings.HasPrefix(id, "refresh_") {
			if sec, err := strconv.ParseFloat(strings.TrimPrefix(id, "refresh_"), 64); err == nil {
				a.state.SetRefreshSeconds(sec)
			}
		} else if strings.HasPrefix(id, "opacity_") {
			if pct, err := strconv.ParseFloat(strings.TrimPrefix(id, "opacity_"), 64); err == nil {
				a.state.SetOpacity(pct / 100.0)
			}
		}
	}
}
