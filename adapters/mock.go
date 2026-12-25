package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"time"
)

// Mock 是一个"假桥"，用来在没有任何真实桥的情况下验证整条链路：
// 端口分配 → 拉起 → 探活 → 列模型 → 转发对话 → 状态回报。
// 它自己起一个最小 HTTP 服务，行为模仿真实桥的 /v1/models 和 /v1/chat/completions。
type Mock struct {
	ID    string
	Label string

	mu   sync.Mutex
	port int
	srv  *http.Server
	ax   bool // 是否"已登录"
}

func NewMock(id, label string) *Mock { return &Mock{ID: id, Label: label} }

func (m *Mock) Info() Info {
	return Info{ID: m.ID, Label: m.Label, Hint: "点一下就模拟登录成功（这是骨架自检用的假桥）"}
}

func (m *Mock) Start(ctx context.Context, port int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.srv != nil {
		return nil
	}
	m.port = port
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"status": "ok", "accounts": b2i(m.ax)})
	})
	mux.HandleFunc("/v1/models", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{
			{"id": m.ID + "-demo-model"},
		}})
	})
	mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"id": "chatcmpl-mock", "object": "chat.completion",
			"choices": []map[string]any{{"index": 0, "message": map[string]string{
				"role": "assistant", "content": "（这是 " + m.Label + " 假桥的回复，用于验证链路）",
			}}},
		})
	})
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: mux}
	m.srv = srv
	go srv.Serve(ln)
	// 等它真起来
	for i := 0; i < 50; i++ {
		if c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 100*time.Millisecond); err == nil {
			c.Close()
			return nil
		}
		time.Sleep(20 * time.Millisecond)
	}
	return fmt.Errorf("mock 桥启动超时")
}

func (m *Mock) Stop() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = m.srv.Shutdown(ctx)
		m.srv = nil
	}
	m.port = 0
	return nil
}

func (m *Mock) State() State {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := State{Running: m.srv != nil, Port: m.port}
	if !st.Running {
		st.Message = "未启动"
		return st
	}
	st.LoggedIn = m.ax
	if m.ax {
		st.Accounts = 1
		st.Quota = "演示额度 9999"
		st.Message = "已就绪"
	} else {
		st.Message = "已启动 · 未登录"
	}
	return st
}

func (m *Mock) Models(ctx context.Context) ([]Model, error) {
	m.mu.Lock()
	ok := m.ax
	m.mu.Unlock()
	if !ok {
		return nil, nil
	}
	return []Model{{ID: m.ID + "/" + m.ID + "-demo-model", Raw: m.ID + "-demo-model", Bridge: m.ID, Label: "演示模型"}}, nil
}

func (m *Mock) Chat(ctx context.Context, req ChatRequest) ([]byte, error) {
	m.mu.Lock()
	p := m.port
	m.mu.Unlock()
	body, _ := json.Marshal(map[string]any{"model": req.Model, "messages": req.Messages, "stream": false})
	r, err := http.NewRequestWithContext(ctx, "POST", fmt.Sprintf("http://127.0.0.1:%d/v1/chat/completions", p), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	r.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return io.ReadAll(resp.Body)
}

func (m *Mock) Login(ctx context.Context) (map[string]any, error) {
	m.mu.Lock()
	m.ax = true
	m.mu.Unlock()
	return map[string]any{"mode": "auto", "message": "演示桥已模拟登录成功"}, nil
}

// AutoCapture 假桥第一次被扫就"抓到"，用来验证扫描窗口的推进逻辑。
func (m *Mock) AutoCapture(ctx context.Context) (bool, string) {
	m.mu.Lock()
	ax := m.ax
	m.mu.Unlock()
	if ax {
		return true, "已就绪"
	}
	if err := m.Start(ctx, 0); err != nil {
		return false, err.Error()
	}
	m.mu.Lock()
	m.ax = true
	m.mu.Unlock()
	return true, "模拟抓取成功"
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}
