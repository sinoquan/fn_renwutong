//go:build linux

package browser

import (
	"os/exec"
	"syscall"
)

// setProcAttr 让浏览器进程自成进程组，并且父进程（我们）死掉时被内核杀掉。
//
// Setpgid：Chromium 会派生 5 个左右的子进程，只 kill 主进程会留一堆僵尸，
// 所以退出时用 kill(-pgid) 整组收。
// Pdeathsig：与 chromedp 在自己 launch 时做的事一致（allocate_linux.go），
// 区别是我们自己管进程，得自己设。
func setProcAttr(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	cmd.SysProcAttr.Pdeathsig = syscall.SIGKILL
}

// killGroup 先礼后兵地收掉整个进程组。
func killGroup(pid int, force bool) {
	sig := syscall.SIGTERM
	if force {
		sig = syscall.SIGKILL
	}
	// 负数 pid = 整个进程组
	_ = syscall.Kill(-pid, sig)
}
