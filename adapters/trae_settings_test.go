package adapters

import (
	"testing"
)

func TestTraeSettings(t *testing.T) {
	tr := NewTrae(t.TempDir())
	s := tr.Settings()
	if _, ok := s["enabledModelIds"].([]string); !ok {
		t.Fatalf("enabledModelIds should be []string, got %T", s["enabledModelIds"])
	}
	if _, ok := s["imageModelIds"].([]string); !ok {
		t.Fatalf("imageModelIds should be []string, got %T", s["imageModelIds"])
	}
	if err := tr.UpdateSettings(map[string]any{"enabledModelIds": []any{"glm-5.4", "trae/qwen4-max"}}); err != nil {
		t.Fatal(err)
	}
	if err := tr.UpdateSettings(map[string]any{"contextBudgets": map[string]any{"glm-5.4": float64(500000)}}); err != nil {
		t.Fatal(err)
	}
	if got := tr.contextBudgetFor("glm-5.4"); got != 500000 {
		t.Fatalf("contextBudgetFor = %d, want 500000", got)
	}
	if _, ok := tr.Settings()["contextBudgets"].(map[string]int); !ok {
		t.Fatalf("settings should expose contextBudgets map")
	}
	set := tr.enabledModelIDSet()
	if set == nil || !set["glm-5.4"] || !set["qwen4-max"] || !set["trae/qwen4-max"] {
		t.Fatalf("enabled set wrong: %+v", set)
	}
	// imageModelIds 未保存 → 跟随上游 multimodal
	if !tr.imageAllowed("x", true) || tr.imageAllowed("x", false) {
		t.Fatalf("unsaved image defaults should follow upstream multimodal")
	}
	// 显式保存空数组 → 全部关闭识图
	if err := tr.UpdateSettings(map[string]any{"imageModelIds": []any{}}); err != nil {
		t.Fatal(err)
	}
	if tr.imageAllowed("x", true) {
		t.Fatalf("explicit empty imageModelIds should disable image")
	}
	if err := tr.UpdateSettings(map[string]any{"imageModelIds": []any{"glm-5.4"}}); err != nil {
		t.Fatal(err)
	}
	if !tr.imageAllowed("glm-5.4", false) || tr.imageAllowed("other", true) {
		t.Fatalf("explicit image list should win")
	}
	// 持久化后重新加载仍在
	tr2 := NewTrae(tr.dataDir)
	if tr2.Settings()["enabledModelIds"] == nil {
		t.Fatal("settings not persisted")
	}
	if set2 := tr2.enabledModelIDSet(); set2 == nil || !set2["glm-5.4"] {
		t.Fatalf("persisted enabled set wrong: %+v", set2)
	}
	// 未知字段拒绝
	if err := tr.UpdateSettings(map[string]any{"bogus": 1}); err == nil {
		t.Fatal("unknown setting should be rejected")
	}
}

func TestTraeStateShowsAccountName(t *testing.T) {
	tr := NewTrae("")
	tr.creds = []*traeCredential{
		{AccessToken: "a", AccountName: "李星星", UserID: "u1"},
		{AccessToken: "b", AccountName: "另一个", UserID: "u2"},
	}
	tr.ok = true
	st := tr.State()
	if st.Message == "已就绪" || st.Message == "" {
		t.Fatalf("state should show account name, got %q", st.Message)
	}
	if st.Accounts != 2 {
		t.Fatalf("accounts = %d", st.Accounts)
	}
}
