//go:build windows

package main

import (
	"embed"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/zhyu-gao/cc-usage-float/internal/desktop"
	"github.com/zhyu-gao/cc-usage-float/internal/modelsdev"
	"github.com/zhyu-gao/cc-usage-float/internal/scanner"
	"golang.org/x/sys/windows"
)

//go:embed data/pricing.json
var embeddedPricing string

//go:embed ui
var uiAssets embed.FS

const appVersion = "0.4.0"

func hasArg(name string) bool {
	for _, a := range os.Args[1:] {
		if a == name {
			return true
		}
	}
	return false
}

// attachParentConsole 让 -H windowsgui 构建的 GUI 程序在终端执行 --probe 等命令时也能直接输出文本；
// 当标准输出已被重定向到管道/文件时保留原句柄，保证脚本捕获输出不受影响。
func attachParentConsole() {
	k32 := windows.NewLazySystemDLL("kernel32.dll")
	getStdHandle := k32.NewProc("GetStdHandle")
	getFileType := k32.NewProc("GetFileType")

	// STD_OUTPUT_HANDLE = -11；FILE_TYPE_UNKNOWN = 0
	stdoutHandle, _, _ := getStdHandle.Call(^uintptr(10))
	ft, _, _ := getFileType.Call(stdoutHandle)
	if stdoutHandle != 0 && ft != 0 {
		return // 已有有效控制台或管道句柄
	}
	attachConsole := k32.NewProc("AttachConsole")
	const attachParentProcess = ^uintptr(0) // (DWORD)-1
	r, _, _ := attachConsole.Call(attachParentProcess)
	if r == 0 {
		return
	}
	if f, err := os.OpenFile("CONOUT$", os.O_WRONLY, 0); err == nil {
		os.Stdout = f
		os.Stderr = f
	}
}

func compactNum(n int64) string {
	v := float64(n)
	if v >= 1e6 {
		return fmt.Sprintf("%.1fM", v/1e6)
	}
	if v >= 1e3 {
		return fmt.Sprintf("%.0fK", v/1e3)
	}
	return fmt.Sprintf("%d", n)
}

func findProbePricingFile() string {
	candidates := []string{filepath.Join("data", "pricing.json")}
	if exe, err := os.Executable(); err == nil {
		candidates = append(candidates, filepath.Join(filepath.Dir(exe), "data", "pricing.json"))
	}
	for _, p := range candidates {
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return p
		}
	}
	return ""
}

func probe() {
	var table *scanner.PricingTable
	if p := findProbePricingFile(); p != "" {
		table = scanner.LoadPricing(p)
	} else {
		table = scanner.ParsePricing(embeddedPricing)
	}
	extra := scanner.ExtraRoots{}
	sc := scanner.NewScanner()

	for _, rng := range []string{"today", "7d", "30d", "all"} {
		t0 := time.Now()
		snap := sc.BuildSnapshot(rng, extra, table)
		s := snap.Summary
		elapsed := time.Since(t0).Milliseconds()
		fmt.Printf("\n[%s] cost=$%.4f requests=%d tokens=%s in=%s out=%s cacheR=%s hitRate=%.1f%%  (%dms)\n",
			rng, s.Cost, s.Requests, compactNum(s.Tokens), compactNum(s.Input), compactNum(s.Output),
			compactNum(s.CacheRead), s.HitRate*100.0, elapsed)
		fmt.Printf("  files: codex=%d claude=%d events: codex=%d claude=%d\n",
			snap.Sources.CodexFiles, snap.Sources.ClaudeFiles, snap.Sources.CodexRequests, snap.Sources.ClaudeRequests)
		if len(snap.UnpricedModels) > 0 {
			fmt.Printf("  未定价模型: %s\n", strings.Join(snap.UnpricedModels, ", "))
		}
	}

	all := sc.BuildSnapshot("30d", extra, table)
	fmt.Println("\n--- 按模型 ---")
	for i, m := range all.Models {
		if i >= 8 {
			break
		}
		fmt.Printf("%-28s req=%4d cost=$%.4f tokens=%s\n", m.Model, m.Requests, m.Cost, compactNum(m.Tokens))
	}

	fmt.Println("\n--- 按天 ---")
	start := len(all.Buckets) - 8
	if start < 0 {
		start = 0
	}
	for _, b := range all.Buckets[start:] {
		fmt.Printf("%-6s req=%4d cost=$%.4f tokens=%s\n", b.Label, b.Requests, b.Cost, compactNum(b.Tokens))
	}

	fmt.Println("\n--- 最近 8 条明细（今日）---")
	today := sc.BuildSnapshot("today", extra, table)
	for i, d := range today.Detail {
		if i >= 8 {
			break
		}
		ttft := "-"
		if d.TTFTMs != nil {
			ttft = fmt.Sprintf("%.1fs", float64(*d.TTFTMs)/1000.0)
		}
		speed := "-"
		if d.Speed != nil {
			speed = fmt.Sprintf("%.1ft/s", *d.Speed)
		}
		fmt.Printf("%s %-24s in=%6d out=%5d cache=%6s cost=$%.4f ttft=%s speed=%s\n",
			d.Time, d.Model, d.Input, d.Output, compactNum(d.CacheRead), d.Cost, ttft, speed)
	}
}

func main() {
	// 命令行自启动开关：必须在单实例互斥前处理（应用运行时也能用）
	if code, ok := desktop.HandleAutostartCLI(); ok {
		attachParentConsole()
		os.Exit(code)
	}

	// 无界面同步定价：退出码 0 = 成功，1 = 失败
	if hasArg("--sync-pricing") {
		attachParentConsole()
		path := filepath.Join(os.Getenv("APPDATA"), "io.ccusage.float", "pricing.json")
		n, err := modelsdev.Sync(path)
		if err != nil {
			fmt.Fprintf(os.Stderr, "sync failed: %v\n", err)
			os.Exit(1)
		}
		fmt.Fprintf(os.Stderr, "synced %d models -> %s\n", n, path)
		os.Exit(0)
	}

	// 命令行自检探针：不创建窗口、不占用单实例互斥
	if hasArg("--probe") {
		attachParentConsole()
		probe()
		return
	}

	if hasArg("--version") {
		attachParentConsole()
		fmt.Println(appVersion)
		return
	}

	// 主线程锁定 OS 线程，Win32 消息泵与 COM 调用都在同一线程执行
	runtime.LockOSThread()
	uiFS, err := fs.Sub(uiAssets, "ui")
	if err != nil {
		desktop.ShowFatalError("初始化失败：" + err.Error())
		os.Exit(1)
	}
	if err := desktop.Run(embeddedPricing, uiFS); err != nil {
		desktop.ShowFatalError("启动 CC Usage Float 失败：\n" + err.Error())
		os.Exit(1)
	}
}
