package adapters

// WorkBuddy 客户端可执行文件发现（与平台无关的公共部分）。
//
// 发现顺序（wbFindExe）：
//   1. HUB_WORKBUDDY_EXE 显式覆盖（原样使用，不解析启动器）；
//   2. 系统级发现（进程/快捷方式/卸载注册表/App Paths，见 workbuddy_discover_windows.go）；
//   3. 标准安装根目录（LOCALAPPDATA / ProgramFiles / ProgramFiles(x86) 下的 WorkBuddy/CodeBuddy）。
//
// 根目录的 WorkBuddy.exe 可能只是启动器，必须优先解析同级 versions/<数值最新>/WorkBuddy-app.exe；
// 只有该根目录没有可用 versions 时才退回根目录 exe。

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// wbExeNames WorkBuddy（旧名 CodeBuddy）Electron 主程序可能的文件名。
var wbExeNames = []string{"WorkBuddy-app.exe", "CodeBuddy-app.exe", "WorkBuddy.exe", "CodeBuddy.exe"}

// wbInstallRoots 候选安装根目录：多查实际安装位置，不局限于单一标准路径。
func wbInstallRoots() []string {
	var roots []string
	for _, base := range []string{os.Getenv("LOCALAPPDATA"), os.Getenv("ProgramFiles"), os.Getenv("ProgramFiles(x86)")} {
		if base == "" {
			continue
		}
		for _, prod := range []string{"WorkBuddy", "CodeBuddy"} {
			roots = append(roots, filepath.Join(base, "Programs", prod))
			roots = append(roots, filepath.Join(base, prod))
		}
	}
	return roots
}

// wbVersionLess 按数值比较版本号（5.9 < 5.10；字典序会把 5.10 排到 5.9 前）。
func wbVersionLess(a, b string) bool {
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(as) || i < len(bs); i++ {
		var av, bv int
		if i < len(as) {
			av, _ = strconv.Atoi(as[i])
		}
		if i < len(bs) {
			bv, _ = strconv.Atoi(bs[i])
		}
		if av != bv {
			return av < bv
		}
	}
	return false
}

func wbIsAllowedExeBase(name string) bool {
	switch strings.ToLower(name) {
	case "workbuddy.exe", "workbuddy-app.exe", "codebuddy.exe", "codebuddy-app.exe":
		return true
	}
	return false
}

// wbIsExeFile 校验候选：文件名合法且是真实存在的普通文件。
func wbIsExeFile(p string) bool {
	if p == "" || !wbIsAllowedExeBase(filepath.Base(p)) {
		return false
	}
	st, err := os.Stat(p)
	return err == nil && st.Mode().IsRegular()
}

// wbLatestVersionedExeInfo 在 <root>/versions 下按数值版本取最新的 Electron 主程序。
// 返回 (版本号, 路径)；找不到返回空。
func wbLatestVersionedExeInfo(root string) (ver, path string) {
	entries, err := os.ReadDir(filepath.Join(root, "versions"))
	if err != nil {
		return "", ""
	}
	found := false
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		for _, name := range wbExeNames {
			p := filepath.Join(root, "versions", e.Name(), name)
			if wbIsExeFile(p) {
				if !found || wbVersionLess(ver, e.Name()) {
					ver, path, found = e.Name(), p, true
				}
				break
			}
		}
	}
	if !found {
		return "", ""
	}
	return ver, path
}

func wbLatestVersionedExe(root string) string {
	_, p := wbLatestVersionedExeInfo(root)
	return p
}

// wbExpandEnv 展开候选值里的环境变量：兼容 Windows 注册表 REG_EXPAND_SZ 的 %VAR%，
// 以及 $VAR / ${VAR} 写法。未定义的变量原样保留。
func wbExpandEnv(s string) string {
	s = os.ExpandEnv(s)
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] == '%' {
			if j := strings.IndexByte(s[i+1:], '%'); j > 0 {
				if v, ok := os.LookupEnv(s[i+1 : i+1+j]); ok {
					b.WriteString(v)
					i += j + 2
					continue
				}
			}
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

// wbTrimIconIndex 去掉目录/路径末尾的 ",<数字>" 图标索引后缀（如 DisplayIcon 的 ",0"）。
func wbTrimIconIndex(s string) string {
	i := strings.LastIndex(s, ",")
	if i < 0 {
		return s
	}
	suffix := strings.TrimSpace(s[i+1:])
	if suffix == "" {
		return s
	}
	for _, r := range suffix {
		if r < '0' || r > '9' {
			return s
		}
	}
	return strings.TrimSpace(s[:i])
}

// wbCleanExeCandidate 清洗注册表 DisplayIcon / 快捷方式等原始值：
// 去引号、去 ",0" 图标后缀、展开环境变量。目录保持为目录（由 wbResolveExeCandidate 再拼 exe）。
func wbCleanExeCandidate(raw string) string {
	s := wbExpandEnv(strings.TrimSpace(raw))
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "\"") {
		if end := strings.Index(s[1:], "\""); end >= 0 {
			s = s[1 : 1+end]
		} else {
			s = strings.Trim(s, "\"")
		}
	} else {
		s = strings.Trim(s, "\"")
	}
	// 去掉 .exe 后面的 ",0" 或其它图标/参数后缀。
	lower := strings.ToLower(s)
	if i := strings.LastIndex(lower, ".exe"); i >= 0 {
		s = s[:i+4]
	} else {
		s = wbTrimIconIndex(s)
	}
	return strings.TrimSpace(strings.Trim(s, "\""))
}

