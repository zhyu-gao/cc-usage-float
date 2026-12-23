//go:build windows

package desktop

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"

	"golang.org/x/sys/windows/registry"
)

const (
	autostartAppName    = "CC Usage Float"
	runKeyPath          = `SOFTWARE\Microsoft\Windows\CurrentVersion\Run`
	startupApprovedPath = `SOFTWARE\Microsoft\Windows\CurrentVersion\Explorer\StartupApproved\Run`
)

var enabledStartupBytes = []byte{0x02, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00}

func isNotFoundErr(err error) bool {
	return errors.Is(err, registry.ErrNotExist) ||
		errors.Is(err, syscall.ERROR_FILE_NOT_FOUND) ||
		errors.Is(err, syscall.ERROR_PATH_NOT_FOUND)
}

func isAccessDeniedErr(err error) bool {
	return errors.Is(err, syscall.ERROR_ACCESS_DENIED)
}

func isRegisteredInRoot(root registry.Key) bool {
	k, err := registry.OpenKey(root, runKeyPath, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	_, _, err = k.GetStringValue(autostartAppName)
	return err == nil
}

func isTaskManagerEnabledInRoot(root registry.Key) bool {
	k, err := registry.OpenKey(root, startupApprovedPath, registry.QUERY_VALUE)
	if err != nil {
		return true // 与 auto-launch 一致：不存在键时视为未禁用
	}
	defer k.Close()
	raw, _, err := k.GetBinaryValue(autostartAppName)
	if err != nil {
		return true
	}
	if len(raw) < 8 {
		return true
	}
	for _, v := range raw[len(raw)-8:] {
		if v != 0 {
			return false
		}
	}
	return true
}

func isAutostartEnabled() bool {
	registered := isRegisteredInRoot(registry.LOCAL_MACHINE) || isRegisteredInRoot(registry.CURRENT_USER)
	if !registered {
		return false
	}
	return isTaskManagerEnabledInRoot(registry.LOCAL_MACHINE) && isTaskManagerEnabledInRoot(registry.CURRENT_USER)
}

func enableInRoot(root registry.Key, exe string) error {
	k, _, err := registry.CreateKey(root, runKeyPath, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	// 写带引号的 exe 路径；is_registered 只检查值是否存在，与原实现完全兼容
	if err := k.SetStringValue(autostartAppName, fmt.Sprintf("\"%s\"", exe)); err != nil {
		return err
	}

	// 同步清除任务管理器禁用标记（StartupApproved 键不存在时忽略）
	if sk, err := registry.OpenKey(root, startupApprovedPath, registry.SET_VALUE); err == nil {
		serr := sk.SetBinaryValue(autostartAppName, enabledStartupBytes)
		sk.Close()
		if serr != nil {
			return serr
		}
	} else if !isNotFoundErr(err) {
		return err
	}
	return nil
}

func deleteValueInRoot(root registry.Key) error {
	k, err := registry.OpenKey(root, runKeyPath, registry.SET_VALUE)
	if err != nil {
		if isNotFoundErr(err) {
			return nil
		}
		return err
	}
	defer k.Close()
	err = k.DeleteValue(autostartAppName)
	if err != nil && !isNotFoundErr(err) {
		return err
	}
	return nil
}

func autostartEnable() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	err = enableInRoot(registry.LOCAL_MACHINE, exe)
	if err != nil {
		if isAccessDeniedErr(err) {
			err = enableInRoot(registry.CURRENT_USER, exe)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func autostartDisable() error {
	errHKLM := deleteValueInRoot(registry.LOCAL_MACHINE)
	if errHKLM != nil && !isAccessDeniedErr(errHKLM) {
		return errHKLM
	}
	return deleteValueInRoot(registry.CURRENT_USER)
}

// HandleAutostartCLI 处理 --autostart=on|off|status；返回 (退出码, 是否命中该参数)。
// 退出码：0 = 已生效/已开启，1 = 未生效/未开启，2 = 参数或环境错误。
func HandleAutostartCLI() (int, bool) {
	mode := ""
	found := false
	for _, a := range os.Args {
		if strings.HasPrefix(a, "--autostart=") {
			mode = strings.TrimPrefix(a, "--autostart=")
			found = true
			break
		}
	}
	if !found {
		return 0, false
	}
	switch mode {
	case "on":
		if err := autostartEnable(); err == nil && isAutostartEnabled() {
			return 0, true
		}
		return 1, true
	case "off":
		if err := autostartDisable(); err == nil && !isAutostartEnabled() {
			return 0, true
		}
		return 1, true
	case "status":
		if isAutostartEnabled() {
			return 0, true
		}
		return 1, true
	default:
		return 2, true
	}
}
