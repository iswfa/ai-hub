package adapters

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// ---- 目录解析 ----

func TestTraeParseCatalog(t *testing.T) {
	// display_contact_config 是字符串里套 JSON：consumption_rate + activity_discount
	cc := map[string]any{
		"consumption_rate": map[string]any{"enable": true, "data": map[string]any{"rate": 0.08}},
		"activity_discount": map[string]any{
			"enable": true, "subKey": "limited_time",
			"data": map[string]any{"current": map[string]any{"discount_type": "limited", "before_consumption_rate": 0.8, "consumption_rate": 0.08, "discount": 10}},
		},
	}
	ccJSON, _ := json.Marshal(cc)
	list := []any{
		map[string]any{
			"config_name":            "DeepSeek-V4-Flash-Official",
			"display_config":         map[string]any{"display_name": "DeepSeek V4 Flash"},
			"context_window_tokens":  map[string]any{"dev": 200000},
			"model_detail_list":      []any{map[string]any{"prompt_max_tokens": 180000, "max_tokens": 8192}},
			"display_contact_config": string(ccJSON),
			"usage":                  "chat",
			"config_source":          1,
		},
		map[string]any{ // 同 id 重复，first-wins，但补名
			"config_name":    "DeepSeek-V4-Flash-Official",
			"display_config": map[string]any{"display_name": " ignored"},
		},
		map[string]any{ // 无 display_name → 用 id
			"config_name": "glm-5.2",
		},
	}
	models := TraeParseCatalog(list, "chat_v3")
	if len(models) != 2 {
		t.Fatalf("want 2 models, got %d", len(models))
	}
	m := models[0]
	if m.ID != "DeepSeek-V4-Flash-Official" || m.Name != "DeepSeek V4 Flash" {
		t.Fatalf("id/name wrong: %+v", m)
	}
	if m.ContextWindow != 180000 || m.MaxTokens != 8192 {
		t.Fatalf("context/max wrong: %d/%d", m.ContextWindow, m.MaxTokens)
	}
	if m.CreditMultiplier == nil || *m.CreditMultiplier != 0.08 {
		t.Fatalf("multiplier wrong: %v", m.CreditMultiplier)
	}
	if m.ActivityDiscount == nil || m.ActivityDiscount.Current == nil {
		t.Fatalf("activity discount missing")
	}
	if models[1].Name != "glm-5.2" {
		t.Fatalf("fallback name wrong: %s", models[1].Name)
	}
}

// ---- 促销判定 ----

func TestTraePromoLimitedCurrent(t *testing.T) {
	d := TraeParseActivityDiscount(map[string]any{
		"enable": true, "subKey": "limited_time",
		"data": map[string]any{"current": map[string]any{"discount_type": "limited", "before_consumption_rate": 0.8, "consumption_rate": 0.08, "discount": 10}},
	})
	if d == nil {
		t.Fatal("discount nil")
	}
	b := TraeSelectPromoBadge(d, time.Now(), "Asia/Shanghai")
	if b == nil {
		t.Fatal("badge nil")
	}
	if b.Kind != "limited" || b.DiscountPercent != 10 || b.PercentOff != 90 {
		t.Fatalf("badge wrong: %+v", b)
	}
}

func TestTraePromoOffPeakWindow(t *testing.T) {
	// 闲时窗：周一 00:00-08:00（Asia/Shanghai），5 折
	d := TraeParseActivityDiscount(map[string]any{
		"enable": true, "subKey": "off_peak_sale",
		"data": map[string]any{
			"off_peak": map[string]any{
				"before_consumption_rate": 0.8, "consumption_rate": 0.4, "discount": 50,
				"time_zone":    "Asia/Shanghai",
				"time_windows": []any{map[string]any{"weekdays": []any{1}, "start_minute": 0, "end_minute": 480}},
			},
		},
	})
	if d == nil || d.OffPeak == nil {
		t.Fatal("offPeak nil")
	}
	loc, _ := time.LoadLocation("Asia/Shanghai")
	// 2026-12-28 是周一；03:00 在窗内
	in := time.Date(2026, 12, 28, 3, 0, 0, 0, loc)
	b := TraeSelectPromoBadge(d, in, "Asia/Shanghai")
	if b == nil || b.Kind != "offPeak" || b.DiscountPercent != 50 {
		t.Fatalf("in-window badge wrong: %+v", b)
	}
	if b.FromClock != "00:00" || b.UntilClock != "08:00" {
		t.Fatalf("window clocks wrong: %s-%s", b.FromClock, b.UntilClock)
	}
	// 同日 10:00 在窗外 → 无徽标
	out := time.Date(2026, 12, 28, 10, 0, 0, 0, loc)
	if b2 := TraeSelectPromoBadge(d, out, "Asia/Shanghai"); b2 != nil {
		t.Fatalf("out-of-window should be nil, got %+v", b2)
	}
}

func TestTraePromoDisabled(t *testing.T) {
	if d := TraeParseActivityDiscount(map[string]any{"enable": false, "data": map[string]any{}}); d != nil {
		t.Fatal("enable=false should be nil")
	}
	if d := TraeParseActivityDiscount(""); d != nil {
		t.Fatal("empty string should be nil")
	}
}

// ---- agent-v3 GCM 加密round-trip ----

