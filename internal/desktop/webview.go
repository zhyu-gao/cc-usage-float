//go:build windows

package desktop

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"unsafe"

	"github.com/wailsapp/go-webview2/pkg/edge"
	"golang.org/x/sys/windows"
)

// 允许通过本地回环 HTTP 提供的内嵌前端文件白名单（特权调用一律走 WebView2 消息桥，不走 HTTP）。
var allowedUIFiles = map[string]string{
	"index.html": "text/html; charset=utf-8",
	"style.css":  "text/css; charset=utf-8",
	"app.js":     "application/javascript; charset=utf-8",
	"bridge.js":  "application/javascript; charset=utf-8",
}

func startAssetServer(assets fs.FS) (string, func(), error) {
	// 优先使用固定回环端口（38473）：保持 localStorage origin（scheme://host:port）跨重启稳定，
	// 使前端的币种偏好（localStorage 键 ccuf-currency）能像 Tauri 版一样持久保存。端口被占用时退回随机端口。
	ln, err := net.Listen("tcp", "127.0.0.1:38473")
	if err != nil {
		ln, err = net.Listen("tcp", "127.0.0.1:0")
	}
	if err != nil {
		return "", nil, err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		name := r.URL.Path
		if name == "/" || name == "" {
			name = "index.html"
		} else {
			name = name[1:]
		}
		if name == "favicon.ico" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		ctype, ok := allowedUIFiles[name]
		if !ok {
			http.NotFound(w, r)
			return
		}
		data, err := fs.ReadFile(assets, name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", ctype)
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; script-src 'self'")
		_, _ = w.Write(data)
	})
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()

	addr := ln.Addr().(*net.TCPAddr)
	baseURL := "http://127.0.0.1:" + strconv.Itoa(addr.Port)
	return baseURL, func() { _ = srv.Close() }, nil
}

func (a *App) browserArgs() []string {
	args := make([]string, 0, 4)
	// 默认关闭 GPU 合成以省下一个约 80 MB 的 GPU 进程（与 Rust 版一致；CCUF_GPU=1 开启硬件加速）。
	if os.Getenv("CCUF_GPU") != "1" {
		args = append(args, "--disable-gpu", "--disable-gpu-compositing")
	}
	if a.wvNoSandbox || os.Getenv("CCUF_NO_SANDBOX") == "1" {
		args = append(args, "--no-sandbox", "--disable-setuid-sandbox")
	}
	return args
}

func (a *App) initWebView(baseURL string) error {
	a.baseURL = baseURL
	return a.startChromium(a.childHwnd)
}

