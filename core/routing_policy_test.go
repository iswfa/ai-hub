package core

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"walingo-ai-hub/adapters"
)

type routingFake struct{ id string }

func (f *routingFake) Info() adapters.Info                       { return adapters.Info{ID: f.id, Label: f.id} }
func (f *routingFake) Start(ctx context.Context, port int) error { return nil }
func (f *routingFake) Stop() error                               { return nil }
func (f *routingFake) State() adapters.State                     { return adapters.State{Running: true, LoggedIn: true} }
func (f *routingFake) Models(ctx context.Context) ([]adapters.Model, error) {
	return []adapters.Model{{ID: f.id + "/m1", Raw: "m1", Bridge: f.id, Label: "M1"}}, nil
}
func (f *routingFake) Chat(ctx context.Context, req adapters.ChatRequest) ([]byte, error) {
	return []byte(`{"choices":[{"message":{"content":"` + f.id + `"}}]}`), nil
}
func (f *routingFake) MediaCapabilities(model string) adapters.MediaCapabilities {
	return adapters.MediaCapabilities{}
}
func (f *routingFake) Login(ctx context.Context) (map[string]any, error) { return nil, nil }
func (f *routingFake) AutoCapture(ctx context.Context) (bool, string)    { return true, "ok" }

func TestRoutingEnabledSubsetAndPersistence(t *testing.T) {
	dir := t.TempDir()
	reg := NewRegistry()
	reg.Register(&routingFake{id: "a"})
	reg.Register(&routingFake{id: "b"})
	reg.Register(&routingFake{id: "c"})
	reg.LoadRoutingPolicy(dir)

	if err := reg.SetRoutingPolicy(RoutingPolicy{EnabledBridges: []string{"b", "c"}}); err != nil {
		t.Fatal(err)
	}
	if len(reg.ordered()) != 2 || reg.ordered()[0].Info().ID != "b" {
		t.Fatalf("ordered wrong: %v", reg.ordered())
	}
	if err := reg.SetRoutingPolicy(RoutingPolicy{EnabledBridges: []string{"nope"}}); err == nil {
		t.Fatal("unknown bridge should fail")
	}
	reg2 := NewRegistry()
	reg2.Register(&routingFake{id: "a"})
	reg2.Register(&routingFake{id: "b"})
	reg2.LoadRoutingPolicy(dir)
	if len(reg2.ordered()) != 1 || reg2.ordered()[0].Info().ID != "b" {
		t.Fatalf("policy not persisted: %v", reg2.ordered())
	}
	if _, _, err := reg2.ChatWithMedia(context.Background(), adapters.ChatRequest{Model: "a/m1"}, "r1"); err == nil {
		t.Fatal("disabled explicit bridge should fail")
	}
	if _, err := filepath.Abs(filepath.Join(dir, "routing-policy.json")); err != nil {
		t.Fatal(err)
	}
}

func TestRoutingRotationAndGate(t *testing.T) {
	reg := NewRegistry()
	reg.Register(&routingFake{id: "a"})
	reg.Register(&routingFake{id: "b"})
	reg.SetOrder([]string{"a", "b"})

	for i := 0; i < 2; i++ {
		out, _, err := reg.ChatWithMedia(context.Background(), adapters.ChatRequest{Model: "auto"}, "r")
		if err != nil || !strings.Contains(string(out), `"content":"a"`) {
			t.Fatalf("ordered should start with a: %v %s", err, out)
		}
	}
	pol := reg.RoutingPolicy()
	pol.Rotation.Mode = "round_robin"
	if err := reg.SetRoutingPolicy(pol); err != nil {
		t.Fatal(err)
	}
	seq := []string{}
	for i := 0; i < 4; i++ {
		out, _, _ := reg.ChatWithMedia(context.Background(), adapters.ChatRequest{Model: "auto"}, "r")
		if strings.Contains(string(out), `"content":"a"`) {
			seq = append(seq, "a")
		} else {
			seq = append(seq, "b")
		}
	}
	if seq[0] == seq[1] || seq[1] == seq[2] {
		t.Fatalf("round_robin not alternating: %v", seq)
	}

	pol.Gates.MaxConcurrentGlobal = 1
	pol.Gates.OnSaturated = "fail"
	if err := reg.SetRoutingPolicy(pol); err != nil {
		t.Fatal(err)
	}
	rel, err := reg.AcquireGlobalGate()
	if err != nil {
		t.Fatal(err)
	}
	_, _, gerr := reg.ChatWithMedia(context.Background(), adapters.ChatRequest{Model: "auto"}, "r")
	var ge *GateLimitError
	if !errors.As(gerr, &ge) || ge.Scope != "global" {
		t.Fatalf("expected GateLimitError, got %v", gerr)
	}
	rel()
	if _, _, err := reg.ChatWithMedia(context.Background(), adapters.ChatRequest{Model: "auto"}, "r"); err != nil {
		t.Fatalf("after release: %v", err)
	}
}
