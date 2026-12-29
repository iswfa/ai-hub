package adapters

// Trae CN agent-v5 对话（照 DSH dsh-connect-trae 4.20.6 的 agent-v5 实现）：
// 从 2026-12-26 起，Trae CN 对旧的 agent-v3 create_agent_task 拒绝第三方流量
// （HTTP 403 + 4011 access_rejected [U002]），官方 3.4.44 主对话已迁到
// POST /api/agent/v5/generate（请求体同样是 AES-256-GCM 密封）。
// hub 先走 v5；只有 v5 端点/模型不存在（404 / 5900000）才回退 agent-v3。

import (
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

//go:embed trae_v5_template.json
var traeV5TemplateJSON []byte

const (
	traeV5Path             = "/api/agent/v5/generate"
	traeV5Version          = "3.4.44"
	traeV5VersionCode      = "20261222"
	traeV5InputTokenBudget = 180000
)

func traeV5Effort(effort string) string {
	switch strings.ToLower(strings.TrimSpace(effort)) {
	case "max", "xhigh", "extra_high":
		return "extra_high"
	case "low", "light", "minimal", "none", "off":
		return "light"
	default:
		return "high"
	}
}

// traeV5CharCost 按 v5 tokenizer 的粗略权重估算（CJK≈0.6、ASCII≈0.2）。
func traeV5CharCost(r rune) float64 {
	if (r >= 0x2E80 && r <= 0x9FFF) || (r >= 0xF900 && r <= 0xFAFF) ||
		(r >= 0xFE30 && r <= 0xFE4F) || (r >= 0xFF00 && r <= 0xFFEF) {
		return 0.6
	}
	return 0.2
}

func traeV5EstimateTokens(s string) int {
	n := 0.0
	for _, r := range s {
		n += traeV5CharCost(r)
	}
	return int(math.Ceil(n))
}

// traeV5FitPrompt 把 prompt 控制在 v5 的压缩预算以内（超过 ~190k token 会报 4026）。
func traeV5FitPrompt(prompt string) string {
	budget := traeV5InputTokenBudget
	if traeV5EstimateTokens(prompt) <= budget {
		return prompt
	}
	runes := []rune(prompt)
	headCost := float64(budget) / 6
	headEnd, cost := 0, 0.0
	for headEnd < len(runes) && cost < headCost {
		cost += traeV5CharCost(runes[headEnd])
		headEnd++
	}
	tailStart, tailCost := len(runes), 0.0
	for tailStart > headEnd && tailCost < float64(budget)-cost {
		tailStart--
		tailCost += traeV5CharCost(runes[tailStart])
	}
	return string(runes[:headEnd]) + "\n...\n" + string(runes[tailStart:])
}

// traeV5ContentText 把一条消息的 content 渲染成文本；图片位置统一编号 [Image #N]。
func traeV5ContentText(content any, counter *int) string {
	if s, ok := content.(string); ok {
		return s
	}
	var parts []string
	for _, m := range traeContentParts(content) {
		if _, isImg := mediaImagePartURL(m); isImg {
			*counter++
			parts = append(parts, fmt.Sprintf("[Image #%d]", *counter))
			continue
		}
		if m["type"] == "text" || m["type"] == "input_text" || m["type"] == "output_text" || m["text"] != nil || m["text_content"] != nil {
			v := traeStr(m["text"])
			if v == "" {
				v = traeStr(m["text_content"])
			}
			if v != "" {
				parts = append(parts, v)
			}
		}
	}
	return strings.Join(parts, "\n")
}

// traeV5FlattenMessages 照插件 flattenForV5：system 放最前，其余按 User/Assistant 拼成单条 prompt。
// 与插件不同：历史图片也保留 [Image #N] 占位（hub 会把历史图一起上传送达）。
func traeV5FlattenMessages(messages []map[string]any) string {
	var system []string
	var blocks []string
	counter := 0
	for _, m := range messages {
		role := strings.ToLower(strings.TrimSpace(traeStr(m["role"])))
		if role == "" {
			role = "user"
		}
		text := traeV5ContentText(m["content"], &counter)
		if role == "system" || role == "developer" {
			if strings.TrimSpace(text) != "" {
				system = append(system, strings.TrimSpace(text))
			}
			continue
		}
		switch role {
		case "user":
			blocks = append(blocks, "User: "+text)
		case "assistant":
			if strings.TrimSpace(text) == "" {
				blocks = append(blocks, "Assistant:")
			} else {
				blocks = append(blocks, "Assistant: "+text)
			}
		case "tool", "function":
			blocks = append(blocks, "Tool result:\n"+text)
		default:
			blocks = append(blocks, role+": "+text)
		}
	}
	prompt := strings.Join(blocks, "\n\n")
	lastRole := ""
	if len(messages) > 0 {
		lastRole = strings.ToLower(strings.TrimSpace(traeStr(messages[len(messages)-1]["role"])))
	}
	if lastRole != "user" && len(blocks) > 0 {
		prompt = "## Conversation Transcript\n\n" + prompt + "\n\nContinue directly from the latest tool outputs above. Do NOT re-read files already shown in the transcript unless they changed."
	}
	if len(system) > 0 {
		prompt = strings.Join(system, "\n\n") + "\n\n" + prompt
	}
	return prompt
}

func traeV5ModelName(model string) string {
	raw := strings.TrimSpace(model)
	if strings.HasPrefix(strings.ToLower(raw), "trae-cn/") {
		raw = raw[len("trae-cn/"):]
	}
	switch raw {
	case "Doubao_1_6", "doubao-for-auto":
		return "Doubao-Seed-Code"
	}
	return raw
}

// traeV5BuildBody 构造 agent-v5 请求体（不加密）。
func traeV5BuildBody(messages []map[string]any, model, effort, uid, deviceID string, imageIDs []string) (map[string]any, error) {
	var body map[string]any
	if err := json.Unmarshal(traeV5TemplateJSON, &body); err != nil {
		return nil, fmt.Errorf("Trae v5 模板解析失败: %w", err)
	}
	prompt := traeV5FitPrompt(traeV5FlattenMessages(messages))
	modelName := traeV5ModelName(model)

	run := traeRecord(body["run_context"])
	if run == nil {
		return nil, fmt.Errorf("Trae v5 模板缺少 run_context")
	}
	agent := traeRecord(run["agent"])
	if agent == nil {
		agent = map[string]any{}
		run["agent"] = agent
	}
	agent["model_name"] = modelName
	agent["config_name"] = modelName
	if caps := traeRecord(run["capabilities"]); caps != nil {
		caps["available_tool_list"] = []any{}
		caps["mcp_tool_names"] = map[string]any{}
		caps["mcp_tools"] = []any{}
	}
	// 渲染变量：模板里是 JSON 字符串，需要解析后替换再序列化回去。
	umid := traeRandHex(12)
	if br := traeRecord(run["base_render_context"]); br != nil {
		if rc := traeRecord(br["render_context"]); rc != nil {
			var vars map[string]any
			_ = json.Unmarshal([]byte(traeStr(rc["variables"])), &vars)
			if vars == nil {
				vars = map[string]any{}
			}
			loc, err := time.LoadLocation("Asia/Shanghai")
			if err != nil {
				loc = time.FixedZone("CST", 8*3600)
			}
			now := time.Now().In(loc)
			requestUser := deviceID
			if requestUser == "" {
				requestUser = uid
			}
			ext, _ := json.Marshal(map[string]any{
				"schemaVersion": 1, "requestId": umid, "settingsRevision": 0,
				"enabled": false, "status": "disabled", "text": "",
			})
			for k, v := range map[string]any{
				"input": prompt, "raw_input": prompt, "conversation_name": "New chat",
				"date": now.Format("2006-01-02"), "current_time": now.Format("20060102 15:04:05") + ", " + now.Weekday().String(),
				"unique_user_id": requestUser, "external_memory_context": string(ext),
				"workspace_folder": "", "workspace_folders": "", "workspace_path": "", "workspace_id": "",
				"project_name": "", "project_id_for_chat_memory": "", "project_chat_memory_folder": "",
				"chat_memory_folder": "", "user_data_dir": "", "upload_dir": "", "home_dir": "",
			} {
				vars[k] = v
			}
			if vb, err := json.Marshal(vars); err == nil {
				rc["variables"] = string(vb)
			}
		}
	}
	if inp := traeRecord(body["input"]); inp != nil {
		if um := traeRecord(inp["user_message"]); um != nil {
			msgs := make([]any, 0, len(imageIDs)+1)
			msgs = append(msgs, map[string]any{"type": "text", "text_content": prompt})
			for _, id := range imageIDs {
				msgs = append(msgs, map[string]any{"type": "image", "image_id": id})
			}
			um["messages"] = msgs
		}
	}
	body["history_id_list"] = []any{}
	body["turn"] = map[string]any{
		"user_message_id": umid,
		"conversation_id": strings.ReplaceAll(newUUID(), "-", ""),
		"agent_run_id":    "arun_" + traeRandHex(10),
	}
	opt := traeRecord(body["options"])
	if opt == nil {
		opt = map[string]any{}
		body["options"] = opt
	}
	opt["reasoning_effort_level"] = traeV5Effort(effort)
	return body, nil
}

// traeV5Headers 从零构建 v5 请求头（照插件 buildAgentV5Headers）。
func traeV5Headers(c *traeCredential, id traeIdentity, pin, requestedAt, endpoint string) map[string]string {
	trace := traeRandHex(16)
	span := traeRandHex(8)
	h := traeIdentityHeaders(id)
	for k, v := range map[string]string{
		"Authorization":                 "Cloud-IDE-JWT " + c.AccessToken,
		"x-ide-token":                   c.AccessToken,
		"x-uid":                         c.UserID,
		"x-app-id":                      "6eefa01c-1036-4c7e-9ca5-d891f63bfcd8",
		"x-device-cpu":                  traeDeviceCPU(),
		"x-device-brand":                "All%20Series",
		"x-os-version":                  "Windows%2011%20Pro",
		"Content-Type":                  "application/json",
		"Accept":                        "*/*",
		"User-Agent":                    "TraeClient/TTNet",
		"app-version":                   traeV5Version,
		"package-type":                  "stable_cn",
		"x-app-version":                 traeV5Version,
		"x-app-version-code":            traeV5VersionCode,
		"x-ide-version":                 traeV5Version,
		"x-ide-version-code":            traeV5VersionCode,
		"x-ide-version-type":            "stable",
		"x-user-region":                 "CN",
		"x-harness":                     "1",
		"x-bridge-transport":            "aha",
		"x-agent-host-type":             "0",
		"x-lgw-req-sdk-type":            "3",
		"x-trae-exec-review-capability": "exec_review_v1",
		"x-custom-trace-id":             trace,
		"traceparent":                   "00-" + trace + "-" + span + "-01",
		"x-flow-traceparent":            "04-" + trace + "-" + span + "-01",
		"x-request-id":                  "req_" + newUUID(),
		"x-trae-request-id":             "req_" + traeRandHex(12),
		"x-lscbd-aid":                   "787976",
		"x-ss-dp":                       "787976",
		"x-lscbd-platform":              "windows",
		"x-ahanet-timeout":              "86400",
		"referer":                       endpoint,
		"x-request-pin":                 pin,
		"x-requested-at":                requestedAt,
		"x-requested-at-ms":             strconv.FormatInt(time.Now().UnixMilli(), 10),
	} {
		h[k] = v
	}
	return h
}

type traeV5Result struct {
	Content      string
	Reasoning    string
	FinishReason string
	Err          string
	ErrCode      string
	Usage        map[string]any
}

// traeV5ParseSSE 解析 agent-v5 的 SSE（event: output_text_delta / reasoning_delta / request_completion / ...）。
func traeV5ParseSSE(sse string) traeV5Result {
	var res traeV5Result
	var content, reasoning strings.Builder
	blocks := strings.Split(strings.ReplaceAll(sse, "\r\n", "\n"), "\n\n")
	for _, block := range blocks {
		var eventName string
		var dataLines []string
		for _, line := range strings.Split(block, "\n") {
			if strings.HasPrefix(line, "event:") {
				eventName = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			} else if strings.HasPrefix(line, "data:") {
				dataLines = append(dataLines, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
			}
		}
		if len(dataLines) == 0 {
			continue
		}
		raw := strings.Join(dataLines, "\n")
		var d map[string]any
		if json.Unmarshal([]byte(raw), &d) != nil {
			continue
		}
		ev := eventName
		if ev == "" {
			ev = traeStr(d["event"])
		}
		if ev == "" {
			ev = traeStr(d["type"])
		}
		switch ev {
		case "output_text_delta":
			content.WriteString(traeStr(d["delta"]))
		case "reasoning_delta":
			reasoning.WriteString(traeStr(d["delta"]))
		case "request_completion":
			if f := traeStr(d["finish_reason"]); f != "" {
				res.FinishReason = f
			} else if f := traeStr(d["stop_reason"]); f != "" {
				res.FinishReason = f
			} else if traeStr(d["status"]) == "completed" {
				res.FinishReason = "stop"
			}
		case "error":
			res.Err = traeStr(d["message"])
			if res.Err == "" {
				res.Err = raw
			}
			if code, ok := d["code"]; ok && code != nil {
				res.ErrCode = fmt.Sprintf("%v", code)
			}
		case "token_usage":
			if u := traeRecord(d["usage"]); u != nil {
				res.Usage = u
			} else {
				res.Usage = d
			}
		}
	}
	res.Content = content.String()
	res.Reasoning = reasoning.String()
	return res
}

func traeV5ErrKind(status int, code, body string) string {
	if status == 401 || code == "1001" {
		return "auth"
	}
	if status == 402 || code == "4008" {
		return "credit"
	}
	if status == 429 || code == "4011" || strings.Contains(body, "access_rejected") {
		return "rate"
	}
	if strings.Contains(strings.ToLower(body), "rate limit") || strings.Contains(body, "requests have exceeded") {
		return "rate"
	}
	if status >= 500 {
		return "server"
	}
	return "client"
}

// chatV5 单账号一次 agent-v5 对话；返回 OpenAI JSON、失败类别（成功为 ""）、错误。
// kind=="fallback" 表示 v5 端点/模型不可用，调用方应回退 agent-v3。
func (t *Trae) chatV5(ctx context.Context, c *traeCredential, ident traeIdentity, req ChatRequest, imageIDs []string) ([]byte, string, error) {
	body, err := traeV5BuildBody(req.Messages, req.Model, req.ReasoningEffort, c.UserID, ident.DeviceID, imageIDs)
	if err != nil {
		return nil, "client", err
	}
	plain, _ := json.Marshal(body)
	salt := make([]byte, 8)
	nonce := make([]byte, 12)
	_, _ = rand.Read(salt)
	_, _ = rand.Read(nonce)
	requestedAt := strconv.FormatInt(time.Now().Unix(), 10)
	sealed, pin, err := TraeEncryptAgentV3Body(string(plain), TraeAgentV3DefaultBaseKeyHex, salt, nonce, requestedAt)
	if err != nil {
		return nil, "client", err
	}
	endpoint := traeCN.chat + traeV5Path
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(sealed))
	if err != nil {
		return nil, "client", err
	}
	traeApplyHeaders(httpReq, traeV5Headers(c, ident, pin, requestedAt, endpoint))
	resp, err := t.client.Do(httpReq)
	if err != nil {
		return nil, "server", fmt.Errorf("Trae v5 对话请求失败：%w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if resp.StatusCode >= 400 {
		text := truncate(string(raw), 400)
		var doc map[string]any
		_ = json.Unmarshal(raw, &doc)
		code := ""
		if v, ok := doc["code"]; ok && v != nil {
			code = fmt.Sprintf("%v", v)
		}
		if resp.StatusCode == 404 || code == "5900000" {
			return nil, "fallback", fmt.Errorf("Trae v5 不可用（HTTP %d）：%s", resp.StatusCode, text)
		}
		return nil, traeV5ErrKind(resp.StatusCode, code, string(raw)), fmt.Errorf("Trae v5 对话 HTTP %d：%s", resp.StatusCode, text)
	}
	res := traeV5ParseSSE(string(raw))
	if res.Err != "" {
		return nil, traeV5ErrKind(200, res.ErrCode, res.Err), fmt.Errorf("Trae v5 上游错误：%s", res.Err)
	}
	msg := map[string]any{"role": "assistant", "content": res.Content}
	if res.Reasoning != "" {
		msg["reasoning_content"] = res.Reasoning
	}
	finish := res.FinishReason
	if finish == "" {
		finish = "stop"
	}
	out := map[string]any{
		"id": "chatcmpl-" + traeRandHex(12), "object": "chat.completion",
		"created": time.Now().Unix(), "model": req.Model,
		"choices": []map[string]any{{"index": 0, "message": msg, "finish_reason": finish}},
	}
	if res.Usage != nil {
		out["usage"] = res.Usage
	}
	b, err := json.Marshal(out)
	return b, "", err
}
