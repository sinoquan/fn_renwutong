//go:build windows

package updater

import "syscall"

// Windows 下自更新不启用（正式运行环境是 fnOS/Linux），
// 但本机开发要能编译与跑测试，所以保留一个空实现。
func detachAttr() *syscall.SysProcAttr { return nil }
