//go:build windows

package adapters

import "syscall"

// hiddenProcAttr 让子进程不弹黑窗（Windows 专用）。
func hiddenProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{HideWindow: true}
}
