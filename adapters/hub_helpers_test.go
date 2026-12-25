package adapters

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

func TestRetryAfterMsFromHeader(t *testing.T) {
	h := http.Header{}
	if got := retryAfterMsFromHeader(h); got != 0 {
		t.Fatalf("empty header = %d, want 0", got)
	}
	h.Set("Guard-Retry-After-Ms", "939211")
	if got := retryAfterMsFromHeader(h); got != 939211 {
		t.Fatalf("guard header = %d, want 939211", got)
	}
	h2 := http.Header{}
	h2.Set("Retry-After", "120")
	if got := retryAfterMsFromHeader(h2); got != 120000 {
		t.Fatalf("retry-after = %d, want 120000", got)
	}
}

func TestParseMultiplierValue(t *testing.T) {
	cases := map[string]*float64{
		"x0.29 credits": ptrFloat(0.29),
		"x1.00":         ptrFloat(1),
		"x0.00":         ptrFloat(0),
		"0.45":          ptrFloat(0.45),
	}
	for in, want := range cases {
		got := parseMultiplierValue(in)
		if got == nil || want == nil || *got != *want {
			t.Fatalf("parseMultiplierValue(%q) = %v, want %v", in, deref(got), deref(want))
		}
	}
	if p := parseMultiplierValue(0.8); p == nil || *p != 0.8 {
		t.Fatalf("numeric multiplier failed: %v", deref(p))
	}
	if p := multiplierFromText("GLM-5.2（x0.79）"); p == nil || *p != 0.79 {
		t.Fatalf("name multiplier failed: %v", deref(p))
	}
	if p := parseMultiplierValue("not-a-number"); p != nil {
		t.Fatalf("garbage parsed as multiplier: %v", *p)
	}
}

func ptrFloat(v float64) *float64 { return &v }
func deref(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}

func TestDumateChatBodyIncludesParams(t *testing.T) {
	temp := 0.2
	top := 0.9
	maxTokens := 32
	req := ChatRequest{
		Model: "m", Messages: []map[string]any{{"role": "user", "content": "hi"}},
		Temperature: &temp, TopP: &top, MaxTokens: &maxTokens,
		Tools:      []map[string]any{{"type": "function"}},
		ToolChoice: "auto",
	}
	body := dumateChatBody(req)
	var doc map[string]any
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatal(err)
	}
	if doc["temperature"] != 0.2 || doc["top_p"] != 0.9 || doc["max_tokens"] != float64(32) {
		t.Fatalf("optional params missing: %s", string(body))
	}
	if _, ok := doc["tools"]; !ok {
		t.Fatalf("tools missing: %s", string(body))
	}
	// 没传参数时不应出现空值字段。
	empty := dumateChatBody(ChatRequest{Model: "m", Messages: []map[string]any{}})
	var d2 map[string]any
	_ = json.Unmarshal(empty, &d2)
	for _, k := range []string{"temperature", "top_p", "max_tokens", "tools", "tool_choice"} {
		if _, ok := d2[k]; ok {
			t.Fatalf("unexpected %s in %s", k, string(empty))
		}
	}
}

func TestDumateDrawClaimPerAccountPerDay(t *testing.T) {
	d := &Dumate{}
	if !d.drawClaim("cookie-a") {
		t.Fatal("first claim for a should succeed")
	}
	if d.drawClaim("cookie-a") {
		t.Fatal("second claim for same account/day should be blocked")
	}
	if !d.drawClaim("cookie-b") {
		t.Fatal("different account should be allowed")
	}
}

func TestMultiplierFromRateText(t *testing.T) {
	cases := map[string]any{
		"0.65x":         0.65,
		"限时优惠 0.05x":    0.05,
		"1214 更新 0.01x": 0.01,
		"小额免费":          nil,
	}
	for in, want := range cases {
		got := multiplierFromRateText(in)
		if want == nil {
			if got != nil {
				t.Fatalf("multiplierFromRateText(%q) = %v, want nil", in, *got)
			}
			continue
		}
		if got == nil || *got != want.(float64) {
			t.Fatalf("multiplierFromRateText(%q) = %v, want %v", in, deref(got), want)
		}
	}
}

func TestDoubaoReasoningFor(t *testing.T) {
	cases := []struct {
		effort string
		think  int
		wire   string
	}{
		{"low", 1, "3"},
		{"minimal", 1, "3"},
		{"medium", 1, "4"},
		{"high", 1, "5"},
		{"xhigh", 1, "6"},
		{"max", 1, "7"},
		{"off", 0, "5"},
	}
	for _, c := range cases {
		think, wire := doubaoReasoningFor(c.effort, 1, "5")
		if think != c.think || wire != c.wire {
			t.Fatalf("doubaoReasoningFor(%q) = (%d,%q), want (%d,%q)", c.effort, think, wire, c.think, c.wire)
		}
	}
	if think, wire := doubaoReasoningFor("", 1, "5"); think != 1 || wire != "5" {
		t.Fatalf("empty effort = (%d,%q)", think, wire)
	}
}

func TestDoubaoImageSkillPrompt(t *testing.T) {
	if got := doubaoImageSkillPrompt("a cat", "", "1024x1792"); got != "生成一张图片: 9:16 a cat" {
		t.Fatalf("prompt = %q", got)
	}
	if got := doubaoImageSkillPrompt("a cat", "1:1", "1024x1792"); got != "生成一张图片: 1:1 a cat" {
		t.Fatalf("prompt with style = %q", got)
	}
}

func TestLoomyCooldown(t *testing.T) {
	l := &Loomy{}
	h := http.Header{}
	h.Set("Guard-Retry-After-Ms", "60000")
	if err := l.rateLimitedError("sess-1", "/chat/completions", []byte(`{"model":"spark-x2.6"}`), h, []byte(`{"error":{"code":"user_rate_limit_exceeded"}}`)); err == nil {
		t.Fatal("rateLimitedError returned nil")
	}
	rem, code := l.cooldownLeft("sess-1", "/chat/completions", []byte(`{"model":"spark-x2.6"}`))
	if rem <= 0 || rem > time.Minute || code != "user_rate_limit_exceeded" {
		t.Fatalf("cooldown = %v/%q, want ~60s/user_rate_limit_exceeded", rem, code)
	}
	// 其它模型不受影响。
	if rem, _ := l.cooldownLeft("sess-1", "/chat/completions", []byte(`{"model":"other"}`)); rem != 0 {
		t.Fatalf("cooldown leaked to another model: %v", rem)
	}
	// 没有 header 时走本地 60 秒兜底，且错误文案不编造上游恢复时间。
	h2 := http.Header{}
	err := l.rateLimitedError("sess-2", "/chat/completions", []byte(`{"model":"m"}`), h2, []byte(`{"error":{"code":"HTTP_429"}}`))
	if err == nil {
		t.Fatal("expected error")
	}
	if rem, _ := l.cooldownLeft("sess-2", "/chat/completions", []byte(`{"model":"m"}`)); rem <= 0 || rem > time.Minute {
		t.Fatalf("fallback cooldown = %v", rem)
	}
}
