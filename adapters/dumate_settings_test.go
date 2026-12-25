package adapters

import (
	"testing"
)

func TestDumateEffectiveContextWindow(t *testing.T) {
	// 照 DSH dumate-pro：≤200K 用原生；>200K 时 saved==原生→原生，否则 200K。
	cases := []struct {
		native, saved, want int
	}{
		{0, 0, 0},
		{128000, 0, 128000},
		{128000, 200000, 128000},
		{1000000, 0, 200000},
		{1000000, 200000, 200000},
		{1000000, 1000000, 1000000}, // saved==原生 → 跟随原生
		{983000, 983000, 983000},
	}
	for _, c := range cases {
		if got := dumateEffectiveContextWindow(c.native, c.saved); got != c.want {
			t.Fatalf("dumateEffectiveContextWindow(%d,%d)=%d want %d", c.native, c.saved, got, c.want)
		}
	}
}

func TestParseDumateContextBudgets(t *testing.T) {
	got, err := parseDumateContextBudgets(map[string]any{"qwen4-max": float64(983000), "glm-5": float64(1000000)})
	if err != nil || len(got) != 2 || got["qwen4-max"] != 983000 {
		t.Fatalf("budgets=%#v err=%v", got, err)
	}
	// 严格校验：非正整数整批拒绝。
	if _, err := parseDumateContextBudgets(map[string]any{"x": float64(1.5)}); err == nil {
		t.Fatal("non-integer budget should fail")
	}
	if _, err := parseDumateContextBudgets(map[string]any{"": float64(100)}); err == nil {
		t.Fatal("empty id should fail")
	}
}

func TestDumateSettingsRoundTrip(t *testing.T) {
	dir := t.TempDir()
	d := NewDumate(dir)
	if len(d.Settings()["contextBudgets"].(map[string]int)) != 0 {
		t.Fatal("initial budgets should be empty")
	}
	if err := d.UpdateSettings(map[string]any{"contextBudgets": map[string]any{"qwen4-max": float64(983000)}}); err != nil {
		t.Fatal(err)
	}
	if b := d.contextBudgetFor("qwen4-max"); b != 983000 {
		t.Fatalf("budget=%d", b)
	}
	if err := d.UpdateSettings(map[string]any{"unknown": true}); err == nil {
		t.Fatal("unknown setting should fail")
	}
	// 持久化
	d2 := NewDumate(dir)
	if b := d2.contextBudgetFor("qwen4-max"); b != 983000 {
		t.Fatalf("persisted budget=%d", b)
	}
}
