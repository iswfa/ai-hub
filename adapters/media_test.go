package adapters

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func TestMediaCapabilitiesDoubao(t *testing.T) {
	d := NewDoubaoNative(filepath.Join(t.TempDir(), "bridge-state.json"), "")
	c := d.MediaCapabilities("auto")
	if !c.SupportsImages || c.MaxImages != doubaoMaxImages || c.MaxImageBytes != doubaoMaxImageBytes {
		t.Fatalf("auto should support images: %+v", c)
	}
	if !c.SupportsHistoryImages {
		t.Fatalf("doubao hub should aggregate history images: %+v", c)
	}
	if !c.SupportsFiles || !c.FileTextFallback || c.SupportsNativeFiles {
		t.Fatalf("file fallback caps wrong: %+v", c)
	}
	if c.MaxTextFallbackChars != hubMaxTextFallbackChars {
		t.Fatalf("text fallback chars=%d", c.MaxTextFallbackChars)
	}
	// 纯文本模型不声明 image
	c2 := d.MediaCapabilities("doubao-2.1-lite")
	if c2.SupportsImages || c2.MaxImages != 0 {
		t.Fatalf("text model should not declare images: %+v", c2)
	}
	// 生图技能不接受输入图
	if c3 := d.MediaCapabilities("image-gen"); c3.SupportsImages {
		t.Fatalf("image-gen should not accept images: %+v", c3)
	}
}

func TestMediaCapabilitiesTraeUsesMultimodalAndSettings(t *testing.T) {
	tr := NewTrae(t.TempDir())
	tr.mediaMultimodal = map[string]bool{"glm-5.4": true, "text-only-model": false}
	c := tr.MediaCapabilities("glm-5.4")
	if !c.SupportsImages || c.MaxImages != traeImageMaxCount || c.MaxImageBytes != traeImageMaxBytes {
		t.Fatalf("multimodal model should support images: %+v", c)
	}
	if !c.SupportsHistoryImages {
		t.Fatalf("hub uploads history images too: %+v", c)
	}
	if c := tr.MediaCapabilities("text-only-model"); c.SupportsImages {
		t.Fatalf("text-only model must not claim image: %+v", c)
	}
	// 用户 imageModelIds 显式勾选可以对上游标纯文本的模型开图片（DSH 口径）。
	if err := tr.UpdateSettings(map[string]any{"imageModelIds": []any{"text-only-model"}}); err != nil {
		t.Fatal(err)
	}
	if c := tr.MediaCapabilities("text-only-model"); !c.SupportsImages {
		t.Fatalf("explicit imageModelIds should enable image: %+v", c)
	}
}

func TestMediaCapabilitiesLoomyUsesUpstreamVision(t *testing.T) {
	l := NewLoomy(t.TempDir())
	l.mediaImages = map[string]bool{"GLM-5.3-Flash": true, "spark-x2.6": false}
	c := l.MediaCapabilities("GLM-5.3-Flash")
	if !c.SupportsImages || c.MaxImages != 50 || c.MaxImageBytes != 10<<20 || !c.SupportsHistoryImages {
		t.Fatalf("loomy vision model caps unexpected: %+v", c)
	}
	if c.SupportsNativeFiles || !c.FileTextFallback {
		t.Fatalf("loomy file caps unexpected: %+v", c)
	}
	if c := l.MediaCapabilities("spark-x2.6"); c.SupportsImages {
		t.Fatalf("loomy non-vision model must not claim image: %+v", c)
	}
}

func TestMediaCapabilitiesDumateUsesModelMetadata(t *testing.T) {
	d := NewDumate(t.TempDir())
	if c := d.MediaCapabilities("qwen4-max"); c.SupportsImages {
		t.Fatalf("before metadata is known, dumate must not claim image: %+v", c)
	}
	d.imgModels = map[string]bool{"qwen4-max": true, "glm-5": false}
	if c := d.MediaCapabilities("qwen4-max"); !c.SupportsImages || c.MaxImages != 1 {
		t.Fatalf("qwen4-max should be image capable: %+v", c)
	}
	if c := d.MediaCapabilities("glm-5"); c.SupportsImages {
		t.Fatalf("glm-5 should stay text only: %+v", c)
	}
	if c := d.MediaCapabilities("dm-auto-model/mm.L1"); !c.SupportsImages {
		t.Fatalf("auto mm model should be image capable: %+v", c)
	}
	if c := d.MediaCapabilities("dm-auto-model/text.L1"); c.SupportsImages {
		t.Fatalf("auto text model should be text only: %+v", c)
	}
}

func TestMediaCapabilitiesWorkBuddy(t *testing.T) {
	w := NewWorkBuddy(t.TempDir())
	if c := w.MediaCapabilities("hy4flash"); !c.SupportsImages || c.MaxImages != 1 {
		t.Fatalf("hy4flash default multimodal should support image: %+v", c)
	}
	if c := w.MediaCapabilities("deepseek-v4-pro"); c.SupportsImages {
		t.Fatalf("text model should not support image: %+v", c)
	}
	// Models() 里缓存的结果优先于静态判定
	w.mediaImages = map[string]bool{"deepseek-v4-pro": true}
	if c := w.MediaCapabilities("deepseek-v4-pro"); !c.SupportsImages {
		t.Fatalf("cached image capability should win: %+v", c)
	}
}

func TestMediaCapabilitiesJSONShape(t *testing.T) {
	c := withImages(baseMediaCapabilities(), 6, 24<<20, true)
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	wantKeys := []string{"maxImages", "maxImageBytes", "maxFiles", "maxFileBytes", "maxTextFallbackChars", "supportsHistoryImages", "supportsNativeFiles", "fileTextFallback"}
	for _, k := range wantKeys {
		if _, ok := doc[k]; !ok {
			t.Fatalf("missing media key %q in %s", k, string(b))
		}
	}
	if _, ok := doc["SupportsImages"]; ok {
		t.Fatalf("internal fields must not leak: %s", string(b))
	}
	if doc["maxImages"].(float64) != 6 || doc["supportsHistoryImages"] != true {
		t.Fatalf("unexpected values: %s", string(b))
	}
	// 文本模型：不声明 image，但文件文本兜底仍可用
	mods := MediaInputModalities(baseMediaCapabilities())
	if strings.Join(mods, ",") != "text,file" {
		t.Fatalf("text-only modalities = %v", mods)
	}
	mods = MediaInputModalities(withImages(baseMediaCapabilities(), 1, 0, true))
	if strings.Join(mods, ",") != "text,image,file" {
		t.Fatalf("image modalities = %v", mods)
	}
}

func TestMediaCapabilitiesMockAndProbe(t *testing.T) {
	if c := NewMock("m", "M").MediaCapabilities("demo"); c.SupportsImages || !c.FileTextFallback {
		t.Fatalf("mock caps unexpected: %+v", c)
	}
	if c := NewProbe("p", "P", "hint", "runtime").MediaCapabilities("x"); c.SupportsImages {
		t.Fatalf("probe caps unexpected: %+v", c)
	}
}
