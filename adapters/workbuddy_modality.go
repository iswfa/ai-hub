package adapters

// WorkBuddy 识图能力判定（照 DSH workbuddy 插件的 native-modality.ts / imageDefaultFor）。
//
// 三层：
//  1. 上游 supportsImages === false 一票否决（平台明确说不行）；
//  2. 文档标记的精确模型表（NATIVE_MODALITY_BY_MODEL_ID）+ hy4 前缀默认 multimodal；
//  3. 最终开关是用户保存的 imageModelIds（默认只决定预勾选，用户可手动改）。
//
// hub 输出 inputModalities 时：supportsImages≠false 且（imageModelIds 里 或 默认 multimodal）→ text+image。

import "strings"

// wbNativeModality 精确表：逐 id 审核过的分类，未知 id 不继承家族/名字/平台标志。
var wbNativeModality = map[string]string{
	"deepseek-v4-pro":     "text",
	"glm-5.1":             "text",
	"glm-5.2":             "text",
	"glm-5.3":             "text",
	"hy3":                 "text",
	"deepseek-v4.1-flash": "multimodal",
	"glm-5.3-flash":       "multimodal",
	"glm-5v-turbo":        "multimodal",
	"kimi-k2.6":           "multimodal",
	"kimi-k2.7":           "multimodal",
	"kimi-k3-1":           "multimodal",
	"minimax-m3":          "multimodal",
	"hy4free":             "multimodal",
	"hy4std":              "multimodal",
	"minimax-m3.1-flash":  "multimodal",
	"space-bunny":         "multimodal",
}

func wbNativeModalityOf(id string) string {
	if v, ok := wbNativeModality[id]; ok {
		return v
	}
	if strings.HasPrefix(id, "hy4") {
		return "multimodal"
	}
	return "unknown"
}

// wbImageDefault 照 DSH imageDefaultFor：supportsImages=false 否决；否则文档 multimodal 预选。
func wbImageDefault(id string, supportsImages bool, platformExplicitNo bool) bool {
	if platformExplicitNo {
		return false
	}
	return wbNativeModalityOf(id) == "multimodal"
}

// wbInputModalities 计算最终输出模态：用户 imageModelIds 是最终开关。
func (w *WorkBuddy) wbInputModalities(id string, supportsImages bool, platformExplicitNo bool) []string {
	w.settingsMu.Lock()
	w.loadSettingsLocked()
	imageIDs := append([]string(nil), w.settings.ImageModelIDs...)
	configured := w.imageModelIDsSet
	w.settingsMu.Unlock()
	// 保存过 imageModelIds 时以保存列表为最终开关（空数组=全部关闭）；
	// 未保存时才用文档默认（supportsImages:false 只否决默认，不否决用户手动勾选）。
	enabled := false
	for _, saved := range imageIDs {
		if saved == id {
			enabled = true
			break
		}
	}
	if !configured {
		enabled = wbImageDefault(id, supportsImages, platformExplicitNo)
	}
	if enabled {
		return []string{"text", "image"}
	}
	return []string{"text"}
}
