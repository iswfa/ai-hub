package core

// 媒体统一处理（宿主 → hub 的 OpenAI 多模态 messages → 按桥能力分发）。
//
// 职责：
//   - 解析所有消息中的所有 image_url / file 分块（不只看最后一条 user）；
//   - 按适配器声明的 media 能力裁剪（保留最新 N 张图 / N 个文件）、校验大小与类型；
//   - 文本类文件在 hub 层统一抽成文本注入上下文（保留末尾 MaxTextFallbackChars 字）；
//   - 二进制等无法处理的一律进 media.dropped，绝不静默丢弃；
//   - 生成统一 media 回执（响应和日志共用）。
//
// 宿主协议细节见 README「媒体输入统一接口」。

import (
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"walingo-ai-hub/adapters"
)

const (
	mediaPolicyStrict = "strict"
	// 文件类 media 的稳定 reason（宿主/日志按这个分支）。
	mediaDropUnsupportedImage = "unsupported_image"
	mediaDropUnsupportedFile  = "unsupported_file"
	mediaDropTooManyImages    = "too_many_images"
	mediaDropTooManyFiles     = "too_many_files"
	mediaDropImageTooLarge    = "image_too_large"
	mediaDropFileTooLarge     = "file_too_large"
	mediaDropExtractFailed    = "extract_failed"
)

type mediaImageRef struct {
	mi, pi     int
	url        string
	size       int64
	sizeKnown  bool
	dropReason string
}

type mediaFileRef struct {
	mi, pi        int
	name          string
	mime          string
	data          []byte
	isText        bool
	dropReason    string
	replacement   any // 文本兜底时替换分块的内容
	fallbackChars int
	fallbackTrunc bool
}

func mediaDebugf(requestID, format string, args ...any) {
	if strings.TrimSpace(os.Getenv("HUB_MEDIA_DEBUG")) != "1" {
		return
	}
	fmt.Fprintf(os.Stderr, "[hub][media] %s "+format+"\n", append([]any{requestID}, args...)...)
}

func mediaContentParts(content any) ([]any, bool) {
	switch t := content.(type) {
	case []any:
		return t, true
	case []map[string]any:
		out := make([]any, len(t))
		for i := range t {
			out[i] = t[i]
		}
		return out, true
	}
	return nil, false
}

