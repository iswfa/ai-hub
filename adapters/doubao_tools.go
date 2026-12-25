package adapters

// 豆包没有原生 function calling（上游会静默忽略 tools 字段）；这里照 DSH
// doubao-plus 的「实验性：工具调用（提示词模拟）」实现：
//   - 把声明工具落成中文契约追加在 prompt 末尾；
//   - 把 OpenAI 的 role=tool / assistant.tool_calls 折叠成单条豆包文本；
//   - 解析模型输出的 ```doubao-tool fenced JSON，还原成标准 tool_calls。
//
// 与 DSH 的同一套契约、同一套解析/校验规则；唯一差异是契约文案不再写死 "DSH"。

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"walingo-ai-hub/doubaolib/doubao"
)

const (
	doubaoToolFenceLanguage = "doubao-tool"
	doubaoTurnSeparator     = "\n\n"
	// DSH 的 prompt 字节上限（UTF-8 字节；实测 262144 上限时留的安全余量）。
	doubaoPromptBudget = 211808
)

func doubaoFlattenContent(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case []any:
		var parts []string
		for _, block := range t {
			if s := doubaoFlattenContent(block); s != "" {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, "")
	case []string:
		return strings.Join(t, "")
	case map[string]any:
		if s, ok := t["text"].(string); ok {
			return s
		}
		if s, ok := t["content"].(string); ok {
			return s
		}
	}
	return ""
}

func doubaoToolFencedCall(name string, args any) string {
	obj := map[string]any{"name": name, "arguments": args}
	raw, _ := json.Marshal(obj)
	return "```doubao-tool\n" + string(raw) + "\n```"
}

// doubaoRenderTurn 把一条 OpenAI message 渲染成 DSH 同款文本回合。
func doubaoRenderTurn(m map[string]any) string {
	text := doubaoFlattenContent(m["content"])
	role, _ := m["role"].(string)
	if role == "" {
		role = "user"
	}
	if role == "tool" {
		if text == "" {
			return ""
		}
		name, _ := m["name"].(string)
		return doubaoToolResultAsText(name, text)
	}
	if role == "assistant" {
		if tcs, ok := m["tool_calls"].([]any); ok && len(tcs) > 0 {
			var fenced []string
			for _, it := range tcs {
				tc, _ := it.(map[string]any)
				if tc == nil {
					continue
				}
				fn, _ := tc["function"].(map[string]any)
				name := ""
				var args any = map[string]any{}
				if fn != nil {
					name, _ = fn["name"].(string)
					args = fn["arguments"]
				}
				if name == "" {
					continue
				}
				switch a := args.(type) {
				case string:
					var parsed any
					if json.Unmarshal([]byte(a), &parsed) == nil {
						args = parsed
					}
				}
				fenced = append(fenced, doubaoToolFencedCall(name, args))
			}
			trimmed := strings.TrimSpace(text)
			body := strings.Join(fenced, "\n\n")
			if trimmed != "" {
				return "[assistant] " + trimmed + "\n\n" + body
			}
			return "[assistant] " + body
		}
	}
	if text == "" {
		return ""
	}
	if role == "user" {
		return text
	}
	return "[" + role + "] " + text
}

func doubaoRenderTranscript(messages []map[string]any) string {
	var turns []string
	for _, m := range messages {
		if t := doubaoRenderTurn(m); t != "" {
			turns = append(turns, t)
		}
	}
	return strings.Join(turns, doubaoTurnSeparator)
}

// doubaoTail 保留字符串的末尾 n 个 UTF-8 字节，不切坏多字节字符。
func doubaoTail(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if len(s) <= n {
		return s
	}
	i := len(s) - n
	for i < len(s) && !utf8.RuneStart(s[i]) {
		i++
	}
	return s[i:]
}

// doubaoFitPrompt 对齐 DSH 的 fitPromptToByteBudget：保留最近的消息，按字节预算截断。
func doubaoFitPrompt(messages []map[string]any, contractText string) string {
	budget := doubaoPromptBudget - len(contractText)
	if budget < 0 {
		budget = 0
	}
	var turns []string
	used := 0
	for i := len(messages) - 1; i >= 0; i-- {
		turn := doubaoRenderTurn(messages[i])
		if turn == "" {
			continue
		}
		b := len(turn)
		if len(turns) > 0 {
			b += 2
		}
		if used+b > budget {
			if len(turns) == 0 {
				if clipped := doubaoTail(turn, budget); clipped != "" {
					turns = append(turns, clipped)
				}
			}
			break
		}
		used += b
		turns = append(turns, turn)
	}
	for i, j := 0, len(turns)-1; i < j; i, j = i+1, j-1 {
		turns[i], turns[j] = turns[j], turns[i]
	}
	return strings.Join(turns, doubaoTurnSeparator)
}

