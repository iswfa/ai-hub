package adapters

import (
	"strings"

	"walingo-ai-hub/doubaolib/registry"
)

// 各桥的媒体能力声明（统一接口）。
//
// 口径：能力 = 「经 hub 当前这条链路，媒体能真正送到模型」，不是上游模型目录里的
// metadata。拿不准的（未实测/当前实现会丢）一律声明为不支持，绝不虚报。

// ---- 豆包（原生）----

func (d *DoubaoNative) MediaCapabilities(model string) MediaCapabilities {
	c := baseMediaCapabilities()
	if model == "image-gen" {
		return c // 生图技能模型：不吃输入图
	}
	key := ""
	if rm := registry.Resolve(model, nil); rm.ModelItemKey != "" {
		key = rm.ModelItemKey
	}
	if key == "" {
		key = model
	}
	if doubaoVisionModelKeys[key] || doubaoVisionModelKeys[model] {
		c = withImages(c, doubaoMaxImages, doubaoMaxImageBytes, true)
	}
	return c
}

// ---- 豆包（旧的本地子进程适配器，当前未注册；按文本+文件兜底声明）----

func (d *Doubao) MediaCapabilities(model string) MediaCapabilities {
	return baseMediaCapabilities()
}

// ---- 百度搭子 ----
//
// 图片走 messages 原样透传给搭子网关（已实测单张能识图）；多张/大小上限未逐项实测，
// 这里保守按「1 张」声明，避免虚报。识别到 gateway /models 的 modalities.input 含 image
// 的模型才开启（在 Models() 里记录到 imgModels）。

func (d *Dumate) MediaCapabilities(model string) MediaCapabilities {
	c := baseMediaCapabilities()
	img := false
	lower := strings.ToLower(model)
	switch {
	case strings.HasPrefix(lower, "dm-auto-model/mm"):
		img = true
	case strings.HasPrefix(lower, "dm-auto-model/text"):
		img = false
	default:
		d.imgMu.RLock()
		v, ok := d.imgModels[model]
		d.imgMu.RUnlock()
		if ok {
			img = v
		} else {
			for _, m := range dumateCatalogModels() {
				if m.Raw == model {
					img = hasModality(m.InputModalities, "image")
					break
				}
			}
		}
	}
	if img {
		c = withImages(c, 1, hubMaxImageBytesDefault, true)
	}
	return c
}

// ---- WorkBuddy ----
//
// 图片走 messages 原样透传给 WorkBuddy /v2/chat/completions（已实测单张能识图）；
// 是否可识图以 Models() 里按上游 supportsImages + imageModelIds 算出的结果为准，
// 未拉到目录时退回静态判定（文档 multimodal 表 + 用户开关）。多张上限未实测，保守按 1 张。

func (w *WorkBuddy) MediaCapabilities(model string) MediaCapabilities {
	c := baseMediaCapabilities()
	img := false
	w.mediaMu.RLock()
	v, ok := w.mediaImages[model]
	w.mediaMu.RUnlock()
	if ok {
		img = v
	} else {
		img = hasModality(w.wbInputModalities(model, true, false), "image")
	}
	if img {
		c = withImages(c, 1, hubMaxImageBytesDefault, true)
	}
	return c
}

// ---- 讯飞 Loomy ----
//
// 上游是 OpenAI 兼容网关，支持 image_url + data URL（rag §4.6 实测 GLM-5.3-Flash 读图成功）；
// 可识图与否以 /models 的 capabilities.vision && input_modalities 含 image 为准（DSH loomy 插件口径）。
// 远程 http(s) 图由 Chat 先下载转 data URL（上游只认 data URL）。

func (l *Loomy) MediaCapabilities(model string) MediaCapabilities {
	c := baseMediaCapabilities()
	l.mediaMu.RLock()
	img := l.mediaImages[model]
	l.mediaMu.RUnlock()
	if img {
		c = withImages(c, 50, 10<<20, true)
	}
	return c
}

// ---- Trae ----
//
// 图片走 agent-v3 的官方资源上传链（照 DSH trae 插件）：上传拿 image_id 放进 create_agent_task。
// 是否可识图按 DSH trae 口径：用户 imageModelIds 显式勾选的 ∪ 上游 multimodal===true；
// 每张 ≤8MB、单次总 ≤20MB、≤50 张（同插件上限）。

func (t *Trae) MediaCapabilities(model string) MediaCapabilities {
	c := baseMediaCapabilities()
	t.mediaMu.RLock()
	mm := t.mediaMultimodal[model]
	t.mediaMu.RUnlock()
	if t.imageAllowed(model, mm) {
		c = withImages(c, traeImageMaxCount, traeImageMaxBytes, true)
	}
	return c
}

// ---- 测试用假桥 / 探测桥 ----

func (m *Mock) MediaCapabilities(model string) MediaCapabilities {
	return baseMediaCapabilities()
}

func (p *Probe) MediaCapabilities(model string) MediaCapabilities {
	return baseMediaCapabilities()
}

func hasModality(list []string, want string) bool {
	for _, x := range list {
		if x == want {
			return true
		}
	}
	return false
}
