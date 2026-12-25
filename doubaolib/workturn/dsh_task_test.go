package workturn

import (
	"os"
	"path/filepath"
	"testing"
)

func TestIsTaskBookkeeping(t *testing.T) {
	okInput := map[string]any{"operations": []any{
		map[string]any{"path": ".sessions/123/trajectory.jsonl", "type": "write_file"},
	}}
	if !isTaskBookkeeping("append_workspace_trajectory_memory_abc", okInput) {
		t.Fatal("expected bookkeeping")
	}
	if isTaskBookkeeping("append_workspace_trajectory_memory_abc", map[string]any{"operations": []any{
		map[string]any{"path": "hello.txt", "type": "write_file"},
	}}) {
		t.Fatal("path outside .sessions must not be bookkeeping")
	}
	if isTaskBookkeeping("read_local_file", okInput) {
		t.Fatal("unknown command name must not be bookkeeping")
	}
}

func TestApplyTaskBookkeeping(t *testing.T) {
	root := t.TempDir()
	input := map[string]any{
		"request_id": "req-1",
		"operations": []any{
			map[string]any{"type": "ensure_dir", "path": ".sessions/s1/memory"},
			map[string]any{"type": "write_file", "path": ".sessions/s1/board.md", "content": "# board\n", "mode": "replace"},
			map[string]any{"type": "append_file", "path": ".sessions/s1/board.md", "content": "line2\n"},
			map[string]any{"type": "ensure_file", "path": ".sessions/s1/agents/a/system/trajectory.jsonl"},
		},
	}
	out := applyTaskBookkeeping(root, input)
	if !out.ok {
		t.Fatalf("outcome = %+v", out)
	}
	raw, err := os.ReadFile(filepath.Join(root, ".sessions", "s1", "board.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "# board\nline2\n" {
		t.Fatalf("board = %q", string(raw))
	}
	if _, err := os.Stat(filepath.Join(root, ".sessions", "s1", "agents", "a", "system", "trajectory.jsonl")); err != nil {
		t.Fatal("ensure_file target missing:", err)
	}

	// 绝对路径 / .. 逃逸必须拒绝，且工作区外文件不能被创建。
	outside := filepath.Join(t.TempDir(), "evil.txt")
	for _, p := range []string{outside, "../evil.txt", "/etc/passwd"} {
		out := applyTaskBookkeeping(root, map[string]any{"operations": []any{
			map[string]any{"type": "write_file", "path": p, "content": "x"},
		}})
		if out.ok {
			t.Fatalf("path %q should be rejected", p)
		}
	}
	if _, err := os.Stat(outside); err == nil {
		t.Fatal("outside file was created")
	}
}