func (a *App) startChromium(childHwnd uintptr) error {
	// 独立的 WebView2 User Data 目录：避免与正在运行的旧版 Tauri 窗口争用同一个 EBWebView 单实例锁。
	dataRoot := os.Getenv("APPDATA")
	if dataRoot == "" {
		dataRoot = "."
	}
	dataPath := filepath.Join(dataRoot, "io.ccusage.float", "GoEBWebView")

	ch := edge.NewChromium()
	ch.DataPath = dataPath
	ch.Debug = os.Getenv("CCUF_DEVTOOLS") == "1"
	ch.AdditionalBrowserArgs = a.browserArgs()

	ch.SetErrorCallback(func(err error) {
		debugLogf("webview2 error callback: %v", err)
	})
	ch.MessageCallback = func(msg string, sender *edge.ICoreWebView2, args *edge.ICoreWebView2WebMessageReceivedEventArgs) {
		a.handleRPCMessage(msg)
	}
	ch.ProcessFailedCallback = func(sender *edge.ICoreWebView2, args *edge.ICoreWebView2ProcessFailedEventArgs) {
		info := readProcessFailed(args)
		debugLogf("ProcessFailed: kind=%d reason=%d exitCode=0x%x desc=%q failModule=%q",
			info.kind, info.reason, uint32(info.exitCode), info.desc, info.failMod)
		if a.chromium != ch {
			return // 旧实例的迟到回调，忽略
		}
		// 受限机器上 Chromium 沙箱子进程可能因 ERROR_ACCESS_DENIED(5) 退出：
		// 自动降级一次为 --no-sandbox 重建渲染环境，普通机器不会触发该分支。
		isRenderFail := info.kind == 1 || info.kind == 3
		accessDeniedOrLaunchFail := info.exitCode == 5 || info.reason == 4
		if isRenderFail && accessDeniedOrLaunchFail && !a.wvNoSandbox && os.Getenv("CCUF_NO_SANDBOX") != "1" {
			a.wvNoSandbox = true
			a.dispatch(func() { a.recoverWebViewNoSandbox() })
		} else if a.chromium != ch {
			return
		}
	}
	ch.NavigationCompletedCallback = func(sender *edge.ICoreWebView2, args *edge.ICoreWebView2NavigationCompletedEventArgs) {
		src := ""
		if ctrl := ch.GetController(); ctrl != nil {
			if wv, err := ctrl.GetCoreWebView2(); err == nil && wv != nil {
				if u, err := wv.GetSource(); err == nil {
					src = u
				}
			}
		}
		debugLogf("NavigationCompleted success=%v url=%s", navIsSuccess(args), src)
		if a.chromium != ch || !navIsSuccess(args) || src == "" || src == "about:blank" {
			return
		}
		a.pageReady = true
		if len(a.pendingPush) > 0 {
			payload := string(a.pendingPush)
			a.pendingPush = nil
			ch.Eval("window.__ccufState && window.__ccufState(" + payload + ");")
		}
	}

	if !ch.Embed(childHwnd) {
		return fmt.Errorf("WebView2 初始化失败：请确认已安装 Edge WebView2 Runtime")
	}
	a.chromium = ch

	if settings, err := ch.GetSettings(); err == nil {
		_ = settings.PutIsScriptEnabled(true)
		_ = settings.PutIsWebMessageEnabled(true)
		_ = settings.PutAreDefaultContextMenusEnabled(false)
		_ = settings.PutAreDevToolsEnabled(os.Getenv("CCUF_DEVTOOLS") == "1")
		_ = settings.PutIsStatusBarEnabled(false)
		_ = settings.PutAreBrowserAcceleratorKeysEnabled(false)
		_ = settings.PutIsPinchZoomEnabled(false)
		_ = settings.PutIsSwipeNavigationEnabled(false)
	}

	// 透明背景（A=0），配合父窗口 DwmEnableBlurBehindWindow 实现无边框透明悬浮窗。
	ch.SetBackgroundColour(0, 0, 0, 0)
	ch.Resize()
	ch.Navigate(a.baseURL + "/index.html")
	_ = ch.Show()
	return nil
}

// recoverWebViewNoSandbox 通过拉起带 --no-sandbox 的新进程并退出当前进程完成降级。
// 相比原地销毁重建 WebView2 控制器，进程级接力不存在旧 COM 实例残留与用户数据目录锁冲突。
func (a *App) recoverWebViewNoSandbox() {
	debugLogf("relaunching process with --no-sandbox")
	exe, err := os.Executable()
	if err != nil {
		ShowFatalError("无法确定程序路径以完成兼容模式重启：" + err.Error())
		return
	}
	// 先隐藏当前窗口，避免重启交接期间屏幕闪烁或残影
	if a.chromium != nil {
		_ = a.chromium.Hide()
	}
	procShowWindow.Call(a.hwnd, swHide)

	cmd := exec.Command(exe)
	cmd.Env = append(os.Environ(), "CCUF_NO_SANDBOX=1", "CCUF_RELAUNCH=1")
	cmd.Dir = filepath.Dir(exe)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x00000200} // CREATE_NEW_PROCESS_GROUP
	if err := cmd.Start(); err != nil {
		ShowFatalError("以兼容模式重启失败：" + err.Error())
		return
	}
	_ = cmd.Process.Release()
	a.requestQuit()
}

func comSlot(obj unsafe.Pointer, index uintptr) uintptr {
	vtbl := *(*unsafe.Pointer)(unsafe.Pointer(obj))
	return *(*uintptr)(unsafe.Add(vtbl, index*unsafe.Sizeof(uintptr(0))))
}

