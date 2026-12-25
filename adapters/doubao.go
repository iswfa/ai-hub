package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Doubao 是豆包适配器：spawn 现成的 doubao2api.exe。
// 它自己会读 %LOCALAPPDATA%\Doubao\User Data 的 Cookie（DPAPI 解密），
// 所以我们这边的"自动抓取"只要确认那个目录里有 Cookies 就够了。
type Doubao struct {
	exePath  string // bridge 可执行文件
	dataDir  string // 豆包客户端 User Data
	stateDir string // 桥自己的状态文件目录

	mu      sync.Mutex
	cmd     *exec.Cmd
	port    int
	ready   bool
	lastErr string
	stderr  string
}

func NewDoubao(exePath, stateDir string) *Doubao {
	return &Doubao{exePath: exePath, dataDir: doubaoUserData(), stateDir: stateDir}
}

func (d *Doubao) Info() Info {
	return Info{ID: "doubao", Label: "豆包", Hint: "打开豆包客户端登录一次即可，本组件直接读取本机登录态"}
}

// AutoCapture 只做一件事：本机豆包登录过吗？有 Cookies 就算能抓。
func (d *Doubao) AutoCapture(ctx context.Context) (bool, string) {
	if d.dataDir == "" {
		return false, "没找到豆包客户端数据目录，请先安装并登录豆包客户端"
	}
	if d.State().LoggedIn {
		return true, "已就绪"
	}
	// 有登录态就顺手拉起来（扫描窗口里反复调，只成功一次）
	if err := d.Start(ctx, 0); err != nil {
		return false, err.Error()
	}
	if d.State().LoggedIn {
		return true, "已读取本机登录态"
	}
	return false, "已找到豆包数据，但还没就绪"
}

func (d *Doubao) Start(ctx context.Context, port int) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.cmd != nil && d.cmd.Process != nil {
		return nil
	}
	if d.exePath == "" {
		return fmt.Errorf("找不到 doubao2api.exe")
	}
	// 同一豆包多次导入 ⇒ doubao2api 按 cookie 派生 id ⇒ 同名多条（面板显示"2 个账号"）。
	// 启动前按 name 去重，只留 last_used 最新的一条。
	doubaoDedupeState(d.stateDir)
	if d.dataDir == "" {
		return fmt.Errorf("没找到豆包客户端数据目录（请先打开豆包登录一次）")
	}
	if port == 0 {
		p, err := freePortLocal()
		if err != nil {
			return err
		}
		port = p
	}
	// stateDir 可以是目录，也可以直接是**状态文件完整路径**（WaLingo 用 <userData>/bridge-state.json）
	state := d.stateDir
	if !strings.HasSuffix(strings.ToLower(state), ".json") {
		_ = os.MkdirAll(state, 0o755)
		state = filepath.Join(state, "doubao-state.json")
	} else if dir := filepath.Dir(state); dir != "" {
		_ = os.MkdirAll(dir, 0o755)
	}

	cmd := exec.Command(d.exePath,
		"-port", fmt.Sprint(port),
		"-doubao-dir", d.dataDir,
		"-data", state,
	)
	cmd.SysProcAttr = hiddenProcAttr()
	var errBuf bytes.Buffer
	cmd.Stderr = &errBuf
	cmd.Stdout = io.Discard
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("拉起豆包桥失败：%w", err)
	}
	d.cmd, d.port, d.ready = cmd, port, false
	d.stderr = ""

	// 等 /readyz（首次要 DPAPI 解密 Cookie，通常 1-3 秒）
	// 🔴 这里**不能调 probeReady()**——它自己会抢 d.mu，而本函数持锁 ⇒ 死锁。
	// 用不碰锁的 readyz(port) 探测。
	deadline := time.Now().Add(25 * time.Second)
	for time.Now().Before(deadline) {
		if cmd.ProcessState != nil && cmd.ProcessState.Exited() {
			d.lastErr = "豆包桥已退出：" + truncate(errBuf.String(), 200)
			d.cmd = nil
			return fmt.Errorf("%s", d.lastErr)
		}
		if d.readyz(port) {
			d.ready, d.lastErr = true, ""
			return nil
		}
		time.Sleep(400 * time.Millisecond)
	}
	d.lastErr = "豆包桥启动超时（" + truncate(errBuf.String(), 160) + "）"
	return fmt.Errorf("%s", d.lastErr)
}

func (d *Doubao) Stop() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.cmd != nil && d.cmd.Process != nil {
		_ = d.cmd.Process.Kill()
		_, _ = d.cmd.Process.Wait()
	}
	d.cmd, d.port, d.ready = nil, 0, false
	return nil
}

func (d *Doubao) State() State {
	d.mu.Lock()
	port, ready, cmd := d.port, d.ready, d.cmd
	lastErr := d.lastErr
	d.mu.Unlock()

	st := State{Port: port}
	if cmd == nil || cmd.Process == nil {
		st.Message = "未启动"
		if lastErr != "" {
			st.Message = lastErr
		}
		return st
	}
	st.Running = true
	if !ready {
		st.Message = "启动中…"
		return st
	}
	// /health 拿账号数
	if h, err := d.health(); err == nil {
		st.LoggedIn = h.Accounts > 0
		st.Accounts = h.Accounts
		if st.LoggedIn {
			st.Message = "已就绪"
		} else {
			st.Message = "已启动 · 未读到登录态"
		}
	} else {
		st.Message = "桥无响应"
	}
	return st
}

