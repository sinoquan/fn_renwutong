//go:build !windows

package updater

import "syscall"

// detachAttr 让更新脚本脱离父进程的进程组：
// 父进程随后会退出，脚本必须活下来完成换文件与重启。
func detachAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setsid: true}
}
