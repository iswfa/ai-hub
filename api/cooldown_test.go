package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"walingo-ai-hub/adapters"
	"walingo-ai-hub/core"
)

func newCooldownAPITest(t *testing.T, cool map[string]adapters.CooldownState, fail error) *httptest.Server {
	t.Helper()
	reg := core.NewRegistry()
	reg.Register(&apiFakeAdapter{images: true, fail: fail, cool: cool})
	return httptest.NewServer(Server(reg, core.NewScan(reg), nil, t.TempDir()))
}

func TestCooldownRoutesAndChatErrorHeaders(t *testing.T) {
	until := time.Now().Add(90 * time.Second)
	cool := map[string]adapters.CooldownState{
		"fake-0": {Active: true, Code: "4011", Source: "local-exponential-backoff", RemainingMs: 90000, RetryAtMs: until.UnixMilli()},
	}
	srv := newCooldownAPITest(t, cool, errors.New("Trae v5 上游错误：4011 access_rejected"))
	defer srv.Close()

	// /api/cooldowns 全桥
	resp, err := http.Get(srv.URL + "/api/cooldowns")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Cooldowns map[string]map[string]adapters.CooldownState `json:"cooldowns"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&doc)
	resp.Body.Close()
	if len(doc.Cooldowns["fake"]) != 1 || doc.Cooldowns["fake"]["fake-0"].Code != "4011" {
		t.Fatalf("cooldowns wrong: %+v", doc)
	}

	// /api/bridges/{id}/accounts 带冷却字段
	resp, err = http.Get(srv.URL + "/api/bridges/fake/accounts")
	if err != nil {
		t.Fatal(err)
	}
	var accDoc struct {
		Accounts  []map[string]any                  `json:"accounts"`
		Cooldowns map[string]adapters.CooldownState `json:"cooldowns"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&accDoc); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if len(accDoc.Cooldowns) != 1 {
		t.Fatalf("accounts cooldowns missing: %+v", accDoc)
	}

	// /v1/chat/completions 出错时带 Retry-After / X-Hub-* 头与 error 字段
	body := []byte(`{"model":"fake/m1","messages":[{"role":"user","content":"hi"}]}`)
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/chat/completions", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 502 {
		t.Fatalf("status = %d, body=%s", resp.StatusCode, raw)
	}
	if resp.Header.Get("Retry-After") == "" || resp.Header.Get("X-Hub-Retry-After-Ms") == "" || resp.Header.Get("X-Hub-Cooldown-Code") != "4011" {
		t.Fatalf("cooldown headers missing: %v", resp.Header)
	}
	var errDoc struct {
		Error map[string]any `json:"error"`
	}
	if json.Unmarshal(raw, &errDoc) != nil {
		t.Fatalf("bad error json: %s", raw)
	}
	if errDoc.Error["cooldown_code"] != "4011" || errDoc.Error["retry_after_ms"] == nil {
		t.Fatalf("error cooldown fields missing: %v", errDoc.Error)
	}
}
