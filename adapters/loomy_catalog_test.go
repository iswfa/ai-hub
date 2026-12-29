package adapters

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestLoomyCatalogModels(t *testing.T) {
	list := []map[string]any{
		{
			"id": "spark-x2.6", "name": "Spark X2.6", "type": "chat", "protocol": "openai_chat", "context_length": 1048576,
			"capabilities": map[string]any{"vision": false, "input_modalities": []any{"text"}, "output_modalities": []any{"text"}},
		},
		{
			"id": "GLM-5.3-Flash", "name": "GLM 5.3 Flash", "type": "chat", "protocol": "openai_chat", "context_length": 1048576,
			"capabilities":             map[string]any{"vision": true, "input_modalities": []any{"text", "image", "video"}, "output_modalities": []any{"text"}},
			"reasoning_efforts":        []any{"low", "high", "xhigh"},
			"default_reasoning_effort": "low",
		},
		{"id": "auto", "type": "chat", "protocol": "openai_chat"},
		{"id": "hy-image", "type": "image", "protocol": "openai_chat", "capabilities": map[string]any{"output_modalities": []any{"image"}}},
		{"id": "no-text-out", "type": "chat", "protocol": "openai_chat", "capabilities": map[string]any{"output_modalities": []any{"image"}}},
		{"id": "other-proto", "type": "chat", "protocol": "other"},
	}
	out, images := loomyCatalogModels(list)
	if len(out) != 2 {
		t.Fatalf("want 2 chat models, got %d: %+v", len(out), out)
	}
	if out[0].Raw != "spark-x2.6" || out[0].ContextWindow != 1048576 || strings.Contains(strings.Join(out[0].InputModalities, ","), "image") {
		t.Fatalf("spark model wrong: %+v", out[0])
	}
	if out[1].Raw != "GLM-5.3-Flash" || out[1].ContextWindow != 1048576 || !hasModality(out[1].InputModalities, "image") {
		t.Fatalf("GLM model wrong: %+v", out[1])
	}
	if out[1].Reasoning == nil || len(out[1].Reasoning.SupportedEfforts) != 3 || out[1].Reasoning.DefaultEffort != "low" {
		t.Fatalf("reasoning wrong: %+v", out[1].Reasoning)
	}
	if !images["GLM-5.3-Flash"] || images["spark-x2.6"] {
		t.Fatalf("images map wrong: %+v", images)
	}
}

func TestLoomyInlineImageURLs(t *testing.T) {
	png := []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A, 1, 2, 3, 4}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(png)
	}))
	defer srv.Close()
	dataURI := "data:image/png;base64,AAAA"
	msgs := []map[string]any{
		{"role": "user", "content": []any{
			map[string]any{"type": "text", "text": "see"},
			map[string]any{"type": "image_url", "image_url": map[string]any{"url": srv.URL + "/a.png"}},
			map[string]any{"type": "image_url", "image_url": map[string]any{"url": dataURI}},
		}},
	}
	out, err := loomyInlineImageURLs(context.Background(), http.DefaultClient, msgs)
	if err != nil {
		t.Fatal(err)
	}
	parts := out[0]["content"].([]any)
	if len(parts) != 3 {
		t.Fatalf("parts=%v", parts)
	}
	u1 := parts[1].(map[string]any)["image_url"].(map[string]any)["url"].(string)
	want := "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)
	if u1 != want {
		t.Fatalf("http image not inlined: %q want %q", u1, want)
	}
	u2 := parts[2].(map[string]any)["image_url"].(map[string]any)["url"].(string)
	if u2 != dataURI {
		t.Fatalf("data url should stay: %q", u2)
	}
	// 原消息不能被改
	orig := msgs[0]["content"].([]any)[1].(map[string]any)["image_url"].(map[string]any)["url"].(string)
	if !strings.HasPrefix(orig, "http://") && !strings.HasPrefix(orig, "https://") {
		t.Fatalf("input messages were mutated: %q", orig)
	}
}
