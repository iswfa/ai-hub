package adapters

// Trae agent-v3 图片上传（照 DSH dsh-connect-trae 的 agent-v3 实现）：
//   - 当前请求里的图片（按消息顺序）全部上传成资源 id；
//   - 上传链：POST /api/ide/v1/get_resource_upload_url → PUT 资源地址（带 CRC32）→
//     POST /api/ide/v1/commit_resource_upload_result（取 override_resource_id）；
//   - 上传后的 image_id 放进 create_agent_task 的 query / user_input.messages；
//   - 提示词里每个图片位置写成 [Image #N]，编号与上传顺序一致。
// 只读/正常对话的一部分：每张都真实上传（不像 DSH 插件只传当前轮，hub 需要把历史图也送达）。

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"io"
	"net/http"
	"strings"
)

const (
	traeAgentV3UploadURLPath    = "/api/ide/v1/get_resource_upload_url"
	traeAgentV3UploadCommitPath = "/api/ide/v1/commit_resource_upload_result"
	traeImageMaxBytes           = 8 << 20
	traeImagesTotalMaxBytes     = 20 << 20
	traeImageMaxCount           = 50
)

type traeImageInput struct {
	mime string
	ext  string
	data []byte
}

func traeMediaErr(code, media, stage, msg string, status int) *MediaError {
	if status == 0 {
		status = 502
	}
	typ := "upstream_error"
	if status == 400 || status == 413 {
		typ = "invalid_request_error"
	}
	return &MediaError{
		Code: code, Type: typ, HTTPStatus: status, Adapter: "trae",
		Media: media, Stage: stage, Message: msg,
	}
}

func traeImageMimeExt(mime string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(mime)) {
	case "image/png":
		return "png", true
	case "image/jpeg", "image/jpg":
		return "jpg", true
	case "image/webp":
		return "webp", true
	case "image/gif":
		return "gif", true
	}
	return "", false
}

func traeSniffImageMime(data []byte) string {
	if len(data) >= 8 && data[0] == 0x89 && data[1] == 0x50 && data[2] == 0x4E && data[3] == 0x47 {
		return "image/png"
	}
	if len(data) >= 3 && data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF {
		return "image/jpeg"
	}
	if len(data) >= 12 && string(data[8:12]) == "WEBP" {
		return "image/webp"
	}
	if len(data) >= 6 && string(data[0:6]) == "GIF87a" || len(data) >= 6 && string(data[0:6]) == "GIF89a" {
		return "image/gif"
	}
	return ""
}

func traeDecodeDataURL(raw string) (string, []byte, error) {
	if !strings.HasPrefix(raw, "data:") {
		return "", nil, fmt.Errorf("not a data URL")
	}
	comma := strings.Index(raw, ",")
	if comma < 0 {
		return "", nil, fmt.Errorf("data URL 缺逗号")
	}
	meta := raw[len("data:"):comma]
	payload := raw[comma+1:]
	if !strings.Contains(strings.ToLower(meta), ";base64") {
		return "", nil, fmt.Errorf("只接受 base64 data URL")
	}
	mime := meta
	if i := strings.Index(mime, ";"); i >= 0 {
		mime = mime[:i]
	}
	clean := strings.Map(func(r rune) rune {
		switch r {
		case '\n', '\r', ' ', '\t':
			return -1
		}
		return r
	}, payload)
	data, err := base64.StdEncoding.DecodeString(clean)
	if err != nil {
		if d2, e2 := base64.RawStdEncoding.DecodeString(strings.TrimRight(clean, "=")); e2 == nil {
			return strings.ToLower(mime), d2, nil
		}
		return "", nil, err
	}
	return strings.ToLower(mime), data, nil
}

func traeDownloadImage(ctx context.Context, client *http.Client, rawURL, name string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, traeMediaErr("media_upload_failed", name, "upload", "图片 URL 非法："+err.Error(), 502)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, traeMediaErr("media_upload_failed", name, "upload", "下载图片失败："+err.Error(), 502)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, traeMediaErr("media_upload_failed", name, "upload", fmt.Sprintf("下载图片 HTTP %d", resp.StatusCode), 502)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, traeImageMaxBytes+1))
	if err != nil {
		return nil, traeMediaErr("media_upload_failed", name, "upload", "读取图片失败："+err.Error(), 502)
	}
	if len(data) > traeImageMaxBytes {
		return nil, traeMediaErr("media_too_large", name, "upload", "Trae 单张图片超过 8MB 上限", 413)
	}
	if len(data) == 0 {
		return nil, traeMediaErr("invalid_media_part", name, "parse", "图片内容为空", 400)
	}
	return data, nil
}

