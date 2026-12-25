package adapters

import (
	"strings"
	"testing"
)

func testEchoTools() []map[string]any {
	return []map[string]any{{
		"type": "function",
		"function": map[string]any{
			"name":        "local_echo",
			"description": "原样返回输入文本",
			"parameters": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"text": map[string]any{"type": "string"},
				},
				"required": []any{"text"},
			},
		},
	}}
}

func TestDoubaoParseToolCalls(t *testing.T) {
	tools := testEchoTools()
	reply := "我先调用工具。\n\n```doubao-tool\n{\"name\":\"local_echo\",\"arguments\":{\"text\":\"hello\"}}\n```\n"
	clean, calls := doubaoParseToolCalls(reply, tools)
	if len(calls) != 1 {
		t.Fatalf("calls=%d, want 1 (clean=%q)", len(calls), clean)
	}
	if strings.Contains(clean, "doubao-tool") || !strings.Contains(clean, "我先调用工具") {
		t.Fatalf("clean text = %q", clean)
	}
	fn, _ := calls[0]["function"].(map[string]any)
	if fn["name"] != "local_echo" || fn["arguments"] != `{"text":"hello"}` {
		t.Fatalf("function = %#v", fn)
	}
	if calls[0]["type"] != "function" || calls[0]["id"] == "" {
		t.Fatalf("call shape = %#v", calls[0])
	}
}

func TestDoubaoParseToolCallsRejectsUndeclaredOrInvalid(t *testing.T) {
	tools := testEchoTools()
	for _, reply := range []string{
		"```doubao-tool\n{\"name\":\"not_declared\",\"arguments\":{\"text\":\"x\"}}\n```",
		"```doubao-tool\n{\"name\":\"local_echo\",\"arguments\":{\"text\":123}}\n```",
		"```doubao-tool\n{\"name\":\"local_echo\",\"arguments\":{}}\n```",
	} {
		clean, calls := doubaoParseToolCalls(reply, tools)
		if len(calls) != 0 {
			t.Fatalf("reply %q produced calls %#v", reply, calls)
		}
		if !strings.Contains(clean, "工具调用未执行") {
			t.Fatalf("reply %q clean text missing rejection notice: %q", reply, clean)
		}
	}
}

func TestDoubaoBuildToolContractAndTranscript(t *testing.T) {
	contract := doubaoBuildToolContract(testEchoTools())
	for _, want := range []string{"local_echo", "doubao-tool", "硬性规则"} {
		if !strings.Contains(contract, want) {
			t.Fatalf("contract missing %q: %s", want, contract)
		}
	}
	messages := []map[string]any{
		{"role": "user", "content": "请调用 local_echo"},
		{"role": "assistant", "content": "", "tool_calls": []any{map[string]any{
			"function": map[string]any{"name": "local_echo", "arguments": `{"text":"hi"}`},
		}}},
		{"role": "tool", "name": "local_echo", "content": "hi"},
	}
	prompt := doubaoRenderTranscript(messages)
	if !strings.Contains(prompt, "```doubao-tool") || !strings.Contains(prompt, "[tool result] local_echo: hi") {
		t.Fatalf("prompt = %q", prompt)
	}
}

func TestDoubaoChatUsageEstimate(t *testing.T) {
	messages := []map[string]any{
		{"role": "system", "content": "你是一个助手"},
		{"role": "user", "content": "hello"},
	}
	usage := doubaoChatUsage(messages, nil, "", "world", nil)
	prompt, _ := usage["prompt_tokens"].(int)
	completion, _ := usage["completion_tokens"].(int)
	total, _ := usage["total_tokens"].(int)
	if prompt <= 0 || completion <= 0 || total != prompt+completion {
		t.Fatalf("usage = %#v", usage)
	}
	if usage["estimated"] != true {
		t.Fatalf("estimated flag missing: %#v", usage)
	}
	if doubaoCountTextTokens("") != 0 || doubaoCountTextTokens("hello") != 2 {
		t.Fatalf("token counts unexpected: empty=%d hello=%d", doubaoCountTextTokens(""), doubaoCountTextTokens("hello"))
	}
}
