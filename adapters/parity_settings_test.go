package adapters

import (
	"testing"
)

func TestDoubaoAutoCheckinSetting(t *testing.T) {
	d := NewDoubaoNative(t.TempDir()+"/bridge-state.json", "")
	if got := d.Settings()["autoCheckin"]; got != false {
		t.Fatalf("default autoCheckin = %v", got)
	}
	if err := d.UpdateSettings(map[string]any{"autoCheckin": true}); err != nil {
		t.Fatal(err)
	}
	if got := d.Settings()["autoCheckin"]; got != true {
		t.Fatalf("autoCheckin = %v", got)
	}
	if err := d.UpdateSettings(map[string]any{"autoCheckin": "yes"}); err == nil {
		t.Fatal("non-bool autoCheckin should fail")
	}
}

func TestDumateAutoLevelsAndEnabled(t *testing.T) {
	d := NewDumate(t.TempDir())
	if err := d.UpdateSettings(map[string]any{
		"autoLevels":      map[string]any{"text": "L1", "mm": "L2"},
		"enabledModelIds": []any{"qwen4-max"},
	}); err != nil {
		t.Fatal(err)
	}
	s := d.Settings()
	levels := s["autoLevels"].(map[string]string)
	if levels["text"] != "L1" || levels["mm"] != "L2" {
		t.Fatalf("levels = %#v", levels)
	}
	if d.autoLevelFor("text") != "L1" || d.autoLevelFor("mm") != "L2" {
		t.Fatal("autoLevelFor mismatch")
	}
	if d.autoLevelFor("unknown") != "L0" {
		t.Fatal("default auto level should be L0")
	}
	set := d.enabledModelIDSet()
	if set == nil || !set["qwen4-max"] || !set["dumate/qwen4-max"] {
		t.Fatalf("enabled set = %#v", set)
	}
	if err := d.UpdateSettings(map[string]any{"autoLevels": map[string]any{"text": "L9"}}); err == nil {
		t.Fatal("invalid auto level should fail")
	}
	if err := d.UpdateSettings(map[string]any{"autoLevels": map[string]any{"xxx": "L0"}}); err == nil {
		t.Fatal("invalid auto track should fail")
	}
}

func TestWorkBuddyFullSettings(t *testing.T) {
	w := NewWorkBuddy(t.TempDir())
	if err := w.UpdateSettings(map[string]any{
		"enabledModelIds":        []any{"hy4flash", "deepseek-v4.1-flash"},
		"imageModelIds":          []any{"seedream"},
		"offModelIds":            []any{"hy4flash"},
		"defaultThinkingEfforts": map[string]any{"hy4flash": "high"},
	}); err != nil {
		t.Fatal(err)
	}
	s := w.Settings()
	if len(s["enabledModelIds"].([]string)) != 2 || len(s["imageModelIds"].([]string)) != 1 {
		t.Fatalf("settings = %#v", s)
	}
	if s["defaultThinkingEfforts"].(map[string]string)["hy4flash"] != "high" {
		t.Fatalf("efforts = %#v", s["defaultThinkingEfforts"])
	}
	if w.defaultThinkingEffortFor("hy4flash") != "high" {
		t.Fatal("defaultThinkingEffortFor mismatch")
	}
	if !w.offModelAllowed("hy4flash") {
		t.Fatal("hy4flash off should be allowed")
	}
	// 拒绝名单：deepseek-v4.1-flash 即使勾选也拒绝 off。
	if err := w.UpdateSettings(map[string]any{"offModelIds": []any{"deepseek-v4.1-flash"}}); err != nil {
		t.Fatal(err)
	}
	if w.offModelAllowed("deepseek-v4.1-flash") {
		t.Fatal("deepseek-v4.1-flash off should be refused")
	}
	if err := w.UpdateSettings(map[string]any{"defaultThinkingEfforts": map[string]any{"x": "ultra"}}); err == nil {
		t.Fatal("invalid effort should fail")
	}
}
