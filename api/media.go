package api

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"walingo-ai-hub/adapters"
)

// newAPIRequestID 生成请求 ID（req-<16 hex>）；同时作为 X-Request-Id 与 media.requestId。
func newAPIRequestID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "req-0"
	}
	return "req-" + hex.EncodeToString(b)
}

// mediaErrorResponse 生成媒体错误的稳定 JSON（code/message/type + 适配器/媒体名/阶段 + media 回执）。
func mediaErrorResponse(me *adapters.MediaError, receipt adapters.MediaReceipt) map[string]any {
	typ := me.Type
	if typ == "" {
		typ = "invalid_request_error"
	}
	e := map[string]any{
		"code":    me.Code,
		"message": me.Message,
		"type":    typ,
		"media":   receipt,
	}
	if me.Adapter != "" {
		e["adapter"] = me.Adapter
	}
	if me.Media != "" {
		e["filename"] = me.Media
	}
	if me.Stage != "" {
		e["stage"] = me.Stage
	}
	return map[string]any{"error": e}
}

// injectMediaReceipt 往适配器返回的 OpenAI JSON 顶层加 media 字段（保持 choices 等原样），
// 用 RawMessage 避免重编码改变数值精度。
func injectMediaReceipt(out []byte, receipt adapters.MediaReceipt) []byte {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(out, &obj); err != nil || obj == nil {
		return out
	}
	mb, err := json.Marshal(receipt)
	if err != nil {
		return out
	}
	obj["media"] = mb
	b, err := json.Marshal(obj)
	if err != nil {
		return out
	}
	return b
}

// sanitizeReceiptForLog 日志里文件名只留前 80 字符（不记录正文/base64）。
func sanitizeReceiptForLog(rc adapters.MediaReceipt) adapters.MediaReceipt {
	out := rc
	out.TextFallback = make([]adapters.MediaTextFallback, 0, len(rc.TextFallback))
	for _, f := range rc.TextFallback {
		f.Filename = truncateName(f.Filename)
		out.TextFallback = append(out.TextFallback, f)
	}
	out.Dropped = make([]adapters.MediaDropped, 0, len(rc.Dropped))
	for _, d := range rc.Dropped {
		d.Filename = truncateName(d.Filename)
		out.Dropped = append(out.Dropped, d)
	}
	out.Errors = make([]adapters.MediaIssue, 0, len(rc.Errors))
	for _, e := range rc.Errors {
		e.Filename = truncateName(e.Filename)
		out.Errors = append(out.Errors, e)
	}
	return out
}

func truncateName(s string) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) > 80 {
		return string(r[:80])
	}
	return s
}

// logMediaRequest 每次 /v1/chat/completions 输出一行结构化日志（stderr）：
// 媒体到没到、在哪一步失败、延迟多少；不含 base64/文件正文/密钥。
func logMediaRequest(requestID, bridge, model string, stream bool, policy string, receipt adapters.MediaReceipt, stage, errCode, errMsg string, latency time.Duration) {
	line := map[string]any{
		"ts":        time.Now().Format(time.RFC3339),
		"requestId": requestID,
		"bridge":    bridge,
		"model":     model,
		"stream":    stream,
		"received":  receipt.Received,
		"delivered": receipt.Delivered,
		"dropped":   sanitizeReceiptForLog(receipt).Dropped,
		"latencyMs": latency.Milliseconds(),
	}
	if policy != "" {
		line["mediaPolicy"] = policy
	}
	if len(receipt.TextFallback) > 0 {
		line["textFallback"] = sanitizeReceiptForLog(receipt).TextFallback
	}
	if stage != "" {
		line["stage"] = stage
	}
	if errCode != "" {
		line["errorCode"] = errCode
	}
	if errMsg != "" {
		line["errorMessage"] = truncateName(errMsg)
	}
	b, err := json.Marshal(line)
	if err != nil {
		return
	}
	fmt.Fprintln(os.Stderr, string(b))
}

// modelBridgePrefix 从模型 id（如 "doubao/auto"）取桥名；无前缀时返回 "auto"（日志展示用）。
func modelBridgePrefix(model string) string {
	if i := strings.Index(model, "/"); i > 0 {
		return model[:i]
	}
	return "auto"
}
