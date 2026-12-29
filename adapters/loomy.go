package adapters

// 讯飞 Loomy 适配器 —— 纯 Go，零运行时依赖。
//
// 协议依据 loomy2api（MIT）：docs/PROTOCOL.md + upstream.py + account.py + signer.py + crypto.py。
//   · 模型网关 https://loomyad.xunfei.cn/api/v1 是 OpenAI 兼容的，session 直接当 Bearer（useSessionAuth）
//   · 每次请求必须带 traceparent，否则上游会挂到超时
//   · 登录态优先读官方客户端：C:\Users\Public\Loomy\<hash>\userData\auth-session.json（明文 JSON）
//   · session 过期时，若存了手机号+密码，就用 account.py 那套（RSA 加密 + HMAC 签名）自动重登
//
// 不 spawn 任何进程；不依赖 Python/Node。

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// loomyPoolEntry 是号池里的一份登录态（一个 auth-session.json = 一个 Loomy 账号）。
type loomyPoolEntry struct {
	session string
	userID  string
	phone   string
	srcFile string
}

type Loomy struct {
	mu       sync.RWMutex
	accounts []loomyPoolEntry // 号池：客户端扫到的全部登录态
	pickIdx  int              // 轮询游标（401/403 切下一个）
	session  string
	userID   string
	phone    string
	srcFile  string
	lastErr  string
	ok       bool
	ident    loomyIdentity
	acct     *loomyAccountClient
	storeDir string
	client   *http.Client

	// 429 冷却（按 账号+路径+模型；避免重复请求延长上游惩罚窗口）。
	coolMu sync.Mutex
	cool   map[string]loomyCool

	// 模型目录里各模型是否可识图（capabilities.vision && input_modalities 含 image）。
	mediaMu     sync.RWMutex
	mediaImages map[string]bool
}

type loomyCool struct {
	until time.Time
	code  string
}

// loomyStore 是组件自己落盘的账号状态（密码可选，用于自动续期）。
type loomyStore struct {
	Phone     string        `json:"phone"`
	Password  string        `json:"password,omitempty"`
	Identity  loomyIdentity `json:"identity"`
	Session   string        `json:"session,omitempty"`
	SessionAt int64         `json:"sessionAt,omitempty"`
}

func NewLoomy(storeDir string) *Loomy {
	ident := newLoomyIdentity()
	l := &Loomy{
		storeDir: storeDir,
		ident:    ident,
		acct:     newLoomyAccountClient(ident),
		client:   &http.Client{Timeout: 90 * time.Second},
	}
	l.loadStore()
	return l
}

func (l *Loomy) Info() Info {
	return Info{ID: "loomy", Label: "讯飞 Loomy",
		Hint: "打开 Loomy 客户端登录一次即可；也可填手机号密码让组件自动续期"}
}

// ---- 持久化 ----

func (l *Loomy) storePath() string {
	if l.storeDir == "" {
		return ""
	}
	return filepath.Join(l.storeDir, "account.json")
}

func (l *Loomy) loadStore() {
	p := l.storePath()
	if p == "" {
		return
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return
	}
	var st loomyStore
	if json.Unmarshal(b, &st) != nil {
		return
	}
	l.mu.Lock()
	if st.Identity.DeviceID != "" {
		l.ident = st.Identity
		l.acct = newLoomyAccountClient(st.Identity)
	}
	if st.Session != "" {
		l.session, l.userID, l.phone = st.Session, "", st.Phone
	}
	l.mu.Unlock()
}

func (l *Loomy) saveStore(st loomyStore) {
	p := l.storePath()
	if p == "" {
		return
	}
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	b, _ := json.MarshalIndent(st, "", "  ")
	_ = os.WriteFile(p, b, 0o600)
}

