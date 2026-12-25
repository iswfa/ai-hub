//go:build !windows

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// instanceLock 在非 Windows 上用独占创建锁文件（崩溃可能留下旧锁，需要手动删除）。
type instanceLock struct {
	path string
}

func acquireInstanceLock(dataDir string) (*instanceLock, error) {
	abs, err := filepath.Abs(dataDir)
	if err != nil {
		abs = dataDir
	}
	sum := sha256.Sum256([]byte(strings.ToLower(abs)))
	path := filepath.Join(dataDir, ".hub-instance-"+hex.EncodeToString(sum[:8])+".lock")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		if os.IsExist(err) {
			return nil, fmt.Errorf("已有 hub 实例在使用数据目录 %s（若确认无实例，可删除 %s）", abs, path)
		}
		return nil, err
	}
	_, _ = f.WriteString(strconv.Itoa(os.Getpid()) + "\n")
	_ = f.Close()
	return &instanceLock{path: path}, nil
}

func (l *instanceLock) Release() {
	if l != nil && l.path != "" {
		_ = os.Remove(l.path)
		l.path = ""
	}
}
