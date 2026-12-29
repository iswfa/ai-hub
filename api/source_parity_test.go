package api

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"walingo-ai-hub/core"
)

// 端到端契约测试：覆盖 WaLingo 侧对一个 OpenAI 兼容源会调用的所有 hub 接口，
// 确认「像桥一样」全套可用、账号池类接口干净返回空、且密钥零回显。
func TestOpenAISourceFullHostContract(t *testing.T) {
	const key = "sk-host-contract-secret"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/models") && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{
				{"id": "chat-model", "context_window": 128000, "input_modalities": []string{"text", "image"}},
			}})
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "c1", "choices": []map[string]any{{
				"index": 0, "message": map[string]any{"role": "assistant", "content": "ok"},
			}}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	reg := core.NewRegistry()
	srv := httptest.NewServer(Server(reg, core.NewScan(reg), nil, t.TempDir()))
	defer srv.Close()

	call := func(method, path, body string) (int, string) {
		t.Helper()
		var rdr io.Reader
		if body != "" {
			rdr = strings.NewReader(body)
		}
		req, err := http.NewRequest(method, srv.URL+path, rdr)
		if err != nil {
			t.Fatal(err)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if bytes.Contains(raw, []byte(key)) {
			t.Fatalf("API key leaked in %s %s: %s", method, path, raw)
		}
		return resp.StatusCode, string(raw)
	}

	// 1) 预览真实清单（不落盘）
	st, body := call("POST", "/api/sources/discover", `{"baseUrl":"`+upstream.URL+`/v1","apiKey":"`+key+`"}`)
	if st != 200 || !strings.Contains(body, `"capabilitySource":"upstream"`) || !strings.Contains(body, `"contextWindow":128000`) {
		t.Fatalf("discover failed: %d %s", st, body)
	}

	// 2) 创建源（含 WaLingo 下发的 contextBudget / contextBudgetOptions）
	create := `{"id":"openai_prod","label":"OpenAI 生产","vendor":"OpenAI","baseUrl":"` + upstream.URL + `/v1","apiKey":"` + key + `","models":["chat-model"],"defaultModel":"chat-model","capabilities":{"contextWindow":128000,"contextBudget":64000,"contextBudgetOptions":[32000,64000],"inputModalities":["text","image"]}}`
	st, body = call("POST", "/api/sources", create)
	if st != 200 || !strings.Contains(body, `"ok":true`) {
		t.Fatalf("create failed: %d %s", st, body)
	}

	// 3) 统一列表 / 旧别名
	for _, path := range []string{"/api/sources", "/api/openai-sources"} {
		st, body = call("GET", path, "")
		if st != 200 || !strings.Contains(body, `"openai_prod"`) {
			t.Fatalf("list %s failed: %d %s", path, st, body)
		}
	}

	// 4) 桥级设置（WaLingo 齿轮统一入口）
	st, body = call("GET", "/api/bridges/openai_prod/settings", "")
	if st != 200 || !strings.Contains(body, `"contextBudget":64000`) {
		t.Fatalf("bridge settings failed: %d %s", st, body)
	}
	st, body = call("POST", "/api/bridges/openai_prod/settings", `{"label":"OpenAI 生产改"}`)
	if st != 200 || !strings.Contains(body, `"OpenAI 生产改"`) {
		t.Fatalf("update bridge settings failed: %d %s", st, body)
	}

	// 5) 账号池类接口：没有账号池，干净空列表/明确错误，不是假账号
	st, body = call("GET", "/api/bridges/openai_prod/accounts", "")
	if st != 200 || !strings.Contains(body, `"accounts":[]`) || strings.Contains(body, "openai_prod-0") {
		t.Fatalf("accounts should be empty: %d %s", st, body)
	}
	st, body = call("GET", "/api/bridges/openai_prod/accounts/quotas", "")
	if st != 200 || !strings.Contains(body, `"accounts":[]`) {
		t.Fatalf("account quotas should be empty: %d %s", st, body)
	}
	st, body = call("GET", "/api/bridges/openai_prod/quota", "")
	if st != 200 || !strings.Contains(body, `"supported":false`) {
		t.Fatalf("quota should honestly say unsupported: %d %s", st, body)
	}
	st, body = call("GET", "/api/bridges/openai_prod/stats", "")
	if st != 200 || !strings.Contains(body, `"openai_compat"`) {
		t.Fatalf("stats failed: %d %s", st, body)
	}

	// 6) 测试 / 刷新真实清单
	st, body = call("POST", "/api/sources/openai_prod/test", "")
	if st != 200 || !strings.Contains(body, `"ok":true`) {
		t.Fatalf("test failed: %d %s", st, body)
	}
	st, body = call("POST", "/api/sources/openai_prod/models", "")
	if st != 200 || !strings.Contains(body, `"capabilitySource":"upstream"`) {
		t.Fatalf("refresh models failed: %d %s", st, body)
	}

	// 7) /v1/models 与对话
	st, body = call("GET", "/v1/models", "")
	if st != 200 || !strings.Contains(body, `"capabilitySource":"upstream"`) || !strings.Contains(body, `"sourceKind":"openai_compat"`) {
		t.Fatalf("/v1/models failed: %d %s", st, body)
	}
	st, body = call("POST", "/v1/chat/completions", `{"model":"openai_prod/chat-model","messages":[{"role":"user","content":"hi"}]}`)
	if st != 200 || !strings.Contains(body, `"ok"`) && !strings.Contains(body, `"content":"ok"`) {
		t.Fatalf("chat failed: %d %s", st, body)
	}

	// 8) 启停 / 登录 / 启用开关 / 删除
	for _, path := range []string{"/api/bridges/openai_prod/start", "/api/bridges/openai_prod/login"} {
		st, body = call("POST", path, "")
		if st != 200 {
			t.Fatalf("%s failed: %d %s", path, st, body)
		}
	}
	st, body = call("PATCH", "/api/sources/openai_prod", `{"enabled":false}`)
	if st != 200 || !strings.Contains(body, `"enabled":false`) {
		t.Fatalf("disable failed: %d %s", st, body)
	}
	st, body = call("DELETE", "/api/sources/openai_prod", "")
	if st != 200 || !strings.Contains(body, `"ok":true`) {
		t.Fatalf("delete failed: %d %s", st, body)
	}
}

