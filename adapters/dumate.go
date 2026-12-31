package adapters

// 百度搭子 DuMate 适配器 —— 纯 Go，零运行时依赖。
//
// 协议照抄 dumate2api（src/auth-import.js + src/web-pool.js + src/dumate-web-api.js）：
//   · 登录态：%APPDATA%\qianfan-desktop-app\auth.json 的 cookies（AES-256-GCM 密文）
//     密钥在同目录 .cookie-key（32 字节），排布 [12B iv][16B tag][ciphertext]（tag 前置）
//   · 换 token：GET https://www.dumate.cn/api/dumate/app/token/get 带 Cookie → {token, expired_at}
//   · 调模型：https://dumate-svc.baidu.com/gateway/apis/v1/chat/completions，Authorization: Bearer <token>
//
// 不 spawn 任何进程；不依赖 Node。

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	dumateWebBase     = "https://www.dumate.cn"
	dumateGatewayBase = "https://dumate-svc.baidu.com"
	dumateGatewayPath = "/gateway/apis/v1"
	// token 提前刷新余量（照抄 web-pool.js 的 REFRESH_SKEW_MS）
	dumateRefreshSkew = 5 * 60
)

// 统计/无关域，与登录态无关（照抄 auth-import.js 的 SKIP_DOMAINS）
var dumateSkipDomains = map[string]bool{
	".hm.baidu.com": true, "hao123.com": true, ".hao123.com": true,
	"yoojia.com": true, ".yoojia.com": true, "xlab.baidu.com": true,
}

// dumatePoolEntry 是号池里的一份登录态（一个 accountProfile = 一个搭子账号）。
type dumatePoolEntry struct {
	cookie string
	name   string
}

type Dumate struct {
	mu       sync.RWMutex
	accounts []dumatePoolEntry // 号池：客户端 accountProfiles[] 的全部 cookie
	pickIdx  int               // 轮询游标
	cookie   string
	userID   string
	nameHint string
	token    string
	tokenExp int64
	lastErr  string
	ok       bool
	client   *http.Client

	// 模型目录缓存（网关 /models，10 分钟）；失败回退到静态目录。
	catMu     sync.Mutex
	catModels []Model
	catAt     time.Time
	// 媒体能力：网关 /models 里 modalities.input 含 image 的模型（随目录一起刷新）。
	imgMu     sync.RWMutex
	imgModels map[string]bool

	// 429 冷却（按 账号+模型，避免重复请求延长上游惩罚窗口）。
	coolMu sync.Mutex
	cool   map[string]dumateCool

	// 抽奖每日占位（按账号；防并发/重复 POST）。
	drawMu sync.Mutex
	drawed map[string]string

	// 用户自选上下文预算（照 DSH dumate-pro 的 contextBudgets 两档语义）。
	dataDir        string
	settingsMu     sync.Mutex
	settings       dumateBridgeSettings
	settingsLoaded bool
}

type dumateCool struct {
	until time.Time
	code  string
}

func NewDumate(dataDir string) *Dumate {
	return &Dumate{client: &http.Client{Timeout: 90 * time.Second}, dataDir: dataDir}
}

func (d *Dumate) Info() Info {
	return Info{ID: "dumate", Label: "百度搭子", Hint: "打开搭子客户端登录一次，本组件直接读它的加密登录态"}
}

// ---- 本机登录态读取 ----

type dumateAuthFile struct {
	Cookies         string `json:"cookies"`
	ActiveProfileID string `json:"activeProfileId"`
	AccountProfiles []struct {
		ProfileID        string `json:"profileId"`
		DisplayName      string `json:"displayName"`
		BceUserID        string `json:"bceUserId"`
		LastLogin        int64  `json:"lastLogin"`
		EncryptedCookies string `json:"encryptedCookies"`
	} `json:"accountProfiles"`
}

// dumateAppDir 搭子客户端数据目录。优先 HUB_DUMATE_DIR 覆盖；否则 %APPDATA%\qianfan-desktop-app。
func dumateAppDir() string {
	if v := strings.TrimSpace(os.Getenv("HUB_DUMATE_DIR")); v != "" {
		return v
	}
	return filepath.Join(os.Getenv("APPDATA"), "qianfan-desktop-app")
}

// dumateCookieFromClient 解出本机客户端的 Cookie 串。
// 返回 (cookie, 显示名, 错误)。任何一步不符合预期就**如实报错，不猜**。
func dumateCookieFromClient() (string, string, error) {
	dir := dumateAppDir()
	authRaw, err := os.ReadFile(filepath.Join(dir, "auth.json"))
	if err != nil {
		return "", "", fmt.Errorf("读不到搭子登录态文件，确认本机装过 DuMate 并登录过")
	}
	key, err := os.ReadFile(filepath.Join(dir, ".cookie-key"))
	if err != nil {
		return "", "", fmt.Errorf("读不到 .cookie-key，搭子可能升级了加密方式")
	}
	if len(key) != 32 {
		return "", "", fmt.Errorf(".cookie-key 不是 32 字节（实际 %d），加密排布可能已变", len(key))
	}
	var auth dumateAuthFile
	if err := json.Unmarshal(authRaw, &auth); err != nil {
		return "", "", fmt.Errorf("auth.json 不是合法 JSON：%w", err)
	}
	cookieStr, err := decryptDumateCookie(auth.Cookies, key)
	if err != nil {
		return "", "", err
	}

	// 显示名：按 activeProfileId 找，找不到就取最近登录的
	name := ""
	var best int64 = -1
	for _, p := range auth.AccountProfiles {
		if p.ProfileID == auth.ActiveProfileID {
			name = p.DisplayName
			break
		}
		if p.LastLogin > best {
			best, name = p.LastLogin, p.DisplayName
		}
	}
	return cookieStr, name, nil
}

// decryptDumateCookie 解一份 [12B iv][16B tag][ciphertext] 的 Cookie 密文 → "k=v; ..." 串。
func decryptDumateCookie(encB64 string, key []byte) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(encB64)
	if err != nil {
		return "", fmt.Errorf("cookies 不是合法 base64")
	}
	if len(raw) < 12+16+1 {
		return "", fmt.Errorf("cookies 密文过短（%d 字节），排布异常", len(raw))
	}
	iv, tag, ct := raw[:12], raw[12:28], raw[28:]
	sealed := make([]byte, 0, len(ct)+len(tag))
	sealed = append(sealed, ct...)
	sealed = append(sealed, tag...)
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", fmt.Errorf("AES 初始化失败：%w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", fmt.Errorf("GCM 初始化失败：%w", err)
	}
	plain, err := gcm.Open(nil, iv, sealed, nil)
	if err != nil {
		return "", fmt.Errorf("解密失败——搭子可能升级了加密排布：%w", err)
	}
	var cookies []struct {
		Name   string `json:"name"`
		Value  string `json:"value"`
		Domain string `json:"domain"`
	}
	if json.Unmarshal(plain, &cookies) != nil || len(cookies) == 0 {
		return "", fmt.Errorf("解密结果不是 cookie 数组")
	}
	parts := make([]string, 0, len(cookies))
	for _, c := range cookies {
		if c.Name == "" || dumateSkipDomains[c.Domain] {
			continue
		}
		parts = append(parts, c.Name+"="+c.Value)
	}
	if len(parts) == 0 {
		return "", fmt.Errorf("过滤后没有可用 cookie")
	}
	return strings.Join(parts, "; "), nil
}

