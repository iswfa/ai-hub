package adapters

import (
	"os"
	"path/filepath"
	"testing"
)

// isolateStandardRoots 把标准安装根目录指向临时目录，并关闭系统级发现，保证测试 hermetic。
func isolateStandardRoots(t *testing.T) string {
	t.Helper()
	tmp := t.TempDir()
	t.Setenv("LOCALAPPDATA", tmp)
	t.Setenv("ProgramFiles", "")
	t.Setenv("ProgramFiles(x86)", "")
	t.Setenv("HUB_WORKBUDDY_EXE", "")
	t.Setenv("HUB_WORKBUDDY_NO_SYSTEM_DISCOVERY", "1")
	return tmp
}

func writeExe(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestWbVersionLess(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"5.9", "5.10", true}, // 字典序会排错的关键案例
		{"5.10", "5.13", true},
		{"5.10", "5.9", false},
		{"5.11.3", "5.11.10", true},
		{"5.11.10", "5.11.3", false},
		{"5.11", "5.11", false},
		{"5.9", "5.9.1", true},
		{"6.0", "5.99", false},
	}
	for _, c := range cases {
		if got := wbVersionLess(c.a, c.b); got != c.want {
			t.Errorf("wbVersionLess(%q,%q)=%v want %v", c.a, c.b, got, c.want)
		}
	}
}

func TestWbFindExePicksNumericLatest(t *testing.T) {
	tmp := isolateStandardRoots(t)
	vbase := filepath.Join(tmp, "Programs", "WorkBuddy", "versions")
	for _, v := range []string{"5.9", "5.10", "5.13"} {
		writeExe(t, filepath.Join(vbase, v, "WorkBuddy-app.exe"))
	}
	got := wbFindExe()
	want := filepath.Join(vbase, "5.13", "WorkBuddy-app.exe")
	if got != want {
		t.Fatalf("wbFindExe=%q want %q", got, want)
	}
}

func TestWbFindExeEnvOverride(t *testing.T) {
	tmp := isolateStandardRoots(t)
	custom := filepath.Join(tmp, "MyWorkBuddy.exe")
	writeExe(t, custom)
	t.Setenv("HUB_WORKBUDDY_EXE", custom)
	if got := wbFindExe(); got != custom {
		t.Fatalf("env override: got %q want %q", got, custom)
	}
}

// HUB_WORKBUDDY_EXE 是精确路径语义：即使指向根目录启动器，也不能被改写成 versions 里的 app。
func TestWbFindExeEnvOverrideKeepsExactLauncherPath(t *testing.T) {
	tmp := isolateStandardRoots(t)
	root := filepath.Join(tmp, "custom", "WorkBuddy")
	launcher := filepath.Join(root, "WorkBuddy.exe")
	writeExe(t, launcher)
	writeExe(t, filepath.Join(root, "versions", "5.13", "WorkBuddy-app.exe"))
	t.Setenv("HUB_WORKBUDDY_EXE", launcher)
	if got := wbFindExe(); got != launcher {
		t.Fatalf("env override must stay exact: got %q want %q", got, launcher)
	}
}

func TestWbFindExeCodeBuddyName(t *testing.T) {
	tmp := isolateStandardRoots(t)
	dir := filepath.Join(tmp, "Programs", "CodeBuddy", "versions", "5.16.0")
	want := filepath.Join(dir, "CodeBuddy-app.exe")
	writeExe(t, want)
	if got := wbFindExe(); got != want {
		t.Fatalf("CodeBuddy name: got %q want %q", got, want)
	}
}

// 自定义安装根目录：从根目录启动器解析出数值最新的 versions app。
func TestWbFindExeWithCustomRootLauncherResolvesLatestVersion(t *testing.T) {
	isolateStandardRoots(t)
	root := filepath.Join(t.TempDir(), "wk", "WorkBuddy")
	launcher := filepath.Join(root, "WorkBuddy.exe")
	writeExe(t, launcher)
	for _, v := range []string{"5.9", "5.10", "5.13"} {
		writeExe(t, filepath.Join(root, "versions", v, "WorkBuddy-app.exe"))
	}
	got := wbFindExeWith([]string{launcher})
	want := filepath.Join(root, "versions", "5.13", "WorkBuddy-app.exe")
	if got != want {
		t.Fatalf("wbFindExeWith=%q want %q", got, want)
	}
}

// 自定义根目录只有启动器、没有 versions：退回根目录 exe。
func TestWbFindExeWithCustomRootOnlyLauncher(t *testing.T) {
	isolateStandardRoots(t)
	root := filepath.Join(t.TempDir(), "wk", "WorkBuddy")
	launcher := filepath.Join(root, "WorkBuddy.exe")
	writeExe(t, launcher)
	if got := wbFindExeWith([]string{launcher}); got != launcher {
		t.Fatalf("wbFindExeWith=%q want %q", got, launcher)
	}
}