// traeCollectImageInputs 按消息顺序收集全部图片（data URL 或 http(s) URL 都接受），
// 做 MIME 嗅探与单张/总大小校验。顺序必须与 traeFlattenMessages 的 [Image #N] 编号一致。
func traeCollectImageInputs(ctx context.Context, client *http.Client, messages []map[string]any) ([]traeImageInput, error) {
	var out []traeImageInput
	total := 0
	idx := 0
	for _, msg := range messages {
		for _, part := range traeContentParts(msg["content"]) {
			rawURL, isImg := mediaImagePartURL(part)
			if !isImg {
				continue
			}
			idx++
			name := fmt.Sprintf("image-%d", idx)
			if rawURL == "" {
				return nil, traeMediaErr("invalid_media_part", name, "parse", "Trae 图片分块缺少 url", 400)
			}
			if idx > traeImageMaxCount {
				return nil, traeMediaErr("media_count_exceeded", name, "parse", fmt.Sprintf("Trae 单次最多 %d 张图片", traeImageMaxCount), 400)
			}
			var data []byte
			switch {
			case strings.HasPrefix(rawURL, "data:"):
				_, d, err := traeDecodeDataURL(rawURL)
				if err != nil {
					return nil, traeMediaErr("invalid_media_part", name, "parse", "Trae 图片 data URL 非法："+err.Error(), 400)
				}
				data = d
			case strings.HasPrefix(rawURL, "http://") || strings.HasPrefix(rawURL, "https://"):
				d, err := traeDownloadImage(ctx, client, rawURL, name)
				if err != nil {
					return nil, err
				}
				data = d
			default:
				return nil, traeMediaErr("invalid_media_part", name, "parse", "Trae 图片只支持 data: base64 或 http(s) URL", 400)
			}
			mime := traeSniffImageMime(data)
			ext, ok := traeImageMimeExt(mime)
			if !ok {
				return nil, traeMediaErr("media_upload_failed", name, "upload", "Trae 只支持 png/jpeg/webp/gif 图片", 400)
			}
			if len(data) > traeImageMaxBytes {
				return nil, traeMediaErr("media_too_large", name, "upload", "Trae 单张图片超过 8MB 上限", 413)
			}
			total += len(data)
			if total > traeImagesTotalMaxBytes {
				return nil, traeMediaErr("media_too_large", name, "upload", "Trae 单次请求图片总大小超过 20MB 上限", 413)
			}
			out = append(out, traeImageInput{mime: mime, ext: ext, data: data})
		}
	}
	return out, nil
}

func traeUnwrapEnvelope(v any) map[string]any {
	cur := traeRecord(v)
	for _, k := range []string{"Result", "result", "data", "Data"} {
		if cur == nil {
			break
		}
		if next := traeRecord(cur[k]); next != nil {
			cur = next
		}
	}
	if cur == nil {
		return map[string]any{}
	}
	return cur
}

func traeFirstStoreInfo(info map[string]any) map[string]any {
	for _, k := range []string{"store_infos", "storeInfos"} {
		arr, _ := info[k].([]any)
		for _, e := range arr {
			if m := traeRecord(e); m != nil {
				return m
			}
		}
	}
	return nil
}

func traeFirstUploadHost(v any) string {
	switch t := v.(type) {
	case string:
		return strings.TrimSpace(t)
	case []any:
		for _, e := range t {
			if h := traeFirstUploadHost(e); h != "" {
				return h
			}
		}
	case map[string]any:
		for _, k := range []string{"host", "url", "upload_host", "domain"} {
			if h := traeStr(t[k]); h != "" {
				return strings.TrimSpace(h)
			}
		}
	}
	return ""
}

func traeOverrideResourceID(v any) string {
	switch t := v.(type) {
	case map[string]any:
		for _, k := range []string{"override_resource_id", "overrideResourceId"} {
			if s := strings.TrimSpace(traeStr(t[k])); s != "" {
				return s
			}
		}
		for _, e := range t {
			if s := traeOverrideResourceID(e); s != "" {
				return s
			}
		}
	case []any:
		for _, e := range t {
			if s := traeOverrideResourceID(e); s != "" {
				return s
			}
		}
	}
	return ""
}

func traeFieldStr(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s := strings.TrimSpace(traeStr(m[k])); s != "" {
			return s
		}
	}
	return ""
}

