package adapters

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestOpenAICompatModelsAndChat(t *testing.T) {
	var gotAuth, gotModel string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		switch r.URL.Path {
		case "/models":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{{"id": "m1"}, {"id": "m2"}}})
		case "/chat/completions":
			_ = json.NewDecoder(r.Body).Decode(&gotBody)
			gotModel, _ = gotBody["model"].(string)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "cmpl-1", "model": gotModel,
				"choices": []map[string]any{{"index": 0, "message": map[string]any{"role": "assistant", "content": "你好"}}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	o := NewOpenAICompat(OpenAICompatSource{
		ID: "openai-test", Label: "测试源", BaseURL: srv.URL, APIKey: "sk-secret-value",
	})
	ms, err := o.Models(context.Background())
	if err != nil || len(ms) != 2 || ms[0].Bridge != "openai-test" || ms[0].ID != "openai-test/m1" {
		t.Fatalf("models wrong: %v %v", ms, err)
	}
	if gotAuth != "Bearer sk-secret-value" {
		t.Fatalf("auth header wrong: %q", gotAuth)
	}
	out, err := o.Chat(context.Background(), ChatRequest{
		Model: "m1", Messages: []map[string]any{{"role": "user", "content": "hi"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if gotModel != "m1" || !strings.Contains(string(out), "你好") {
		t.Fatalf("chat wrong: model=%q out=%s", gotModel, out)
	}
	// 对外 model 补成带桥前缀
	var doc map[string]any
	_ = json.Unmarshal(out, &doc)
	if doc["model"] != "m1" {
		t.Fatalf("model should be upstream raw in chat body: %v", doc["model"])
	}
}

func TestOpenAICompatRateLimitCooldownAndRedaction(t *testing.T) {
	const key = "sk-do-not-leak-me"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "120")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"error":{"code":"rate_limit_exceeded","message":"quota of `+key+`"}}`)
	}))
	defer srv.Close()

	o := NewOpenAICompat(OpenAICompatSource{ID: "openai-rl", Label: "RL", BaseURL: srv.URL, APIKey: key})
	_, err := o.Chat(context.Background(), ChatRequest{Model: "m1", Messages: []map[string]any{{"role": "user", "content": "hi"}}})
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(err.Error(), key) {
		t.Fatalf("apiKey leaked in error: %v", err)
	}
	st := o.Cooldowns()["openai-rl"]
	if !st.Active || st.Code != "rate_limit_exceeded" || st.Source != "retry-after" || st.RemainingMs < 100000 {
		t.Fatalf("cooldown wrong: %+v", st)
	}
	// 成功后清除
	o.clearCooldown("openai-rl")
	if len(o.Cooldowns()) != 0 {
		t.Fatal("cooldown not cleared")
	}
	_ = time.Now()
}

func TestOpenAICompatSanitizeID(t *testing.T) {
	if got := OpenAICompatSanitizeID("DeepSeek API", "DeepSeek API"); got != "openai-deepseek-api" {
		t.Fatalf("id = %q", got)
	}
	if got := OpenAICompatSanitizeID("", "我的私有源!!!"); !strings.HasPrefix(got, "openai-") || strings.Contains(got, "!") {
		t.Fatalf("id = %q", got)
	}
	if err := OpenAICompatValidateSource(OpenAICompatSource{BaseURL: "ftp://x"}); err == nil {
		t.Fatal("bad scheme should fail")
	}
}
