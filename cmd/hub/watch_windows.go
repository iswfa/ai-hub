//go:build windows

package main

import (
	"fmt"
	"os"
)

// watchParent 看门狗：宿主被强杀/崩溃时 hub 自己退出，别留孤儿进程。
//
// Windows 上父进程退出后 os.Getppid() 仍返回原 PID（不重父化），轮询 ppid
// 是无效的。这里改为打开父进程句柄并 Wait：父进程一退出，Wait 立即返回。
func watchParent(shutdown func()) {
	ppid := os.Getppid()
	if ppid == 0 {
		return
	}
	p, err := os.FindProcess(ppid)
	if err != nil {
		// 打不开父进程（权限/已退出）：无力监控，保持运行更安全。
		fmt.Fprintf(os.Stderr, "watchParent: open parent %d failed: %v\n", ppid, err)
		return
	}
	_, _ = p.Wait()
	shutdown()
}
