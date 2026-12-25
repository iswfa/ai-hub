package adapters

// 豆包模型识图能力（照 DSH doubao-plus 的 VISION_MODEL_IDS = {"0","3","9"}）。
// 输入模态用 model_item_key 判定；image-gen 是技能模型，不参与识图。

var doubaoVisionModelKeys = map[string]bool{"0": true, "3": true, "9": true}

func doubaoInputModalities(modelItemKey string) []string {
	if doubaoVisionModelKeys[modelItemKey] {
		return []string{"text", "image"}
	}
	return []string{"text"}
}
