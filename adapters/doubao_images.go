package adapters

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"walingo-ai-hub/doubaolib/doubao"
)

// GenerateImage 实现 OpenAI Images 形状的豆包生图（对齐 DSH doubao-plus 的
// /v1/images/generations 与 hub 里 doubaolib/server/images.go 的既有链路）：
// 豆包没有独立文生图 REST，走「图像生成」技能（skill_type=3）的普通对话，
// 上游以 creation_block 回传图片 URL。
func (d *DoubaoNative) GenerateImage(ctx context.Context, in ImageRequest) (map[string]any, error) {
	prompt := strings.TrimSpace(in.Prompt)
	if prompt == "" {
		return nil, fmt.Errorf("prompt 不能为空")
	}
	n := in.N
	if n <= 0 {
		n = 1
	}
	if n > 8 {
		n = 8
	}
	d.mu.RLock()
	st, client := d.store, d.client
	d.mu.RUnlock()
	if st == nil || client == nil {
		return nil, fmt.Errorf("豆包桥未就绪")
	}
	upReq := doubao.ChatRequest{
		Text:       doubaoImageSkillPrompt(prompt, in.Style, in.Size),
		ThinkLevel: doubao.ThinkOff,
		SkillID:    doubao.SkillImageGen,
	}
	seen := map[string]bool{}
	var urls []string
	exclude := map[string]bool{}
	var lastErr error
	for attempt := 0; attempt < 8; attempt++ {
		acct := d.pickAccount(exclude)
		if acct == nil {
			break
		}
		exclude[acct.ID] = true
		var local []string
		err := client.ChatStream(ctx, acct, upReq, func(ch doubao.CompletionChunk) error {
			if ch.ErrorCode != 0 {
				return fmt.Errorf("豆包上游错误 %d: %s", ch.ErrorCode, ch.ErrorMsg)
			}
			for _, cr := range ch.Creations {
				if cr.URL == "" || seen[cr.ID] {
					continue
				}
				seen[cr.ID] = true
				local = append(local, cr.URL)
			}
			return nil
		})
		if len(local) > 0 {
			urls = append(urls, local...)
			st.MarkAccountResult(acct.ID, true, "")
			break
		}
		lastErr = err
		if err != nil {
			st.MarkAccountResult(acct.ID, false, err.Error())
		}
	}
	if len(urls) == 0 {
		if lastErr == nil {
			lastErr = fmt.Errorf("上游未返回图片（该账号可能无图像生成权限，或提示词未触发图像技能）")
		}
		return nil, lastErr
	}
	if len(urls) > n {
		urls = urls[:n]
	}
	data := make([]map[string]any, 0, len(urls))
	for i, u := range urls {
		// 下载一次：b64_json 与本地落盘都用它（DSH 也是把生图落盘）。
		b, _, ferr := doubao.FetchImage(ctx, u)
		if in.ResponseFormat == "b64_json" {
			if ferr == nil && len(b) > 0 {
				data = append(data, map[string]any{"b64_json": base64.StdEncoding.EncodeToString(b)})
				if p := d.saveGeneratedImage(b, i, u); p != "" {
					data[len(data)-1]["path"] = p
				}
				continue
			}
		}
		item := map[string]any{"url": u}
		if ferr == nil && len(b) > 0 {
			if p := d.saveGeneratedImage(b, i, u); p != "" {
				item["path"] = p
			}
		}
		data = append(data, item)
	}
	return map[string]any{"created": time.Now().Unix(), "data": data}, nil
}

func (d *DoubaoNative) imagesDir() string {
	if v := strings.TrimSpace(os.Getenv("HUB_DOUBAO_IMAGES_DIR")); v != "" {
		return v
	}
	return filepath.Join(filepath.Dir(d.stateFile()), "doubao-images")
}

// saveGeneratedImage 把生成的图片保存到数据目录（参考 DSH 的 ~/.dsh/doubao-images）。
func (d *DoubaoNative) saveGeneratedImage(data []byte, idx int, src string) string {
	if len(data) == 0 {
		return ""
	}
	ext := ".png"
	if u, err := url.Parse(src); err == nil {
		switch strings.ToLower(path.Ext(u.Path)) {
		case ".png", ".jpg", ".jpeg", ".webp", ".gif":
			ext = strings.ToLower(path.Ext(u.Path))
		}
	}
	dir := d.imagesDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return ""
	}
	name := fmt.Sprintf("%s-%d%s", time.Now().Format("20060102-150405"), idx+1, ext)
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, data, 0o644); err != nil {
		return ""
	}
	return p
}

// doubaoImageSkillPrompt 套用桌面端「图像生成」技能默认模板。
func doubaoImageSkillPrompt(prompt, style, size string) string {
	slot := strings.TrimSpace(style)
	if slot == "" {
		slot = doubaoRatioFromSize(size)
	}
	if slot == "" {
		return "生成一张图片: " + prompt
	}
	return "生成一张图片: " + slot + " " + prompt
}

// doubaoRatioFromSize 把 OpenAI size 映射为豆包支持的宽高比。
func doubaoRatioFromSize(size string) string {
	switch strings.ToLower(strings.TrimSpace(size)) {
	case "1792x1024", "1536x1024", "16:9":
		return "16:9"
	case "1024x1792", "1024x1536", "9:16":
		return "9:16"
	case "1024x1024", "512x512", "256x256", "2048x2048", "1:1":
		return "1:1"
	}
	return ""
}
