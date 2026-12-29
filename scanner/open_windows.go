//go:build windows

package main

import (
	"fmt"
	"syscall"
	"unsafe"
)

var (
	shell32DLL        = syscall.NewLazyDLL("shell32.dll")
	procShellExecuteW = shell32DLL.NewProc("ShellExecuteW")
)

const swShowNormal = 1

// openURI 直接调用 ShellExecuteW 打开 winc:// URI（走系统注册的协议处理器），
// 不经过 cmd.exe 解析命令行，路径中的 &、; 等字符不会被当作 shell 元字符执行。
func openURI(uri string) error {
	verb, err := syscall.UTF16PtrFromString("open")
	if err != nil {
		return err
	}
	target, err := syscall.UTF16PtrFromString(uri)
	if err != nil {
		return err
	}
	ret, _, callErr := procShellExecuteW.Call(
		0,
		uintptr(unsafe.Pointer(verb)),
		uintptr(unsafe.Pointer(target)),
		0,
		0,
		uintptr(swShowNormal),
	)
	// ShellExecuteW 返回值大于 32 表示成功。
	if ret <= 32 {
		if callErr != nil && callErr != syscall.Errno(0) {
			return fmt.Errorf("ShellExecuteW 返回错误码 %d: %v", int(ret), callErr)
		}
		return fmt.Errorf("ShellExecuteW 返回错误码 %d", int(ret))
	}
	return nil
}
