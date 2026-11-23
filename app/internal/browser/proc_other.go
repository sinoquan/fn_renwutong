//go:build !linux

package browser

import "os/exec"

// 非 Linux（开发机 Windows/macOS）只做最朴素的收尾：
// 生产目标是 fnOS（Linux），进程组收尾只在那条路径上验证。
func setProcAttr(cmd *exec.Cmd) {}

func killGroup(pid int, force bool) {}