func TestAuditGaps(t *testing.T) {
	reg := core.NewRegistry()
	fake := &apiFakeAdapter{}
	reg.Register(fake)
	srv := httptest.NewServer(Server(reg, core.NewScan(reg), nil, t.TempDir()))
	defer srv.Close()
	call := func(method, path, body string) (int, string) {
		t.Helper()
		var rdr io.Reader
		if body != "" {
			rdr = strings.NewReader(body)
		}
		req, _ := http.NewRequest(method, srv.URL+path, rdr)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp.StatusCode, string(raw)
	}
	// 本机桥模型也如实带 capabilitySource
	st, body := call("GET", "/v1/models", "")
	if st != 200 || !strings.Contains(body, `"capabilitySource":"upstream"`) {
		t.Fatalf("local bridge capabilitySource missing: %d %s", st, body)
	}
	// 与本机桥同名的 source id 必须拒绝（防止覆盖本机桥）
	st, body = call("POST", "/api/sources", `{"id":"fake","label":"冲突","baseUrl":"https://api.example.com/v1","apiKey":"sk-x","models":["m1"]}`)
	if st == 200 {
		t.Fatalf("bridge id collision should be rejected: %d %s", st, body)
	}
	// enabledSources 别名在子路由下也生效
	st, body = call("PUT", "/api/routing/enabled", `{"enabledSources":["fake"]}`)
	if st != 200 || !strings.Contains(body, `"fake"`) {
		t.Fatalf("enabledSources alias failed: %d %s", st, body)
	}
}

func TestReasoningEffortSettingsApplied(t *testing.T) {
	var gotEffort string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/models") {
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{
				{"id": "m1", "effort": map[string]any{"supported_levels": []string{"low", "high", "max"}, "default_level": "high"}},
			}})
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotEffort, _ = body["reasoning_effort"].(string)
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []map[string]any{{"message": map[string]any{"content": "ok"}}}})
	}))
	defer upstream.Close()

	reg := core.NewRegistry()
	srv := httptest.NewServer(Server(reg, core.NewScan(reg), nil, t.TempDir()))
	defer srv.Close()
	create := `{"id":"openai-effort","label":"Effort","baseUrl":"` + upstream.URL + `/v1","apiKey":"sk-eff","models":["m1"],"defaultThinkingEfforts":{"m1":"low"}}`
	resp, err := http.Post(srv.URL+"/api/sources", "application/json", strings.NewReader(create))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("create failed: %d", resp.StatusCode)
	}
	// /api/bridges/{id}/settings 可见档位配置
	resp, err = http.Get(srv.URL + "/api/bridges/openai-effort/settings")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(raw), `"defaultThinkingEfforts":{"m1":"low"}`) {
		t.Fatalf("settings missing effort: %s", raw)
	}
	// 请求不传 reasoning_effort 时自动应用默认档位 low
	resp, err = http.Post(srv.URL+"/v1/chat/completions", "application/json", strings.NewReader(`{"model":"openai-effort/m1","messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if gotEffort != "low" {
		t.Fatalf("default effort not applied: %q", gotEffort)
	}
	// 显式传 max 覆盖默认
	resp, err = http.Post(srv.URL+"/v1/chat/completions", "application/json", strings.NewReader(`{"model":"openai-effort/m1","reasoning_effort":"max","messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if gotEffort != "max" {
		t.Fatalf("explicit effort not applied: %q", gotEffort)
	}
}