func navIsSuccess(args *edge.ICoreWebView2NavigationCompletedEventArgs) bool {
	if args == nil {
		return false
	}
	ap := unsafe.Pointer(args)
	slot := comSlot(ap, 3)
	var b int32
	_, _, _ = syscall.SyscallN(slot, uintptr(ap), uintptr(unsafe.Pointer(&b)))
	return b != 0
}

type processFailInfo struct {
	kind     int32
	reason   int32
	exitCode int32
	desc     string
	failMod  string
}

func readProcessFailed(args *edge.ICoreWebView2ProcessFailedEventArgs) processFailInfo {
	if args == nil {
		return processFailInfo{}
	}
	ap := unsafe.Pointer(args)
	qi := comSlot(ap, 0)
	type guid struct {
		Data1 uint32
		Data2 uint16
		Data3 uint16
		Data4 [8]byte
	}
	// IID_ICoreWebView2ProcessFailedEventArgs3 = AB667428-094D-5FD1-B480-8B4C0FDBDF2F
	iid := guid{Data1: 0xab667428, Data2: 0x094d, Data3: 0x5fd1, Data4: [8]byte{0xb4, 0x80, 0x8b, 0x4c, 0x0f, 0xdb, 0xdf, 0x2f}}
	var p3 unsafe.Pointer
	hr, _, _ := syscall.SyscallN(qi, uintptr(ap), uintptr(unsafe.Pointer(&iid)), uintptr(unsafe.Pointer(&p3)))
	if int32(hr) < 0 || p3 == nil {
		var kind int32
		_, _, _ = syscall.SyscallN(comSlot(ap, 3), uintptr(ap), uintptr(unsafe.Pointer(&kind)))
		return processFailInfo{kind: kind}
	}
	defer func() {
		_, _, _ = syscall.SyscallN(comSlot(p3, 2), uintptr(p3))
	}()

	callInt := func(slot uintptr) int32 {
		var out int32
		_, _, _ = syscall.SyscallN(comSlot(p3, slot), uintptr(p3), uintptr(unsafe.Pointer(&out)))
		return out
	}
	readStr := func(slot uintptr) string {
		var sp *uint16
		r, _, _ := syscall.SyscallN(comSlot(p3, slot), uintptr(p3), uintptr(unsafe.Pointer(&sp)))
		if int32(r) < 0 || sp == nil {
			return ""
		}
		defer windows.CoTaskMemFree(unsafe.Pointer(sp))
		return windows.UTF16PtrToString(sp)
	}
	return processFailInfo{
		kind:     callInt(3),
		reason:   callInt(4),
		exitCode: callInt(5),
		desc:     readStr(6),
		failMod:  readStr(7),
	}
}

// ---------------------------------------------------------------- 跨线程投递

func (a *App) dispatch(f func()) {
	a.dispatchMu.Lock()
	a.dispatchQ = append(a.dispatchQ, f)
	a.dispatchMu.Unlock()
	procPostThreadMessageW.Call(uintptr(a.mainThreadID), wmAppDispatch, 0, 0)
}

func (a *App) flushDispatch() {
	a.dispatchMu.Lock()
	q := a.dispatchQ
	a.dispatchQ = nil
	a.dispatchMu.Unlock()
	for _, f := range q {
		f()
	}
}

func (a *App) pushStateToJS(payload []byte) {
	cp := append([]byte(nil), payload...)
	a.dispatch(func() {
		if a.chromium == nil {
			return
		}
		if !a.pageReady {
			a.pendingPush = cp
			return
		}
		a.chromium.Eval("window.__ccufState && window.__ccufState(" + string(cp) + ");")
	})
}

// ---------------------------------------------------------------- JS -> Go RPC

type rpcRequest struct {
	ID     int               `json:"id"`
	Method string            `json:"method"`
	Params []json.RawMessage `json:"params"`
}

func paramString(params []json.RawMessage, i int) string {
	if i >= len(params) {
		return ""
	}
	var s string
	_ = json.Unmarshal(params[i], &s)
	return s
}

func paramBool(params []json.RawMessage, i int) bool {
	if i >= len(params) {
		return false
	}
	var b bool
	_ = json.Unmarshal(params[i], &b)
	return b
}

