package api

// 用户自配的 OpenAI 协议 API 源：作为与普通桥完全同构的「桥」接入同一套路由/闸门/冷却。
// 配置文件 <dataDir>/openai-sources.json（0600，含 apiKey）；所有对接口都不回传 apiKey，只给 hasApiKey。

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"walingo-ai-hub/adapters"
	"walingo-ai-hub/core"
)

type openaiSourceStore struct {
	Sources []adapters.OpenAICompatSource `json:"sources"`
}

type openaiSourceManager struct {
	mu      sync.Mutex
	dataDir string
	reg     *core.Registry
}

func openaiSourcesPath(dataDir string) string {
	if strings.TrimSpace(dataDir) == "" {
		return ""
	}
	return filepath.Join(dataDir, "openai-sources.json")
}

func (m *openaiSourceManager) read() []adapters.OpenAICompatSource {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := openaiSourcesPath(m.dataDir)
	if p == "" {
		return nil
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return nil
	}
	var doc openaiSourceStore
	if json.Unmarshal(raw, &doc) != nil {
		return nil
	}
	return doc.Sources
}

func (m *openaiSourceManager) write(list []adapters.OpenAICompatSource) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := openaiSourcesPath(m.dataDir)
	if p == "" {
		return fmt.Errorf("没有配置数据目录")
	}
	if list == nil {
		list = []adapters.OpenAICompatSource{}
	}
	b, err := json.MarshalIndent(openaiSourceStore{Sources: list}, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, p); err != nil {
		_ = os.Remove(tmp)
		return os.WriteFile(p, b, 0o600)
	}
	return nil
}

func openaiSourcePublic(s adapters.OpenAICompatSource) map[string]any {
	out := map[string]any{
		"id": s.ID, "label": s.Label, "baseUrl": s.BaseURL,
		"models": s.Models, "supportsImages": s.SupportsImages,
		"imageModels": s.ImageModels, "hasApiKey": s.APIKey != "", "hasKey": s.APIKey != "",
		"enabled": s.IsEnabled(),
	}
	if s.Capabilities != nil {
		out["capabilities"] = s.Capabilities
	}
	if s.Vendor != "" {
		out["vendor"] = s.Vendor
	}
	if len(s.DefaultThinkingEfforts) > 0 {
		out["defaultThinkingEfforts"] = s.DefaultThinkingEfforts
	}
	if s.Kind != "" {
		out["kind"] = s.Kind
	}
	return out
}

func (m *openaiSourceManager) loadAndRegister() {
	for _, s := range m.read() {
		if err := adapters.OpenAICompatValidateSource(s); err != nil {
			continue
		}
		m.reg.RegisterOrReplace(m.adapter(s))
	}
}

// adapter 构造适配器并注入设置持久化钩子，保证 /api/bridges/{id}/settings 与 /api/sources 同源。
func (m *openaiSourceManager) adapter(s adapters.OpenAICompatSource) *adapters.OpenAICompat {
	o := adapters.NewOpenAICompat(s)
	o.OnSettingsChange = func(updated adapters.OpenAICompatSource) error {
		list := m.read()
		for i, x := range list {
			if x.ID == updated.ID {
				list[i] = updated
				return m.write(list)
			}
		}
		return fmt.Errorf("source %s 不存在", updated.ID)
	}
	return o
}

func registerOpenAISourceRoutes(mux *http.ServeMux, reg *core.Registry, dataDir string) *openaiSourceManager {
	mgr := &openaiSourceManager{dataDir: dataDir, reg: reg}
	mgr.loadAndRegister()

	mux.HandleFunc("GET /api/openai-sources", func(w http.ResponseWriter, r *http.Request) {
		list := mgr.read()
		out := make([]map[string]any, 0, len(list))
		for _, s := range list {
			out = append(out, openaiSourcePublic(s))
		}
		writeJSON(w, 200, map[string]any{"ok": true, "sources": out})
	})
	mux.HandleFunc("POST /api/openai-sources", func(w http.ResponseWriter, r *http.Request) {
		const maxBody = 1 << 20
		body, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
		if err != nil || len(body) > maxBody {
			writeJSON(w, 400, map[string]any{"ok": false, "error": "请求体过大或读取失败"})
			return
		}
		var s adapters.OpenAICompatSource
		if json.Unmarshal(body, &s) != nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": "请求不是合法 JSON"})
			return
		}
		if err := adapters.OpenAICompatValidateSource(s); err != nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		s.ID = adapters.OpenAICompatSanitizeID(s.ID, s.Label)
		s.BaseURL = strings.TrimRight(strings.TrimSpace(s.BaseURL), "/")
		for _, b := range reg.Bridges() {
			if b["id"] == s.ID {
				writeJSON(w, 409, map[string]any{"ok": false, "error": "source id 与已注册的本机桥冲突：" + s.ID})
				return
			}
		}
		list := mgr.read()
		replaced := false
		for i, existing := range list {
			if existing.ID == s.ID {
				list[i] = s
				replaced = true
				break
			}
		}
		if !replaced {
			list = append(list, s)
		}
		if err := mgr.write(list); err != nil {
			writeJSON(w, 500, map[string]any{"ok": false, "error": "保存 API 源失败：" + err.Error()})
			return
		}
		reg.RegisterOrReplace(mgr.adapter(s))
		_ = replaced
		writeJSON(w, 200, map[string]any{"ok": true, "source": openaiSourcePublic(s), "bridges": reg.Bridges()})
	})
	mux.HandleFunc("DELETE /api/openai-sources/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		list := mgr.read()
		found := false
		out := make([]adapters.OpenAICompatSource, 0, len(list))
		for _, s := range list {
			if s.ID == id {
				found = true
				continue
			}
			out = append(out, s)
		}
		if !found {
			writeJSON(w, 404, map[string]any{"ok": false, "error": "没有这个 API 源"})
			return
		}
		if err := mgr.write(out); err != nil {
			writeJSON(w, 500, map[string]any{"ok": false, "error": "保存 API 源失败：" + err.Error()})
			return
		}
		reg.Unregister(id)
		writeJSON(w, 200, map[string]any{"ok": true, "bridges": reg.Bridges()})
	})
	return mgr
}
