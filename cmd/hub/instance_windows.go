//go:build windows

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"
)

// instanceLock 用 Windows 命名互斥量保证同一个 --data 目录只有一个 hub.exe。
type instanceLock struct {
	handle uintptr
}

var (
	kernel32Instance = syscall.NewLazyDLL("kernel32.dll")
	createMutexW     = kernel32Instance.NewProc("CreateMutexW")
)

const errorAlreadyExists = 183

func acquireInstanceLock(dataDir string) (*instanceLock, error) {
	abs, err := filepath.Abs(dataDir)
	if err != nil {
		abs = dataDir
	}
	sum := sha256.Sum256([]byte(strings.ToLower(abs)))
	name := "Local\\WalingoAIHub-" + hex.EncodeToString(sum[:8])
	p, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	h, _, callErr := createMutexW.Call(0, 0, uintptr(unsafe.Pointer(p)))
	if h == 0 {
		return nil, fmt.Errorf("创建单实例锁失败: %v", callErr)
	}
	if errno, ok := callErr.(syscall.Errno); ok && errno == errorAlreadyExists {
		_ = syscall.CloseHandle(syscall.Handle(h))
		return nil, fmt.Errorf("已有 hub 实例在使用数据目录 %s", abs)
	}
	return &instanceLock{handle: h}, nil
}

func (l *instanceLock) Release() {
	if l != nil && l.handle != 0 {
		_ = syscall.CloseHandle(syscall.Handle(l.handle))
		l.handle = 0
	}
}
