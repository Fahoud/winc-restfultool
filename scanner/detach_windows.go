//go:build windows

package main

import (
	"os/exec"
	"syscall"
)

// detachBackground 以无窗口、脱离父进程作业对象的方式启动后台校验进程。
// 父进程（Winc 插件命令）退出时不会因为作业对象清理而终止后台任务。
func detachBackground(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP | 0x00000008, // DETACHED_PROCESS
	}
}
