package adapters

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
)

// wbFakeRT 是 WorkBuddy 上游的假传输层：目录 GET 首次可配置 401（触发刷新），
// 刷新 POST 返回可配置状态/正文，刷新成功后目录第二次返回 200 + 目录信封。
type wbFakeRT struct {
	mu            sync.Mutex
	catalogCalls  int
	firstStatus   int // 目录首次响应状态（默认 401）
	refreshStatus int
	refreshBody   string
	catalogBody   string
}

func wbJSONResp(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func (f *wbFakeRT) RoundTrip(req *http.Request) (*http.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if req.Method == http.MethodPost && strings.Contains(req.URL.Path, "/auth/token/refresh") {
		return wbJSONResp(f.refreshStatus, f.refreshBody), nil
	}
	f.catalogCalls++
	if f.catalogCalls == 1 && (f.firstStatus == 401 || f.firstStatus == 403) {
		return wbJSONResp(f.firstStatus, "<html><head><title>401 Authorization Required</title></head></html>"), nil
	}
	return wbJSONResp(200, f.catalogBody), nil
}

func newWBWithRT(rt *wbFakeRT) *WorkBuddy {
	w := NewWorkBuddy("")
	w.ok = true
	w.region = "cn"
	w.access = "oldtok"
	w.refresh = "rt"
	w.uid = "u-1"
	w.domain = "www.codebuddy.cn"
	w.client = &http.Client{Transport: rt}
	return w
}

const wbCatalogOK = `{"code":0,"msg":"OK","data":{"models":[{"id":"hy4free","name":"HY4 Free","maxInputTokens":128000,"maxOutputTokens":8192,"credits":"x0.5 credits","supportsImages":true,"reasoning":{"supportedEfforts":["low","high"],"defaultEffort":"low","canDisableThinking":true}}]}}`

// 401 → 刷新成功 → 重试 200 → 正确解析出模型与统一字段。
func TestWorkBuddyModelsRefreshThenParse(t *testing.T) {
	rt := &wbFakeRT{
		firstStatus:   401,
		refreshStatus: 200,
		refreshBody:   `{"code":0,"data":{"accessToken":"newtok","expiresIn":3600}}`,
		catalogBody:   wbCatalogOK,
	}
	w := newWBWithRT(rt)
	models, err := w.Models(context.Background())
	if err != nil {
		t.Fatalf("Models error: %v", err)
	}
	if len(models) != 1 {
		t.Fatalf("want 1 model, got %d", len(models))
	}
	m := models[0]
	if m.ID != "workbuddy/hy4free" || m.Raw != "hy4free" || m.Bridge != "workbuddy" || m.Label != "HY4 Free" {
		t.Fatalf("identity fields wrong: %+v", m)
	}
	if m.ContextWindow != 128000 {
		t.Fatalf("contextWindow = %d, want 128000", m.ContextWindow)
	}
	if m.CreditMultiplier == nil || *m.CreditMultiplier != 0.5 {
		t.Fatalf("creditMultiplier = %v, want 0.5", m.CreditMultiplier)
	}
	hasImage := false
	for _, x := range m.InputModalities {
		if x == "image" {
			hasImage = true
		}
	}
	if !hasImage {
		t.Fatalf("inputModalities missing image: %v", m.InputModalities)
	}
	if m.Reasoning == nil || len(m.Reasoning.SupportedEfforts) != 2 {
		t.Fatalf("reasoning wrong: %+v", m.Reasoning)
	}
	if w.access != "newtok" {
		t.Fatalf("access token not updated after refresh: %q", w.access)
	}
}

// 目录直接 200（无需刷新）也能解析。
func TestWorkBuddyModelsDirectOK(t *testing.T) {
	rt := &wbFakeRT{firstStatus: 200, catalogBody: wbCatalogOK}
	w := newWBWithRT(rt)
	models, err := w.Models(context.Background())
	if err != nil || len(models) != 1 {
		t.Fatalf("direct OK: models=%d err=%v", len(models), err)
	}
	if rt.catalogCalls != 1 {
		t.Fatalf("should not refresh on 200, catalogCalls=%d", rt.catalogCalls)
	}
}

// refresh token 被吊销：刷新 401，目录仍 401 → Models 返回错误（不静默吞掉）。
func TestWorkBuddyModelsRevoked(t *testing.T) {
	rt := &wbFakeRT{
		firstStatus:   401,
		refreshStatus: 401,
		refreshBody:   `{"code":12153,"msg":"12153:refresh token failed: refresh token revoked"}`,
		catalogBody:   wbCatalogOK,
	}
	w := newWBWithRT(rt)
	_, err := w.Models(context.Background())
	if err == nil {
		t.Fatal("expected error for revoked session, got nil")
	}
	if !strings.Contains(err.Error(), "401") {
		t.Fatalf("error should mention HTTP 401: %v", err)
	}
}