// doubaoBuildToolContract 对齐 DSH buildToolContract 的硬规则版本（措辞稍作宿主无关化）。
func doubaoBuildToolContract(tools []map[string]any) string {
	type namedTool struct {
		name string
		desc string
		args string
	}
	var list []namedTool
	for _, t := range tools {
		if typ, _ := t["type"].(string); typ != "function" {
			continue
		}
		fn, _ := t["function"].(map[string]any)
		if fn == nil {
			continue
		}
		name, _ := fn["name"].(string)
		if name == "" {
			continue
		}
		desc := ""
		if d, ok := fn["description"].(string); ok && d != "" {
			desc = " — " + d
		}
		args := ""
		if p, ok := fn["parameters"]; ok && p != nil {
			if raw, err := json.Marshal(p); err == nil {
				args = " — 参数: " + string(raw)
			}
		}
		list = append(list, namedTool{name: name, desc: desc, args: args})
	}
	if len(list) == 0 {
		return ""
	}
	lines := []string{"", "", "你是执行型助手，只能通过本次请求明确列出的工具操作当前工作区。可用工具："}
	for _, t := range list {
		lines = append(lines, "- "+t.name+t.desc+t.args)
	}
	lines = append(lines,
		"",
		"需要调用工具时，可先用一句话告诉用户当前要做的步骤，然后输出一个代码围栏，语言标记为 doubao-tool，围栏内放恰好一个 JSON 对象：{\"name\":\"<工具名>\",\"arguments\":{...}}。",
		"只调用上面的工具名，不要伪造工具或绕过权限。执行结果会以 [tool result] 开头的消息回给你，然后你继续推进。",
		"向用户显示简短进度与操作结果，不输出隐藏的逐步思维链。",
		"",
		"硬性规则：",
		"- 需要文件操作时，先用一句简短进度说明，再调用工具；不要长篇计划或贴代码让用户手工执行。",
		"- 严禁在回复里声称「已完成」「已修改」——除非你真的执行了工具调用并收到 [tool result]。没有结果就等于没做。",
		"- 不要把修改后的代码贴给用户让他自己粘贴；直接调用工具去改。",
		"- 一次只调用一个工具；JSON 必须严格合法（双引号、无注释、无尾逗号）。",
		"- 不要重复刚刚已经做过的调用。",
		"- 每次修改文件之后，先重新读取该文件，再决定下一步；不要凭记忆连续拼接多次改动。",
		"- 全部完成后，用下列格式说明你做了什么（不要只说「已修改」）：",
		"  **改了哪个文件** → 具体改了什么（哪个函数/哪一行），为什么这么改。",
		"  报告新增/删除行数时，必须引用工具结果中的 diff 或统计；没有数据就明确写「工具未提供」，不能估算。",
		"  如果有多处改动，逐条列出。",
	)
	return strings.Join(lines, "\n")
}

func doubaoToolResultAsText(name, content string) string {
	if name != "" {
		return "[tool result] " + name + ": " + content
	}
	return "[tool result] " + content
}

func doubaoIsObject(v any) bool {
	_, ok := v.(map[string]any)
	return ok
}

// doubaoMatchesSchema 是 DSH matchesDeclaredSchema 的常用 JSON-Schema 子集。
func doubaoMatchesSchema(schema any, value any) bool {
	return doubaoMatchesSchemaDepth(schema, value, 0)
}