// wbResolveExeCandidate 把一个候选（exe 文件或安装目录）解析成真正可用的 Electron 主程序。
// 若拿到的是根目录 WorkBuddy.exe/CodeBuddy.exe 启动器，优先解析同级 versions 最新版；
// 没有 versions 才退回启动器本身。
func wbResolveExeCandidate(raw string) string {
	p := wbCleanExeCandidate(raw)
	if p == "" {
		return ""
	}
	if st, err := os.Stat(p); err == nil && st.IsDir() {
		if exe := wbLatestVersionedExe(p); exe != "" {
			return exe
		}
		for _, name := range wbExeNames {
			q := filepath.Join(p, name)
			if wbIsExeFile(q) {
				return q
			}
		}
		return ""
	}
	if !wbIsExeFile(p) {
		return ""
	}
	base := strings.ToLower(filepath.Base(p))
	if base == "workbuddy-app.exe" || base == "codebuddy-app.exe" {
		return p
	}
	if exe := wbLatestVersionedExe(filepath.Dir(p)); exe != "" {
		return exe
	}
	return p
}

// wbFindInStandardRoots 标准安装根目录扫描：先跨根取数值最新 versions，再退回根目录 exe。
func wbFindInStandardRoots() string {
	type cand struct{ ver, path string }
	var best cand
	found := false
	direct := ""
	for _, root := range wbInstallRoots() {
		if ver, exe := wbLatestVersionedExeInfo(root); exe != "" {
			if !found || wbVersionLess(best.ver, ver) {
				best = cand{ver, exe}
				found = true
			}
		}
		if direct == "" {
			for _, name := range wbExeNames {
				p := filepath.Join(root, name)
				if wbIsExeFile(p) {
					direct = p
					break
				}
			}
		}
	}
	if found {
		return best.path
	}
	return direct
}

// wbParseShellDiscoveryOutput 解析 PowerShell 输出：RUN| 在前、LNK| 在后。
func wbParseShellDiscoveryOutput(out string) []string {
	var running, shortcuts []string
	for _, line := range strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(strings.TrimPrefix(line, "\ufeff"))
		switch {
		case strings.HasPrefix(line, "RUN|"):
			if p := strings.TrimSpace(line[4:]); p != "" {
				running = append(running, p)
			}
		case strings.HasPrefix(line, "LNK|"):
			if p := strings.TrimSpace(line[4:]); p != "" {
				shortcuts = append(shortcuts, p)
			}
		}
	}
	return append(running, shortcuts...)
}

// wbFindExeWith 按“系统候选 → 标准根目录”顺序发现；系统候选按给定顺序逐个解析。
func wbFindExeWith(systemCandidates []string) string {
	for _, raw := range systemCandidates {
		if exe := wbResolveExeCandidate(raw); exe != "" {
			return exe
		}
	}
	return wbFindInStandardRoots()
}

// wbFindExe 找 WorkBuddy 的 Electron 主程序。
// HUB_WORKBUDDY_EXE 显式覆盖优先且原样使用；自动发现见 wbFindExeWith。
// HUB_WORKBUDDY_NO_SYSTEM_DISCOVERY=1 可关闭系统级发现（测试隔离/排障用）。
func wbFindExe() string {
	if v := strings.TrimSpace(os.Getenv("HUB_WORKBUDDY_EXE")); v != "" {
		if st, err := os.Stat(v); err == nil && !st.IsDir() {
			return v
		}
	}
	if os.Getenv("HUB_WORKBUDDY_NO_SYSTEM_DISCOVERY") == "1" {
		return wbFindExeWith(nil)
	}
	return wbFindExeWith(wbSystemCandidatePaths())
}
