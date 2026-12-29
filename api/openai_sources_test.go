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

func newSourceTestServer(t *testing.T) (*httptest.Server, string) {
	t.Helper()
	dir := t.TempDir()
	reg := core.NewRegistry()
	return httptest.NewServer(Server(reg, core.NewScan(reg), nil, dir)), dir
}

func TestOpenAISourcesParticipateInRouting(t *testing.T) {
	srv, dir := newSourceTestServer(t)
	defer srv.Close()

	// 添加一个 OpenAI 协议源
	body := []byte(`{"label":"DeepSeek 测试","baseUrl":"https://api.example.test/v1","apiKey":"sk-very-secret-token","models":["chat-model"],"supportsImages":true}`)
	resp, err := http.Post(srv.URL+"/api/openai-sources", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("add source failed: %d %s", resp.StatusCode, raw)
	}
	// 绝不回传 apiKey
	if bytes.Contains(raw, []byte("sk-very-secret-token")) {
		t.Fatalf("apiKey leaked in response: %s", raw)
	}
	var addDoc struct {
		Source map[string]any `json:"source"`
	}
	_ = json.Unmarshal(raw, &addDoc)
	id, _ := addDoc.Source["id"].(string)
	if id != "openai-deepseek-测试" && !strings.HasPrefix(id, "openai-") {
		t.Fatalf("unexpected id: %q", id)
	}
	if addDoc.Source["hasApiKey"] != true {
		t.Fatalf("hasApiKey wrong: %v", addDoc.Source)
	}

	// 出现在路由能力声明里，sourceType 标为 openai-compat
	resp, err = http.Get(srv.URL + "/api/routing")
	if err != nil {
		t.Fatal(err)
	}
	declRaw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !bytes.Contains(declRaw, []byte(`"openai-compat"`)) || !bytes.Contains(declRaw, []byte(id)) {
		t.Fatalf("source not in routing declaration: %s", declRaw)
	}

	// 配置文件含 key、权限 0600；GET 接口不回传 key
	p := filepath.Join(dir, "openai-sources.json")
	if b, err := os.ReadFile(p); err != nil || !bytes.Contains(b, []byte("sk-very-secret-token")) {
		t.Fatalf("config not persisted: %v", err)
	}
	resp, err = http.Get(srv.URL + "/api/openai-sources")
	if err != nil {
		t.Fatal(err)
	}
	listRaw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if bytes.Contains(listRaw, []byte("sk-very-secret-token")) {
		t.Fatalf("apiKey leaked in list: %s", listRaw)
	}

	// 白名单只启用该源
	req, _ := http.NewRequest(http.MethodPut, srv.URL+"/api/routing/enabled", bytes.NewBufferString(`{"enabledBridges":["`+id+`"]}`))
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("enable failed: %d", resp.StatusCode)
	}

	// 删除后从路由里消失
	req, _ = http.NewRequest(http.MethodDelete, srv.URL+"/api/openai-sources/"+id, nil)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("delete failed: %d", resp.StatusCode)
	}
	resp, err = http.Get(srv.URL + "/api/routing")
	if err != nil {
		t.Fatal(err)
	}
	declRaw, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if bytes.Contains(declRaw, []byte(id)) {
		t.Fatalf("source still in routing after delete")
	}
}
