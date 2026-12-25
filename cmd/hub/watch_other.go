//go:build !windows

package main

import (
	"os"
	"time"
)

// watchParent 看门狗：宿主被强杀/崩溃时 hub 自己退出，别留孤儿进程。
// Unix 上父进程退出会重父化到 init，ppid 会变（Go 的 os.Getppid 读的是父 PID）；
// 轮询比对足够。
func watchParent(shutdown func()) {
	ppid := os.Getppid()
	if ppid == 0 {
		return
	}
	t := time.NewTicker(3 * time.Second)
	defer t.Stop()
	for range t.C {
		if os.Getppid() != ppid || ppid == 0 {
			shutdown()
			return
		}
	}
}
