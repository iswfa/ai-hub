package core

import (
	"context"
	"sync"
	"time"

	"walingo-ai-hub/adapters"
)

// ScanResult 是某个桥在一次扫描窗口里的状态。
type ScanResult struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	State   string `json:"state"` // captured / waiting / probing / needs-manual / failed
	Message string `json:"message"`
	At      int64  `json:"at"` // 更新时间（unix 秒），0=从未
}

// Scan 是"扫描窗口"：给用户一段时间，逐个打开各 AI 客户端，
// hub 在窗口内反复尝试**无交互抓取**本机登录态，谁先就绪谁先算抓到。
type Scan struct {
	reg *Registry

	mu       sync.Mutex
	active   bool
	deadline time.Time
	seconds  int
	results  map[string]*ScanResult
	probing  map[string]bool
	stopCh   chan struct{}
}

func NewScan(reg *Registry) *Scan {
	return &Scan{reg: reg, results: map[string]*ScanResult{}, probing: map[string]bool{}}
}

// Start 开始一个扫描窗口。seconds<=0 时默认 180。
func (s *Scan) Start(seconds int) {
	if seconds <= 0 {
		seconds = 180
	}
	if seconds > 900 {
		seconds = 900
	}
	s.mu.Lock()
	if s.stopCh != nil {
		close(s.stopCh)
	}
	s.active = true
	s.seconds = seconds
	s.deadline = time.Now().Add(time.Duration(seconds) * time.Second)
	s.results = map[string]*ScanResult{}
	s.probing = map[string]bool{}
	for _, b := range s.reg.Bridges() {
		id := b["id"].(string)
		s.results[id] = &ScanResult{ID: id, Label: b["label"].(string), State: "waiting", Message: "等待中"}
	}
	ch := make(chan struct{})
	s.stopCh = ch
	s.mu.Unlock()

	go s.loop(ch)
}

// Stop 提前结束扫描。
func (s *Scan) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopCh != nil {
		close(s.stopCh)
		s.stopCh = nil
	}
	s.active = false
}

// Status 返回当前扫描进度，供宿主 UI 轮询。
func (s *Scan) Status() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	res := make([]*ScanResult, 0, len(s.results))
	for _, r := range s.results {
		cp := *r
		res = append(res, &cp)
	}
	remaining := 0
	if s.active {
		remaining = int(time.Until(s.deadline).Seconds())
		if remaining < 0 {
			remaining = 0
		}
	}
	captured := 0
	for _, r := range res {
		if r.State == "captured" {
			captured++
		}
	}
	return map[string]any{
		"active": s.active, "remaining": remaining, "seconds": s.seconds,
		"captured": captured, "total": len(res), "bridges": res,
	}
}

func (s *Scan) loop(ch chan struct{}) {
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	// 先立刻扫一轮，别让用户等 2 秒
	s.sweep(ch)
	for {
		select {
		case <-ch:
			return
		case <-tick.C:
			s.mu.Lock()
			done := time.Now().After(s.deadline)
			s.mu.Unlock()
			if done {
				s.finish()
				return
			}
			s.sweep(ch)
		}
	}
}

// sweep 对每个还没抓到的桥并发尝试一次自动抓取。
func (s *Scan) sweep(ch chan struct{}) {
	s.reg.mu.RLock()
	list := append([]adapters.Adapter(nil), s.reg.adapters...)
	s.reg.mu.RUnlock()

	for _, a := range list {
		id := a.Info().ID
		s.mu.Lock()
		r := s.results[id]
		skip := r == nil || r.State == "captured" || r.State == "needs-manual" || s.probing[id]
		if !skip {
			s.probing[id] = true
			r.State, r.Message = "probing", "正在检测…"
		}
		s.mu.Unlock()
		if skip {
			continue
		}

		go func(a adapters.Adapter, id string) {
			defer func() {
				s.mu.Lock()
				s.probing[id] = false
				s.mu.Unlock()
			}()
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			ok, msg := a.AutoCapture(ctx)
			select {
			case <-ch: // 扫描已结束，丢弃结果
				return
			default:
			}
			s.mu.Lock()
			defer s.mu.Unlock()
			if r := s.results[id]; r != nil {
				r.At = time.Now().Unix()
				if ok {
					r.State, r.Message = "captured", msg
				} else {
					r.State, r.Message = "waiting", msg
				}
			}
		}(a, id)
	}
}

// finish 窗口到点：还在等待的标成"超时未抓到"。
func (s *Scan) finish() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.active = false
	for _, r := range s.results {
		if r.State == "waiting" || r.State == "probing" {
			r.State, r.Message = "failed", "窗口内没抓到这个客户端的登录态"
		}
	}
	if s.stopCh != nil {
		close(s.stopCh)
		s.stopCh = nil
	}
}
