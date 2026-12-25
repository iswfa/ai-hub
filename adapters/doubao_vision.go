package adapters

// 读图（OpenAI 多模态 messages -> 豆包附件块）。
//
// 对齐 DSH doubao-plus 的约束：豆包对话端点没有 base64 / 远程 URL 图片通道，图片必须
// 先上传成对象存储资源，再以 image.uri 下发；DSH 走官方页面拖动上传，hub 这里用
// doubaolib 的 UploadImage（prepare_upload / imagex / commit）拿到 resource uri 后由
// ChatRequest.Images 带出。只有最新一条 user 消息里的图片生效。

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"walingo-ai-hub/doubaolib/doubao"
)

const (
	doubaoMaxImageBytes = 24 * 1024 * 1024
	doubaoMaxImages     = 6
)

// collectDoubaoImages 只取最新一条 user 消息里的 image_url（OpenAI 形状）。
// data:base64 URI 和 http(s) URL 都支持；其余消息里的历史图片不重复上传（同 DSH）。
func (d *DoubaoNative) collectDoubaoImages(ctx context.Context, messages []map[string]any) ([]doubao.ImageAttachment, error) {
	for i := len(messages) - 1; i >= 0; i-- {
		role, _ := messages[i]["role"].(string)
		if role != "user" {
			continue
		}
		parts := doubaoContentParts(messages[i]["content"])
		var out []doubao.ImageAttachment
		for _, part := range parts {
			url := doubaoImagePartURL(part)
			if url == "" {
				continue
			}
			if len(out) >= doubaoMaxImages {
				return nil, fmt.Errorf("一次最多 %d 张图片", doubaoMaxImages)
			}
			img, err := doubaoLoadImage(ctx, url)
			if err != nil {
				return nil, err
			}
			img.Name = fmt.Sprintf("image-%d.%s", len(out)+1, doubaoImageExt(img.Format))
			out = append(out, img)
		}
		return out, nil
	}
	return nil, nil
}

func doubaoContentParts(content any) []any {
	switch t := content.(type) {
	case []any:
		return t
	case []map[string]any:
		out := make([]any, len(t))
		for i := range t {
			out[i] = t[i]
		}
		return out
	}
	return nil
}

func doubaoImagePartURL(part any) string {
	m, ok := part.(map[string]any)
	if !ok {
		return ""
	}
	typ, _ := m["type"].(string)
	switch typ {
	case "image_url", "input_image", "image":
		switch v := m["image_url"].(type) {
		case string:
			return strings.TrimSpace(v)
		case map[string]any:
			if s, ok := v["url"].(string); ok {
				return strings.TrimSpace(s)
			}
		}
		if v, ok := m["url"].(string); ok {
			return strings.TrimSpace(v)
		}
		if v, ok := m["image"].(string); ok {
			return strings.TrimSpace(v)
		}
		if v, ok := m["image"].(map[string]any); ok {
			if s, ok := v["url"].(string); ok {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}

func doubaoLoadImage(ctx context.Context, src string) (doubao.ImageAttachment, error) {
	if strings.HasPrefix(src, "data:") {
		comma := strings.Index(src, ",")
		if comma < 0 {
			return doubao.ImageAttachment{}, fmt.Errorf("图片 data URI 非法")
		}
		meta := src[len("data:"):comma]
		payload := src[comma+1:]
		// 只接受 base64；非 base64 的 data URI 极少见。
		if !strings.Contains(strings.ToLower(meta), ";base64") {
			return doubao.ImageAttachment{}, fmt.Errorf("图片 data URI 需要 base64")
		}
		data, err := base64.StdEncoding.DecodeString(strings.Map(func(r rune) rune {
			if r == '\n' || r == '\r' || r == ' ' || r == '\t' {
				return -1
			}
			return r
		}, payload))
		if err != nil {
			return doubao.ImageAttachment{}, fmt.Errorf("图片 base64 解码失败: %w", err)
		}
		return doubaoImageFromBytes(strings.Split(meta, ";")[0], data)
	}
	u, err := url.Parse(src)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return doubao.ImageAttachment{}, fmt.Errorf("不支持的图片地址（只支持 data:image 或 http/https）")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, src, nil)
	if err != nil {
		return doubao.ImageAttachment{}, err
	}
	hc := &http.Client{Timeout: 30 * time.Second}
	resp, err := hc.Do(req)
	if err != nil {
		return doubao.ImageAttachment{}, fmt.Errorf("下载图片失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return doubao.ImageAttachment{}, fmt.Errorf("下载图片 HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, doubaoMaxImageBytes+1))
	if err != nil {
		return doubao.ImageAttachment{}, fmt.Errorf("读图片失败: %w", err)
	}
	if len(data) > doubaoMaxImageBytes {
		return doubao.ImageAttachment{}, fmt.Errorf("图片超过 %d MB 上限", doubaoMaxImageBytes/1024/1024)
	}
	ct := resp.Header.Get("Content-Type")
	if ct == "" {
		ct = mime.TypeByExtension(path.Ext(u.Path))
	}
	return doubaoImageFromBytes(ct, data)
}

func doubaoImageFromBytes(mimeType string, data []byte) (doubao.ImageAttachment, error) {
	if len(data) == 0 {
		return doubao.ImageAttachment{}, fmt.Errorf("图片为空")
	}
	if len(data) > doubaoMaxImageBytes {
		return doubao.ImageAttachment{}, fmt.Errorf("图片超过 %d MB 上限", doubaoMaxImageBytes/1024/1024)
	}
	mimeType = strings.ToLower(strings.TrimSpace(strings.Split(mimeType, ";")[0]))
	format := ""
	if mimeType != "" {
		if f, _, err := mime.ParseMediaType(mimeType); err == nil {
			format = strings.TrimPrefix(f, "image/")
		}
	}
	if format == "" {
		format = "png"
	}
	if format == "jpg" {
		format = "jpeg"
	}
	img := doubao.ImageAttachment{Data: data, Format: format}
	if cfg, _, err := image.DecodeConfig(bytes.NewReader(data)); err == nil {
		img.Width, img.Height = cfg.Width, cfg.Height
	}
	return img, nil
}

func doubaoImageExt(format string) string {
	switch strings.ToLower(format) {
	case "jpeg", "jpg":
		return "jpg"
	case "png":
		return "png"
	case "gif":
		return "gif"
	case "webp":
		return "webp"
	}
	return "png"
}
