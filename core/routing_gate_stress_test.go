package core

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"walingo-ai-hub/adapters"
)

// 闸门压测：并发下全局/单桥上限不被突破，槽位全部归还，不同桥互不阻塞。
type gateProbe struct {
	routingFake
	cur    *int64
	max    *int64
	global *int64
	gmax   *int64
}

func (p *gateProbe) Chat(ctx context.Context, req adapters.ChatRequest) ([]byte, error) {
	c := atomic.AddInt64(p.cur, 1)
	g := atomic.AddInt64(p.global, 1)
	for {
		m := atomic.LoadInt64(p.max)
		if c <= m || atomic.CompareAndSwapInt64(p.max, m, c) {
			break
		}
	}
	for {
		m := atomic.LoadInt64(p.gmax)
		if g <= m || atomic.CompareAndSwapInt64(p.gmax, m, g) {
			break
		}
	}
	time.Sleep(time.Millisecond)
	out, err := p.routingFake.Chat(ctx, req)
	atomic.AddInt64(p.cur, -1)
	atomic.AddInt64(p.global, -1)
	return out, err
}

func TestRoutingGateStress(t *testing.T) {
	reg := NewRegistry()
	var aCur, aMax, bCur, bMax, gCur, gMax int64
	reg.Register(&gateProbe{routingFake: routingFake{id: "a"}, cur: &aCur, max: &aMax, global: &gCur, gmax: &gMax})
	reg.Register(&gateProbe{routingFake: routingFake{id: "b"}, cur: &bCur, max: &bMax, global: &gCur, gmax: &gMax})
	if err := reg.SetRoutingPolicy(RoutingPolicy{
		Rotation: RoutingRotation{Mode: "round_robin"},
		Gates: RoutingGates{
			MaxConcurrentGlobal:    5,
			MaxConcurrentPerBridge: map[string]int{"a": 2, "b": 3},
			OnSaturated:            "wait",
			QueueTimeoutMs:         3000,
		},
	}); err != nil {
		t.Fatal(err)
	}
	sched := reg.sched
	const n = 120
	var okCount int64
	var wg sync.WaitGroup
	start := time.Now()
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			model := "a/m1"
			if i%2 == 1 {
				model = "b/m1"
			}
			out, _, err := reg.ChatWithMedia(context.Background(), adapters.ChatRequest{Model: model}, "stress")
			if err != nil {
				t.Errorf("chat %d failed: %v", i, err)
				return
			}
			if len(out) == 0 {
				t.Errorf("chat %d empty", i)
				return
			}
			atomic.AddInt64(&okCount, 1)
		}(i)
	}
	wg.Wait()
	if okCount != n {
		t.Fatalf("ok=%d, want %d", okCount, n)
	}
	stats := sched.Stats()
	if stats["globalInFlight"] != 0 {
		t.Fatalf("gate leaked: %v", stats)
	}
	per, _ := stats["perBridgeInFlight"].(map[string]int)
	if len(per) != 0 {
		t.Fatalf("per-bridge gate leaked: %v", per)
	}
	if gMax > 5 || aMax > 2 || bMax > 3 {
		t.Fatalf("gate breached: global=%d a=%d b=%d", gMax, aMax, bMax)
	}
	t.Logf("%d gated chats in %v; peak global=%d a=%d b=%d; no leak", n, time.Since(start), gMax, aMax, bMax)
}

func TestRoutingGateFailModeAndIsolation(t *testing.T) {
	reg := NewRegistry()
	reg.Register(&routingFake{id: "a"})
	reg.Register(&routingFake{id: "b"})
	if err := reg.SetRoutingPolicy(RoutingPolicy{
		Gates: RoutingGates{
			MaxConcurrentPerBridge: map[string]int{"a": 1},
			OnSaturated:            "fail",
		},
	}); err != nil {
		t.Fatal(err)
	}
	rel, err := reg.AcquireBridgeGate("a")
	if err != nil {
		t.Fatal(err)
	}
	// a 满：立刻失败；b 不受影响
	_, _, errA := reg.ChatWithMedia(context.Background(), adapters.ChatRequest{Model: "a/m1"}, "x")
	var ge *GateLimitError
	if !errors.As(errA, &ge) || ge.Scope != "bridge" || ge.Bridge != "a" {
		t.Fatalf("expected bridge a gate error: %v", errA)
	}
	if _, _, errB := reg.ChatWithMedia(context.Background(), adapters.ChatRequest{Model: "b/m1"}, "x"); errB != nil {
		t.Fatalf("bridge b should be unaffected: %v", errB)
	}
	rel()
	if _, _, errA := reg.ChatWithMedia(context.Background(), adapters.ChatRequest{Model: "a/m1"}, "x"); errA != nil {
		t.Fatalf("a after release: %v", errA)
	}
}
