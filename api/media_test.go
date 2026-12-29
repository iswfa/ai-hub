package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"walingo-ai-hub/adapters"
	"walingo-ai-hub/core"
)

type apiFakeAdapter struct {
	images bool
	fail   error
	cool   map[string]adapters.CooldownState
}

func (f *apiFakeAdapter) Info() adapters.Info {
	return adapters.Info{ID: "fake", Label: "Fake"}
}
func (f *apiFakeAdapter) Start(ctx context.Context, port int) error { return nil }
func (f *apiFakeAdapter) Stop() error                               { return nil }
func (f *apiFakeAdapter) State() adapters.State {
	return adapters.State{Running: true, LoggedIn: true}
}
func (f *apiFakeAdapter) Models(ctx context.Context) ([]adapters.Model, error) {
	return []adapters.Model{{ID: "fake/m1", Raw: "m1", Bridge: "fake", Label: "M1"}}, nil
}
func (f *apiFakeAdapter) Chat(ctx context.Context, req adapters.ChatRequest) ([]byte, error) {
	if f.fail != nil {
		return nil, f.fail
	}
	return []byte(`{"id":"x","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"}}]}`), nil
}
func (f *apiFakeAdapter) MediaCapabilities(model string) adapters.MediaCapabilities {
	c := adapters.MediaCapabilities{
		SupportsFiles: true, MaxFiles: 3, MaxFileBytes: 8 << 20, MaxTextFallbackChars: 6000, FileTextFallback: true,
	}
	if f.images {
		c.SupportsImages = true
		c.MaxImages = 2
		c.MaxImageBytes = 1024 * 1024
		c.SupportsHistoryImages = true
	}
	return c
}
func (f *apiFakeAdapter) Login(ctx context.Context) (map[string]any, error) { return nil, nil }
func (f *apiFakeAdapter) AutoCapture(ctx context.Context) (bool, string)    { return true, "ok" }
func (f *apiFakeAdapter) Cooldowns() map[string]adapters.CooldownState      { return f.cool }

func newAPIForTest(t *testing.T, images bool, fail error) *httptest.Server {
	t.Helper()
	reg := core.NewRegistry()
	reg.Register(&apiFakeAdapter{images: images, fail: fail})
	srv := Server(reg, core.NewScan(reg), nil, t.TempDir())
	return httptest.NewServer(srv)
}

func apiImageData() string {
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte("fakepng"))
}

func apiChatBody(model string, images int) string {
	parts := []any{map[string]any{"type": "text", "text": "看看"}}
	for i := 0; i < images; i++ {
		parts = append(parts, map[string]any{"type": "image_url", "image_url": map[string]any{"url": apiImageData()}})
	}
	body, _ := json.Marshal(map[string]any{
		"model":    model,
		"messages": []any{map[string]any{"role": "user", "content": parts}},
	})
	return string(body)
}

func postJSON(t *testing.T, url, body string) *http.Response {
	t.Helper()
	resp, err := http.Post(url, "application/json", bytes.NewBufferString(body))
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestChatCompletionsReturnsMediaReceiptAndRequestID(t *testing.T) {
	srv := newAPIForTest(t, true, nil)
	defer srv.Close()
	resp := postJSON(t, srv.URL+"/v1/chat/completions", apiChatBody("fake/m1", 3))
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status=%d", resp.StatusCode)
	}
	if rid := resp.Header.Get("X-Request-Id"); !strings.HasPrefix(rid, "req-") {
		t.Fatalf("X-Request-Id=%q", rid)
	}
	var doc map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil {
		t.Fatal(err)
	}
	media, ok := doc["media"].(map[string]any)
	if !ok {
		t.Fatalf("media field missing: %v", doc)
	}
	recv := media["received"].(map[string]any)
	deliv := media["delivered"].(map[string]any)
	if recv["images"].(float64) != 3 || deliv["images"].(float64) != 2 {
		t.Fatalf("receipt counts wrong: %v", media)
	}
	if d, _ := media["dropped"].([]any); len(d) != 1 {
		t.Fatalf("dropped wrong: %v", media)
	}
	if _, ok := doc["choices"]; !ok {
		t.Fatalf("choices must be preserved: %v", doc)
	}
}

func TestChatCompletionsUnsupportedMediaErrorShape(t *testing.T) {
	srv := newAPIForTest(t, false, nil)
	defer srv.Close()
	resp := postJSON(t, srv.URL+"/v1/chat/completions", apiChatBody("fake/m1", 1))
	defer resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Fatalf("status=%d", resp.StatusCode)
	}
	if rid := resp.Header.Get("X-Request-Id"); !strings.HasPrefix(rid, "req-") {
		t.Fatalf("X-Request-Id=%q", rid)
	}
	var doc struct {
		Error struct {
			Code      string `json:"code"`
			Message   string `json:"message"`
			Type      string `json:"type"`
			Adapter   string `json:"adapter"`
			Stage     string `json:"stage"`
			RequestID string `json:"requestId"`
			Media     struct {
				RequestID string           `json:"requestId"`
				Dropped   []map[string]any `json:"dropped"`
			} `json:"media"`
		} `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil {
		t.Fatal(err)
	}
	if doc.Error.Code != "unsupported_media" || doc.Error.Type != "invalid_request_error" || doc.Error.Adapter != "fake" {
		t.Fatalf("error shape wrong: %+v", doc.Error)
	}
	if doc.Error.Media.RequestID == "" || len(doc.Error.Media.Dropped) != 1 {
		t.Fatalf("error.media wrong: %+v", doc.Error.Media)
	}
}

func TestChatCompletionsWrapsAdapterMediaFailure(t *testing.T) {
	srv := newAPIForTest(t, true, errors.New("provider boom"))
	defer srv.Close()
	resp := postJSON(t, srv.URL+"/v1/chat/completions", apiChatBody("fake/m1", 1))
	defer resp.Body.Close()
	if resp.StatusCode != 502 {
		t.Fatalf("status=%d", resp.StatusCode)
	}
	var doc struct {
		Error struct {
			Code    string `json:"code"`
			Adapter string `json:"adapter"`
			Stage   string `json:"stage"`
		} `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil {
		t.Fatal(err)
	}
	if doc.Error.Code != "adapter_media_error" || doc.Error.Adapter != "fake" || doc.Error.Stage != "provider" {
		t.Fatalf("error shape wrong: %+v", doc.Error)
	}
}

func TestModelsExposeMediaCapabilities(t *testing.T) {
	srv := newAPIForTest(t, true, nil)
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/v1/models")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var doc struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Data) != 1 {
		t.Fatalf("data=%v", doc.Data)
	}
	media, _ := doc.Data[0]["media"].(map[string]any)
	if media == nil || media["maxImages"].(float64) != 2 || media["supportsHistoryImages"] != true {
		t.Fatalf("media missing/wrong: %v", doc.Data[0])
	}
	mods, _ := doc.Data[0]["inputModalities"].([]any)
	var got []string
	for _, m := range mods {
		got = append(got, m.(string))
	}
	if strings.Join(got, ",") != "text,image,file" {
		t.Fatalf("inputModalities=%v", got)
	}
}