// 自定义系统候选优先于标准根目录（即使标准根目录有更新版本）。
func TestWbFindExeWithCustomCandidateBeatsStandardRoots(t *testing.T) {
	tmp := isolateStandardRoots(t)
	writeExe(t, filepath.Join(tmp, "Programs", "WorkBuddy", "versions", "9.0", "WorkBuddy-app.exe"))

	root := filepath.Join(t.TempDir(), "wk", "WorkBuddy")
	launcher := filepath.Join(root, "WorkBuddy.exe")
	writeExe(t, launcher)
	writeExe(t, filepath.Join(root, "versions", "5.12.1", "WorkBuddy-app.exe"))

	want := filepath.Join(root, "versions", "5.12.1", "WorkBuddy-app.exe")
	if got := wbFindExeWith([]string{launcher}); got != want {
		t.Fatalf("custom candidate should win: got %q want %q", got, want)
	}
}

// 第一个系统候选无效时继续尝试后面的候选。
func TestWbFindExeWithSkipsInvalidCandidates(t *testing.T) {
	isolateStandardRoots(t)
	root := filepath.Join(t.TempDir(), "wk", "WorkBuddy")
	launcher := filepath.Join(root, "WorkBuddy.exe")
	writeExe(t, launcher)
	want := filepath.Join(root, "versions", "5.12.1", "WorkBuddy-app.exe")
	writeExe(t, want)

	cands := []string{
		filepath.Join(t.TempDir(), "missing", "WorkBuddy.exe"),
		"",
		filepath.Join(t.TempDir(), "not-an-exe.txt"),
		launcher,
	}
	if got := wbFindExeWith(cands); got != want {
		t.Fatalf("wbFindExeWith=%q want %q", got, want)
	}
}

func TestWbFindExeWithNoCandidatesReturnsEmpty(t *testing.T) {
	isolateStandardRoots(t)
	if got := wbFindExeWith([]string{"", filepath.Join(t.TempDir(), "nope", "WorkBuddy.exe")}); got != "" {
		t.Fatalf("expected empty, got %q", got)
	}
}

func TestWbCleanExeCandidate(t *testing.T) {
	t.Setenv("WB_TEST_ROOT", `C:\wk\WorkBuddy`)
	cases := []struct {
		raw  string
		want string
	}{
		{`"C:\wk\WorkBuddy\WorkBuddy.exe",0`, `C:\wk\WorkBuddy\WorkBuddy.exe`},
		{`C:\wk\WorkBuddy\WorkBuddy.exe,0`, `C:\wk\WorkBuddy\WorkBuddy.exe`},
		{`"C:\wk\WorkBuddy\WorkBuddy.exe"`, `C:\wk\WorkBuddy\WorkBuddy.exe`},
		{`  C:\wk\WorkBuddy\WorkBuddy.exe  `, `C:\wk\WorkBuddy\WorkBuddy.exe`},
		{`C:\wk\WorkBuddy`, `C:\wk\WorkBuddy`},
		{`%WB_TEST_ROOT%\WorkBuddy.exe`, `C:\wk\WorkBuddy\WorkBuddy.exe`},
		{``, ``},
		{`   `, ``},
	}
	for _, c := range cases {
		if got := wbCleanExeCandidate(c.raw); got != c.want {
			t.Errorf("wbCleanExeCandidate(%q)=%q want %q", c.raw, got, c.want)
		}
	}
}

func TestWbResolveExeCandidateDirectory(t *testing.T) {
	root := filepath.Join(t.TempDir(), "wk", "WorkBuddy")
	writeExe(t, filepath.Join(root, "versions", "5.12.1", "WorkBuddy-app.exe"))
	if got, want := wbResolveExeCandidate(root), filepath.Join(root, "versions", "5.12.1", "WorkBuddy-app.exe"); got != want {
		t.Fatalf("dir candidate: got %q want %q", got, want)
	}
	// 注册表 DisplayIcon 常见写法：目录 + ,0
	if got, want := wbResolveExeCandidate(root+",0"), filepath.Join(root, "versions", "5.12.1", "WorkBuddy-app.exe"); got != want {
		t.Fatalf("dir+icon suffix candidate: got %q want %q", got, want)
	}
}

func TestWbParseShellDiscoveryOutput(t *testing.T) {
	out := "\ufeffRUN|C:\\wk\\WorkBuddy\\versions\\5.12.1\\WorkBuddy-app.exe\r\n" +
		"garbage line\n" +
		"LNK|C:\\wk\\WorkBuddy\\WorkBuddy.exe\r\n" +
		"RUN|\n" +
		"LNK|D:\\tools\\CodeBuddy\\CodeBuddy.exe\n"
	got := wbParseShellDiscoveryOutput(out)
	want := []string{
		`C:\wk\WorkBuddy\versions\5.12.1\WorkBuddy-app.exe`,
		`C:\wk\WorkBuddy\WorkBuddy.exe`,
		`D:\tools\CodeBuddy\CodeBuddy.exe`,
	}
	if len(got) != len(want) {
		t.Fatalf("got %v want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("index %d: got %q want %q", i, got[i], want[i])
		}
	}
}

func TestWbParseShellDiscoveryOutputEmpty(t *testing.T) {
	if got := wbParseShellDiscoveryOutput(""); len(got) != 0 {
		t.Fatalf("expected empty, got %v", got)
	}
}
