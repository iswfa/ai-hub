package adapters

// Loomy 图片输入（照 DSH dsh-connect-loomy-pro 与 loomy-upstream.md §4.6）：
//   - 上游只接受 image_url + data: base64；远程 http(s) URL 会卡 ~92s 才 400；
//   - 所以 hub 在发之前把 http(s) 图片下载并转成 data URL（客户端上限 10MB）；
//   - data URL 原样透传；超过 10MB 报 media_too_large；下载失败报 media_upload_failed。

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"strings"
)

const loomyImageMaxBytes = 10 << 20

func loomyMediaErr(code, name, stage, msg string, status int) *MediaError {
	if status == 0 {
		status = 502
	}
	typ := "upstream_error"
	if status == 400 || status == 413 {
		typ = "invalid_request_error"
	}
	return &MediaError{Code: code, Type: typ, HTTPStatus: status, Adapter: "loomy", Media: name, Stage: stage, Message: msg}
}

// loomyInlineImageURLs 把消息里 http(s) 的 image_url 下载并转成 data URL。
// 其它消息/分块原样保留（不修改入参 map）。
func loomyInlineImageURLs(ctx context.Context, client *http.Client, messages []map[string]any) ([]map[string]any, error) {
	out := make([]map[string]any, 0, len(messages))
	for _, msg := range messages {
		rawParts, isArr := msg["content"].([]any)
		if !isArr {
			out = append(out, msg)
			continue
		}
		changed := false
		newParts := make([]any, 0, len(rawParts))
		for _, part := range rawParts {
			pm, ok := part.(map[string]any)
			if !ok {
				newParts = append(newParts, part)
				continue
			}
			url, isImg := mediaImagePartURL(pm)
			if !isImg || url == "" || strings.HasPrefix(url, "data:") {
				newParts = append(newParts, part)
				continue
			}
			if !strings.HasPrefix(url, "http://") && !strings.HasPrefix(url, "https://") {
				newParts = append(newParts, part)
				continue
			}
			data, mime, err := loomyDownloadImage(ctx, client, url)
			if err != nil {
				return nil, err
			}
			dataURI := "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data)
			np := make(map[string]any, len(pm))
			for k, v := range pm {
				np[k] = v
			}
			if obj, ok := pm["image_url"].(map[string]any); ok {
				nu := make(map[string]any, len(obj))
				for k, v := range obj {
					nu[k] = v
				}
				nu["url"] = dataURI
				np["image_url"] = nu
			} else {
				np["image_url"] = map[string]any{"url": dataURI}
			}
			newParts = append(newParts, np)
			changed = true
		}
		if !changed {
			out = append(out, msg)
			continue
		}
		cp := make(map[string]any, len(msg))
		for k, v := range msg {
			cp[k] = v
		}
		cp["content"] = newParts
		out = append(out, cp)
	}
	return out, nil
}

// loomyDownloadImage 下载远程图片并检查 10MB 上限（客户端上限同源）。
func loomyDownloadImage(ctx context.Context, client *http.Client, rawURL string) ([]byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, "", loomyMediaErr("media_upload_failed", "image", "upload", "Loomy 图片 URL 非法："+err.Error(), 502)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", loomyMediaErr("media_upload_failed", "image", "upload", "Loomy 下载图片失败："+err.Error(), 502)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", loomyMediaErr("media_upload_failed", "image", "upload", fmt.Sprintf("Loomy 下载图片 HTTP %d", resp.StatusCode), 502)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, loomyImageMaxBytes+1))
	if err != nil {
		return nil, "", loomyMediaErr("media_upload_failed", "image", "upload", "Loomy 读图片失败："+err.Error(), 502)
	}
	if len(data) > loomyImageMaxBytes {
		return nil, "", loomyMediaErr("media_too_large", "image", "upload", "Loomy 单张图片超过 10MB 上限", 413)
	}
	if len(data) == 0 {
		return nil, "", loomyMediaErr("invalid_media_part", "image", "parse", "图片内容为空", 400)
	}
	mime := strings.ToLower(strings.TrimSpace(strings.Split(resp.Header.Get("Content-Type"), ";")[0]))
	if !strings.HasPrefix(mime, "image/") {
		mime = traeSniffImageMime(data) // 同一种按字节嗅探（PNG/JPEG/WebP/GIF）
	}
	if mime == "" {
		mime = "image/png"
	}
	return data, mime, nil
}