func (l *Loomy) readStorePassword() string {
	p := l.storePath()
	if p == "" {
		return ""
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	var st loomyStore
	if json.Unmarshal(b, &st) != nil {
		return ""
	}
	return st.Password
}

// persistSession 把当前 session 落盘（保留已存的密码）。
func (l *Loomy) persistSession() {
	l.mu.RLock()
	st := loomyStore{
		Phone: l.phone, Identity: l.ident,
		Session: l.session, SessionAt: time.Now().Unix(),
	}
	l.mu.RUnlock()
	st.Password = l.readStorePassword()
	l.saveStore(st)
}

// SetCredentials 保存手机号+密码并立刻验证登录（用于 session 过期后自动续期）。
func (l *Loomy) SetCredentials(ctx context.Context, phone, password string) error {
	if phone == "" || password == "" {
		return fmt.Errorf("手机号和密码都要填")
	}
	if _, err := l.loginWithPassword(ctx, phone, password); err != nil {
		return err
	}
	st := loomyStore{Phone: phone, Password: password, Identity: l.ident}
	l.mu.RLock()
	st.Session, st.SessionAt = l.session, time.Now().Unix()
	l.mu.RUnlock()
	l.saveStore(st)
	return nil
}

// ---- Adapter 接口 ----

func (l *Loomy) Start(ctx context.Context, port int) error {
	if ok, msg := l.AutoCapture(ctx); !ok {
		return fmt.Errorf("%s", msg)
	}
	return nil
}

func (l *Loomy) Stop() error {
	l.mu.Lock()
	l.ok = false
	l.mu.Unlock()
	return nil
}

func (l *Loomy) State() State {
	l.mu.RLock()
	ok, phone, lastErr := l.ok, l.phone, l.lastErr
	nAcc := len(l.accounts)
	l.mu.RUnlock()
	st := State{Running: ok, LoggedIn: ok}
	if ok {
		st.Accounts = nAcc
		if st.Accounts == 0 {
			st.Accounts = 1 // 自有 session / 密码登录的兜底
		}
		st.Message = maskTail(phone)
		if nAcc > 1 {
			st.Message += fmt.Sprintf(" +%d 账号（自动轮换）", nAcc-1)
		}
	} else if lastErr != "" {
		st.Message = lastErr
	} else {
		st.Message = "未检测到登录态"
	}
	return st
}

func (l *Loomy) Models(ctx context.Context) ([]Model, error) {
	body, err := l.callModel(ctx, http.MethodGet, "/models", nil)
	if err != nil {
		return nil, err
	}
	var j struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(body, &j); err != nil {
		return nil, err
	}
	out, images := loomyCatalogModels(j.Data)
	l.mediaMu.Lock()
	l.mediaImages = images
	l.mediaMu.Unlock()
	return out, nil
}

// loomyCatalogModels 解析上游 /models（照 DSH dsh-connect-loomy-pro 的 catalog.ts）：
//   - 只收 type=chat、protocol=openai_chat、输出含 text 的模型；排除 auto（上游对未知模型
//     会静默回落 spark-x2.6 并计费，不能放进来）；
//   - context_length → contextWindow；capabilities.vision && input_modalities 含 image → 可识图；
//   - reasoning_efforts / default_reasoning_effort → 推理档位；
//   - billing_effective_multiplier / billing_multiplier 或名称里的 (xN) → 倍率。
func loomyCatalogModels(list []map[string]any) ([]Model, map[string]bool) {
	out := make([]Model, 0, len(list))
	images := map[string]bool{}
	for _, m := range list {
		id, _ := m["id"].(string)
		id = strings.TrimSpace(id)
		if id == "" || strings.EqualFold(id, "auto") {
			continue
		}
		if typ, _ := m["type"].(string); !strings.EqualFold(strings.TrimSpace(typ), "chat") {
			continue
		}
		if proto, _ := m["protocol"].(string); strings.TrimSpace(proto) != "openai_chat" {
			continue
		}
		caps, _ := m["capabilities"].(map[string]any)
		if outs, ok := caps["output_modalities"].([]any); ok && len(outs) > 0 {
			hasText := false
			for _, o := range outs {
				if s, ok := o.(string); ok && s == "text" {
					hasText = true
					break
				}
			}
			if !hasText {
				continue
			}
		}
		// 上游在 billing_effective_multiplier / billing_multiplier 里给倍率
		// （照 dsh-connect-desktop 的 catalog.ts）；没有就留 nil。
		var mult *float64
		for _, k := range []string{"billing_effective_multiplier", "billing_multiplier"} {
			if p := parseMultiplierValue(m[k]); p != nil {
				mult = p
				break
			}
		}
		label, _ := m["name"].(string)
		if label == "" {
			label = id
		}
		if mult == nil {
			// 上游有的模型把倍率写在名称里（"名称（x0.8）"），照 dsh-connect-desktop 解析。
			mult = multiplierFromText(label)
		}
		var ctxWindow int
		for _, k := range []string{"context_length", "contextWindow", "context_window", "contextLength", "maxContext", "total_window_size"} {
			if n, ok := numberValue(m[k]); ok && n > 0 {
				ctxWindow = int(n)
				break
			}
		}
		vision := false
		if caps != nil {
			v, _ := caps["vision"].(bool)
			hasImg := false
			if inputs, ok := caps["input_modalities"].([]any); ok {
				for _, x := range inputs {
					if s, ok := x.(string); ok && s == "image" {
						hasImg = true
						break
					}
				}
			}
			vision = v && hasImg
		}
		images[id] = vision
		mods := []string{"text"}
		if vision {
			mods = append(mods, "image")
		}
		var levels []string
		if arr, ok := m["reasoning_efforts"].([]any); ok {
			for _, x := range arr {
				if s, ok := x.(string); ok && strings.TrimSpace(s) != "" {
					levels = append(levels, s)
				}
			}
		}
		var reasoning *ModelReasoning
		if len(levels) > 0 {
			def, _ := m["default_reasoning_effort"].(string)
			canDisable := false
			for _, e := range levels {
				if e == "none" || e == "off" {
					canDisable = true
					break
				}
			}
			reasoning = &ModelReasoning{SupportedEfforts: levels, DefaultEffort: def, CanDisableThinking: canDisable}
		}
		out = append(out, Model{
			ID: "loomy/" + id, Raw: id, Bridge: "loomy", Label: label,
			CreditMultiplier: mult, ContextWindow: ctxWindow,
			InputModalities: mods, ReasoningLevels: levels, Reasoning: reasoning,
		})
	}
	return out, images
}

func (l *Loomy) Chat(ctx context.Context, req ChatRequest) ([]byte, error) {
	msgs, err := loomyInlineImageURLs(ctx, l.client, req.Messages)
	if err != nil {
		return nil, err
	}
	payload := map[string]any{
		"model": req.Model, "messages": msgs, "stream": false,
	}
	if req.Temperature != nil {
		payload["temperature"] = *req.Temperature
	}
	if req.TopP != nil {
		payload["top_p"] = *req.TopP
	}
	if req.MaxTokens != nil {
		payload["max_tokens"] = *req.MaxTokens
	}
	if len(req.Tools) > 0 {
		payload["tools"] = req.Tools
		if req.ToolChoice != nil {
			payload["tool_choice"] = req.ToolChoice
		}
	}
	if strings.TrimSpace(req.ReasoningEffort) != "" {
		payload["reasoning_effort"] = strings.TrimSpace(req.ReasoningEffort)
	}
	body, _ := json.Marshal(payload)
	return l.callModel(ctx, http.MethodPost, "/chat/completions", body)
}

func (l *Loomy) Login(ctx context.Context) (map[string]any, error) {
	if ok, msg := l.AutoCapture(ctx); ok {
		return map[string]any{"mode": "auto", "message": msg}, nil
	}
	return map[string]any{
		"mode": "form", "fields": []string{"phone", "password"},
		"message": "没读到客户端登录态。可打开 Loomy 客户端登录一次，或填手机号+密码让组件自动续期。",
	}, nil
}

// ---- 登录态获取（三级，每级都真实验活） ----

func (l *Loomy) AutoCapture(ctx context.Context) (bool, string) {
	// 1. 自有 session（上次读到的或登录得到的）
	l.mu.RLock()
	cur := l.session
	l.mu.RUnlock()
	if cur != "" {
		if _, err := l.Models(ctx); err == nil {
			l.mu.Lock()
			l.ok, l.lastErr = true, ""
			l.mu.Unlock()
			return true, "已就绪"
		}
	}

	// 2. 官方客户端 auth-session.json —— 全部加载成号池（照抄 loomy2api/pool.py 多账号）
	if list := findLoomySessions(); len(list) > 0 {
		best := list[0]
		l.mu.Lock()
		l.accounts = make([]loomyPoolEntry, 0, len(list))
		for _, one := range list {
			l.accounts = append(l.accounts, loomyPoolEntry{
				session: one.Data.Session, userID: one.Data.UserID,
				phone: one.Data.Phone, srcFile: one.Path,
			})
		}
		l.pickIdx = 0
		l.session, l.userID, l.phone, l.srcFile = best.Data.Session, best.Data.UserID, best.Data.Phone, best.Path
		l.mu.Unlock()
		if _, err := l.Models(ctx); err == nil {
			l.persistSession()
			l.mu.Lock()
			l.ok, l.lastErr = true, ""
			l.mu.Unlock()
			days := int(time.Since(time.UnixMilli(best.Data.UpdatedAt)).Hours() / 24)
			return true, fmt.Sprintf("已读取 Loomy 登录态（%s，%d 天前登录）", maskTail(best.Data.Phone), days)
		}
	}

	// 3. 存的手机号+密码自动登录
	if pw := l.readStorePassword(); pw != "" {
		l.mu.RLock()
		ph := l.phone
		l.mu.RUnlock()
		if ph != "" {
			if _, err := l.loginWithPassword(ctx, ph, pw); err == nil {
				l.mu.Lock()
				l.ok, l.lastErr = true, ""
				l.mu.Unlock()
				return true, "已用保存的账号自动登录"
			}
		}
	}

	const msg = "没找到可用登录态：请打开 Loomy 客户端登录一次，或填手机号密码"
	l.mu.Lock()
	l.ok, l.lastErr = false, msg
	l.mu.Unlock()
	return false, msg
}

// loginWithPassword 走账号服务密码登录（RSA 加密 + HMAC 签名），成功后落盘。
func (l *Loomy) loginWithPassword(ctx context.Context, phone, password string) (loginResult, error) {
	l.mu.RLock()
	acct := l.acct
	l.mu.RUnlock()
	res, err := acct.loginByPassword(ctx, phone, password)
	if err != nil {
		return res, err
	}
	l.mu.Lock()
	l.session, l.userID, l.phone = res.Session, res.UserID, res.Phone
	l.ok, l.lastErr = true, ""
	l.mu.Unlock()
	l.persistSession()
	return res, nil
}

// ---- 模型网关请求 ----

// callModel 转发一次；401/403 时若存了密码就自动重登一次再重试。
func (l *Loomy) callModel(ctx context.Context, method, path string, body []byte) ([]byte, error) {
	l.mu.RLock()
	poolSize := len(l.accounts)
	curSess := l.session
	l.mu.RUnlock()
	if rem, code := l.cooldownLeft(curSess, path, body); rem > 0 {
		return nil, fmt.Errorf("Loomy 429 限流中（%s），预计约 %s后恢复；冷却期内不会重复请求上游", code, formatWaitDuration(rem))
	}

	type attemptResult struct {
		out    []byte
		status int
		header http.Header
		sess   string
		err    error
	}
	attempt := func() attemptResult {
		l.mu.RLock()
		sess := l.session
		l.mu.RUnlock()
		out, status, header, err := l.doModelWithSessionFull(ctx, method, path, body, sess)
		return attemptResult{out: out, status: status, header: header, sess: sess, err: err}
	}
	r := attempt()
	if r.status == 401 || r.status == 403 {
		// 号池：先把当前号标记冷却，切下一个重试（照抄 loomy2api/pool.py）
		if poolSize > 1 {
			for i := 0; i < poolSize; i++ {
				if next, ok := l.switchNextAccount(); ok {
					_ = next
					r = attempt()
					if r.status != 401 && r.status != 403 {
						break
					}
				} else {
					break
				}
			}
		}
		// 号池全挂才走密码自动续期（最后手段）
		if r.status == 401 || r.status == 403 {
			if pw := l.readStorePassword(); pw != "" {
				l.mu.RLock()
				ph := l.phone
				l.mu.RUnlock()
				if ph != "" {
					if _, e2 := l.loginWithPassword(ctx, ph, pw); e2 == nil {
						r = attempt()
					}
				}
			}
		}
	}
	if r.err != nil {
		return nil, r.err
	}
	if r.status == 401 || r.status == 403 {
		l.mu.Lock()
		l.ok, l.lastErr = false, "Loomy 所有账号登录态已失效，请在客户端重新登录"
		l.mu.Unlock()
		return nil, fmt.Errorf("Loomy 登录态已失效（HTTP %d），请在客户端重新登录", r.status)
	}
	if r.status == 429 {
		return nil, l.rateLimitedError(r.sess, path, body, r.header, r.out)
	}
	if r.status >= 400 {
		return nil, fmt.Errorf("Loomy 上游 HTTP %d：%s", r.status, truncate(string(r.out), 160))
	}
	return r.out, nil
}

func loomyAccountKey(sess string) string {
	sum := sha256.Sum256([]byte(sess))
	return fmt.Sprintf("%x", sum[:8])
}

func loomyBodyModel(body []byte) string {
	var doc struct {
		Model string `json:"model"`
	}
	if json.Unmarshal(body, &doc) != nil {
		return ""
	}
	return doc.Model
}

func (l *Loomy) cooldownKey(sess, path string, body []byte) string {
	return loomyAccountKey(sess) + "|" + path + "|" + loomyBodyModel(body)
}

func (l *Loomy) cooldownLeft(sess, path string, body []byte) (time.Duration, string) {
	if sess == "" {
		return 0, ""
	}
	key := l.cooldownKey(sess, path, body)
	l.coolMu.Lock()
	defer l.coolMu.Unlock()
	if l.cool == nil {
		return 0, ""
	}
	c, ok := l.cool[key]
	if !ok {
		return 0, ""
	}
	if rem := time.Until(c.until); rem > 0 {
		return rem, c.code
	}
	delete(l.cool, key)
	return 0, ""
}

func (l *Loomy) noteCooldown(sess, path string, body []byte, ms int64, code string) {
	if sess == "" || ms <= 0 {
		return
	}
	key := l.cooldownKey(sess, path, body)
	l.coolMu.Lock()
	if l.cool == nil {
		l.cool = map[string]loomyCool{}
	}
	l.cool[key] = loomyCool{until: time.Now().Add(time.Duration(ms) * time.Millisecond), code: code}
	l.coolMu.Unlock()
}

func (l *Loomy) rateLimitedError(sess, path string, body []byte, header http.Header, respBody []byte) error {
	code := jsonErrorCode(respBody)
	if code == "" {
		code = "HTTP_429"
	}
	ms := retryAfterMsFromHeader(header)
	if ms > 0 {
		l.noteCooldown(sess, path, body, ms, code)
		return fmt.Errorf("Loomy 429 限流（%s），预计约 %s后恢复；冷却期内不会重复请求上游", code, formatWaitDuration(time.Duration(ms)*time.Millisecond))
	}
	// 上游没给恢复时间：本地保守冷却 60 秒，避免连续请求把限流拖长。
	l.noteCooldown(sess, path, body, 60_000, code)
	return fmt.Errorf("Loomy 429 限流（%s），已本地冷却 %s（上游未给恢复时间）；冷却期内不会重复请求上游", code, formatWaitDuration(60*time.Second))
}

// switchNextAccount 在号池里切到下一个账号（轮询 + 跳过当前）。
func (l *Loomy) switchNextAccount() (string, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := len(l.accounts)
	if n < 2 {
		return "", false
	}
	cur := l.session
	for i := 0; i < n; i++ {
		l.pickIdx = (l.pickIdx + 1) % n
		a := l.accounts[l.pickIdx]
		if a.session != cur && a.session != "" {
			l.session, l.userID, l.phone, l.srcFile = a.session, a.userID, a.phone, a.srcFile
			l.lastErr = ""
			return maskTail(a.phone), true
		}
	}
	return "", false
}

// doModel 真正转发：4 个 header + 原样透传响应体。
func (l *Loomy) doModel(ctx context.Context, method, path string, body []byte) ([]byte, int, error) {
	l.mu.RLock()
	sess := l.session
	l.mu.RUnlock()
	return l.doModelWithSession(ctx, method, path, body, sess)
}

// doModelWithSession 用指定 session 发一次桥请求（按账号查询用）。
func (l *Loomy) doModelWithSession(ctx context.Context, method, path string, body []byte, sess string) ([]byte, int, error) {
	out, status, _, err := l.doModelWithSessionFull(ctx, method, path, body, sess)
	return out, status, err
}

// doModelWithSessionFull 同 doModelWithSession，但把响应头也返回（429 用）。
func (l *Loomy) doModelWithSessionFull(ctx context.Context, method, path string, body []byte, sess string) ([]byte, int, http.Header, error) {
	if sess == "" {
		return nil, 0, nil, fmt.Errorf("Loomy 未登录")
	}
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, loomyModelBase+path, rd)
	if err != nil {
		return nil, 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+sess)
	req.Header.Set("token", sess)
	req.Header.Set("traceparent", newTraceparent())
	req.Header.Set("loomy-version", loomyVersion)
	req.Header.Set("Content-Type", "application/json")

	resp, err := l.client.Do(req)
	if err != nil {
		return nil, 0, nil, err
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return out, resp.StatusCode, resp.Header, nil
}

// ---- 登录态发现（照抄 account.py 的"客户端导入"思路） ----

type loomySessionFile struct {
	Session   string `json:"session"`
	UserID    string `json:"userid"`
	Phone     string `json:"phone"`
	UpdatedAt int64  `json:"updatedAt"`
}

// loomyClientRootDir 解析 Loomy 公共数据目录。优先 HUB_LOOMY_DIR 覆盖；否则用 %PUBLIC%
// （Windows 公共目录，可能在非 C 盘）拼 Loomy；最后退回 C:\Users\Public\Loomy。
func loomyClientRootDir() string {
	if v := strings.TrimSpace(os.Getenv("HUB_LOOMY_DIR")); v != "" {
		return v
	}
	if pub := os.Getenv("PUBLIC"); pub != "" {
		return filepath.Join(pub, "Loomy")
	}
	return `C:\Users\Public\Loomy`
}

// findLoomySessions 扫 <公共目录>\Loomy\*\userData\auth-session.json，多账号按 updatedAt 取最新。
func findLoomySessions() []struct {
	Path string
	Data loomySessionFile
} {
	root := loomyClientRootDir()
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	var out []struct {
		Path string
		Data loomySessionFile
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		p := filepath.Join(root, e.Name(), "userData", "auth-session.json")
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var s loomySessionFile
		if json.Unmarshal(b, &s) != nil || s.Session == "" {
			continue
		}
		out = append(out, struct {
			Path string
			Data loomySessionFile
		}{p, s})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Data.UpdatedAt > out[j].Data.UpdatedAt })
	return out
}

