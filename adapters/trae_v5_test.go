package adapters

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestTraeV5BuildBody(t *testing.T) {
	msgs := []map[string]any{
		{"role": "system", "content": "你是助手"},
		{"role": "user", "content": []any{
			map[string]any{"type": "text", "text": "看图"},
			map[string]any{"type": "image_url", "image_url": map[string]any{"url": "data:image/png;base64,AAAA"}},
		}},
	}
	body, err := traeV5BuildBody(msgs, "doubao-seed-2.2-turbo", "extra_high", "uid1", "dev1", []string{"img-id-1"})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(body)
	raw := string(b)
	if strings.Contains(raw, "PLACEHOLDER_") {
		t.Fatalf("placeholders not replaced in body")
	}
	run := body["run_context"].(map[string]any)
	agent := run["agent"].(map[string]any)
	if agent["model_name"] != "doubao-seed-2.2-turbo" || agent["config_name"] != "doubao-seed-2.2-turbo" {
		t.Fatalf("model wrong: %v", agent)
	}
	turn := body["turn"].(map[string]any)
	if turn["user_message_id"] == "" || turn["conversation_id"] == "" || !strings.HasPrefix(turn["agent_run_id"].(string), "arun_") {
		t.Fatalf("turn wrong: %v", turn)
	}
	opt := body["options"].(map[string]any)
	if opt["reasoning_effort_level"] != "extra_high" {
		t.Fatalf("effort wrong: %v", opt)
	}
	um := body["input"].(map[string]any)["user_message"].(map[string]any)
	parts := um["messages"].([]any)
	if len(parts) != 2 {
		t.Fatalf("user_message.messages=%v", parts)
	}
	textPart := parts[0].(map[string]any)
	if !strings.Contains(textPart["text_content"].(string), "看图") || !strings.Contains(textPart["text_content"].(string), "[Image #1]") {
		t.Fatalf("prompt wrong: %v", textPart)
	}
	imgPart := parts[1].(map[string]any)
	if imgPart["type"] != "image" || imgPart["image_id"] != "img-id-1" {
		t.Fatalf("image part wrong: %v", imgPart)
	}
	rc := run["base_render_context"].(map[string]any)["render_context"].(map[string]any)
	var vars map[string]any
	if err := json.Unmarshal([]byte(rc["variables"].(string)), &vars); err != nil {
		t.Fatalf("variables not JSON: %v", err)
	}
	if vars["input"] != textPart["text_content"] || vars["unique_user_id"] != "dev1" {
		t.Fatalf("variables wrong: input=%v uid=%v", vars["input"], vars["unique_user_id"])
	}
	if _, ok := vars["external_memory_context"].(string); !ok {
		t.Fatalf("external_memory_context missing")
	}
	caps := run["capabilities"].(map[string]any)
	if len(caps["available_tool_list"].([]any)) != 0 {
		t.Fatalf("no tools expected: %v", caps)
	}
	if _, ok := caps["mcp_tool_names"].(map[string]any); !ok {
		t.Fatalf("mcp_tool_names should be object")
	}
}

func TestTraeV5EffortAndModelMappings(t *testing.T) {
	cases := map[string]string{
		"": "high", "max": "extra_high", "xhigh": "extra_high", "extra_high": "extra_high",
		"low": "light", "light": "light", "minimal": "light", "none": "light", "off": "light", "medium": "high",
	}
	for in, want := range cases {
		if got := traeV5Effort(in); got != want {
			t.Errorf("traeV5Effort(%q)=%q want %q", in, got, want)
		}
	}
	if traeV5ModelName("Doubao_1_6") != "Doubao-Seed-Code" || traeV5ModelName("doubao-for-auto") != "Doubao-Seed-Code" {
		t.Fatalf("alias mapping wrong")
	}
	if traeV5ModelName("trae-cn/glm-5.4") != "glm-5.4" {
		t.Fatalf("trae-cn prefix should be stripped")
	}
}

func TestTraeV5ParseSSE(t *testing.T) {
	sse := "event: reasoning_delta\ndata: {\"delta\":\"想\"}\n\n" +
		"event: output_text_delta\ndata: {\"delta\":\"你好\"}\n\n" +
		"event: output_text_delta\ndata: {\"delta\":\"世界\"}\n\n" +
		"event: token_usage\ndata: {\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":2}}\n\n" +
		"event: request_completion\ndata: {\"status\":\"completed\",\"finish_reason\":\"stop\"}\n\n"
	res := traeV5ParseSSE(sse)
	if res.Content != "你好世界" || res.Reasoning != "想" || res.FinishReason != "stop" {
		t.Fatalf("result wrong: %+v", res)
	}
	if res.Usage == nil || res.Usage["prompt_tokens"] == nil {
		t.Fatalf("usage missing: %+v", res.Usage)
	}
	if res.Err != "" {
		t.Fatalf("unexpected err: %s", res.Err)
	}
	res2 := traeV5ParseSSE("event: error\ndata: {\"code\":4011,\"message\":\"rate limit\"}\n\n")
	if res2.Err != "rate limit" || res2.ErrCode != "4011" {
		t.Fatalf("error parse wrong: %+v", res2)
	}
	if got := traeV5ErrKind(200, res2.ErrCode, res2.Err); got != "rate" {
		t.Fatalf("error kind=%q", got)
	}
}

func TestTraeV5ErrKinds(t *testing.T) {
	if got := traeV5ErrKind(401, "1001", ""); got != "auth" {
		t.Fatalf("401 kind=%q", got)
	}
	if got := traeV5ErrKind(403, "4011", ""); got != "rate" {
		t.Fatalf("403/4011 kind=%q", got)
	}
	if got := traeV5ErrKind(402, "4008", ""); got != "credit" {
		t.Fatalf("402 kind=%q", got)
	}
	if got := traeV5ErrKind(500, "", ""); got != "server" {
		t.Fatalf("500 kind=%q", got)
	}
	if got := traeV5ErrKind(200, "", "We're sorry, your requests have exceeded the rate limit."); got != "rate" {
		t.Fatalf("stream rate-limit kind=%q", got)
	}
}

func TestTraeV5TemplateValidJSON(t *testing.T) {
	if !json.Valid(traeV5TemplateJSON) {
		t.Fatalf("embedded template is not valid JSON")
	}
}