func mediaFirstString(vs ...any) string {
	for _, v := range vs {
		if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

// mediaImagePartURL 取 image 分块的 URL（兼容 image_url 为字符串或 {url} 对象）。
func mediaImagePartURL(pm map[string]any) string {
	switch v := pm["image_url"].(type) {
	case string:
		return strings.TrimSpace(v)
	case map[string]any:
		if s, ok := v["url"].(string); ok {
			return strings.TrimSpace(s)
		}
	}
	return mediaFirstString(pm["url"], pm["image"])
}

func mediaDecodeDataURI(raw string) (mime string, data []byte, err error) {
	if !strings.HasPrefix(raw, "data:") {
		return "", nil, fmt.Errorf("not a data URI")
	}
	comma := strings.Index(raw, ",")
	if comma < 0 {
		return "", nil, fmt.Errorf("data URI 缺少逗号")
	}
	meta := raw[len("data:"):comma]
	payload := raw[comma+1:]
	if i := strings.Index(meta, ";"); i >= 0 {
		mime = meta[:i]
		if !strings.Contains(strings.ToLower(meta[i:]), ";base64") {
			return "", nil, fmt.Errorf("只接受 base64 data URI")
		}
	} else {
		mime = meta
		return "", nil, fmt.Errorf("只接受 base64 data URI")
	}
	clean := strings.Map(func(r rune) rune {
		switch r {
		case '\n', '\r', ' ', '\t':
			return -1
		}
		return r
	}, payload)
	data, err = base64.StdEncoding.DecodeString(clean)
	if err != nil {
		if d2, e2 := base64.RawStdEncoding.DecodeString(strings.TrimRight(clean, "=")); e2 == nil {
			return strings.ToLower(mime), d2, nil
		}
		return "", nil, err
	}
	return strings.ToLower(mime), data, nil
}

// mediaIsTextFile 判断文件是否属于「文本类」。
func mediaIsTextFile(name, mime string) bool {
	m := strings.ToLower(strings.TrimSpace(strings.Split(mime, ";")[0]))
	if strings.HasPrefix(m, "text/") {
		return true
	}
	switch m {
	case "application/json", "application/xml", "application/javascript", "application/x-javascript",
		"application/x-yaml", "application/yaml", "application/x-sh", "application/sql",
		"application/csv", "application/x-ndjson", "application/toml":
		return true
	}
	ext := strings.ToLower(filepath.Ext(name))
	switch ext {
	case ".log", ".txt", ".json", ".md", ".markdown", ".csv", ".tsv", ".xml", ".yaml", ".yml",
		".js", ".mjs", ".cjs", ".ts", ".tsx", ".jsx", ".py", ".html", ".htm", ".css", ".scss",
		".ini", ".conf", ".cfg", ".env", ".sh", ".bat", ".ps1", ".sql", ".go", ".java",
		".c", ".h", ".cpp", ".cs", ".rs", ".toml", ".jsonl", ".ndjson":
		return true
	}
	return false
}

// mediaParseFilePart 解析 file/input_file 分块。
func mediaParseFilePart(pm map[string]any) (name, mime string, data []byte, ok bool) {
	obj := pm
	if f, isMap := pm["file"].(map[string]any); isMap {
		obj = f
	}
	name = mediaFirstString(obj["filename"], obj["name"], pm["filename"], pm["name"])
	mime = mediaFirstString(obj["mime_type"], obj["mimeType"], pm["mime_type"], pm["mimeType"])
	raw := mediaFirstString(obj["file_data"], obj["data"], pm["file_data"], pm["data"])
	if raw == "" {
		return "", "", nil, false
	}
	if strings.HasPrefix(raw, "data:") {
		m, d, err := mediaDecodeDataURI(raw)
		if err != nil {
			return "", "", nil, false
		}
		data = d
		if mime == "" {
			mime = m
		}
	} else {
		clean := strings.Map(func(r rune) rune {
			switch r {
			case '\n', '\r', ' ', '\t':
				return -1
			}
			return r
		}, raw)
		d, err := base64.StdEncoding.DecodeString(clean)
		if err != nil {
			return "", "", nil, false
		}
		data = d
	}
	if name == "" {
		name = "file"
	}
	return name, mime, data, true
}

// prepareMedia 根据模型媒体能力处理一次请求的 messages，返回改写后的 messages 与回执。
// 返回的 *adapters.MediaError 非空时，请求应按该错误拒绝（receipt 里保留 dropped 以便宿主排查）。
func prepareMedia(messages []map[string]any, caps adapters.MediaCapabilities, policy, requestID, bridge string) ([]map[string]any, adapters.MediaReceipt, *adapters.MediaError) {
	receipt := adapters.NewMediaReceipt(requestID)
	if len(messages) == 0 {
		return messages, receipt, nil
	}
	var images []*mediaImageRef
	var files []*mediaFileRef
	partsByMsg := map[int][]any{}

	fail := func(code, msg, stage string, status int) ([]map[string]any, adapters.MediaReceipt, *adapters.MediaError) {
		e := &adapters.MediaError{Code: code, Message: msg, Type: "invalid_request_error", Adapter: bridge, Stage: stage, HTTPStatus: status}
		return messages, receipt, e
	}

	// 1) 解析所有消息里的图片/文件分块。
	for mi, msg := range messages {
		parts, hasParts := mediaContentParts(msg["content"])
		if !hasParts {
			continue
		}
		partsByMsg[mi] = parts
		for pi, part := range parts {
			pm, _ := part.(map[string]any)
			if pm == nil {
				continue
			}
			typ, _ := pm["type"].(string)
			switch typ {
			case "image_url", "input_image", "image":
				raw := mediaImagePartURL(pm)
				if raw == "" {
					return fail("invalid_media_part", "image 分块缺少 url", "parse", 400)
				}
				ref := &mediaImageRef{mi: mi, pi: pi, url: raw}
				if strings.HasPrefix(raw, "data:") {
					_, data, err := mediaDecodeDataURI(raw)
					if err != nil {
						return fail("invalid_media_part", "image data URI 非法（只接受 base64）", "parse", 400)
					}
					ref.size, ref.sizeKnown = int64(len(data)), true
				} else if !strings.HasPrefix(raw, "http://") && !strings.HasPrefix(raw, "https://") {
					return fail("invalid_media_part", "image_url 只支持 data:image base64 或 http(s) URL", "parse", 400)
				}
				images = append(images, ref)
			case "file", "input_file":
				name, mime, data, ok := mediaParseFilePart(pm)
				if !ok {
					return fail("invalid_media_part", "file 分块缺 filename/file_data 或 file_data 不是 base64 data URI", "parse", 400)
				}
				ref := &mediaFileRef{mi: mi, pi: pi, name: name, mime: mime, data: data}
				ref.isText = mediaIsTextFile(name, mime) && utf8.Valid(data) && !strings.ContainsRune(string(data), '\x00')
				files = append(files, ref)
			}
		}
	}
	receipt.Received.Images = len(images)
	receipt.Received.Files = len(files)
	mediaDebugf(requestID, "bridge=%s model caps: images=%v maxImages=%d files=%v maxFiles=%d policy=%s received(images=%d files=%d)",
		bridge, caps.SupportsImages, caps.MaxImages, caps.SupportsFiles, caps.MaxFiles, policy, len(images), len(files))

	// 2) 能力不匹配（模型/桥不支持该模态）：明确报错，不能假装收下后丢掉。
	if len(images) > 0 && !caps.SupportsImages {
		for range images {
			receipt.Dropped = append(receipt.Dropped, adapters.MediaDropped{Kind: "image", Reason: mediaDropUnsupportedImage})
		}
		return fail("unsupported_media", "当前模型不支持 image 输入", "parse", 400)
	}
	if len(files) > 0 && !caps.SupportsFiles {
		for _, f := range files {
			receipt.Dropped = append(receipt.Dropped, adapters.MediaDropped{Kind: "file", Filename: f.name, Reason: mediaDropUnsupportedFile})
		}
		return fail("unsupported_media", "当前模型不支持 file 输入", "parse", 400)
	}

	// 3) 图片：先按大小剔除，再按数量只保留最新 N 张（顺序不变）。
	for _, im := range images {
		if im.sizeKnown && caps.MaxImageBytes > 0 && im.size > caps.MaxImageBytes {
			im.dropReason = mediaDropImageTooLarge
		}
	}
	if caps.MaxImages > 0 {
		keptIdx := make([]int, 0, len(images))
		for i, im := range images {
			if im.dropReason == "" {
				keptIdx = append(keptIdx, i)
			}
		}
		if len(keptIdx) > caps.MaxImages {
			for _, i := range keptIdx[:len(keptIdx)-caps.MaxImages] {
				images[i].dropReason = mediaDropTooManyImages
			}
		}
	}

	// 4) 文件：大小 → 数量（保留最新 N 个）→ 文本抽尾部 / 原生透传 / 二进制丢弃。
	for _, f := range files {
		if caps.MaxFileBytes > 0 && int64(len(f.data)) > caps.MaxFileBytes {
			f.dropReason = mediaDropFileTooLarge
		}
	}
	if caps.MaxFiles > 0 {
		keptIdx := make([]int, 0, len(files))
		for i, f := range files {
			if f.dropReason == "" {
				keptIdx = append(keptIdx, i)
			}
		}
		if len(keptIdx) > caps.MaxFiles {
			for _, i := range keptIdx[:len(keptIdx)-caps.MaxFiles] {
				files[i].dropReason = mediaDropTooManyFiles
			}
		}
	}
	for _, f := range files {
		if f.dropReason != "" {
			continue
		}
		if f.isText && caps.FileTextFallback {
			limit := caps.MaxTextFallbackChars
			text := string(f.data)
			runes := []rune(text)
			trunc := false
			if limit > 0 && len(runes) > limit {
				runes = runes[len(runes)-limit:]
				trunc = true
			}
			kept := string(runes)
			header := fmt.Sprintf("[文件 %s", f.name)
			if trunc {
				header += fmt.Sprintf("（文本提取，仅保留末尾 %d 字）", limit)
			}
			header += "]\n"
			f.replacement = map[string]any{"type": "text", "text": header + kept}
			f.fallbackChars = len(runes)
			f.fallbackTrunc = trunc
			continue
		}
		if caps.SupportsNativeFiles {
			continue // 原生透传 file 分块
		}
		f.dropReason = mediaDropUnsupportedFile
	}

	// 5) 计算回执里的 dropped / textFallback / delivered。
	for i, im := range images {
		if im.dropReason != "" {
			receipt.Dropped = append(receipt.Dropped, adapters.MediaDropped{Kind: "image", Reason: im.dropReason})
			mediaDebugf(requestID, "image #%d dropped: %s", i+1, im.dropReason)
			continue
		}
		receipt.Delivered.Images++
	}
	nativeFiles := 0
	for _, f := range files {
		switch {
		case f.dropReason != "":
			receipt.Dropped = append(receipt.Dropped, adapters.MediaDropped{Kind: "file", Filename: f.name, Reason: f.dropReason})
			mediaDebugf(requestID, "file %s dropped: %s", f.name, f.dropReason)
		case f.replacement != nil:
			receipt.TextFallback = append(receipt.TextFallback, adapters.MediaTextFallback{Filename: f.name, Chars: f.fallbackChars, Truncated: f.fallbackTrunc})
			mediaDebugf(requestID, "file %s -> text fallback chars=%d truncated=%v", f.name, f.fallbackChars, f.fallbackTrunc)
		default:
			nativeFiles++
		}
	}
	receipt.Delivered.Files = nativeFiles

	// 6) strict 策略：任一项未送达（被 drop）即报错。
	if strings.EqualFold(strings.TrimSpace(policy), mediaPolicyStrict) && len(receipt.Dropped) > 0 {
		code, status := "unsupported_media", 400
		for _, d := range receipt.Dropped {
			switch d.Reason {
			case mediaDropImageTooLarge, mediaDropFileTooLarge:
				code, status = "media_too_large", 413
			case mediaDropTooManyImages, mediaDropTooManyFiles:
				if code == "unsupported_media" {
					code, status = "media_count_exceeded", 400
				}
			}
		}
		e := &adapters.MediaError{
			Code: code, Type: "invalid_request_error", Adapter: bridge, Stage: "parse", HTTPStatus: status,
			Message: fmt.Sprintf("media_policy=strict：有 %d 项媒体未能送达模型", len(receipt.Dropped)),
		}
		return messages, receipt, e
	}

	// 7) 改写 messages：删除被 drop 的分块、把文本文件分块替换成提取文本。
	changed := map[int]bool{}
	for _, im := range images {
		if im.dropReason != "" {
			changed[im.mi] = true
		}
	}
	for _, f := range files {
		if f.dropReason != "" || f.replacement != nil {
			changed[f.mi] = true
		}
	}
	if len(changed) == 0 {
		return messages, receipt, nil
	}
	remove := map[[2]int]bool{}
	replace := map[[2]int]any{}
	for _, im := range images {
		if im.dropReason != "" {
			remove[[2]int{im.mi, im.pi}] = true
		}
	}
	for _, f := range files {
		if f.dropReason != "" {
			remove[[2]int{f.mi, f.pi}] = true
		}
		if f.replacement != nil {
			replace[[2]int{f.mi, f.pi}] = f.replacement
		}
	}
	out := make([]map[string]any, len(messages))
	copy(out, messages)
	for mi := range changed {
		parts := partsByMsg[mi]
		newParts := make([]any, 0, len(parts))
		for pi, part := range parts {
			key := [2]int{mi, pi}
			if remove[key] {
				continue
			}
			if rep, ok := replace[key]; ok {
				newParts = append(newParts, rep)
				continue
			}
			newParts = append(newParts, part)
		}
		if len(newParts) == 0 {
			newParts = append(newParts, map[string]any{"type": "text", "text": ""})
		}
		cp := make(map[string]any, len(messages[mi]))
		for k, v := range messages[mi] {
			cp[k] = v
		}
		cp["content"] = newParts
		out[mi] = cp
	}
	return out, receipt, nil
}
