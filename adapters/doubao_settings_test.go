package adapters

import (
	"path/filepath"
	"testing"
)

func TestDoubaoSettingsRoundTrip(t *testing.T) {
	state := filepath.Join(t.TempDir(), "bridge-state.json")
	d := NewDoubaoNative(state, "")
	def := d.Settings()
	if def["toolEmulation"] != true {
		t.Fatalf("default toolEmulation = %v, want true", def["toolEmulation"])
	}
	if ids, _ := def["enabledModelIds"].([]string); len(ids) != 0 {
		t.Fatalf("default enabledModelIds = %v", def["enabledModelIds"])
	}
	err := d.UpdateSettings(map[string]any{
		"toolEmulation":   false,
		"enabledModelIds": []any{"seed-2-2-preview", "doubao/image-gen"},
		"projectId":       "proj-1",
		"projectName":     "P",
	})
	if err != nil {
		t.Fatal(err)
	}
	got := d.Settings()
	if got["toolEmulation"] != false || got["projectId"] != "proj-1" || got["projectName"] != "P" {
		t.Fatalf("settings = %#v", got)
	}
	// 重启后仍能读到（文件在 state 同目录）。
	d2 := NewDoubaoNative(state, "")
	got2 := d2.Settings()
	if got2["toolEmulation"] != false || got2["projectId"] != "proj-1" {
		t.Fatalf("persisted settings = %#v", got2)
	}
	if err := d.UpdateSettings(map[string]any{"unknown": true}); err == nil {
		t.Fatal("unknown setting should be rejected")
	}
}

func TestDoubaoEnabledModelFilter(t *testing.T) {
	state := filepath.Join(t.TempDir(), "bridge-state.json")
	d := NewDoubaoNative(state, "")
	models := []Model{
		{ID: "doubao/a", Raw: "a"},
		{ID: "doubao/b", Raw: "b"},
	}
	if got := d.filterEnabledModels(models); len(got) != 2 {
		t.Fatalf("no filter: %+v", got)
	}
	if err := d.UpdateSettings(map[string]any{"enabledModelIds": []any{"a"}}); err != nil {
		t.Fatal(err)
	}
	got := d.filterEnabledModels(models)
	if len(got) != 1 || got[0].Raw != "a" {
		t.Fatalf("filtered = %+v", got)
	}
}