// traePostJSON 用给定头 POST JSON，返回解析后的对象与 HTTP 状态。
func (t *Trae) traePostJSON(ctx context.Context, url string, headers map[string]string, payload any) (map[string]any, int, error) {
	b, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(b))
	if err != nil {
		return nil, 0, err
	}
	traeApplyHeaders(req, headers)
	resp, err := t.client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	var doc map[string]any
	_ = json.Unmarshal(raw, &doc)
	return doc, resp.StatusCode, nil
}

// uploadAgentV3Image 上传一张图片，返回 agent-v3 可用的 image_id。
func (t *Trae) uploadAgentV3Image(ctx context.Context, c *traeCredential, ident traeIdentity, img traeImageInput, name string) (string, error) {
	headers := traeModelDetailHeaders(c, ident)
	headers["Accept"] = "application/json"
	fail := func(status int, msg string) (string, error) {
		return "", traeMediaErr("media_upload_failed", name, "upload", msg, status)
	}
	doc, status, err := t.traePostJSON(ctx, traeCN.chat+traeAgentV3UploadURLPath, headers,
		map[string]any{"targets": []string{name}, "biz_type": "image"})
	if err != nil {
		return fail(502, "Trae 图片上传地址请求失败："+err.Error())
	}
	if status >= 400 {
		return fail(502, fmt.Sprintf("Trae 图片上传地址请求失败（HTTP %d）", status))
	}
	info := traeUnwrapEnvelope(doc)
	store := traeFirstStoreInfo(info)
	if store == nil {
		return fail(502, "Trae 图片上传地址响应缺少 store_infos")
	}
	storeURI := traeFieldStr(store, "store_uri", "storeUri")
	auth := traeFieldStr(store, "auth", "Authorization")
	sessionKey := traeFieldStr(info, "session_key", "sessionKey")
	override := traeFieldStr(store, "override_resource_id", "overrideResourceId")
	if override == "" {
		override = traeOverrideResourceID(info)
	}
	if storeURI == "" {
		return fail(502, "Trae 图片上传地址响应缺少 store_uri")
	}
	putURL := storeURI
	if !strings.HasPrefix(putURL, "http://") && !strings.HasPrefix(putURL, "https://") {
		host := traeFirstUploadHost(info["upload_hosts"])
		if host == "" {
			host = traeFirstUploadHost(info["uploadHosts"])
		}
		if host == "" {
			return fail(502, "Trae 图片上传地址响应缺少 upload_hosts")
		}
		if !strings.Contains(host, "://") {
			host = "https://" + host
		}
		putURL = strings.TrimRight(host, "/") + "/" + strings.TrimLeft(storeURI, "/")
	}
	putReq, err := http.NewRequestWithContext(ctx, http.MethodPut, putURL, bytes.NewReader(img.data))
	if err != nil {
		return fail(502, "Trae 图片上传 PUT 构造失败："+err.Error())
	}
	putReq.Header.Set("Authorization", auth)
	putReq.Header.Set("Content-CRC32", fmt.Sprintf("%08x", crc32.ChecksumIEEE(img.data)))
	putReq.Header.Set("Content-Type", img.mime)
	putResp, err := t.client.Do(putReq)
	if err != nil {
		return fail(502, "Trae 图片上传失败："+err.Error())
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(putResp.Body, 1<<20))
	putResp.Body.Close()
	if putResp.StatusCode >= 400 {
		return fail(502, fmt.Sprintf("Trae 图片上传失败（HTTP %d）", putResp.StatusCode))
	}
	imageID := override
	if imageID == "" {
		imageID = storeURI
	}
	// commit 是拿到最终 resource id 的第二步；失败不致命（照 DSH 插件：仍用 storeUri/override）。
	if cdoc, cstatus, cerr := t.traePostJSON(ctx, traeCN.chat+traeAgentV3UploadCommitPath, headers, map[string]any{
		"oids": []string{storeURI}, "success_oids": []string{storeURI}, "session_key": sessionKey, "biz_type": "image",
	}); cerr == nil && cstatus < 400 {
		if id := traeOverrideResourceID(cdoc); id != "" {
			imageID = id
		}
	}
	return imageID, nil
}

// traePrepareImages 上传本次对话里的全部图片，返回按 [Image #N] 顺序的 image_id 列表。
func (t *Trae) traePrepareImages(ctx context.Context, c *traeCredential, ident traeIdentity, messages []map[string]any) ([]string, error) {
	imgs, err := traeCollectImageInputs(ctx, t.client, messages)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(imgs))
	for i, img := range imgs {
		name := fmt.Sprintf("image-%d.%s", i+1, img.ext)
		id, err := t.uploadAgentV3Image(ctx, c, ident, img, name)
		if err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, nil
}
