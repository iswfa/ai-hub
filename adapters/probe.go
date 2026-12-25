package adapters

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

// Probe 是"只探测登录态、还没接转发"的适配器。
//
// 用途：扫描窗口里能判断某个客户端**本机是否已登录**（看它的 Cookie 文件），
// 让用户立刻看到"这个我认到了"；真正的对话转发要等对应的桥运行时接进来
// （Loomy → loomy2api，DuMate → dumate2api）。
//
// 它**不会假装能用**：Models 返回空、Chat 明确报"转发还没接"。
type Probe struct {
	ID    string
	Label string
	Hint  string
	// cookiePaths 是候选的 Cookie 文件（存在且非空 = 本机登录过）
	cookiePaths []string
	// runtimeName 是真正接转发需要的桥运行时，用于提示文案
	runtimeName string

	mu       sync.Mutex
	captured bool
	detail   string
}

func NewProbe(id, label, hint, runtimeName string, cookiePaths ...string) *Probe {
	return &Probe{ID: id, Label: label, Hint: hint, runtimeName: runtimeName, cookiePaths: cookiePaths}
}

func (p *Probe) Info() Info { return Info{ID: p.ID, Label: p.Label, Hint: p.Hint} }

func (p *Probe) Start(ctx context.Context, port int) error {
	// 探测型没有进程可拉；只要本机有登录态就算"启动成功"
	if ok, msg := p.AutoCapture(ctx); !ok {
		return fmt.Errorf("%s", msg)
	}
	return nil
}

func (p *Probe) Stop() error {
	p.mu.Lock()
	p.captured = false
	p.detail = ""
	p.mu.Unlock()
	return nil
}

func (p *Probe) State() State {
	p.mu.Lock()
	captured, detail := p.captured, p.detail
	p.mu.Unlock()
	st := State{Running: captured, LoggedIn: captured}
	if captured {
		st.Accounts = 1
		st.Message = detail
	} else {
		st.Message = "未检测到本机登录态"
	}
	return st
}

// Models / Chat：明确"转发还没接"，不给假象。
func (p *Probe) Models(ctx context.Context) ([]Model, error) { return nil, nil }

func (p *Probe) Chat(ctx context.Context, req ChatRequest) ([]byte, error) {
	return nil, fmt.Errorf("%s 的对话转发还没接入（需要 %s 运行时）", p.Label, p.runtimeName)
}

func (p *Probe) Login(ctx context.Context) (map[string]any, error) {
	ok, msg := p.AutoCapture(ctx)
	return map[string]any{"mode": "auto", "message": msg, "captured": ok}, nil
}

// AutoCapture 看本机 Cookie 文件在不在、有没有内容。
func (p *Probe) AutoCapture(ctx context.Context) (bool, string) {
	for _, cp := range p.cookiePaths {
		if st, err := os.Stat(cp); err == nil && !st.IsDir() && st.Size() > 1024 {
			p.mu.Lock()
			p.captured = true
			p.detail = fmt.Sprintf("已检测到本机登录态（%s，%d KB）· 转发待接入", filepath.Base(filepath.Dir(filepath.Dir(cp))), st.Size()/1024)
			p.mu.Unlock()
			return true, p.detail
		}
	}
	p.mu.Lock()
	p.captured = false
	p.mu.Unlock()
	return false, "没找到本机登录态，请先打开并登录 " + p.Label + " 客户端"
}
