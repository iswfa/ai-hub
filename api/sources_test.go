package api

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"walingo-ai-hub/core"
)

func TestUnifiedSourcesAPI(t *testing.T) {
	dir := t.TempDir()
	reg := core.NewRegistry()
	reg.Register(&apiFakeAdapter{})
	srv := httptest.NewServer(Server(reg, core.NewScan(reg), nil, dir))
	defer srv.Close()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/models") {
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{{"id": "gpt-4o"}}})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "c1", "choices": []map[string]any{{"message": map[string]any{"content": "pong"}}}})
	}))
	defer upstream.Close()
	base := func(path string) string {
		return strings.ReplaceAll(path, "https://api.openai.com/v1", upstream.URL+"/v1")
	}

	// 创建两个同厂商同模型、不同 key 的 OpenAI 源
	for _, body := range []string{
		base(`{"id":"openai_prod","kind":"openai_compat","label":"OpenAI 生产","vendor":"OpenAI","baseurl":"https://api.openai.com/v1","apikey":"sk-prod-secret-1234","models":["gpt-4o"],"defaultModel":"gpt-4o","capabilities":{"inputModalities":["text"]}}`),
		base(`{"id":"openai_backup","kind":"openai_compat","label":"OpenAI 备用","vendor":"OpenAI","baseurl":"https://api.openai.com/v1","apikey":"sk-backup-secret-5678","models":["gpt-4o"],"capabilities":{"inputModalities":["text"]}}`),
	} {
		resp, err := http.Post(srv.URL+"/api/sources", "application/json", bytes.NewBufferString(body))
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("add source failed: %d %s", resp.StatusCode, raw)
		}
		if bytes.Contains(raw, []byte("sk-prod")) || bytes.Contains(raw, []byte("sk-backup")) {
			t.Fatalf("apiKey leaked: %s", raw)
		}
	}

	// GET /api/sources 统一列表（bridge + openai_compat），不含明文密钥
	resp, err := http.Get(srv.URL + "/api/sources")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if bytes.Contains(raw, []byte("sk-prod")) || bytes.Contains(raw, []byte("sk-backup")) {
		t.Fatalf("apiKey leaked in /api/sources: %s", raw)
	}
	var doc struct {
		Sources []map[string]any `json:"sources"`
	}
	_ = json.Unmarshal(raw, &doc)
	hasBridge, hasCompat := false, 0
	for _, s := range doc.Sources {
		if s["kind"] == "bridge" {
			hasBridge = true
		}
		if s["kind"] == "openai_compat" {
			hasCompat++
			if s["hasKey"] != true || s["keyMask"] == "" || s["baseurlHost"] == "" {
				t.Fatalf("compat meta missing: %v", s)
			}
		}
	}
	if !hasBridge || hasCompat != 2 {
		t.Fatalf("unified sources wrong: %s", raw)
	}

	// /v1/models 两条同 raw 不合并，带 sourceId/sourceKind/sourceLabel/vendor
	resp, err = http.Get(srv.URL + "/v1/models")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if bytes.Contains(raw, []byte("sk-prod")) {
		t.Fatalf("apiKey leaked in /v1/models")
	}
	var mdoc struct {
		Data []map[string]any `json:"data"`
	}
	_ = json.Unmarshal(raw, &mdoc)
	gptCount, sourceIDs := 0, map[string]bool{}
	for _, m := range mdoc.Data {
		if m["raw"] == "gpt-4o" {
			gptCount++
			sourceIDs[m["sourceId"].(string)] = true
			if m["sourceKind"] != "openai_compat" || m["sourceLabel"] == "" || m["bridge"] == "" {
				t.Fatalf("model enrichment missing: %v", m)
			}
		}
	}
	if gptCount != 2 || !sourceIDs["openai_prod"] || !sourceIDs["openai_backup"] {
		t.Fatalf("duplicate raw models merged or missing: count=%d ids=%v", gptCount, sourceIDs)
	}

	// PATCH 空 apikey 不覆盖
	req, _ := http.NewRequest(http.MethodPatch, srv.URL+"/api/sources/openai_prod", bytes.NewBufferString(`{"apiKey":"","label":"OpenAI 生产新名"}`))
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("patch failed: %d", resp.StatusCode)
	}
	p := filepath.Join(dir, "openai-sources.json")
	if b, err := os.ReadFile(p); err != nil || !bytes.Contains(b, []byte("sk-prod-secret-1234")) {
		t.Fatalf("empty apiKey overwrote existing key: %v", err)
	}

	// /api/sources/{id}/test 探活（mock 端点不可达时也要正常返回 JSON 且不泄露 key）
	req, _ = http.NewRequest(http.MethodPost, srv.URL+"/api/sources/openai_prod/test", nil)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || bytes.Contains(raw, []byte("sk-prod")) {
		t.Fatalf("test source wrong: %d %s", resp.StatusCode, raw)
	}
	if !strings.Contains(string(raw), `"ok"`) {
		t.Fatalf("test response bad: %s", raw)
	}
}
