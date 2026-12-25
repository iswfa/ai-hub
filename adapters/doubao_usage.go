package adapters

// 豆包 token 用量估算（对照 DSH doubao-plus tokens.ts）。
//
// 注意：豆包上游不返回 OpenAI 的 prompt/completion token 数，DSH 与 hub 都只能按
// 文本字符权重估算（CJK 约 1 token/字，ASCII 词字符约 0.27，其他约 0.6~0.75）。
// 这里的 usage 是估算值，不是原生计量；发送给调用方前不改变计费。

import (
	"encoding/json"
	"math"
)

const (
	doubaoImagePartTokens = 256
	doubaoMessageOverhead = 4
	doubaoReplyPriming    = 2
	doubaoToolsOverhead   = 4
)

func doubaoIsCJKOrFullwidth(code rune) bool {
	return (code >= 11904 && code <= 12543) ||
		(code >= 13312 && code <= 19903) ||
		(code >= 19968 && code <= 40959) ||
		(code >= 44032 && code <= 55215) ||
		(code >= 63744 && code <= 64255) ||
		(code >= 65280 && code <= 65519)
}

func doubaoIsASCIIWordChar(code rune) bool {
	return (code >= 48 && code <= 57) || (code >= 65 && code <= 90) || (code >= 97 && code <= 122) || code == 95
}

func doubaoCountTextTokens(text string) int {
	if text == "" {
		return 0
	}
	score := 0.0
	for _, r := range text {
		switch {
		case r > 0xFFFF:
			score += 2
		case r <= 32:
			score += 0.25
		case doubaoIsASCIIWordChar(r):
			score += 0.27
		case doubaoIsCJKOrFullwidth(r):
			score += 1
		case r < 128:
			score += 0.6
		default:
			score += 0.75
		}
	}
	n := int(math.Ceil(score))
	if n < 1 {
		n = 1
	}
	return n
}

func doubaoEstimateContentTokens(content any) int {
	switch t := content.(type) {
	case nil:
		return 0
	case string:
		return doubaoCountTextTokens(t)
	case []any:
		total := 0
		for _, it := range t {
			switch part := it.(type) {
			case string:
				total += doubaoCountTextTokens(part) + 2
			case map[string]any:
				typ, _ := part["type"].(string)
				if typ == "image_url" || typ == "image" {
					total += doubaoImagePartTokens
					continue
				}
				if s, ok := part["text"].(string); ok {
					total += doubaoCountTextTokens(s) + 2
					continue
				}
				raw, _ := json.Marshal(part)
				total += doubaoCountTextTokens(string(raw))
			default:
				raw, _ := json.Marshal(part)
				total += doubaoCountTextTokens(string(raw))
			}
		}
		return total
	default:
		raw, _ := json.Marshal(content)
		return doubaoCountTextTokens(string(raw))
	}
}

func doubaoEstimateMessageTokens(m map[string]any) int {
	total := doubaoMessageOverhead + doubaoEstimateContentTokens(m["content"])
	if s, ok := m["name"].(string); ok && s != "" {
		total += doubaoCountTextTokens(s) + 1
	}
	if s, ok := m["tool_call_id"].(string); ok && s != "" {
		total += doubaoCountTextTokens(s) + 1
	}
	if tcs, ok := m["tool_calls"].([]any); ok {
		for _, it := range tcs {
			tc, _ := it.(map[string]any)
			if tc == nil {
				continue
			}
			fn, _ := tc["function"].(map[string]any)
			name := ""
			args := ""
			if fn != nil {
				name, _ = fn["name"].(string)
				switch a := fn["arguments"].(type) {
				case string:
					args = a
				default:
					raw, _ := json.Marshal(a)
					args = string(raw)
				}
			}
			total += 4 + doubaoCountTextTokens(name) + doubaoCountTextTokens(args)
		}
	}
	return total
}

func doubaoEstimateToolsTokens(tools []map[string]any, contractText string) int {
	schema := 0
	if len(tools) > 0 {
		raw, _ := json.Marshal(tools)
		schema = doubaoCountTextTokens(string(raw)) + doubaoToolsOverhead
	}
	contract := 0
	if contractText != "" {
		contract = doubaoCountTextTokens(contractText) + doubaoToolsOverhead
	}
	if contract > schema {
		return contract
	}
	return schema
}

// doubaoChatUsage 估算一次对话的 usage（prompt/completion/total）。
func doubaoChatUsage(messages []map[string]any, tools []map[string]any, contractText, answerText string, calls []map[string]any) map[string]any {
	messagesTokens := 0
	for _, m := range messages {
		messagesTokens += doubaoEstimateMessageTokens(m)
	}
	prompt := messagesTokens + doubaoEstimateToolsTokens(tools, contractText)
	if len(messages) > 0 {
		prompt += doubaoReplyPriming
	}
	completion := 0
	if answerText != "" {
		completion += doubaoCountTextTokens(answerText)
	}
	for _, c := range calls {
		fn, _ := c["function"].(map[string]any)
		name := ""
		args := ""
		if fn != nil {
			name, _ = fn["name"].(string)
			args, _ = fn["arguments"].(string)
		}
		completion += 4 + doubaoCountTextTokens(name) + doubaoCountTextTokens(args)
	}
	return map[string]any{
		"prompt_tokens":     prompt,
		"completion_tokens": completion,
		"total_tokens":      prompt + completion,
		"estimated":         true,
	}
}
