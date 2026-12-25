package adapters

import (
	"testing"
)

func TestEffectiveContextBudget(t *testing.T) {
	// 缺省=原生；保存值只缩不放。
	cases := []struct {
		native, saved, want int
	}{
		{1000000, 0, 1000000},
		{1000000, 200000, 200000},
		{1000000, 500000, 500000},
		{1000000, 1048576, 1000000}, // 超过原生按原生
		{300000, 500000, 300000},
		{0, 200000, 200000}, // 原生未知时用保存值
		{0, 0, 0},
	}
	for _, c := range cases {
		if got := effectiveContextBudget(c.native, c.saved); got != c.want {
			t.Fatalf("effectiveContextBudget(%d,%d)=%d want %d", c.native, c.saved, got, c.want)
		}
	}
}

func TestParseContextBudgets(t *testing.T) {
	got, err := parseContextBudgets(map[string]any{"hy4flash": float64(200000), "deepseek-v4": float64(500000), "zero": float64(0)})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got["hy4flash"] != 200000 || got["deepseek-v4"] != 500000 {
		t.Fatalf("budgets = %#v", got)
	}
	if _, ok := got["zero"]; ok {
		t.Fatal("zero budget should delete the key")
	}
	if _, err := parseContextBudgets(map[string]any{"x": "bad"}); err == nil {
		t.Fatal("non-numeric budget should fail")
	}
}

func TestWorkBuddySettingsRoundTrip(t *testing.T) {
	dir := t.TempDir()
	w := NewWorkBuddy(dir)
	if s := w.Settings(); len(s["contextBudgets"].(map[string]int)) != 0 {
		t.Fatalf("initial budgets = %#v", s)
	}
	if err := w.UpdateSettings(map[string]any{
		"contextBudgets": map[string]any{"hy4flash": float64(200000)},
	}); err != nil {
		t.Fatal(err)
	}
	if b := w.contextBudgetFor("hy4flash"); b != 200000 {
		t.Fatalf("budget = %d", b)
	}
	if err := w.UpdateSettings(map[string]any{"unknown": true}); err == nil {
		t.Fatal("unknown setting should be rejected")
	}
	// 持久化后重新构造实例仍能读到。
	w2 := NewWorkBuddy(dir)
	if b := w2.contextBudgetFor("hy4flash"); b != 200000 {
		t.Fatalf("persisted budget = %d", b)
	}
}