func (d *Doubao) Models(ctx context.Context) ([]Model, error) {
	d.mu.Lock()
	port, ready := d.port, d.ready
	d.mu.Unlock()
	if !ready {
		return nil, nil
	}
	r, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/v1/models", port))
	if err != nil {
		return nil, err
	}
	defer r.Body.Close()
	var j struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(r.Body).Decode(&j); err != nil {
		return nil, err
	}
	out := make([]Model, 0, len(j.Data))
	for _, m := range j.Data {
		out = append(out, Model{ID: "doubao/" + m.ID, Raw: m.ID, Bridge: "doubao"})
	}
	return out, nil
}

func (d *Doubao) Chat(ctx context.Context, req ChatRequest) ([]byte, error) {
	d.mu.Lock()
	port, ready := d.port, d.ready
	d.mu.Unlock()
	if !ready {
		return nil, fmt.Errorf("豆包桥未就绪")
	}
	body, _ := json.Marshal(map[string]any{"model": req.Model, "messages": req.Messages, "stream": false})
	r, err := http.NewRequestWithContext(ctx, "POST", fmt.Sprintf("http://127.0.0.1:%d/v1/chat/completions", port), bytes.NewReader(body))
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

func (d *Doubao) Login(ctx context.Context) (map[string]any, error) {
	if d.dataDir == "" {
		return map[string]any{"mode": "manual", "message": "请先安装并打开豆包客户端，登录一次"}, nil
	}
	if ok, msg := d.AutoCapture(ctx); ok {
		return map[string]any{"mode": "auto", "message": msg}, nil
	} else {
		return map[string]any{"mode": "manual", "message": msg}, nil
	}
}

// ---- 内部 ----

type dbHealth struct {
	Accounts int `json:"accounts"`
	Ready    int `json:"ready"`
}

func (d *Doubao) health() (dbHealth, error) {
	d.mu.Lock()
	port := d.port
	d.mu.Unlock()
	var h dbHealth
	c := http.Client{Timeout: 2500 * time.Millisecond}
	r, err := c.Get(fmt.Sprintf("http://127.0.0.1:%d/health", port))
	if err != nil {
		return h, err
	}
	defer r.Body.Close()
	if err := json.NewDecoder(r.Body).Decode(&h); err != nil {
		return h, err
	}
	return h, nil
}

// readyz 探测指定端口是否就绪。**不碰任何锁**，可被持锁的 Start 调用。
func (d *Doubao) readyz(port int) bool {
	c := http.Client{Timeout: 1500 * time.Millisecond}
	r, err := c.Get(fmt.Sprintf("http://127.0.0.1:%d/readyz", port))
	if err != nil {
		return false
	}
	defer r.Body.Close()
	var j struct {
		Ready int `json:"ready"`
	}
	if err := json.NewDecoder(r.Body).Decode(&j); err != nil {
		return false
	}
	return j.Ready > 0
}

// doubaoUserData 找豆包客户端数据目录（普通版优先，其次工作版）。
func doubaoUserData() string {
	bases := []string{os.Getenv("LOCALAPPDATA"), os.Getenv("APPDATA")}
	cands := []string{}
	for _, b := range bases {
		if b == "" {
			continue
		}
		cands = append(cands,
			filepath.Join(b, "Doubao", "User Data"),
			filepath.Join(b, "DoubaoWork", "User Data"),
		)
	}
	for _, c := range cands {
		if fileExists(filepath.Join(c, "Local State")) && fileExists(filepath.Join(c, "Default", "Network", "Cookies")) {
			return c
		}
	}
	return ""
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

func freePortLocal() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// doubaoDedupeState 对 bridge-state.json 按 name 去重（只留 last_used 最大的那条）。
// WaLingo 的 bridge-manager.js 里也有一份同逻辑（两条入口都要防）。
func doubaoDedupeState(statePath string) int {
	p := statePath
	if !strings.HasSuffix(strings.ToLower(p), ".json") {
		p = filepath.Join(p, "doubao-state.json")
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return 0
	}
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil {
		return 0
	}
	list, _ := doc["accounts"].([]any)
	if len(list) <= 1 {
		return 0
	}
	keep := map[string]int{} // name -> 最优下标
	for i, v := range list {
		a, _ := v.(map[string]any)
		name, _ := a["name"].(string)
		if name == "" {
			name, _ = a["id"].(string)
		}
		lu := int64(0)
		if f, ok := a["last_used"].(float64); ok {
			lu = int64(f)
		}
		cur, ok := keep[name]
		if !ok {
			keep[name] = i
			continue
		}
		curA, _ := list[cur].(map[string]any)
		curLU := int64(0)
		if f, ok := curA["last_used"].(float64); ok {
			curLU = int64(f)
		}
		if lu > curLU || (lu == curLU && i > cur) {
			keep[name] = i
		}
	}
	if len(keep) == len(list) {
		return 0
	}
	kept := map[int]bool{}
	for _, i := range keep {
		kept[i] = true
	}
	out := make([]any, 0, len(keep))
	for i, v := range list {
		if kept[i] {
			out = append(out, v)
		}
	}
	doc["accounts"] = out
	nb, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return 0
	}
	if os.WriteFile(p, nb, 0o644) != nil {
		return 0
	}
	return len(list) - len(out)
}