// newTraceparent 生成 W3C traceparent：00-<32hex>-<16hex>-01。
func newTraceparent() string {
	b1, b2 := make([]byte, 16), make([]byte, 8)
	_, _ = readRand(b1)
	_, _ = readRand(b2)
	return "00-" + hexEncode(b1) + "-" + hexEncode(b2) + "-01"
}

func hexEncode(b []byte) string {
	const hexc = "0123456789abcdef"
	out := make([]byte, len(b)*2)
	for i, v := range b {
		out[i*2] = hexc[v>>4]
		out[i*2+1] = hexc[v&0x0f]
	}
	return string(out)
}

// maskTail 只显示手机号后 4 位，避免界面/日志出现完整号码。
func maskTail(phone string) string {
	if len(phone) <= 4 {
		return phone
	}
	return "尾号 " + phone[len(phone)-4:]
}

// ---- 额度（照抄 loomy2api/upstream.py 的 points_records / quota） ----

// Quota 查 Loomy 积分：balance（永久）、daily（每日）、available（可用）。
func (l *Loomy) Quota(ctx context.Context) (map[string]any, error) {
	body, err := l.callModel(ctx, http.MethodGet, "/points/records?record_type=all&page_no=1&page_size=1", nil)
	if err != nil {
		return nil, err
	}
	return loomyQuotaFromBody(body)
}