func paramFloat(params []json.RawMessage, i int) float64 {
	if i >= len(params) {
		return 0
	}
	var f float64
	_ = json.Unmarshal(params[i], &f)
	return f
}

func (a *App) resolveRPC(id int, result any, err error) {
	var script string
	if err != nil {
		msg, _ := json.Marshal(err.Error())
		script = "window.__ccufReject && window.__ccufReject(" + strconv.Itoa(id) + "," + string(msg) + ");"
	} else {
		res, merr := json.Marshal(result)
		if merr != nil {
			msg, _ := json.Marshal(merr.Error())
			script = "window.__ccufReject && window.__ccufReject(" + strconv.Itoa(id) + "," + string(msg) + ");"
		} else {
			script = "window.__ccufResolve && window.__ccufResolve(" + strconv.Itoa(id) + "," + string(res) + ");"
		}
	}
	if a.chromium != nil {
		a.chromium.Eval(script)
	}
}

func (a *App) runRPCAsync(id int, fn func() (any, error)) {
	go func() {
		res, err := fn()
		a.dispatch(func() { a.resolveRPC(id, res, err) })
	}()
}

func (a *App) handleRPCMessage(msg string) {
	var req rpcRequest
	if err := json.Unmarshal([]byte(msg), &req); err != nil {
		return
	}
	if req.Method == "" {
		return
	}
	debugLogf("RPC %s id=%d", req.Method, req.ID)

	switch req.Method {
	// ---- 主线程窗口交互 ----
	case "window_toggle":
		a.applyShape(!a.state.Expanded(), true)
		a.dispatch(func() { a.resolveRPC(req.ID, nil, nil) })
	case "window_set_expanded":
		a.applyShape(paramBool(req.Params, 0), true)
		a.dispatch(func() { a.resolveRPC(req.ID, nil, nil) })
	case "drag_start":
		a.dragStart()
		a.dispatch(func() { a.resolveRPC(req.ID, nil, nil) })
	case "drag_end":
		a.dragEnd()
		a.dispatch(func() { a.resolveRPC(req.ID, nil, nil) })
	case "menu_show":
		// 投递到窗口消息队列，避免在 WebView2 COM 回调内直接打开模态菜单
		procPostMessageW.Call(a.hwnd, wmAppShowMenu, 0, 0)
		a.dispatch(func() { a.resolveRPC(req.ID, nil, nil) })

	// ---- 扫描 / 配置类在后台执行，避免阻塞 UI 线程 ----
	case "state_get":
		a.runRPCAsync(req.ID, func() (any, error) {
			preset := a.state.Range()
			snap := a.state.GetSnapshot(preset, false)
			return json.RawMessage(a.state.UIStateJSON(&snap)), nil
		})
	case "usage_get":
		a.runRPCAsync(req.ID, func() (any, error) {
			preset := paramString(req.Params, 0)
			snap := a.state.GetSnapshot(preset, true)
			return snap, nil
		})
	case "usage_refresh":
		a.runRPCAsync(req.ID, func() (any, error) {
			a.state.RefreshAll()
			return true, nil
		})
	case "range_set":
		a.runRPCAsync(req.ID, func() (any, error) {
			a.state.SetRange(paramString(req.Params, 0))
			return nil, nil
		})
	case "theme_set":
		a.runRPCAsync(req.ID, func() (any, error) {
			a.state.SetTheme(paramString(req.Params, 0))
			return nil, nil
		})
	case "opacity_set":
		a.runRPCAsync(req.ID, func() (any, error) {
			a.state.SetOpacity(paramFloat(req.Params, 0))
			return nil, nil
		})
	case "ontop_set":
		v := paramBool(req.Params, 0)
		a.dispatch(func() { a.setAlwaysOnTopNative(v) })
		a.runRPCAsync(req.ID, func() (any, error) {
			a.state.SetAlwaysOnTopState(v)
			return nil, nil
		})
	case "refresh_interval_set":
		a.runRPCAsync(req.ID, func() (any, error) {
			a.state.SetRefreshSeconds(paramFloat(req.Params, 0))
			return nil, nil
		})
	default:
		a.dispatch(func() { a.resolveRPC(req.ID, nil, nil) })
	}
}