func doubaoMatchesSchemaDepth(schema any, value any, depth int) bool {
	if schema == nil {
		return doubaoIsObject(value)
	}
	sch, ok := schema.(map[string]any)
	if !ok {
		return true
	}
	if depth > 24 {
		return false
	}
	typeMatch := func(t string) bool {
		switch t {
		case "object":
			return doubaoIsObject(value)
		case "array":
			_, ok := value.([]any)
			return ok
		case "string":
			_, ok := value.(string)
			return ok
		case "number":
			f, ok := value.(float64)
			return ok && !math.IsInf(f, 0) && !math.IsNaN(f)
		case "integer":
			f, ok := value.(float64)
			return ok && f == math.Trunc(f)
		case "boolean":
			_, ok := value.(bool)
			return ok
		case "null":
			return value == nil
		}
		return false
	}
	if typ, ok := sch["type"]; ok {
		switch v := typ.(type) {
		case string:
			if !typeMatch(v) {
				return false
			}
		case []any:
			matched := false
			for _, it := range v {
				if s, ok := it.(string); ok && typeMatch(s) {
					matched = true
					break
				}
			}
			if !matched {
				return false
			}
		}
	}
	if c, ok := sch["const"]; ok && !reflect.DeepEqual(value, c) {
		return false
	}
	if en, ok := sch["enum"].([]any); ok {
		matched := false
		for _, cand := range en {
			if reflect.DeepEqual(value, cand) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	if obj, ok := value.(map[string]any); ok {
		props, _ := sch["properties"].(map[string]any)
		if req, ok := sch["required"].([]any); ok {
			for _, k := range req {
				ks, _ := k.(string)
				if ks == "" {
					continue
				}
				if _, has := obj[ks]; !has {
					return false
				}
			}
		}
		if min, ok := sch["minProperties"].(float64); ok && float64(len(obj)) < min {
			return false
		}
		if max, ok := sch["maxProperties"].(float64); ok && float64(len(obj)) > max {
			return false
		}
		for k, v := range obj {
			if ps, has := props[k]; has {
				if !doubaoMatchesSchemaDepth(ps, v, depth+1) {
					return false
				}
				continue
			}
			switch ap := sch["additionalProperties"].(type) {
			case bool:
				if !ap {
					return false
				}
			case map[string]any:
				if !doubaoMatchesSchemaDepth(ap, v, depth+1) {
					return false
				}
			}
		}
	}
	if arr, ok := value.([]any); ok {
		if min, ok := sch["minItems"].(float64); ok && float64(len(arr)) < min {
			return false
		}
		if max, ok := sch["maxItems"].(float64); ok && float64(len(arr)) > max {
			return false
		}
		if items, ok := sch["items"].(map[string]any); ok {
			for _, it := range arr {
				if !doubaoMatchesSchemaDepth(items, it, depth+1) {
					return false
				}
			}
		}
	}
	return true
}

type doubaoParsedToolCall struct {
	name string
	args string // JSON object 字符串
}

var (
	doubaoDoubaoFenceRe = regexp.MustCompile("(?m)^\\s*```\\s*doubao-tool\\s*\\r?\\n([\\s\\S]*?)\\r?\\n\\s*```\\s*")
	doubaoJSONFenceRe   = regexp.MustCompile("(?is)(?:^|\\r?\\n)\\s*```\\s*json\\s*\\r?\\n([\\s\\S]*?)\\r?\\n\\s*```\\s*")
)

func doubaoFindDeclaredTool(tools []map[string]any, name string) map[string]any {
	for _, t := range tools {
		if typ, _ := t["type"].(string); typ != "function" {
			continue
		}
		fn, _ := t["function"].(map[string]any)
		if fn == nil {
			continue
		}
		if n, _ := fn["name"].(string); n == name {
			return fn
		}
	}
	return nil
}

func doubaoParseCallJSONList(raw string, strictKeys bool, tools []map[string]any) ([]doubaoParsedToolCall, bool) {
	var value any
	if err := json.Unmarshal([]byte(raw), &value); err != nil {
		return nil, !strictKeys
	}
	items := []any{value}
	if arr, ok := value.([]any); ok {
		items = arr
	}
	var calls []doubaoParsedToolCall
	rejected := false
	for _, it := range items {
		obj, ok := it.(map[string]any)
		if !ok {
			if !strictKeys {
				rejected = true
			}
			continue
		}
		// 兼容 {"function": {...}} / {"type":"function","function":{...}} 的外层包装。
		record := obj
		if fn, ok := obj["function"].(map[string]any); ok {
			record = fn
		}
		if strictKeys {
			_, hasName := record["name"]
			_, hasArgs := record["arguments"]
			_, hasParams := record["params"]
			if !hasName || (!hasArgs && !hasParams) {
				continue
			}
		}
		name, _ := record["name"].(string)
		if name == "" {
			if s, ok := record["tool"].(string); ok {
				name = s
			}
		}
		if name == "" {
			if s, ok := record["function"].(string); ok {
				name = s
			}
		}
		if name == "" {
			if !strictKeys {
				rejected = true
			}
			continue
		}
		args, hasArgs := record["arguments"]
		if !hasArgs {
			args, hasArgs = record["params"]
		}
		if !hasArgs {
			args, hasArgs = record["input"]
		}
		if !hasArgs {
			args = map[string]any{}
		}
		if s, ok := args.(string); ok {
			var parsed any
			if err := json.Unmarshal([]byte(s), &parsed); err != nil {
				rejected = true
				continue
			}
			args = parsed
		}
		declared := doubaoFindDeclaredTool(tools, name)
		if declared == nil {
			rejected = true
			continue
		}
		if !doubaoIsObject(args) {
			rejected = true
			continue
		}
		if _, has := declared["parameters"]; has {
			if !doubaoMatchesSchema(declared["parameters"], args) {
				rejected = true
				continue
			}
		}
		rawArgs, _ := json.Marshal(args)
		calls = append(calls, doubaoParsedToolCall{name: name, args: string(rawArgs)})
	}
	return calls, rejected
}

// doubaoParseToolCalls 对齐 DSH parseToolCalls：解析围栏、校验工具/参数、去重、清理可见文本。
func doubaoParseToolCalls(text string, tools []map[string]any) (cleanText string, calls []map[string]any) {
	var rawCalls []doubaoParsedToolCall
	rejected := false
	rest := text
	matches := doubaoDoubaoFenceRe.FindAllStringSubmatch(rest, -1)
	if len(matches) > 0 {
		rest = doubaoDoubaoFenceRe.ReplaceAllString(rest, "")
		for _, m := range matches {
			raw := ""
			if len(m) > 1 {
				raw = strings.TrimSpace(m[1])
			}
			parsed, rej := doubaoParseCallJSONList(raw, false, tools)
			rawCalls = append(rawCalls, parsed...)
			if rej {
				rejected = true
			}
		}
	}
	rest = strings.TrimSpace(rest)
	if len(rawCalls) == 0 && strings.Contains(rest, "```") {
		rej := false
		rest = strings.TrimSpace(doubaoJSONFenceRe.ReplaceAllStringFunc(rest, func(full string) string {
			m := doubaoJSONFenceRe.FindStringSubmatch(full)
			if len(m) < 2 {
				return full
			}
			parsed, r := doubaoParseCallJSONList(strings.TrimSpace(m[1]), true, tools)
			if len(parsed) == 0 && !r {
				return full
			}
			rawCalls = append(rawCalls, parsed...)
			if r {
				rej = true
			}
			return ""
		}))
		rejected = rejected || rej
	}
	clean := rest
	if rejected {
		clean = strings.TrimSpace(clean + "\n\n工具调用未执行：调用未在本次工具列表中，或参数不符合声明。")
	}
	// 去重 + 生成 call id（对齐 DSH dedupeCalls 的语义）。
	seen := map[string]bool{}
	now := time.Now().UnixMilli()
	for _, rc := range rawCalls {
		key := rc.name + "\x00" + rc.args
		if seen[key] {
			continue
		}
		seen[key] = true
		calls = append(calls, map[string]any{
			"id":   fmt.Sprintf("call_%d_%d", now, len(calls)),
			"type": "function",
			"function": map[string]any{
				"name":      rc.name,
				"arguments": rc.args,
			},
		})
	}
	return clean, calls
}

func (d *DoubaoNative) chatCompletionJSON(model, content string, images []string, calls []map[string]any, usage map[string]any) []byte {
	if len(images) > 0 {
		if content != "" {
			content += "\n"
		}
		content += strings.Join(images, "\n")
	}
	msg := map[string]any{"role": "assistant", "content": content}
	finish := "stop"
	if len(calls) > 0 {
		msg["tool_calls"] = calls
		finish = "tool_calls"
	}
	resp := map[string]any{
		"id":     "chatcmpl-" + fmt.Sprint(time.Now().UnixNano()),
		"object": "chat.completion", "created": time.Now().Unix(), "model": model,
		"choices": []map[string]any{{
			"index": 0, "finish_reason": finish, "message": msg,
		}},
	}
	if usage != nil {
		resp["usage"] = usage
	}
	out, _ := json.Marshal(resp)
	return out
}

// chatWithToolEmulation 走提示词模拟工具调用（DSH 的实验性功能，默认在带 tools 时开启）。
func (d *DoubaoNative) chatWithToolEmulation(ctx context.Context, req ChatRequest, images []doubao.ImageAttachment, taskRuntime bool) ([]byte, error) {
	contract := doubaoBuildToolContract(req.Tools)
	prompt := doubaoFitPrompt(req.Messages, contract) + contract
	content, imageURLs, err := d.complete(ctx, req.Model, prompt, req.ReasoningEffort, images, taskRuntime, req.ProjectID, req.ProjectName)
	if err != nil {
		return nil, err
	}
	clean, calls := doubaoParseToolCalls(content, req.Tools)
	// 视觉/图片 URL 照常附在正文里（工具模拟一般不会出现）。
	usage := doubaoChatUsage(req.Messages, req.Tools, contract, clean, calls)
	return d.chatCompletionJSON(req.Model, clean, imageURLs, calls, usage), nil
}

// 供单元测试使用（非导出包内可见）。
func doubaoBuildPromptForTest(messages []map[string]any, tools []map[string]any) string {
	contract := doubaoBuildToolContract(tools)
	return doubaoFitPrompt(messages, contract) + contract
}
