package core

// 宿主可编排的路由/调度策略（v1）。
// 设计原则：
//   - hub 不写死任何并发/速率上限，所有闸门默认 0（不限），由宿主按自己的用户量下发；
//   - 策略是可选的：不设置时与旧行为完全一致（全部桥启用、按 /api/order 顺序、不做闸门）；
//   - 只声明 hub 真正强制执行的语义，未强制的（如账号级并发）如实标为 delegated，
//     由各桥自己的号池/冷却管理，避免给宿主虚假承诺；
//   - 未来新增桥只需 Register，策略里的桥 id 是开放集合，宿主通过 GET /api/routing 发现。

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

func nowMs() int64 { return time.Now().UnixMilli() }
func sleepShort()  { time.Sleep(20 * time.Millisecond) }

type RoutingRotation struct {
	// Mode：ordered（默认，按 order 逐桥尝试，失败换下一桥）、sticky（只试首选桥，不跨桥）、
	// round_robin（每轮从下一个桥开始，失败仍按序继续）、random（每次随机打乱候选顺序）。
	Mode string `json:"mode"`
	// MaxBridgeFallback：无指定桥时最多尝试几个桥（0=不限）。
	MaxBridgeFallback int `json:"maxBridgeFallback"`
}

type RoutingGates struct {
	// 全局并发上限（0=不限）。
	MaxConcurrentGlobal int `json:"maxConcurrentGlobal"`
	// 单桥并发上限（0=不限）。桥 id 是开放集合，未来新桥自动生效。
	MaxConcurrentPerBridge map[string]int `json:"maxConcurrentPerBridge"`
	// 排队满时：wait（默认，最多等 QueueTimeoutMs）/ fail（立即 429 + Retry-After）。
	OnSaturated    string `json:"onSaturated"`
	QueueTimeoutMs int    `json:"queueTimeoutMs"`
}

type RoutingPolicy struct {
	// EnabledBridges：nil/空 = 全部已登录桥；非空 = 只启用列出的桥（未知 id 校验时忽略/报错由 API 层决定）。
	EnabledBridges []string        `json:"enabledBridges,omitempty"`
	Rotation       RoutingRotation `json:"rotation"`
	Gates          RoutingGates    `json:"gates"`
}

func defaultRoutingPolicy() RoutingPolicy {
	return RoutingPolicy{Rotation: RoutingRotation{Mode: "ordered"}, Gates: RoutingGates{OnSaturated: "wait", QueueTimeoutMs: 2000}}
}

func routingPolicyPath(dataDir string) string {
	if strings.TrimSpace(dataDir) == "" {
		return ""
	}
	return filepath.Join(dataDir, "routing-policy.json")
}

func loadRoutingPolicy(dataDir string) RoutingPolicy {
	p := routingPolicyPath(dataDir)
	if p == "" {
		return defaultRoutingPolicy()
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return defaultRoutingPolicy()
	}
	var pol RoutingPolicy
	if json.Unmarshal(raw, &pol) != nil {
		return defaultRoutingPolicy()
	}
	normalizeRoutingPolicy(&pol)
	return pol
}

func saveRoutingPolicy(dataDir string, pol RoutingPolicy) error {
	p := routingPolicyPath(dataDir)
	if p == "" {
		return nil
	}
	b, err := json.MarshalIndent(pol, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, p); err != nil {
		_ = os.Remove(tmp)
		return os.WriteFile(p, b, 0o600)
	}
	return nil
}

func normalizeRoutingPolicy(pol *RoutingPolicy) {
	if pol.Rotation.Mode == "" {
		pol.Rotation.Mode = "ordered"
	}
	if pol.Rotation.Mode != "" && pol.Rotation.Mode != "ordered" && pol.Rotation.Mode != "sticky" && pol.Rotation.Mode != "round_robin" && pol.Rotation.Mode != "random" {
		pol.Rotation.Mode = "ordered"
	}
	if pol.Gates.OnSaturated == "" {
		pol.Gates.OnSaturated = "wait"
	}
	if pol.Gates.OnSaturated != "wait" && pol.Gates.OnSaturated != "fail" {
		pol.Gates.OnSaturated = "wait"
	}
	if pol.Gates.QueueTimeoutMs < 0 {
		pol.Gates.QueueTimeoutMs = 0
	}
	if pol.Gates.MaxConcurrentGlobal < 0 {
		pol.Gates.MaxConcurrentGlobal = 0
	}
	if pol.Gates.MaxConcurrentPerBridge != nil {
		for k, v := range pol.Gates.MaxConcurrentPerBridge {
			if v < 0 {
				delete(pol.Gates.MaxConcurrentPerBridge, k)
			}
		}
	}
	if len(pol.EnabledBridges) > 0 {
		seen := map[string]bool{}
		out := make([]string, 0, len(pol.EnabledBridges))
		for _, id := range pol.EnabledBridges {
			id = strings.TrimSpace(id)
			if id != "" && !seen[id] {
				seen[id] = true
				out = append(out, id)
			}
		}
		pol.EnabledBridges = out
	}
}