// dumateCookiesFromClient 从客户端 accountProfiles[] 解出**全部账号**的 cookie。
// 每个 profile 有自己的 encryptedCookies（与顶层 cookies 同密钥同格式）——
// 这就是号池来源；不冲突、不用用户手动添加 cookie。
func dumateCookiesFromClient() ([]dumatePoolEntry, error) {
	dir := dumateAppDir()
	authRaw, err := os.ReadFile(filepath.Join(dir, "auth.json"))
	if err != nil {
		return nil, fmt.Errorf("读不到搭子登录态文件")
	}
	key, err := os.ReadFile(filepath.Join(dir, ".cookie-key"))
	if err != nil || len(key) != 32 {
		return nil, fmt.Errorf("读不到或格式不对的 .cookie-key")
	}
	var auth dumateAuthFile
	if json.Unmarshal(authRaw, &auth) != nil {
		return nil, fmt.Errorf("auth.json 不是合法 JSON")
	}
	out := make([]dumatePoolEntry, 0, len(auth.AccountProfiles))
	for _, p := range auth.AccountProfiles {
		if p.EncryptedCookies == "" {
			continue
		}
		cookieStr, err := decryptDumateCookie(p.EncryptedCookies, key)
		if err != nil {
			continue // 某个 profile 解不开不影响其它号
		}
		out = append(out, dumatePoolEntry{cookie: cookieStr, name: p.DisplayName})
	}
	if len(out) == 0 {
		// 回退：profile 没有 encryptedCookies 的老版本，用顶层 cookies
		if cookieStr, err := decryptDumateCookie(auth.Cookies, key); err == nil {
			name := ""
			for _, p := range auth.AccountProfiles {
				if p.ProfileID == auth.ActiveProfileID {
					name = p.DisplayName
					break
				}
			}
			out = append(out, dumatePoolEntry{cookie: cookieStr, name: name})
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("没解出任何账号 cookie")
	}
	return out, nil
}

// ---- 换 token ----

// ensureToken 用 Cookie 换一个模型网关 token（提前 5 分钟刷新，照抄 web-pool.js）。
func (d *Dumate) ensureToken(ctx context.Context) error {
	d.mu.RLock()
	cur, exp := d.token, d.tokenExp
	d.mu.RUnlock()
	if cur != "" && time.Now().Unix() < exp-dumateRefreshSkew {
		return nil
	}
	d.mu.RLock()
	cookie := d.cookie
	d.mu.RUnlock()
	if cookie == "" {
		return fmt.Errorf("搭子 Cookie 为空")
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, dumateWebBase+"/api/dumate/app/token/get", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Cookie", cookie)
	req.Header.Set("Accept", "application/json")
	resp, err := d.client.Do(req)
	if err != nil {
		return fmt.Errorf("换 token 失败：%w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode == 401 || resp.StatusCode == 403 {
		return fmt.Errorf("搭子 Cookie 已失效（HTTP %d），请在客户端重新登录", resp.StatusCode)
	}
	if resp.StatusCode >= 400 {
		return fmt.Errorf("换 token 失败 HTTP %d：%s", resp.StatusCode, truncate(string(body), 160))
	}

	// 实测结构：{"logId":...,"code":0,"success":true,"result":{"token":"...","expired_at":"2026-12-15T12:53:11.6Z"}}
	var j struct {
		Result struct {
			Token     string `json:"token"`
			ExpiredAt string `json:"expired_at"`
		} `json:"result"`
		Data struct {
			Token     string `json:"token"`
			ExpiredAt string `json:"expired_at"`
		} `json:"data"`
		Token     string `json:"token"`
		ExpiredAt string `json:"expired_at"`
	}
	if err := json.Unmarshal(body, &j); err != nil {
		return fmt.Errorf("换 token 返回不是 JSON：%s", truncate(string(body), 160))
	}
	tok, expStr := j.Result.Token, j.Result.ExpiredAt
	if tok == "" {
		tok, expStr = j.Data.Token, j.Data.ExpiredAt
	}
	if tok == "" {
		tok, expStr = j.Token, j.ExpiredAt
	}
	if tok == "" {
		return fmt.Errorf("换 token 成功但没返回 token：%s", truncate(string(body), 160))
	}
	// expired_at 形如 2026-12-14T19:38:34Z
	var expUnix int64
	if t, err := time.Parse(time.RFC3339, expStr); err == nil {
		expUnix = t.Unix()
	} else {
		expUnix = time.Now().Add(30 * time.Minute).Unix() // 解析不了就保守 30 分钟
	}
	d.mu.Lock()
	d.token, d.tokenExp, d.lastErr = tok, expUnix, ""
	d.mu.Unlock()
	return nil
}

// ---- Adapter 接口 ----

func (d *Dumate) Start(ctx context.Context, port int) error {
	if ok, msg := d.AutoCapture(ctx); !ok {
		return fmt.Errorf("%s", msg)
	}
	return nil
}

func (d *Dumate) Stop() error {
	d.mu.Lock()
	d.ok, d.token = false, ""
	d.mu.Unlock()
	return nil
}

func (d *Dumate) State() State {
	d.mu.RLock()
	ok, name, lastErr := d.ok, d.nameHint, d.lastErr
	nAcc := len(d.accounts)
	d.mu.RUnlock()
	st := State{Running: ok, LoggedIn: ok}
	if ok {
		st.Accounts = nAcc
		if st.Accounts == 0 {
			st.Accounts = 1
		}
		if name != "" {
			st.Message = name
		} else {
			st.Message = "已就绪"
		}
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

// Models 用搭子自己的模型清单（照抄 dumate2api 的 dumate-catalog.default.json）。
func (d *Dumate) Models(ctx context.Context) ([]Model, error) {
	if !d.State().LoggedIn {
		return nil, nil
	}
	// 先看内存缓存（10 分钟）；过期后拉网关 /models，失败回退旧缓存/静态目录。
	d.catMu.Lock()
	cached := append([]Model(nil), d.catModels...)
	fresh := len(d.catModels) > 0 && time.Since(d.catAt) < 10*time.Minute
	d.catMu.Unlock()
	if fresh {
		return cached, nil
	}
	fctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	models, err := d.gatewayModels(fctx)
	cancel()
	if err == nil && len(models) > 0 {
		d.catMu.Lock()
		d.catModels = models
		d.catAt = time.Now()
		d.catMu.Unlock()
		return models, nil
	}
	if len(cached) > 0 {
		return cached, nil
	}
	// 上游目录拿不到时的兜底：静态目录（可能过时，但总比没有强）。
	return dumateCatalogModels(), nil
}

// ---- 网关请求头（对齐 DSH dumate-pro：部分模型缺设备头会 400 required headers invalid） ----

func dumateDeviceID() string {
	dir := dumateAppDir()
	raw, err := os.ReadFile(filepath.Join(dir, "qianfan_desk_xdg", "data", "sts", "device_id.json"))
	if err != nil {
		return ""
	}
	var doc struct {
		DeviceID string `json:"device_id"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return ""
	}
	id := strings.TrimSpace(doc.DeviceID)
	if id == "" || !dumateDeviceRe.MatchString(id) {
		return ""
	}
	return id
}

var dumateDeviceRe = regexp.MustCompile(`^1\|[A-Za-z]+\.[0-9A-Fa-f]{16,}$`)

func dumateGatewayHeaders(h http.Header, token, accept string) {
	h.Set("Authorization", "Bearer "+token)
	if accept != "" {
		h.Set("Accept", accept)
	}
	h.Set("X-Dumate-Client-Type", "web")
	h.Set("X-Dumate-Account-Id", "global")
	h.Set("X-Dumate-Prd-Source", "personal")
	if dev := dumateDeviceID(); dev != "" {
		h.Set("X-Dumate-Device-Id", dev)
	}
}

// ---- 网关模型目录 ----

var dumateModelExcludeRe = regexp.MustCompile(`(?i)embed|rerank|ocr|mock|routing|validate|ppt|meeting|wiki|followup|artifact|image|mm|gui|aiassist|reason-summary|tm-`)

// gatewayModels 拉网关 /models 并过滤非对话条目（对齐 DSH dumate-pro 的过滤口径）。
func (d *Dumate) gatewayModels(ctx context.Context) ([]Model, error) {
	if err := d.ensureToken(ctx); err != nil {
		return nil, err
	}
	d.mu.RLock()
	tok := d.token
	d.mu.RUnlock()
	if tok == "" {
		return nil, fmt.Errorf("搭子 token 为空")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, dumateGatewayBase+dumateGatewayPath+"/models", nil)
	if err != nil {
		return nil, err
	}
	dumateGatewayHeaders(req.Header, tok, "application/json")
	resp, err := d.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode == 401 || resp.StatusCode == 403 {
		d.mu.Lock()
		d.token = ""
		d.mu.Unlock()
		return nil, fmt.Errorf("搭子网关返回 HTTP %d", resp.StatusCode)
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("搭子模型目录 HTTP %d：%s", resp.StatusCode, truncate(string(body), 160))
	}
	var doc any
	if json.Unmarshal(body, &doc) != nil {
		return nil, fmt.Errorf("搭子模型目录不是 JSON")
	}
	var list []any
	switch t := doc.(type) {
	case []any:
		list = t
	case map[string]any:
		if arr, ok := t["data"].([]any); ok {
			list = arr
		} else if arr, ok := t["models"].([]any); ok {
			list = arr
		}
	}
	if len(list) == 0 {
		return nil, fmt.Errorf("搭子模型目录为空")
	}
	seen := map[string]bool{}
	enabledSet := d.enabledModelIDSet()
	out := make([]Model, 0, len(list))
	for _, it := range list {
		rec, ok := it.(map[string]any)
		if !ok {
			continue
		}
		id, _ := rec["id"].(string)
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		// 对话用途：输出模态必须含 text；limit.output 必须 > 0。
		var inputModalities []string
		if mods, ok := rec["modalities"].(map[string]any); ok {
			if outs, ok := mods["output"].([]any); ok {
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
			// 识图能力：照 DSH dumate-pro，modalities.input 含 image 即支持图片输入。
			if ins, ok := mods["input"].([]any); ok {
				for _, in := range ins {
					if s, ok := in.(string); ok && s == "image" {
						inputModalities = []string{"text", "image"}
						break
					}
				}
			}
		}
		if lim, ok := rec["limit"].(map[string]any); ok {
			if n, ok := numberValue(lim["output"]); !ok || n <= 0 {
				continue
			}
		}
		// 内部/非对话条目排除；自动模型条目（dm-auto-model/*）保留。
		auto := strings.HasPrefix(id, "dm-auto-model/")
		if !auto && dumateModelExcludeRe.MatchString(id) {
			continue
		}
		if strings.HasPrefix(strings.ToLower(id), "tmp") {
			continue
		}
		if enabledSet != nil && !enabledSet[id] {
			continue
		}
		seen[id] = true
		d.imgMu.Lock()
		if d.imgModels == nil {
			d.imgModels = map[string]bool{}
		}
		d.imgModels[id] = hasModality(inputModalities, "image")
		d.imgMu.Unlock()
		name, _ := rec["name"].(string)
		if strings.TrimSpace(name) == "" {
			name = id
		}
		var mult *float64
		for _, k := range []string{"creditMultiplier", "credits", "credit", "multiplier", "creditRate", "credit_rate", "rate"} {
			if p := parseMultiplierValue(rec[k]); p != nil {
				mult = p
				break
			}
		}
		entry := Model{
			ID: "dumate/" + id, Raw: id, Bridge: "dumate", Label: name,
			CreditMultiplier: mult,
		}
		// 上下文窗口：网关 limit.input（输入 token 上限）。
		var nativeWindow int
		if lim, ok := rec["limit"].(map[string]any); ok {
			if n, ok := numberValue(lim["input"]); ok && n > 0 {
				nativeWindow = int(n)
			}
		}
		entry.ContextWindow = nativeWindow
		// 与 DSH dumate-pro 一致：每个对话模型都带 inputModalities（默认 ["text"]）。
		// 合成自动模型：照 DSH autoGroupModels，只有 mm 通道识图
		// （网关原始 modalities 对 text 通道也标 image，但插件实测口径是 text 不识图）。
		entry.InputModalities = []string{"text"}
		if len(inputModalities) > 0 {
			entry.InputModalities = inputModalities
		}
		if auto && strings.HasPrefix(id, "dm-auto-model/text") {
			entry.InputModalities = []string{"text"}
		}
		// 用户自选预算（照 DSH dumate-pro 两档）：>200K 的模型默认 200K，saved==原生则跟随原生。
		entry.ContextBudget = dumateEffectiveContextWindow(nativeWindow, d.contextBudgetFor(id))
		out = append(out, entry)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("搭子模型目录没有对话模型")
	}
	return out, nil
}

// dumateSwitchAccount 号池内换下一个账号（轮询，401/403 时调用）。
func (d *Dumate) dumateSwitchAccount() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := len(d.accounts)
	if n < 2 {
		return false
	}
	cur := d.cookie
	for i := 0; i < n; i++ {
		d.pickIdx = (d.pickIdx + 1) % n
		a := d.accounts[d.pickIdx]
		if a.cookie != cur && a.cookie != "" {
			d.cookie, d.nameHint, d.token = a.cookie, a.name, ""
			d.lastErr = ""
			return true
		}
	}
	return false
}

func (d *Dumate) Chat(ctx context.Context, req ChatRequest) ([]byte, error) {
	// 合成自动模型 id（照 DSH dumate-pro autoLevels）：dm-auto-model/text|mm → 具体档位。
	if req.Model == "dumate/dm-auto-model/text" || req.Model == "dm-auto-model/text" {
		req.Model = "dm-auto-model/text." + d.autoLevelFor("text")
	} else if req.Model == "dumate/dm-auto-model/mm" || req.Model == "dm-auto-model/mm" {
		req.Model = "dm-auto-model/mm." + d.autoLevelFor("mm")
	}
	d.mu.RLock()
	activeCookie := d.cookie
	d.mu.RUnlock()
	if rem, code := d.cooldownLeft(activeCookie, req.Model); rem > 0 {
		return nil, fmt.Errorf("搭子 429 限流中（%s），预计约 %s后恢复；冷却期内不会重复请求上游", code, dumateRemainText(rem))
	}
	if err := d.ensureToken(ctx); err != nil {
		return nil, err
	}
	d.mu.RLock()
	tok := d.token
	d.mu.RUnlock()

	body := dumateChatBody(req)
	url := dumateGatewayBase + dumateGatewayPath + "/chat/completions"
	type result struct {
		status int
		body   []byte
		header http.Header
		err    error
	}
	do := func(token string) result {
		hr, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
		if err != nil {
			return result{err: err}
		}
		hr.Header.Set("Content-Type", "application/json")
		dumateGatewayHeaders(hr.Header, token, "application/json")
		resp, err := d.client.Do(hr)
		if err != nil {
			return result{err: err}
		}
		defer resp.Body.Close()
		out, _ := io.ReadAll(resp.Body)
		return result{status: resp.StatusCode, body: out, header: resp.Header}
	}
	r := do(tok)
	if r.err != nil {
		return nil, r.err
	}
	if r.status == 401 || r.status == 403 {
		// 号池：换下一个账号重试（token 随 cookie 重换）
		if d.dumateSwitchAccount() {
			if err2 := d.ensureToken(ctx); err2 == nil {
				d.mu.RLock()
				tok2 := d.token
				d.mu.RUnlock()
				r2 := do(tok2)
				if r2.err == nil && r2.status >= 200 && r2.status < 300 {
					return r2.body, nil
				}
				if r2.err == nil && r2.status == 429 {
					return nil, d.dumateRateLimited(req.Model, r2.status, r2.header, r2.body)
				}
			}
		}
		d.mu.Lock()
		d.token = ""
		d.mu.Unlock()
		return nil, fmt.Errorf("搭子所有账号 token 已失效（HTTP %d），请在客户端重新登录", r.status)
	}
	if r.status == 429 {
		return nil, d.dumateRateLimited(req.Model, r.status, r.header, r.body)
	}
	if r.status >= 400 {
		return nil, fmt.Errorf("搭子上游 HTTP %d：%s", r.status, truncate(string(r.body), 160))
	}
	return r.body, nil
}

// dumateChatBody 组上游对话 body；OpenAI 兼容的可选参数有就带、没有就不写。
func dumateChatBody(req ChatRequest) []byte {
	payload := map[string]any{
		"model": req.Model, "messages": req.Messages, "stream": false,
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
	body, _ := json.Marshal(payload)
	return body
}

func dumateAccountKey(cookie string) string {
	sum := sha256.Sum256([]byte(cookie))
	return fmt.Sprintf("%x", sum[:8])
}

func (d *Dumate) cooldownLeft(cookie, model string) (time.Duration, string) {
	if cookie == "" {
		return 0, ""
	}
	key := dumateAccountKey(cookie) + "\x00" + model
	d.coolMu.Lock()
	defer d.coolMu.Unlock()
	if d.cool == nil {
		return 0, ""
	}
	c, ok := d.cool[key]
	if !ok {
		return 0, ""
	}
	if rem := time.Until(c.until); rem > 0 {
		return rem, c.code
	}
	delete(d.cool, key)
	return 0, ""
}

func (d *Dumate) noteCooldown(cookie, model string, ms int64, code string) {
	if cookie == "" || ms <= 0 {
		return
	}
	key := dumateAccountKey(cookie) + "\x00" + model
	d.coolMu.Lock()
	if d.cool == nil {
		d.cool = map[string]dumateCool{}
	}
	d.cool[key] = dumateCool{until: time.Now().Add(time.Duration(ms) * time.Millisecond), code: code}
	d.coolMu.Unlock()
}

func dumateRetryAfterMs(h http.Header) int64 {
	if h == nil {
		return 0
	}
	if v := strings.TrimSpace(h.Get("Guard-Retry-After-Ms")); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
			return n
		}
	}
	if v := strings.TrimSpace(h.Get("Retry-After")); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil && f > 0 {
			return int64(f * 1000)
		}
	}
	return 0
}

func dumateErrorCode(body []byte) string {
	var doc map[string]any
	if json.Unmarshal(body, &doc) != nil {
		return ""
	}
	if e, ok := doc["error"].(map[string]any); ok {
		if c, ok := e["code"].(string); ok {
			return strings.TrimSpace(c)
		}
	}
	return ""
}

// dumateRemainText 把剩余时间写成「N 秒 / N 分钟 / N 小时 M 分钟」。
func dumateRemainText(d time.Duration) string {
	sec := int64(d / time.Second)
	if sec < 1 {
		sec = 1
	}
	if sec < 60 {
		return fmt.Sprintf("%d 秒", sec)
	}
	min := (sec + 59) / 60
	if min < 60 {
		return fmt.Sprintf("%d 分钟", min)
	}
	h, m := min/60, min%60
	if m == 0 {
		return fmt.Sprintf("%d 小时", h)
	}
	return fmt.Sprintf("%d 小时 %d 分钟", h, m)
}

func (d *Dumate) dumateRateLimited(model string, status int, header http.Header, body []byte) error {
	code := dumateErrorCode(body)
	if code == "" {
		code = fmt.Sprintf("HTTP_%d", status)
	}
	ms := dumateRetryAfterMs(header)
	d.mu.RLock()
	cookie := d.cookie
	d.mu.RUnlock()
	if ms > 0 {
		d.noteCooldown(cookie, model, ms, code)
		return fmt.Errorf("搭子 429 限流（%s），预计约 %s后恢复；冷却期内不会重复请求上游", code, dumateRemainText(time.Duration(ms)*time.Millisecond))
	}
	return fmt.Errorf("搭子 429 限流（%s），请稍后再试", code)
}

func (d *Dumate) Login(ctx context.Context) (map[string]any, error) {
	if ok, msg := d.AutoCapture(ctx); ok {
		return map[string]any{"mode": "auto", "message": msg}, nil
	} else {
		return map[string]any{"mode": "manual", "message": msg}, nil
	}
}

// AutoCapture 解本机 Cookie 并真实换一次 token 验活。
func (d *Dumate) AutoCapture(ctx context.Context) (bool, string) {
	pool, err := dumateCookiesFromClient()
	if err != nil {
		d.mu.Lock()
		d.ok, d.lastErr = false, err.Error()
		d.mu.Unlock()
		return false, err.Error()
	}
	d.mu.Lock()
	d.accounts = pool
	d.pickIdx = 0
	d.cookie, d.nameHint = pool[0].cookie, pool[0].name
	d.token = "" // 强制重换，验证 Cookie 真能用
	d.mu.Unlock()

	if err := d.ensureToken(ctx); err != nil {
		d.mu.Lock()
		d.ok, d.lastErr = false, err.Error()
		d.mu.Unlock()
		return false, err.Error()
	}
	d.mu.Lock()
	d.ok, d.lastErr = true, ""
	d.mu.Unlock()
	d.mu.RLock()
	name := d.nameHint
	nAcc := len(d.accounts)
	d.mu.RUnlock()
	if name != "" {
		if nAcc > 1 {
			return true, fmt.Sprintf("已读取搭子登录态（%s +%d 账号）", name, nAcc-1)
		}
		return true, fmt.Sprintf("已读取搭子登录态（%s）", name)
	}
	return true, "已读取搭子登录态"
}

// ---- 额度与签到（照抄 dumate2api/src/dumate-web.js） ----

// dumateWebHosts 是网页接口的两条生产入口。
// 实测（dumate2api issue #19/#26）：www.dumate.cn 对签到等动作固定 403、
// 对 quota_overview 返回空 200；同一 Cookie 换 dumate.baidu.com 全部正常。
// 与 DSH dumate-pro 的 pointsHosts 顺序一致：dumate.baidu.com 优先（旧域 www.dumate.cn 对积分流水只回空 200）。
var dumateWebHosts = []string{"https://dumate.baidu.com", "https://www.dumate.cn"}

// dumateWebReq 打网页接口：Cookie + X-Dumate-Client-Type，遇「裸 403 / GET 空 200」换域重试。
func (d *Dumate) dumateWebReq(ctx context.Context, method, path string) (map[string]any, error) {
	d.mu.RLock()
	cookie := d.cookie
	d.mu.RUnlock()
	return d.dumateWebReqCookie(ctx, method, path, cookie)
}

// dumateWebReqCookie 同 dumateWebReq，但用指定账号的 Cookie（按账号查询用）。
func (d *Dumate) dumateWebReqCookie(ctx context.Context, method, path, cookie string) (map[string]any, error) {
	if cookie == "" {
		return nil, fmt.Errorf("搭子 Cookie 为空")
	}

	var lastErr error
	for i, host := range dumateWebHosts {
		// 照抄 dumate-web.js：POST 不带 body、不带 Content-Type（带了反而 403）
		req, err := http.NewRequestWithContext(ctx, method, host+path, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Cookie", cookie)
		req.Header.Set("Accept", "application/json, text/plain, */*")
		req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9")
		req.Header.Set("X-Dumate-Client-Type", "web")
		req.Header.Set("Referer", host+"/app")
		req.Header.Set("Origin", host)
		req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0 Safari/537.36")

		resp, err := d.client.Do(req)
		if err != nil {
			lastErr = fmt.Errorf("搭子网页接口不可达：%w", err)
			continue
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		text := strings.TrimSpace(string(raw))

		// 裸 403：只有 {"error":"forbidden"}，不是业务层返回 → 换域
		bareForbidden := resp.StatusCode == 403 && strings.Contains(text, "\"forbidden\"")
		// GET 空 200 → 换域
		emptyGet := method == http.MethodGet && resp.StatusCode == 200 && text == ""
		if (bareForbidden || emptyGet) && i < len(dumateWebHosts)-1 {
			lastErr = fmt.Errorf("搭子网页接口在 %s 返回异常（HTTP %d），已换域重试", host, resp.StatusCode)
			continue
		}
		if resp.StatusCode == 401 || resp.StatusCode == 403 {
			return nil, fmt.Errorf("搭子 Cookie 已失效（HTTP %d），请在客户端重新登录", resp.StatusCode)
		}
		if resp.StatusCode >= 400 {
			return nil, fmt.Errorf("搭子网页接口 HTTP %d：%s", resp.StatusCode, truncate(text, 160))
		}
		if text == "" {
			return nil, fmt.Errorf("搭子网页接口返回空响应（HTTP %d）", resp.StatusCode)
		}
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			return nil, fmt.Errorf("返回不是 JSON：%s", truncate(text, 160))
		}
		// 上游信封：{code, success, result:{...}}；兼容 data 与裸对象
		if dd, ok := doc["result"].(map[string]any); ok {
			return dd, nil
		}
		if dd, ok := doc["data"].(map[string]any); ok {
			return dd, nil
		}
		return doc, nil
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("搭子网页接口不可用")
	}
	return nil, lastErr
}

// dumateActivityReqCookie 打签到等活动接口（console.bce.baidu.com）。
// 这些接口会校验 Dumate-Version；不带版本头会返回 code 410105。
func (d *Dumate) dumateActivityReqCookie(ctx context.Context, method, path, cookie string) (map[string]any, error) {
	if cookie == "" {
		return nil, fmt.Errorf("搭子 Cookie 为空")
	}
	version := dumateClientVersion()
	req, err := http.NewRequestWithContext(ctx, method, dumateConsoleBase+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	req.Header.Set("Origin", dumateConsoleBase)
	req.Header.Set("Referer", dumateConsoleBase+"/")
	req.Header.Set("Dumate-Version", version)
	req.Header.Set("X-Dumate-Client-Type", "desktop")
	req.Header.Set("X-Dumate-Channel", "default")
	req.Header.Set("User-Agent", dumateDesktopUA(version))
	req.Header.Set("Cookie", cookie)
	if csrf := dumateCsrfFromCookie(cookie); csrf != "" {
		req.Header.Set("csrftoken", csrf)
		req.Header.Set("x-csrftoken", csrf)
	}
	resp, err := d.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("搭子活动接口不可达：%w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode == 401 || resp.StatusCode == 403 {
		return nil, fmt.Errorf("搭子 Cookie 已失效（HTTP %d），请在客户端重新登录", resp.StatusCode)
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		if loc := resp.Header.Get("Location"); strings.Contains(loc, "login.bce.baidu.com") {
			return nil, fmt.Errorf("搭子 Cookie 已失效（被重定向到登录页）")
		}
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("搭子活动接口 HTTP %d：%s", resp.StatusCode, truncate(string(raw), 160))
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("搭子活动接口返回不是 JSON：%s", truncate(string(raw), 160))
	}
	if code, ok := doc["code"]; ok {
		if n, ok := dumateNum(code); ok && n != 0 {
			msg, _ := doc["message"].(string)
			if msg != "" {
				return nil, fmt.Errorf("搭子活动接口返回 code %v：%s", code, msg)
			}
			return nil, fmt.Errorf("搭子活动接口返回 code %v", code)
		}
	}
	if success, ok := doc["success"].(bool); ok && !success {
		msg, _ := doc["message"].(string)
		if msg != "" {
			return nil, fmt.Errorf("搭子活动接口返回失败：%s", msg)
		}
		return nil, fmt.Errorf("搭子活动接口返回失败")
	}
	if result, ok := doc["result"].(map[string]any); ok {
		return result, nil
	}
	return doc, nil
}

// Quota 查搭子积分（零上游消耗，只打网页读接口）。
func (d *Dumate) Quota(ctx context.Context) (map[string]any, error) {
	dd, err := d.dumateWebReq(ctx, http.MethodGet, "/api/dumate/points/quota_overview?clientType=desktop&timezone=Asia%2FShanghai")
	if err != nil {
		return nil, err
	}
	return dumateQuotaFrom(dd), nil
}

// QuotaAccount 查号池里某个账号的积分（零上游消耗）。
func (d *Dumate) QuotaAccount(ctx context.Context, accountID string) (map[string]any, error) {
	a, ok := d.accountByID(accountID)
	if !ok {
		return nil, fmt.Errorf("没有这个账号：%s", accountID)
	}
	dd, err := d.dumateWebReqCookie(ctx, http.MethodGet, "/api/dumate/points/quota_overview?clientType=desktop&timezone=Asia%2FShanghai", a.cookie)
	if err != nil {
		return nil, err
	}
	q := dumateQuotaFrom(dd)
	q["account"] = accountID
	q["name"] = a.name
	return q, nil
}

// dumateQuotaFrom 把 quota_overview 的原始信封归一成统一字段。
func dumateQuotaFrom(dd map[string]any) map[string]any {
	// 上游可能给数字，也可能给字符串（实测 totalPoints 是 "351600.00" 字符串）。
	num := func(v any) any {
		if v == nil {
			return nil // 缺失不补 0：0 会被读成"用完了"
		}
		switch t := v.(type) {
		case float64:
			return t
		case int:
			return float64(t)
		case string:
			if strings.TrimSpace(t) == "" {
				return nil
			}
			if f, err := strconv.ParseFloat(t, 64); err == nil {
				return f
			}
			return t
		}
		return v
	}
	pick := func(keys ...string) any {
		for _, k := range keys {
			if v, ok := dd[k]; ok {
				return num(v)
			}
		}
		return nil
	}
	total := pick("totalPoints", "total_points", "total")
	used := pick("usedPoints", "used_points", "used")
	left := pick("leftPoints", "left_points", "left", "availablePoints")
	// 上游只给 total/used 时自己算 left（实测 quota_overview 没有 left 字段）
	if left == nil {
		if tf, ok := total.(float64); ok {
			uf := 0.0
			if u, ok2 := used.(float64); ok2 {
				uf = u
			}
			left = tf - uf
		}
	}
	return map[string]any{
		"total":    total,
		"used":     used,
		"left":     left,
		"expiring": dumateExpiringFromQuota(dd),
		"raw":      dd,
	}
}

// Checkin 每日签到：先查状态，未签才发放（接口幂等，但已签不重复打）。
func (d *Dumate) Checkin(ctx context.Context) (map[string]any, error) {
	d.mu.RLock()
	cookie := d.cookie
	d.mu.RUnlock()
	return d.dumateCheckin(ctx, cookie)
}

// CheckinAccount 给号池里某个指定账号签到。
func (d *Dumate) CheckinAccount(ctx context.Context, accountID string) (map[string]any, error) {
	a, ok := d.accountByID(accountID)
	if !ok {
		return nil, fmt.Errorf("没有这个账号：%s", accountID)
	}
	res, err := d.dumateCheckin(ctx, a.cookie)
	if err != nil {
		return nil, err
	}
	res["account"] = accountID
	res["name"] = a.name
	return res, nil
}

// dumateCheckin 用指定 Cookie 执行签到（幂等：先查状态，已签不重复打）。
func (d *Dumate) dumateCheckin(ctx context.Context, cookie string) (map[string]any, error) {
	info, err := d.dumateActivityReqCookie(ctx, http.MethodGet, "/api/dumate/points/loginBonusInfo", cookie)
	if err != nil {
		return map[string]any{"state": "failed", "message": err.Error()}, nil
	}
	hasIssued := false
	for _, k := range []string{"hasIssued", "has_issued"} {
		if v, ok := info[k]; ok {
			if b, ok2 := v.(bool); ok2 {
				hasIssued = b
			}
		}
	}
	days := info["signInDays"]
	if days == nil {
		days = info["sign_in_days"]
	}
	if hasIssued {
		return map[string]any{
			"state":   "already",
			"message": "今天已经签到过了",
			"rewards": map[string]any{"signInDays": days},
		}, nil
	}
	res, err := d.dumateActivityReqCookie(ctx, http.MethodPost, "/api/dumate/points/loginBonus", cookie)
	if err != nil {
		return map[string]any{"state": "failed", "message": err.Error()}, nil
	}
	return map[string]any{
		"state":   "done",
		"message": "签到成功",
		"rewards": res,
	}, nil
}

// accountByID 按 ListAccounts 生成的 id（`name#index`）定位号池里的账号。
func (d *Dumate) accountByID(id string) (dumatePoolEntry, bool) {
	_, a, ok := d.accountIndexByID(id)
	return a, ok
}

// accountIndexByID 定位号池里的账号并返回下标。
func (d *Dumate) accountIndexByID(id string) (int, dumatePoolEntry, bool) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if i := strings.LastIndex(id, "#"); i >= 0 {
		if n, err := strconv.Atoi(id[i+1:]); err == nil && n >= 0 && n < len(d.accounts) {
			return n, d.accounts[n], true
		}
	}
	for i, a := range d.accounts {
		if a.name == id {
			return i, a, true
		}
	}
	return 0, dumatePoolEntry{}, false
}

// SetActiveAccount 手动切换当前活跃账号（切号）。下一次对话/查额度会用这个账号。
func (d *Dumate) SetActiveAccount(accountID string) error {
	idx, a, ok := d.accountIndexByID(accountID)
	if !ok {
		return fmt.Errorf("没有这个账号：%s", accountID)
	}
	d.mu.Lock()
	d.pickIdx = idx
	d.cookie, d.nameHint, d.token = a.cookie, a.name, ""
	d.lastErr = ""
	d.mu.Unlock()
	return nil
}

// ---- 积分流水（照 DSH dumate-pro 的 records/charge + records/usage）----

// dumateExpiryUnix 把到期时间（秒/毫秒/ISO 字符串）归一成 Unix 秒。
func dumateExpiryUnix(v any) (int64, bool) {
	if f, ok := dumateNum(v); ok {
		if f > 1e12 {
			f /= 1000
		}
		if f > 0 {
			return int64(f), true
		}
		return 0, false
	}
	if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			return t.Unix(), true
		}
	}
	return 0, false
}

// dumateExpiringFromQuota 取最近到期日的剩余积分合计（无则 nil）。
func dumateExpiringFromQuota(dd map[string]any) map[string]any {
	var rows []map[string]any
	for _, k := range []string{"subscription", "incremental"} {
		switch t := dd[k].(type) {
		case []any:
			for _, it := range t {
				if m, ok := it.(map[string]any); ok {
					rows = append(rows, m)
				}
			}
		case map[string]any:
			rows = append(rows, t)
		}
	}
	type pkg struct {
		expires   int64
		remaining float64
	}
	var pkgs []pkg
	for _, row := range rows {
		if st, ok := row["status"].(string); ok && st != "" && st != "active" {
			continue
		}
		exRaw, ok := row["expireDate"]
		if !ok {
			exRaw = row["pointsExpireDate"]
		}
		exp, ok := dumateExpiryUnix(exRaw)
		if !ok {
			continue
		}
		total, ok1 := dumateNum(row["totalPoints"])
		used, ok2 := dumateNum(row["usedPoints"])
		if !ok1 || !ok2 {
			continue
		}
		rem := total - used
		if rem < 0 {
			rem = 0
		}
		pkgs = append(pkgs, pkg{expires: exp, remaining: rem})
	}
	if len(pkgs) == 0 {
		return nil
	}
	nearest := pkgs[0].expires
	for _, p := range pkgs {
		if p.expires < nearest {
			nearest = p.expires
		}
	}
	sum := 0.0
	for _, p := range pkgs {
		if p.expires == nearest {
			sum += p.remaining
		}
	}
	sum = math.Round(sum*100) / 100
	if sum <= 0 {
		return nil
	}
	return map[string]any{"amount": sum, "expiresAt": time.Unix(nearest, 0).UTC().Format(time.RFC3339)}
}

func dumateDayBoundary(s string, endOfDay bool) (time.Time, bool) {
	t, err := time.ParseInLocation("2006-01-02", strings.TrimSpace(s), time.Local)
	if err != nil {
		return time.Time{}, false
	}
	if endOfDay {
		t = t.Add(23*time.Hour + 59*time.Minute + 59*time.Second + 999*time.Millisecond)
	}
	return t, true
}

// dumatePointsRows 解析 records/charge 或 records/usage 的 list。
// 返回 nil 表示格式不符（调用方据此把 records 置为 null，而不是伪装成空）。
func dumatePointsRows(raw map[string]any, usage bool) []map[string]any {
	if raw == nil {
		return nil
	}
	list, ok := raw["list"].([]any)
	if !ok {
		return nil
	}
	out := make([]map[string]any, 0, len(list))
	for _, it := range list {
		row, ok := it.(map[string]any)
		if !ok {
			return nil
		}
		sec, ok1 := dumateNum(row["createdAt"])
		amt, ok2 := dumateNum(row["pointsChange"])
		if !ok1 || !ok2 {
			return nil
		}
		desc := ""
		if usage {
			if code, _ := row["skillAPICode"].(string); strings.TrimSpace(code) != "" {
				desc = "技能使用"
			} else {
				desc = "模型调用"
			}
		} else {
			desc, _ = row["changeType"].(string)
		}
		if strings.TrimSpace(desc) == "" {
			return nil
		}
		kind := "charge"
		if usage {
			kind = "usage"
		}
		item := map[string]any{
			"time":        time.Unix(int64(sec), 0).UTC().Format(time.RFC3339),
			"description": desc,
			"amount":      amt,
			"kind":        kind,
			"expiresAt":   nil,
		}
		if ex, ok := dumateExpiryUnix(row["expiredAt"]); ok {
			item["expiresAt"] = time.Unix(ex, 0).UTC().Format(time.RFC3339)
		}
		out = append(out, item)
	}
	return out
}

// dumatePointsMaxPages 单次查询自动翻页上限（100 条/页 × 60 页 = 6000 条，覆盖高频调用账号近 30 天）。
const dumatePointsMaxPages = 60

// dumatePointsFetch 拉 records/charge 或 records/usage；page<=0 时自动翻页覆盖完整 [start,end] 窗口。
// 上游按时间倒序返回且不给 total，只取第 1 页会导致「只能看到最近一两天的流水」。
func (d *Dumate) dumatePointsFetch(ctx context.Context, cookie, startAt, endAt, kind string, usage bool, page, limit int) ([]map[string]any, int, bool) {
	auto := page <= 0
	if auto {
		page, limit = 1, 100
	}
	var all []map[string]any
	seen := map[string]bool{}
	pages, complete := 0, true
	for p := page; ; p++ {
		query := fmt.Sprintf("startAt=%s&endAt=%s&page=%d&limit=%d", startAt, endAt, p, limit)
		m, err := d.dumateWebReqCookie(ctx, http.MethodGet, "/api/dumate/points/records/"+kind+"?"+query, cookie)
		if err != nil {
			if pages == 0 {
				return nil, 0, false
			}
			complete = false
			break
		}
		rows := dumatePointsRows(m, usage)
		if rows == nil {
			if pages == 0 {
				return nil, 0, false
			}
			complete = false
			break
		}
		pages++
		for _, row := range rows {
			t, _ := row["time"].(string)
			amt, _ := row["amount"].(float64)
			desc, _ := row["description"].(string)
			k := t + "\x00" + fmt.Sprintf("%v", amt) + "\x00" + desc
			if !seen[k] {
				seen[k] = true
				all = append(all, row)
			}
		}
		if !auto || len(rows) < limit {
			break
		}
		if p-page+1 >= dumatePointsMaxPages {
			complete = false
			break
		}
	}
	return all, pages, complete
}

// PointsAccount 近 30 天积分流水（默认，自动翻页覆盖整个区间）；from/to 为 YYYY-MM-DD。
// 显式传 page 时只取单页（page/limit 原样透传上游）。
func (d *Dumate) PointsAccount(ctx context.Context, accountID string, q PointsQuery) (map[string]any, error) {
	a, ok := d.accountByID(accountID)
	if !ok {
		return nil, fmt.Errorf("没有这个账号：%s", accountID)
	}
	now := time.Now()
	start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()).AddDate(0, 0, -29)
	end := time.Date(now.Year(), now.Month(), now.Day(), 23, 59, 59, 999000000, now.Location())
	if t, ok := dumateDayBoundary(q.From, false); ok {
		start = t
	}
	if t, ok := dumateDayBoundary(q.To, true); ok {
		end = t
	}
	startAt, endAt := strconv.FormatInt(start.Unix(), 10), strconv.FormatInt(end.Unix(), 10)
	page := q.Page
	if page > 0 && q.Limit <= 0 {
		q.Limit = 20
	}
	if q.Limit > 100 {
		q.Limit = 100
	}
	var summary map[string]any
	var charges, usages []map[string]any
	chargePages, usagePages := 0, 0
	chargeComplete, usageComplete := false, false
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		if m, err := d.dumateWebReqCookie(ctx, http.MethodGet, "/api/dumate/points/quota_overview?timezone=Asia%2FShanghai&clientType=desktop&ignoreLoginBonus=true", a.cookie); err == nil {
			summary = m
		}
	}()
	go func() {
		defer wg.Done()
		charges, chargePages, chargeComplete = d.dumatePointsFetch(ctx, a.cookie, startAt, endAt, "charge", false, page, q.Limit)
	}()
	go func() {
		defer wg.Done()
		usages, usagePages, usageComplete = d.dumatePointsFetch(ctx, a.cookie, startAt, endAt, "usage", true, page, q.Limit)
	}()
	wg.Wait()
	if summary == nil && charges == nil && usages == nil {
		return nil, fmt.Errorf("积分接口请求失败")
	}
	out := map[string]any{
		"account": accountID, "name": a.name,
		"balance": nil, "expiring": nil, "records": nil, "total": nil,
		"pages":    chargePages + usagePages,
		"complete": chargeComplete && usageComplete,
	}
	if summary != nil {
		if total, ok1 := dumateNum(summary["totalPoints"]); ok1 {
			if used, ok2 := dumateNum(summary["usedPoints"]); ok2 {
				out["balance"] = math.Round((total-used)*100) / 100
			}
		}
		if exp := dumateExpiringFromQuota(summary); exp != nil {
			out["expiring"] = exp
		}
	}
	if charges != nil && usages != nil {
		records := append(append([]map[string]any{}, charges...), usages...)
		sort.SliceStable(records, func(i, j int) bool {
			ti, _ := records[i]["time"].(string)
			tj, _ := records[j]["time"].(string)
			return ti > tj
		})
		out["records"] = records
		out["total"] = len(records)
	}
	return out, nil
}

// ---- 每日抽奖（照抄 DSH dumate-pro 的 growth-plan/draw 协议） ----
//
// 抽奖与签到相互独立：先 GET draw/status 查剩余次数，>0 才 POST draw；
// 401/403 或跳到登录页 → login_required；POST 后无法解析结果 → unconfirmed。

const (
	dumateConsoleBase     = "https://console.bce.baidu.com"
	dumateDrawStatus      = dumateConsoleBase + "/api/dumate/activity/growth-plan/draw/status?source=pc"
	dumateDrawURL         = dumateConsoleBase + "/api/dumate/activity/growth-plan/draw"
	dumateVersionFallback = "1.0.102.652"
)

var dumateVersionRe = regexp.MustCompile(`^\d+(?:\.\d+){1,3}$`)

// dumateClientVersion 读取本机搭子客户端版本（app.json）。
// 2026-12-22 实测：签到活动接口不带版本头或旧版本（1.0.92）会返回
// code 410105「您当前版本无法参加此活动，请更新成最新版本」；当前客户端 1.0.102 可正常签到。
func dumateClientVersion() string {
	dir := dumateAppDir()
	raw, err := os.ReadFile(filepath.Join(dir, "app.json"))
	if err != nil {
		return dumateVersionFallback
	}
	var doc struct {
		PendingLaunchReports []struct {
			Version string `json:"version"`
		} `json:"pendingLaunchReports"`
		FileAssociationSyncVersion string `json:"fileAssociationSyncVersion"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return dumateVersionFallback
	}
	best := ""
	consider := func(v string) {
		v = strings.TrimSpace(v)
		if !dumateVersionRe.MatchString(v) {
			return
		}
		if best == "" || dumateVersionCompare(v, best) > 0 {
			best = v
		}
	}
	for _, report := range doc.PendingLaunchReports {
		consider(report.Version)
	}
	consider(doc.FileAssociationSyncVersion)
	if best == "" {
		return dumateVersionFallback
	}
	return best
}

func dumateVersionCompare(a, b string) int {
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	n := len(as)
	if len(bs) > n {
		n = len(bs)
	}
	for i := 0; i < n; i++ {
		av, bv := 0, 0
		if i < len(as) {
			av, _ = strconv.Atoi(as[i])
		}
		if i < len(bs) {
			bv, _ = strconv.Atoi(bs[i])
		}
		if av != bv {
			if av > bv {
				return 1
			}
			return -1
		}
	}
	return 0
}

func dumateDesktopUA(version string) string {
	return "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) qianfan-desktop-app/" + version + " Chrome/150.0.7871.114 Electron/43.1.1 Safari/537.36"
}

func dumateNum(v any) (float64, bool) {
	switch t := v.(type) {
	case float64:
		return t, true
	case int:
		return float64(t), true
	case string:
		var f float64
		if _, err := fmt.Sscan(strings.TrimSpace(t), &f); err == nil {
			return f, true
		}
	}
	return 0, false
}

func dumateInt(v any) (int, bool) {
	f, ok := dumateNum(v)
	if !ok || f < 0 || f != float64(int(f)) {
		return 0, false
	}
	return int(f), true
}

// dumateUnwrap 解开 {code,success,result:{...}} 的多层信封；失败返回 nil。
func dumateUnwrap(doc map[string]any) map[string]any {
	if doc == nil {
		return nil
	}
	if v, ok := doc["code"]; ok {
		if n, ok2 := dumateNum(v); ok2 && n != 0 {
			return nil
		}
	}
	if v, ok := doc["success"].(bool); ok && !v {
		return nil
	}
	if inner, ok := doc["result"].(map[string]any); ok {
		if _, has := inner["code"]; has {
			return dumateUnwrap(inner)
		}
		if _, has := inner["success"]; has {
			return dumateUnwrap(inner)
		}
		if deep, has := inner["result"]; has {
			if m, ok2 := deep.(map[string]any); ok2 {
				return dumateUnwrap(m)
			}
		}
		return inner
	}
	return doc
}

func dumateCsrfFromCookie(cookie string) string {
	for _, seg := range strings.Split(cookie, ";") {
		s := strings.TrimSpace(seg)
		if len(s) == 0 {
			continue
		}
		if strings.HasPrefix(strings.ToLower(s), "bce-user-info=") {
			return strings.Trim(s[len("bce-user-info="):], "\"'")
		}
	}
	return ""
}

func dumateUUID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// dumateDrawCall 发一次抽奖接口请求；返回（解信封后的 JSON、HTTP 状态码、是否登录失效）。
func (d *Dumate) dumateDrawCall(ctx context.Context, cookie, method, url string, body []byte) (map[string]any, int, bool) {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, rd)
	if err != nil {
		return nil, 0, false
	}
	req.Header.Set("content-type", "application/json")
	req.Header.Set("x-requested-with", "XMLHttpRequest")
	req.Header.Set("origin", dumateConsoleBase)
	req.Header.Set("referer", dumateConsoleBase+"/")
	version := dumateClientVersion()
	req.Header.Set("dumate-version", version)
	req.Header.Set("x-dumate-client-type", "desktop")
	req.Header.Set("x-dumate-channel", "default")
	req.Header.Set("user-agent", dumateDesktopUA(version))
	req.Header.Set("cookie", cookie)
	if csrf := dumateCsrfFromCookie(cookie); csrf != "" {
		req.Header.Set("csrftoken", csrf)
	}
	client := &http.Client{
		Timeout: 15 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, false
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode == 401 || resp.StatusCode == 403 {
		return nil, resp.StatusCode, true
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		if loc := resp.Header.Get("location"); strings.HasPrefix(loc, "https://login.bce.baidu.com") {
			return nil, resp.StatusCode, true
		}
	}
	if resp.StatusCode >= 400 {
		return nil, resp.StatusCode, false
	}
	if !strings.Contains(resp.Header.Get("content-type"), "json") {
		return nil, resp.StatusCode, false
	}
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil {
		return nil, resp.StatusCode, false
	}
	return dumateUnwrap(doc), resp.StatusCode, false
}

// DrawAccount 给指定账号抽奖（每日一次；先查剩余次数，不重复抽）。
func (d *Dumate) DrawAccount(ctx context.Context, accountID string) (map[string]any, error) {
	a, ok := d.accountByID(accountID)
	if !ok {
		return nil, fmt.Errorf("没有这个账号：%s", accountID)
	}
	res := d.dumateDraw(ctx, a.cookie)
	res["account"] = accountID
	res["name"] = a.name
	return res, nil
}

// Draw 用当前活跃账号抽奖（兼容只能用单账号接口的宿主）。
func (d *Dumate) Draw(ctx context.Context) (map[string]any, error) {
	d.mu.RLock()
	cookie := d.cookie
	d.mu.RUnlock()
	if cookie == "" {
		return nil, fmt.Errorf("搭子 Cookie 为空")
	}
	return d.dumateDraw(ctx, cookie), nil
}

func (d *Dumate) dumateDraw(ctx context.Context, cookie string) map[string]any {
	st, status, authFail := d.dumateDrawCall(ctx, cookie, http.MethodGet, dumateDrawStatus, nil)
	if authFail {
		return map[string]any{"state": "login_required", "message": "搭子登录态已失效，请在客户端重新登录"}
	}
	if status >= 400 || st == nil {
		return map[string]any{"state": "status_unavailable", "message": fmt.Sprintf("抽奖状态读取失败（HTTP %d）", status)}
	}
	remaining, ok := dumateInt(st["remaining_draws"])
	if !ok {
		return map[string]any{"state": "status_unavailable", "message": "抽奖状态里没有剩余次数"}
	}
	if remaining == 0 {
		return map[string]any{"state": "skipped", "message": "今日抽奖次数已用完", "remaining": 0}
	}
	// 本地每日占位：先标记再 POST，防止并发/重复点击抽两次（照 DSH dumate-pro）。
	if !d.drawClaim(cookie) {
		return map[string]any{"state": "skipped", "message": "今天已经抽过奖了（本地占位防重复）"}
	}
	body, _ := json.Marshal(map[string]any{"x-bce-request-id": dumateUUID(), "source": "pc"})
	prize, status2, auth2 := d.dumateDrawCall(ctx, cookie, http.MethodPost, dumateDrawURL, body)
	if auth2 {
		return map[string]any{"state": "login_required", "message": "搭子登录态已失效，请在客户端重新登录"}
	}
	if status2 >= 400 || prize == nil {
		return map[string]any{"state": "unconfirmed", "message": fmt.Sprintf("抽奖已提交但结果未确认（HTTP %d）", status2)}
	}
	ptype, _ := prize["prize_type"].(string)
	if strings.EqualFold(strings.TrimSpace(ptype), "POINTS") {
		if pts, ok := dumateInt(prize["prize_value"]); ok {
			return map[string]any{
				"state": "done", "message": fmt.Sprintf("抽中 %d 积分", pts),
				"points": pts, "remaining": remaining - 1,
			}
		}
	} else if strings.TrimSpace(ptype) != "" {
		if pname, _ := prize["prize_name"].(string); strings.TrimSpace(pname) != "" {
			return map[string]any{
				"state": "done", "message": "抽中：" + strings.TrimSpace(pname),
				"prize": strings.TrimSpace(pname), "remaining": remaining - 1,
			}
		}
	}
	return map[string]any{"state": "unconfirmed", "message": "抽奖已提交但结果未确认"}
}

// drawClaim 按账号按北京时间每天只放行一次抽奖 POST。
func (d *Dumate) drawClaim(cookie string) bool {
	key := dumateAccountKey(cookie)
	today := time.Now().In(time.FixedZone("CST", 8*3600)).Format("2006-01-02")
	d.drawMu.Lock()
	defer d.drawMu.Unlock()
	if d.drawed == nil {
		d.drawed = map[string]string{}
	}
	if d.drawed[key] == today {
		return false
	}
	d.drawed[key] = today
	return true
}

// ListAccounts 返回搭子号池明细（号级排序/展示用）。
func (d *Dumate) ListAccounts() []map[string]any {
	d.mu.RLock()
	defer d.mu.RUnlock()
	out := make([]map[string]any, 0, len(d.accounts))
	for i, a := range d.accounts {
		out = append(out, map[string]any{
			"id": a.name + "#" + fmt.Sprint(i), "name": a.name,
			"enabled": true, "index": i, "active": a.cookie == d.cookie,
		})
	}
	return out
}