// loomyQuotaFromBody 解析 Loomy 的 points/records 响应。
func loomyQuotaFromBody(body []byte) (map[string]any, error) {
	var j struct {
		Data struct {
			Balance          any `json:"balance"`
			DailyBalance     any `json:"dailyBalance"`
			AvailableBalance any `json:"availableBalance"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &j); err != nil {
		return nil, err
	}
	return map[string]any{
		"balance":   j.Data.Balance,
		"daily":     j.Data.DailyBalance,
		"available": j.Data.AvailableBalance,
		"left":      j.Data.AvailableBalance,
	}, nil
}

// QuotaAccount 按号池里的账号查 Loomy 积分。
func (l *Loomy) QuotaAccount(ctx context.Context, accountID string) (map[string]any, error) {
	a, ok := l.accountByID(accountID)
	if !ok {
		return nil, fmt.Errorf("没有这个账号：%s", accountID)
	}
	body, status, err := l.doModelWithSession(ctx, http.MethodGet, "/points/records?record_type=all&page_no=1&page_size=1", nil, a.session)
	if err != nil {
		return nil, err
	}
	if status == 401 || status == 403 {
		return nil, fmt.Errorf("Loomy 该账号登录态已失效（HTTP %d），请在客户端重新登录", status)
	}
	if status >= 400 {
		return nil, fmt.Errorf("Loomy 上游 HTTP %d：%s", status, truncate(string(body), 160))
	}
	q, err := loomyQuotaFromBody(body)
	if err != nil {
		return nil, err
	}
	q["account"] = accountID
	q["name"] = maskTail(a.phone)
	return q, nil
}

// accountByID 按 ListAccounts 生成的 id（`尾号#index`）定位号池里的账号。
func (l *Loomy) accountByID(id string) (loomyPoolEntry, bool) {
	_, a, ok := l.accountIndexByID(id)
	return a, ok
}

// accountIndexByID 定位号池里的账号并返回下标。
func (l *Loomy) accountIndexByID(id string) (int, loomyPoolEntry, bool) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	if i := strings.LastIndex(id, "#"); i >= 0 {
		if n, err := strconv.Atoi(id[i+1:]); err == nil && n >= 0 && n < len(l.accounts) {
			return n, l.accounts[n], true
		}
	}
	for i, a := range l.accounts {
		if maskTail(a.phone) == id {
			return i, a, true
		}
	}
	return 0, loomyPoolEntry{}, false
}

// SetActiveAccount 手动切换当前活跃账号（切号）。
func (l *Loomy) SetActiveAccount(accountID string) error {
	idx, a, ok := l.accountIndexByID(accountID)
	if !ok {
		return fmt.Errorf("没有这个账号：%s", accountID)
	}
	l.mu.Lock()
	l.pickIdx = idx
	l.session, l.userID, l.phone, l.srcFile = a.session, a.userID, a.phone, a.srcFile
	l.lastErr = ""
	l.mu.Unlock()
	l.persistSession()
	return nil
}

// ListAccounts 返回 Loomy 号池明细。
func (l *Loomy) ListAccounts() []map[string]any {
	l.mu.RLock()
	defer l.mu.RUnlock()
	out := make([]map[string]any, 0, len(l.accounts))
	for i, a := range l.accounts {
		out = append(out, map[string]any{
			"id":   maskTail(a.phone) + "#" + fmt.Sprint(i),
			"name": maskTail(a.phone), "enabled": true, "index": i,
			"active": a.session == l.session,
		})
	}
	return out
}
