//go:build windows

package sidecar

import (
	"os"
	"os/exec"
)

// setPgid 在 Windows 上是空实现：没有进程组语义。
// sidecar 只部署在 NAS（Linux），Windows 只用来跑单测与开发，
// 所以这里不模拟"整组回收"，但保留同名函数让 driver.go 保持平台无关。
func setPgid(cmd *exec.Cmd) {}

// killGroup 在 Windows 上退化为杀单进程（开发机用；生产必须有进程组语义）。
func killGroup(pid int) {
	if pid <= 0 {
		return
	}
	if p, err := os.FindProcess(pid); err == nil {
		_ = p.Kill()
	}
}
