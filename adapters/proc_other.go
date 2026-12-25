//go:build !windows

package adapters

import "syscall"

func hiddenProcAttr() *syscall.SysProcAttr { return &syscall.SysProcAttr{} }
