package adapters

import (
	"os"
	"path/filepath"
	"testing"
)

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
	tmp := t.TempDir()
	t.Setenv("LOCALAPPDATA", tmp)
	t.Setenv("ProgramFiles", "")
	t.Setenv("ProgramFiles(x86)", "")
	t.Setenv("HUB_WORKBUDDY_EXE", "")
	vbase := filepath.Join(tmp, "Programs", "WorkBuddy", "versions")
	for _, v := range []string{"5.9", "5.10", "5.13"} {
		dir := filepath.Join(vbase, v)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "WorkBuddy-app.exe"), []byte("x"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	got := wbFindExe()
	want := filepath.Join(vbase, "5.13", "WorkBuddy-app.exe")
	if got != want {
		t.Fatalf("wbFindExe=%q want %q", got, want)
	}
}

func TestWbFindExeEnvOverride(t *testing.T) {
	tmp := t.TempDir()
	custom := filepath.Join(tmp, "MyWorkBuddy.exe")
	if err := os.WriteFile(custom, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HUB_WORKBUDDY_EXE", custom)
	if got := wbFindExe(); got != custom {
		t.Fatalf("env override: got %q want %q", got, custom)
	}
}

func TestWbFindExeCodeBuddyName(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("LOCALAPPDATA", tmp)
	t.Setenv("ProgramFiles", "")
	t.Setenv("ProgramFiles(x86)", "")
	t.Setenv("HUB_WORKBUDDY_EXE", "")
	dir := filepath.Join(tmp, "Programs", "CodeBuddy", "versions", "5.16.0")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(dir, "CodeBuddy-app.exe")
	if err := os.WriteFile(want, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := wbFindExe(); got != want {
		t.Fatalf("CodeBuddy name: got %q want %q", got, want)
	}
}