func TestTraeEncryptAgentV3RoundTrip(t *testing.T) {
	plaintext := `{"user_input":"你好","model":"glm-5.2"}`
	salt := []byte{1, 2, 3, 4, 5, 6, 7, 8}
	nonce := []byte{9, 8, 7, 6, 5, 4, 3, 2, 1, 0, 11, 12}
	requestedAt := "1798446671"
	body, pin, err := TraeEncryptAgentV3Body(plaintext, TraeAgentV3DefaultBaseKeyHex, salt, nonce, requestedAt)
	if err != nil {
		t.Fatal(err)
	}
	if pin != hex.EncodeToString(salt) {
		t.Fatalf("pin wrong: %s", pin)
	}
	raw, err := base64.StdEncoding.DecodeString(body)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) < 12+16 {
		t.Fatalf("body too short: %d", len(raw))
	}
	gotNonce := raw[:12]
	ct := raw[12:]
	key, _ := hex.DecodeString(TraeAgentV3DefaultBaseKeyHex)
	for i := 0; i < 8; i++ {
		key[i] ^= salt[i]
	}
	block, _ := aes.NewCipher(key)
	gcm, _ := cipher.NewGCM(block)
	dec, err := gcm.Open(nil, gotNonce, ct, []byte(requestedAt))
	if err != nil {
		t.Fatalf("decrypt fail: %v", err)
	}
	if string(dec) != plaintext {
		t.Fatalf("round-trip mismatch: %s", dec)
	}
}

// ---- agent-v3 SSE 解析 ----

func TestTraeParseAgentV3SSE(t *testing.T) {
	sse := "event: thought\ndata: {\"thought\":\"让我想想\",\"reasoning_content\":\"reason\"}\n\n" +
		"event: output\ndata: {\"response\":\"你好\"}\n\n" +
		"event: output\ndata: {\"content\":\"，世界\"}\n\n" +
		"event: tool_call\ndata: {\"toolcall_id\":\"c1\",\"tool_name\":\"bash\",\"arguments\":\"{\\\"cmd\\\":\"}\n\n" +
		"event: tool_call\ndata: {\"toolcall_id\":\"c1\",\"arguments\":\"\\\"ls\\\"}\"}\n\n" +
		"event: token_usage\ndata: {\"prompt_tokens\":10,\"completion_tokens\":5}\n\n" +
		"event: turn_completion\ndata: {\"finish_reason\":\"stop\"}\n\n"
	res := TraeParseAgentV3SSE(sse)
	if res.Content != "你好，世界" {
		t.Fatalf("content wrong: %q", res.Content)
	}
	if res.Reasoning != "让我想想reason" {
		t.Fatalf("reasoning wrong: %q", res.Reasoning)
	}
	if res.FinishReason != "stop" {
		t.Fatalf("finish wrong: %s", res.FinishReason)
	}
	if len(res.ToolCalls) != 1 || res.ToolCalls[0].Name != "bash" {
		t.Fatalf("toolcalls wrong: %+v", res.ToolCalls)
	}
	if res.ToolCalls[0].Arguments != `{"cmd":"ls"}` {
		t.Fatalf("tool args wrong: %q", res.ToolCalls[0].Arguments)
	}
	if res.Usage["prompt_tokens"] != float64(10) {
		t.Fatalf("usage wrong: %+v", res.Usage)
	}
	if res.Err != "" {
		t.Fatalf("unexpected err: %s", res.Err)
	}
}

func TestTraeParseAgentV3SSEError(t *testing.T) {
	sse := "event: error\ndata: {\"code\":4011,\"message\":\"soft_rate\"}\n\n"
	res := TraeParseAgentV3SSE(sse)
	if res.Err == "" || !strings.Contains(res.Err, "soft_rate") {
		t.Fatalf("error not captured: %+v", res)
	}
}

// ---- 签到退避 ----

func TestTraeCheckinDay(t *testing.T) {
	now := time.Date(2026, 12, 26, 0, 5, 0, 0, time.Local)
	if got := TraeCheckinDay(now); got != "2026-12-26" {
		t.Fatalf("day wrong: %s", got)
	}
}

func TestTraeCheckinStep(t *testing.T) {
	if got := TraeCheckinStepMs(0, true); got != 1800000 {
		t.Fatalf("disabled step wrong: %d", got)
	}
	if got := TraeCheckinStepMs(0, false); got != 30000 {
		t.Fatalf("fail0 step wrong: %d", got)
	}
	if got := TraeCheckinStepMs(3, false); got != 240000 {
		t.Fatalf("fail3 step wrong: %d", got)
	}
	if got := TraeCheckinStepMs(10, false); got != 1800000 {
		t.Fatalf("fail10 should cap at 30min: %d", got)
	}
}

func TestTraeCheckinSpread(t *testing.T) {
	step := int64(240000)
	if got := TraeCheckinSpreadMs(step, 0); got != 0 {
		t.Fatalf("spread0 wrong: %d", got)
	}
	if got := TraeCheckinSpreadMs(step, 1); got != 48000 {
		t.Fatalf("spread1 wrong: %d", got)
	}
	if got := TraeCheckinSpreadMs(step, 2); got != 48000 {
		t.Fatalf("spread should clamp >1: %d", got)
	}
	if got := TraeCheckinFirstSpreadMs(1); got != 1200000 {
		t.Fatalf("first spread wrong: %d", got)
	}
}
