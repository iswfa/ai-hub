package core

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"walingo-ai-hub/adapters"
)

// newMediaRequestID 生成一次请求的 requestId（req-<16 hex>）。
func newMediaRequestID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "req-0"
	}
	return "req-" + hex.EncodeToString(b)
}

func mediaPartIsImage(pm map[string]any) bool {
	switch pm["type"] {
	case "image_url", "input_image", "image":
		return true
	}
	return false
}

func mediaPartIsFile(pm map[string]any) bool {
	switch pm["type"] {
	case "file", "input_file":
		return true
	}
	return false
}

// messagesHaveMedia 判断消息里有没有图片/文件分块（用于决定是否预热模型目录）。
func messagesHaveMedia(messages []map[string]any) bool {
	for _, msg := range messages {
		parts, ok := mediaContentParts(msg["content"])
		if !ok {
			continue
		}
		for _, p := range parts {
			if pm, ok := p.(map[string]any); ok && (mediaPartIsImage(pm) || mediaPartIsFile(pm)) {
				return true
			}
		}
	}
	return false
}

// mediaAdapterError 把「带媒体的请求在适配器/上游失败」规范化成稳定媒体错误：
//   - 适配器已给出 *adapters.MediaError（如豆包上传失败）：保留 code/adapter/media/stage；
//   - 否则归为 adapter_media_error（阶段 provider），消息里带适配器名与原始错误。
//
// 同时把回执的 delivered 清零并记一条 errors（模型并没有收到）。
func mediaAdapterError(err error, receipt *adapters.MediaReceipt, bridge string) error {
	if receipt != nil {
		receipt.Delivered = adapters.MediaCounts{}
	}
	var me *adapters.MediaError
	if errors.As(err, &me) {
		cp := *me
		if cp.Adapter == "" {
			cp.Adapter = bridge
		}
		if cp.HTTPStatus == 0 {
			cp.HTTPStatus = 502
		}
		if cp.Type == "" {
			cp.Type = "upstream_error"
		}
		if cp.Message == "" {
			cp.Message = err.Error()
		}
		if cp.Stage == "" {
			cp.Stage = "provider"
		}
		if receipt != nil {
			receipt.Errors = append(receipt.Errors, adapters.MediaIssue{
				Kind: "media", Filename: cp.Media, Stage: cp.Stage, Message: cp.Message,
			})
		}
		return &cp
	}
	msg := fmt.Sprintf("%s 处理媒体失败（阶段 provider）：%s", bridge, err.Error())
	issue := adapters.MediaIssue{Kind: "media", Stage: "provider", Message: msg}
	if receipt != nil {
		// 带一个媒体名方便定位：优先取回执里第一个未丢弃的媒体。
		for _, d := range receipt.Dropped {
			if d.Filename != "" {
				issue.Filename = d.Filename
				break
			}
		}
		receipt.Errors = append(receipt.Errors, issue)
	}
	return &adapters.MediaError{
		Code: "adapter_media_error", Type: "upstream_error", HTTPStatus: 502,
		Adapter: bridge, Media: issue.Filename, Stage: "provider", Message: msg, Err: err,
	}
}

// truncateMediaName 日志里文件名只留前 80 个字符（规范：允许文件名截断，不记正文）。
func truncateMediaName(name string) string {
	name = strings.TrimSpace(name)
	runes := []rune(name)
	if len(runes) > 80 {
		return string(runes[:80])
	}
	return name
}
