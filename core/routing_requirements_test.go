package core

import (
	"context"
	"errors"
	"strings"
	"testing"

	"walingo-ai-hub/adapters"
)

type reqFake struct {
	routingFake
	accIDs   []string
	active   string
	onSwitch func(id string)
}

func (f *reqFake) ListAccounts() []map[string]any {
	out := make([]map[string]any, 0, len(f.accIDs))
	for _, id := range f.accIDs {
		out = append(out, map[string]any{"id": id, "name": id, "enabled": true, "active": id == f.active})
	}
	return out
}
func (f *reqFake) Models(ctx context.Context) ([]adapters.Model, error) {
	out := make([]adapters.Model, 0, len(f.accIDs)+1)
	for _, m := range []string{"m1", "m2", "m3", "m9"} {
		out = append(out, adapters.Model{ID: f.Info().ID + "/" + m, Raw: m, Bridge: f.Info().ID})
	}
	return out, nil
}
func (f *reqFake) SetActiveAccount(id string) error {
	f.active = id
	if f.onSwitch != nil {
		f.onSwitch(id)
	}
	return nil
}
func (f *reqFake) Chat(ctx context.Context, req adapters.ChatRequest) ([]byte, error) {
	if req.Stream {
		return nil, errors.New("unexpected stream")
	}
	return []byte(`{"choices":[{"message":{"content":"` + f.Info().ID + ":" + f.active + ":" + req.Model + `"}}]}`), nil
}

func TestRandomRotationDistributionAndFallback(t *testing.T) {
	reg := NewRegistry()
	for _, id := range []string{"a", "b", "c"} {
		reg.Register(&routingFake{id: id})
	}
	pol := reg.RoutingPolicy()
	pol.Rotation.Mode = "random"
	if err := reg.SetRoutingPolicy(pol); err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for i := 0; i < 600; i++ {
		out, _, err := reg.ChatWithMedia(context.Background(), adapters.ChatRequest{Model: "auto"}, "r")
		if err != nil {
			t.Fatal(err)
		}
		for _, id := range []string{"a", "b", "c"} {
			if strings.Contains(string(out), `"content":"`+id+`"`) {
				counts[id]++
			}
		}
	}
	for _, id := range []string{"a", "b", "c"} {
		if counts[id] < 100 || counts[id] > 300 {
			t.Fatalf("random distribution skewed: %v", counts)
		}
	}
	// maxBridgeFallback=1 只试一个
	pol.Rotation.MaxBridgeFallback = 1
	if err := reg.SetRoutingPolicy(pol); err != nil {
		t.Fatal(err)
	}
	if _, _, err := reg.ChatWithMedia(context.Background(), adapters.ChatRequest{Model: "auto"}, "r"); err != nil {
		t.Fatal(err)
	}
	// 显式指定 source 不受随机影响
	for i := 0; i < 20; i++ {
		out, _, err := reg.ChatWithMedia(context.Background(), adapters.ChatRequest{Model: "b/m1"}, "r")
		if err != nil || !strings.Contains(string(out), `"content":"b"`) {
			t.Fatalf("explicit source affected by random: %v %s", err, out)
		}
	}
}

func TestAccountLevelModelSettingsRouting(t *testing.T) {
	dir := t.TempDir()
	reg := NewRegistry()
	a := &reqFake{routingFake: routingFake{id: "a"}, accIDs: []string{"a0", "a1"}, active: "a0"}
	b := &reqFake{routingFake: routingFake{id: "b"}, accIDs: []string{"b0"}, active: "b0"}
	reg.Register(a)
	reg.Register(b)
	reg.LoadRoutingPolicy(dir)

	store := reg.AccountSettings()
	// a0 只允许 m1，a1 只允许 m2；b0 允许 m3
	if err := store.Set("a", "a0", adapters.AccountModelSettings{EnabledModelIDs: []string{"m1"}}); err != nil {
		t.Fatal(err)
	}
	if err := store.Set("a", "a1", adapters.AccountModelSettings{EnabledModelIDs: []string{"m2"}}); err != nil {
		t.Fatal(err)
	}
	if err := store.Set("b", "b0", adapters.AccountModelSettings{EnabledModelIDs: []string{"m3"}}); err != nil {
		t.Fatal(err)
	}
	// auto 路由：m1 → a/a0；m2 → a/a1（active 冲突，临时切换后恢复）；m3 → b/b0
	for model, want := range map[string]string{"a/m1": `"content":"a:a0:m1"`, "a/m2": `"content":"a:a1:m2"`, "b/m3": `"content":"b:b0:m3"`} {
		out, _, err := reg.ChatWithMedia(context.Background(), adapters.ChatRequest{Model: model}, "r")
		if err != nil || !strings.Contains(string(out), want) {
			t.Fatalf("model %s: got %s err=%v want %s", model, out, err, want)
		}
	}
	if a.active != "a0" {
		t.Fatalf("active account not restored: %s", a.active)
	}
	// 没有任何账号允许 m9 → 明确错误
	if _, _, err := reg.ChatWithMedia(context.Background(), adapters.ChatRequest{Model: "m9"}, "r"); err == nil {
		t.Fatal("m9 should fail")
	}
	// 裸模型名在多个 source 重复 → 明确歧义错误与候选
	_, _, err := reg.ChatWithMedia(context.Background(), adapters.ChatRequest{Model: "m1"}, "r")
	var ambig *AmbiguousModelError
	if !errors.As(err, &ambig) || len(ambig.Candidates) < 2 {
		t.Fatalf("expected ambiguous model error, got %v", err)
	}
	// 图片模型账号级开关：a0 允许 m1 但不允许识图 m1
	if err := store.Set("a", "a0", adapters.AccountModelSettings{
		EnabledModelIDs: []string{"m1"}, ImageModelIDs: []string{"m2"},
	}); err == nil {
		// 这里只是存储层测试，API 层会校验子集；直接测 Allows
	}
	if store.Allows("a", "a0", "m1", true) {
		t.Fatal("a0 should not allow image on m1")
	}
	if !store.Allows("a", "a0", "m1", false) {
		t.Fatal("a0 should allow text on m1")
	}
	// 持久化验证
	reg2 := NewRegistry()
	reg2.LoadRoutingPolicy(dir)
	if reg2.AccountSettings().Get("a", "a0").EnabledModelIDs[0] != "m1" {
		t.Fatal("account settings not persisted")
	}
}
