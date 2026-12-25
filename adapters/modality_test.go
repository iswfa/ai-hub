package adapters

import (
	"testing"
)

func TestDoubaoInputModalities(t *testing.T) {
	// 照 DSH doubao-plus 的 VISION_MODEL_IDS：0/3/9 识图，其余仅文本。
	for _, key := range []string{"0", "3", "9"} {
		if got := doubaoInputModalities(key); len(got) != 2 || got[1] != "image" {
			t.Fatalf("doubaoInputModalities(%q) = %v", key, got)
		}
	}
	for _, key := range []string{"seed-lite-7b", "5", "person-deepseek-v4-1-flash-261017", "image-gen", ""} {
		if got := doubaoInputModalities(key); len(got) != 1 || got[0] != "text" {
			t.Fatalf("doubaoInputModalities(%q) = %v", key, got)
		}
	}
}

func TestWBImageModality(t *testing.T) {
	// 文档精确表 + hy4 前缀默认 multimodal。
	if wbNativeModalityOf("deepseek-v4-pro") != "text" || wbNativeModalityOf("hy4flash") != "multimodal" || wbNativeModalityOf("unknown-xyz") != "unknown" {
		t.Fatal("nativeModalityOf mismatch")
	}
	// supportsImages=false 一票否决。
	if wbImageDefault("hy4flash", true, true) {
		t.Fatal("explicit platform no should veto")
	}
	if !wbImageDefault("hy4flash", false, false) {
		t.Fatal("documented multimodal should be pre-checked")
	}

	w := NewWorkBuddy(t.TempDir())
	// 默认：hy4flash=multimodal 文档标记 → text+image；deepseek-v4-pro=text → text。
	if got := w.wbInputModalities("hy4flash", false, false); len(got) != 2 || got[1] != "image" {
		t.Fatalf("hy4flash default = %v", got)
	}
	if got := w.wbInputModalities("deepseek-v4-pro", false, false); len(got) != 1 || got[0] != "text" {
		t.Fatalf("deepseek-v4-pro = %v", got)
	}
	// 平台显式 no → text。
	if got := w.wbInputModalities("hy4flash", false, true); len(got) != 1 {
		t.Fatalf("platform veto = %v", got)
	}
	// 用户开关：把 text 模型勾选成识图 → text+image（用户可手动开，前提是平台没否决）。
	if err := w.UpdateSettings(map[string]any{"imageModelIds": []any{"deepseek-v4-pro"}}); err != nil {
		t.Fatal(err)
	}
	if got := w.wbInputModalities("deepseek-v4-pro", false, false); len(got) != 2 || got[1] != "image" {
		t.Fatalf("user-enabled = %v", got)
	}
	// 已保存的列表是最终开关：空数组=全部关闭，不再回落到文档默认。
	if err := w.UpdateSettings(map[string]any{"imageModelIds": []any{}}); err != nil {
		t.Fatal(err)
	}
	if got := w.wbInputModalities("hy4flash", false, false); len(got) != 1 || got[0] != "text" {
		t.Fatalf("explicit empty imageModelIds = %v", got)
	}
	// 用户手动勾选可以覆盖 supportsImages:false（平台标志只否决默认预选）。
	if err := w.UpdateSettings(map[string]any{"imageModelIds": []any{"hy4flash"}}); err != nil {
		t.Fatal(err)
	}
	if got := w.wbInputModalities("hy4flash", false, true); len(got) != 2 || got[1] != "image" {
		t.Fatalf("manual image override = %v", got)
	}
}
