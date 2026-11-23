//go:build unix

package sidecar

import (
	"os/exec"
	"syscall"
)

// setPgid 让子进程自成一个进程组（setsid 语义由 Setpgid 近似实现）。
//
// 为什么必须：kill 主进程 pid 只会杀掉 node，它 spawn 的 Chromium 会在别的进程组里留存。
// S1 在 NAS 上实测过这一点（组信号之后仍剩 10 个 chromium 进程）。
func setPgid(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// killGroup 按进程组发 SIGKILL（负 pid = 整组）。
//
// 为什么是 SIGKILL：这条路径上没有时间做优雅退出，而且主程序被 kill -9 时
// 子进程自己的 process.on('exit') 根本不会执行，只能强杀整组兜底。
func killGroup(pid int) {
	if pid <= 0 {
		return
	}
	if err := syscall.Kill(-pid, syscall.SIGKILL); err == nil {
		return
	}
	// 退化：进程组没建起来时，至少把主进程杀掉
	_ = syscall.Kill(pid, syscall.SIGKILL)
}