func validateRoutingPolicy(pol RoutingPolicy, knownBridges map[string]bool, strictEnabled bool) error {
	if pol.Rotation.Mode != "" && pol.Rotation.Mode != "ordered" && pol.Rotation.Mode != "sticky" && pol.Rotation.Mode != "round_robin" && pol.Rotation.Mode != "random" {
		return fmt.Errorf("rotation.mode 只支持 ordered / sticky / round_robin / random")
	}
	if pol.Gates.OnSaturated != "" && pol.Gates.OnSaturated != "wait" && pol.Gates.OnSaturated != "fail" {
		return fmt.Errorf("gates.onSaturated 只支持 wait / fail")
	}
	if pol.Rotation.MaxBridgeFallback < 0 || pol.Gates.MaxConcurrentGlobal < 0 || pol.Gates.QueueTimeoutMs < 0 {
		return fmt.Errorf("数值字段不能为负")
	}
	for k, v := range pol.Gates.MaxConcurrentPerBridge {
		if v < 0 {
			return fmt.Errorf("gates.maxConcurrentPerBridge[%s] 不能为负", k)
		}
		if strictEnabled && !knownBridges[k] {
			return fmt.Errorf("未知的桥 %s", k)
		}
	}
	if strictEnabled {
		for _, id := range pol.EnabledBridges {
			if !knownBridges[id] {
				return fmt.Errorf("未知的桥 %s", id)
			}
		}
	}
	return nil
}

// RoutingScheduler 执行 hub 层闸门（全局 + 单桥），并发安全。
type RoutingScheduler struct {
	mu      sync.Mutex
	global  int
	per     map[string]int
	waiters int
}

func newRoutingScheduler() *RoutingScheduler {
	return &RoutingScheduler{per: map[string]int{}}
}

// Acquire 获取一个请求槽位；返回 release 与是否被限流（被限流时只填 retryAfterMs）。
// 注意：wait 模式等待时不能一直持锁，用条件变量简化为短轮询（策略变更很低频）。
func (s *RoutingScheduler) Acquire(bridge string, gates RoutingGates) (release func(), retryAfterMs int64) {
	limG, limB := gates.MaxConcurrentGlobal, gates.MaxConcurrentPerBridge[bridge]
	if limG <= 0 && limB <= 0 {
		return func() {}, 0
	}
	deadline := int64(0)
	if gates.OnSaturated == "wait" {
		deadline = nowMs() + int64(gates.QueueTimeoutMs)
	}
	for {
		s.mu.Lock()
		if (limG <= 0 || s.global < limG) && (limB <= 0 || s.per[bridge] < limB) {
			s.global++
			s.per[bridge]++
			s.mu.Unlock()
			var once sync.Once
			return func() {
				once.Do(func() {
					s.mu.Lock()
					s.global--
					if s.per[bridge] <= 1 {
						delete(s.per, bridge)
					} else {
						s.per[bridge]--
					}
					s.mu.Unlock()
				})
			}, 0
		}
		s.waiters++
		s.mu.Unlock()
		if gates.OnSaturated != "wait" || nowMs() >= deadline {
			s.mu.Lock()
			s.waiters--
			s.mu.Unlock()
			return nil, 1000 // 建议 1 秒后重试（无上游真值时给保守提示）
		}
		sleepShort()
	}
}

// Stats 返回闸门当前占用情况（供 /api/routing 展示）。
func (s *RoutingScheduler) Stats() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	per := make(map[string]int, len(s.per))
	for k, v := range s.per {
		per[k] = v
	}
	return map[string]any{"globalInFlight": s.global, "perBridgeInFlight": per, "waiters": s.waiters}
}

func sortedKeys(m map[string]int) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
