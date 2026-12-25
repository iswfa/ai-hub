package doubao

import "testing"

func TestParseBriefListOrderingRateAndReasoning(t *testing.T) {
	raw := []byte(`{
	  "data": {"entry_list": [
	    {"action_bar_key": "other", "active_switch_conf": {"menu_conf_v2": {"model_list": {"item_list": [
	      {"name": "豆包 2.2 Turbo", "model_item_key": "seed-2-2-preview", "default_mode": "3",
	       "tag_list": [{"text": "限时优惠 0.05x"}],
	       "reasoning_effort_config": {"option_list": [{"level": 3, "name": "低"}, {"level": 4, "name": "中"}]}}
	    ]}}}},
	    {"action_bar_key": "coco_deep_thinking", "active_switch_conf": {"menu_conf": {"item_list": [
	      {"name": "自动", "model_item_key": "9", "default_mode": "3", "tag_list": [{"text": "小额免费"}]}
	    ]}}},
	    {"action_bar_key": "bad", "active_switch_conf": {"menu_conf_v2": {"model_list": {"item_list": [
	      {"name": "bad_key", "model_item_key": "bad key"}
	    ]}}}}
	  ]}
	}`)
	models, err := ParseBriefList(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 2 {
		t.Fatalf("got %d models, want 2: %+v", len(models), models)
	}
	if models[0].ModelItemKey != "9" || models[1].ModelItemKey != "seed-2-2-preview" {
		t.Fatalf("deep-thinking entry should come first: %+v", models)
	}
	if models[0].AgentMode != 1 || models[0].CreditRateText != "小额免费" {
		t.Fatalf("unexpected first model: %+v", models[0])
	}
	m := models[1]
	if m.AgentMode != 1 || m.CreditRateText != "限时优惠 0.05x" {
		t.Fatalf("unexpected second model: %+v", m)
	}
	if len(m.ReasoningLevels) != 2 || m.ReasoningLevels[0] != "低" || m.ReasoningLevels[1] != "中" {
		t.Fatalf("reasoning levels = %v", m.ReasoningLevels)
	}
}

func TestNormalizeQuotaWindow(t *testing.T) {
	w := normalizeQuotaWindow(map[string]any{
		"window_type": 3, "start_time": float64(1000), "end_time": float64(2000),
		"used_amount": "7", "total_amount": "2,400", "used_percent": float64(0),
	}, "活动赠送额度")
	if w == nil {
		t.Fatal("window nil")
	}
	if w.Type != "incentive" || w.UsedPercent != 0 || w.UsedAmount == nil || *w.UsedAmount != 7 || w.TotalAmount == nil || *w.TotalAmount != 2400 {
		t.Fatalf("unexpected window: %+v", w)
	}
	if w.ResetsAt != 2000 || w.WindowMs != 1000 {
		t.Fatalf("time fields: %+v", w)
	}
	if got := mapQuotaWindowType(4); got != "monthly" {
		t.Fatalf("type 4 = %q", got)
	}
	if got := mapQuotaWindowType(99); got != "" {
		t.Fatalf("unknown type = %q", got)
	}
}

func TestEvaluateQuotaExhausted(t *testing.T) {
	data := map[string]any{
		"window_limit_section": map[string]any{
			"usage_exhausted": true,
			"window_limit_groups": []any{map[string]any{
				"window_limits": []any{map[string]any{"window_type": 4}},
			}},
		},
		"incentive_quota_section": map[string]any{
			"usage_exhausted": false,
			"window_limit_groups": []any{map[string]any{
				"window_limits": []any{map[string]any{"window_type": 3}},
			}},
		},
	}
	if evaluateQuotaExhausted(data) {
		t.Fatal("exhausted must be false while any active entitlement has headroom")
	}
	data["incentive_quota_section"].(map[string]any)["usage_exhausted"] = true
	if !evaluateQuotaExhausted(data) {
		t.Fatal("exhausted should be true when all active entitlements are exhausted")
	}
}
