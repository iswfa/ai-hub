package adapters

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestFetchOpenAIModelMetaGenericAliases(t *testing.T) {
	body := `{"data":[
		{"id":"m-vision","display_name":"Vision Model","context_length":131072,"max_output_tokens":8192,
		 "capabilities":{"input_modalities":["text","image"]}},
		{"id":"m-openrouter","name":"OR","contextWindow":200000,"top_provider":{"max_completion_tokens":4096},"supports_vision":true},
		{"id":"m-plain"}
	]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/models" || r.Header.Get("Authorization") != "Bearer sk-unit-test" {
			w.WriteHeader(401)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	got, err := FetchOpenAIModelMeta(context.Background(), srv.URL, "sk-unit-test")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("want 3 models, got %d", len(got))
	}
	if got[0].ContextWindow != 131072 || got[0].MaxOutputTokens != 8192 || got[0].CapabilitySource != "upstream" {
		t.Fatalf("model 0 bad: %+v", got[0])
	}
	foundImg := false
	for _, m := range got {
		for _, im := range m.InputModalities {
			if im == "image" {
				foundImg = true
			}
		}
	}
	if !foundImg {
		t.Fatalf("expected vision model detected generically: %+v", got)
	}
	if got[2].ContextWindow != 0 || got[2].CapabilitySource != "unknown" {
		t.Fatalf("unknown capabilities must stay unknown, got %+v", got[2])
	}
}

func TestFetchOpenAIModelMetaModelsMap(t *testing.T) {
	body := `{"models":{
		"alias-a":{"name":"Alias A","limit":{"context":65536,"output":2048},"input_modalities":["text","image"]},
		"alias-b":{"context_window":32768},
		"meta_info":"ignore-primitive"
	}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	got, err := FetchOpenAIModelMeta(context.Background(), srv.URL, "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("want 2 models, got %d", len(got))
	}
	byID := map[string]OpenAICompatModelMeta{}
	for _, m := range got {
		byID[m.ID] = m
	}
	if byID["alias-a"].ContextWindow != 65536 || byID["alias-a"].MaxOutputTokens != 2048 {
		t.Fatalf("nested limit not parsed: %+v", byID["alias-a"])
	}
	if byID["alias-b"].ContextWindow != 32768 {
		t.Fatalf("alias-b window not parsed: %+v", byID["alias-b"])
	}
	_ = json.Valid([]byte(body))
}

func TestFetchOpenAIModelMetaEffortLevels(t *testing.T) {
	body := `{"data":[
		{"id":"deepseek-flash","name":"DeepSeek-V4.1-Flash","context_window":1048576,
		 "input_modalities":["text","image"],
		 "effort":{"supported_levels":["low","high","max"],"default_level":"high"}},
		{"id":"deepseek-v4-pro","name":"DeepSeek-V4-Pro","context_window":1048576,
		 "input_modalities":["text"],
		 "effort":{"supported_levels":["low","high","max"],"default_level":"high"}}
	]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	got, err := FetchOpenAIModelMeta(context.Background(), srv.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]OpenAICompatModelMeta{}
	for _, m := range got {
		byID[m.ID] = m
	}
	if len(byID["deepseek-flash"].ReasoningLevels) != 3 || byID["deepseek-flash"].DefaultReasoningEffort != "high" {
		t.Fatalf("effort not parsed: %+v", byID["deepseek-flash"])
	}
	if byID["deepseek-v4-pro"].CapabilitySource != "upstream" || len(byID["deepseek-v4-pro"].InputModalities) != 1 {
		t.Fatalf("pro modalities wrong: %+v", byID["deepseek-v4-pro"])
	}
}
