//go:build windows

package adapters

// Windows 系统级 WorkBuddy/CodeBuddy 安装路径发现：
//   1. 运行中的进程可执行路径；
//   2. 开始菜单 / 桌面快捷方式（.lnk）目标；
//   3. 卸载注册表 DisplayIcon / InstallLocation；
//   4. App Paths 注册表。
// 全部只读、带超时、失败静默降级；不启动客户端、不写文件。

import (
	"context"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

const wbShellDiscoveryScript = `$ErrorActionPreference='SilentlyContinue'
Get-Process -Name WorkBuddy,CodeBuddy,WorkBuddy-app,CodeBuddy-app -ErrorAction SilentlyContinue | ForEach-Object { if($_.Path){ Write-Output ('RUN|' + $_.Path) } }
$sh=New-Object -ComObject WScript.Shell
$dirs=@([Environment]::GetFolderPath('StartMenu'),[Environment]::GetFolderPath('CommonStartMenu'),[Environment]::GetFolderPath('Desktop'),[Environment]::GetFolderPath('CommonDesktop'))
foreach($d in $dirs){ if($d -and (Test-Path -LiteralPath $d)){ Get-ChildItem -LiteralPath $d -Recurse -File -ErrorAction SilentlyContinue | Where-Object { $_.Extension -eq '.lnk' -and $_.Name -match 'WorkBuddy|CodeBuddy' } | Sort-Object LastWriteTime -Descending | ForEach-Object { try { $t=$sh.CreateShortcut($_.FullName).TargetPath; if($t){ Write-Output ('LNK|' + $t) } } catch {} } } }`

// wbPowerShellShellCandidates 通过一次只读 PowerShell 调用取运行进程 + 快捷方式目标。
// 超时/权限/COM 不可用时返回 nil，不影响其它来源。
func wbPowerShellShellCandidates() []string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command", wbShellDiscoveryScript)
	cmd.SysProcAttr = hiddenProcAttr()
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	return wbParseShellDiscoveryOutput(string(out))
}

func wbRegOpen(hive syscall.Handle, path string) (syscall.Handle, bool) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return 0, false
	}
	var h syscall.Handle
	if err := syscall.RegOpenKeyEx(hive, p, 0, syscall.KEY_READ, &h); err != nil {
		return 0, false
	}
	return h, true
}

// wbRegQueryString 读一个 REG_SZ / REG_EXPAND_SZ 值；name 为空=默认值。失败返回空。
func wbRegQueryString(h syscall.Handle, name string) string {
	var namePtr *uint16
	if name != "" {
		p, err := syscall.UTF16PtrFromString(name)
		if err != nil {
			return ""
		}
		namePtr = p
	}
	var typ uint32
	var size uint32
	err := syscall.RegQueryValueEx(h, namePtr, nil, &typ, nil, &size)
	if err != nil && err != syscall.ERROR_MORE_DATA {
		return ""
	}
	if size == 0 {
		return ""
	}
	buf := make([]byte, size)
	if err := syscall.RegQueryValueEx(h, namePtr, nil, &typ, &buf[0], &size); err != nil {
		return ""
	}
	if typ != syscall.REG_SZ && typ != syscall.REG_EXPAND_SZ {
		return ""
	}
	u := make([]uint16, 0, size/2)
	for i := 0; i+1 < len(buf); i += 2 {
		u = append(u, uint16(buf[i])|uint16(buf[i+1])<<8)
	}
	for i, v := range u {
		if v == 0 {
			u = u[:i]
			break
		}
	}
	return strings.TrimSpace(syscall.UTF16ToString(u))
}

func wbRegSubkeys(h syscall.Handle) []string {
	var out []string
	for i := uint32(0); ; i++ {
		buf := make([]uint16, 512)
		size := uint32(len(buf))
		if err := syscall.RegEnumKeyEx(h, i, &buf[0], &size, nil, nil, nil, nil); err != nil {
			break
		}
		out = append(out, syscall.UTF16ToString(buf[:size]))
	}
	return out
}

// wbRegistryCandidates 读卸载注册表（DisplayIcon/InstallLocation）与 App Paths。
func wbRegistryCandidates() []string {
	var out []string
	roots := []struct {
		hive syscall.Handle
		path string
	}{
		{syscall.HKEY_CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Uninstall`},
		{syscall.HKEY_LOCAL_MACHINE, `Software\Microsoft\Windows\CurrentVersion\Uninstall`},
		{syscall.HKEY_LOCAL_MACHINE, `Software\WOW6432Node\Microsoft\Windows\CurrentVersion\Uninstall`},
	}
	for _, r := range roots {
		h, ok := wbRegOpen(r.hive, r.path)
		if !ok {
			continue
		}
		for _, sub := range wbRegSubkeys(h) {
			sh, ok := wbRegOpen(h, sub)
			if !ok {
				continue
			}
			name := wbRegQueryString(sh, "DisplayName")
			icon := wbRegQueryString(sh, "DisplayIcon")
			loc := wbRegQueryString(sh, "InstallLocation")
			_ = syscall.RegCloseKey(sh)
			text := strings.ToLower(name + " " + icon + " " + loc + " " + sub)
			if !strings.Contains(text, "workbuddy") && !strings.Contains(text, "codebuddy") {
				continue
			}
			if icon != "" {
				out = append(out, icon)
			}
			if loc != "" {
				out = append(out, loc)
			}
		}
		_ = syscall.RegCloseKey(h)
	}
	// App Paths：HKCU / HKLM（含 32 位视图）
	for _, hive := range []syscall.Handle{syscall.HKEY_CURRENT_USER, syscall.HKEY_LOCAL_MACHINE} {
		for _, name := range wbExeNames {
			prefixes := []string{`Software\Microsoft\Windows\CurrentVersion\App Paths\`}
			if hive == syscall.HKEY_LOCAL_MACHINE {
				prefixes = append(prefixes, `Software\WOW6432Node\Microsoft\Windows\CurrentVersion\App Paths\`)
			}
			for _, prefix := range prefixes {
				h, ok := wbRegOpen(hive, prefix+name)
				if !ok {
					continue
				}
				if v := wbRegQueryString(h, ""); v != "" {
					out = append(out, v)
				}
				_ = syscall.RegCloseKey(h)
			}
		}
	}
	return out
}

// wbSystemCandidatePaths 系统级来源按优先级合并：运行进程 → 快捷方式 → 卸载注册表 → App Paths。
func wbSystemCandidatePaths() []string {
	var out []string
	out = append(out, wbPowerShellShellCandidates()...)
	out = append(out, wbRegistryCandidates()...)
	return out
}
