package adapters

// WorkBuddy 适配器 —— 纯 Go，零运行时依赖。
//
// 登录态来源（照抄社区实测结论 + Ianzhyh/workbuddy-to-dsh 的 ARCHITECTURE.md）：
//   %LOCALAPPDATA%\CodeBuddyExtension\Data\Public\auth\workbuddy-desktop.info
//   自客户端 5.6.0 起，敏感字段（accessToken / refreshToken / nickname / phone）
//   全部改成**信封加密**：{"$wbEncrypted":1,"envelope":base64(JSON{suite,keyId,nonce,authTag,ciphertext})}
//   解密密钥**不落盘**，只能向客户端自己的 Electron 原生绑定索取：
//     ELECTRON_RUN_AS_NODE=1 <WorkBuddy-app.exe> -e \
//       "process.stdout.write(process._linkedBinding('electron_browser_workbuddy_storage').loggerGet())"
//     → {version, atRestSecretKey, atRestDeveloperPublicKey}
//     key    = SHA256(atRestSecretKey)            ← 哈希的是 base64 字符串本身
//     keyId  = SHA256(key).hex()[:16]             ← 与信封里的 keyId 比对
//     plain  = AES-256-GCM(key, nonce, ct+tag, AAD)  AAD 见 wbAAD()
//
// 区域（照抄 constants.js REGION_SPECS）：
//   cn     chatBase=https://copilot.tencent.com  billingBase=https://www.codebuddy.cn
//   global chatBase=https://www.workbuddy.ai     billingBase=https://www.workbuddy.ai

import (
	"bufio"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type WorkBuddy struct {
	mu      sync.RWMutex
	access  string
	refresh string
	uid     string
	nick    string
	domain  string
	region  string // cn / global
	expires int64
	lastErr string
	ok      bool
	client  *http.Client
	dataDir string

	settingsMu     sync.Mutex
	settings       workbuddyBridgeSettings
	settingsLoaded bool
	// imageModelIDsSet 表示用户显式保存过 imageModelIds（含空数组）；未保存才用默认预选。
	imageModelIDsSet bool
}

// wbAuthFile 是官方认证文件的（相关）结构。
type wbAuthFile struct {
	Auth struct {
		AccessToken  wbEnvelope `json:"accessToken"`
		RefreshToken wbEnvelope `json:"refreshToken"`
		Domain       string     `json:"domain"`
		ExpiresAt    int64      `json:"expiresAt"`
	} `json:"auth"`
	Account struct {
		UID      string `json:"uid"`
		Nickname any    `json:"nickname"` // 可能是字符串，也可能是信封
	} `json:"account"`
}

// wbEnvelope 是 $wbEncrypted 信封；也可能是明文字符串（老版本）。
type wbEnvelope struct {
	Encrypted int    `json:"$wbEncrypted"`
	Envelope  string `json:"envelope"`
	Plain     string // 明文形态（json.Unmarshal 到自定义类型时填）
}

func (e *wbEnvelope) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err == nil {
		e.Plain = s
		return nil
	}
	type alias struct {
		Enc      int    `json:"$wbEncrypted"`
		Envelope string `json:"envelope"`
	}
	var a alias
	if err := json.Unmarshal(b, &a); err != nil {
		return err
	}
	e.Encrypted, e.Envelope = a.Enc, a.Envelope
	return nil
}

func NewWorkBuddy(dataDir string) *WorkBuddy {
	return &WorkBuddy{client: &http.Client{Timeout: 90 * time.Second}, dataDir: dataDir}
}

func (w *WorkBuddy) Info() Info {
	return Info{ID: "workbuddy", Label: "WorkBuddy",
		Hint: "打开 WorkBuddy 客户端登录一次即可（本组件向客户端索取解密密钥读登录态）"}
}

// ---- 区域 ----

func wbChatBase(region string) string {
	if region == "global" {
		return "https://www.workbuddy.ai"
	}
	return "https://copilot.tencent.com"
}

func wbBillingBase(region string) string {
	if region == "global" {
		return "https://www.workbuddy.ai"
	}
	return "https://www.codebuddy.cn"
}

const (
	wbClientUA   = "CLI/2.63.2 CodeBuddy/2.63.2"
	wbVersion    = "5.11.3" // cn 客户端版本，仅用于 UA/头
	wbVersionInt = "5.11.7" // global
)

// ---- 认证文件与解密 ----

// wbAuthFileCandidates 候选登录态文件，顺序重要：
//  1. Tencent-Cloud.genie-ide-cn@codebuddycn.info —— **明文 token**，由 CodeBuddy IDE 侧写入，
//     实测最新且 billing/chat 全 200（2026-12-14 实测：这是唯一能签到的那份）
//  2. workbuddy-desktop.info —— WorkBuddy 桌面端写的**加密信封**；若客户端久未刷新，
//     里面的 refreshToken 可能已在服务端 revoked（chat 网关能过、billing 网关 401）
func wbAuthFileCandidates(region string) []string {
	name := "workbuddy-desktop.info"
	if region == "global" {
		name = "workbuddy-desktop-ai.info"
	}
	var out []string
	if local := os.Getenv("LOCALAPPDATA"); local != "" {
		authDir := filepath.Join(local, "CodeBuddyExtension", "Data", "Public", "auth")
		// 先扫明文的 genie-ide 文件（名字可能带租户前缀，用通配）
		if entries, err := os.ReadDir(authDir); err == nil {
			for _, e := range entries {
				n := e.Name()
				if strings.HasSuffix(n, "genie-ide-cn@codebuddycn.info") {
					out = append(out, filepath.Join(authDir, n))
				}
			}
		}
		out = append(out, filepath.Join(authDir, name))
	}
	if home := os.Getenv("USERPROFILE"); home != "" {
		out = append(out, filepath.Join(home, name))
	}
	if app := os.Getenv("APPDATA"); app != "" {
		out = append(out, filepath.Join(app, "@genie", "workbuddy-desktop", name))
	}
	return out
}

// wbExeNames WorkBuddy（旧名 CodeBuddy）Electron 主程序可能的文件名。
var wbExeNames = []string{"WorkBuddy-app.exe", "CodeBuddy-app.exe", "WorkBuddy.exe", "CodeBuddy.exe"}

// wbInstallRoots 候选安装根目录：多查实际安装位置，不局限于单一标准路径。
func wbInstallRoots() []string {
	var roots []string
	for _, base := range []string{os.Getenv("LOCALAPPDATA"), os.Getenv("ProgramFiles"), os.Getenv("ProgramFiles(x86)")} {
		if base == "" {
			continue
		}
		for _, prod := range []string{"WorkBuddy", "CodeBuddy"} {
			roots = append(roots, filepath.Join(base, "Programs", prod))
			roots = append(roots, filepath.Join(base, prod))
		}
	}
	return roots
}

// wbVersionLess 按数值比较版本号（5.9 < 5.10；字典序会把 5.10 排到 5.9 前）。
func wbVersionLess(a, b string) bool {
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(as) || i < len(bs); i++ {
		var av, bv int
		if i < len(as) {
			av, _ = strconv.Atoi(as[i])
		}
		if i < len(bs) {
			bv, _ = strconv.Atoi(bs[i])
		}
		if av != bv {
			return av < bv
		}
	}
	return false
}

// wbFindExe 找 WorkBuddy 的 Electron 主程序。优先 HUB_WORKBUDDY_EXE 覆盖；
// 否则在多个安装根目录的 versions/<版本>/ 下按数值取最新版本，再退回根目录直放的 exe。
func wbFindExe() string {
	if v := strings.TrimSpace(os.Getenv("HUB_WORKBUDDY_EXE")); v != "" {
		if st, err := os.Stat(v); err == nil && !st.IsDir() {
			return v
		}
	}
	type cand struct{ ver, path string }
	var cands []cand
	var direct []string
	for _, root := range wbInstallRoots() {
		vbase := filepath.Join(root, "versions")
		if entries, err := os.ReadDir(vbase); err == nil {
			for _, e := range entries {
				if !e.IsDir() {
					continue
				}
				for _, name := range wbExeNames {
					p := filepath.Join(vbase, e.Name(), name)
					if st, err := os.Stat(p); err == nil && !st.IsDir() {
						cands = append(cands, cand{e.Name(), p})
						break
					}
				}
			}
		}
		for _, name := range wbExeNames {
			p := filepath.Join(root, name)
			if st, err := os.Stat(p); err == nil && !st.IsDir() {
				direct = append(direct, p)
				break
			}
		}
	}
	if len(cands) > 0 {
		best := cands[0]
		for _, c := range cands[1:] {
			if wbVersionLess(best.ver, c.ver) {
				best = c
			}
		}
		return best.path
	}
	if len(direct) > 0 {
		return direct[0]
	}
	return ""
}

// wbAtRestSecret 向客户端索取 atRestSecretKey（密钥不落盘，只能这么拿）。
func wbAtRestSecret() (string, error) {
	exe := wbFindExe()
	if exe == "" {
		return "", fmt.Errorf("没找到 WorkBuddy 客户端可执行文件（已在 %s 等目录查 versions/*/WorkBuddy-app.exe 等）；请安装并登录 WorkBuddy 客户端，或用环境变量 HUB_WORKBUDDY_EXE 指定 exe 路径", strings.Join(wbInstallRoots(), "、"))
	}
	cmd := exec.Command(exe, "-e",
		"process.stdout.write(process._linkedBinding('electron_browser_workbuddy_storage').loggerGet())")
	cmd.Env = append(os.Environ(), "ELECTRON_RUN_AS_NODE=1")
	cmd.SysProcAttr = hiddenProcAttr()
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("向客户端索取密钥失败：%w", err)
	}
	var doc struct {
		Version         int    `json:"version"`
		AtRestSecretKey string `json:"atRestSecretKey"`
	}
	if err := json.Unmarshal(out, &doc); err != nil {
		return "", fmt.Errorf("客户端返回不是 JSON：%s", truncate(string(out), 120))
	}
	if doc.AtRestSecretKey == "" {
		return "", fmt.Errorf("客户端没返回 atRestSecretKey")
	}
	return doc.AtRestSecretKey, nil
}

// wbAAD 构造 AES-GCM 的 AAD（写错就 InvalidTag）。
// 转录： "WB-AAD\0" | 0x01 | lp("WBEV1") | lp("sym-v1") | uint32BE(suite) | lp(keyId) | 0x02 | 0x00 | 0x00
// lp(s) = uint32BE(len(utf8)) + utf8
func wbAAD(keyID string, suite int) []byte {
	var b []byte
	lp := func(s string) {
		v := []byte(s)
		var l [4]byte
		binary.BigEndian.PutUint32(l[:], uint32(len(v)))
		b = append(b, l[:]...)
		b = append(b, v...)
	}
	b = append(b, []byte("WB-AAD\x00")...)
	b = append(b, 0x01)
	lp("WBEV1")
	lp("sym-v1")
	var s [4]byte
	binary.BigEndian.PutUint32(s[:], uint32(suite))
	b = append(b, s[:]...)
	lp(keyID)
	b = append(b, 0x02, 0x00, 0x00)
	return b
}

// wbDecryptEnvelope 解一个 $wbEncrypted 信封。
func wbDecryptEnvelope(env wbEnvelope, secret string) (string, error) {
	if env.Plain != "" {
		return env.Plain, nil // 老版本明文
	}
	if env.Envelope == "" {
		return "", fmt.Errorf("信封为空")
	}
	b64 := strings.TrimRight(env.Envelope, "=")
	raw, err := base64.RawURLEncoding.DecodeString(b64)
	if err != nil {
		if raw, err = base64.StdEncoding.DecodeString(env.Envelope + strings.Repeat("=", (4-len(env.Envelope)%4)%4)); err != nil {
			return "", fmt.Errorf("信封不是合法 base64")
		}
	}
	var o struct {
		Suite      int    `json:"suite"`
		KeyID      string `json:"keyId"`
		Nonce      string `json:"nonce"`
		AuthTag    string `json:"authTag"`
		Ciphertext string `json:"ciphertext"`
	}
	if err := json.Unmarshal(raw, &o); err != nil {
		return "", fmt.Errorf("信封不是 JSON：%w", err)
	}

	// key = SHA256(atRestSecretKey 的 base64 字符串本身)；keyId = SHA256(key).hex()[:16]
	key := sha256.Sum256([]byte(secret))
	kid := hex.EncodeToString(func() []byte { k := sha256.Sum256(key[:]); return k[:] }())[:16]
	if o.KeyID != "" && o.KeyID != kid {
		return "", fmt.Errorf("keyId 不匹配（信封 %s / 本机 %s）——凭据可能是另一套安装封的，打开一次客户端让它重新密封", o.KeyID, kid)
	}

	nonce, err1 := decodeB64(o.Nonce)
	ct, err2 := decodeB64(o.Ciphertext)
	tag, err3 := decodeB64(o.AuthTag)
	if err1 != nil || err2 != nil || err3 != nil {
		return "", fmt.Errorf("信封字段不是合法 base64")
	}
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	sealed := append(append([]byte{}, ct...), tag...)
	plain, err := gcm.Open(nil, nonce, sealed, wbAAD(o.KeyID, o.Suite))
	if err != nil {
		return "", fmt.Errorf("解密失败（AAD/密钥不符）：%w", err)
	}
	return string(plain), nil
}

func decodeB64(s string) ([]byte, error) {
	if b, err := base64.StdEncoding.DecodeString(s + strings.Repeat("=", (4-len(s)%4)%4)); err == nil {
		return b, nil
	}
	return base64.RawStdEncoding.DecodeString(strings.TrimRight(s, "="))
}

// ---- Adapter 接口 ----

func (w *WorkBuddy) Start(ctx context.Context, port int) error {
	if ok, msg := w.AutoCapture(ctx); !ok {
		return fmt.Errorf("%s", msg)
	}
	return nil
}

func (w *WorkBuddy) Stop() error {
	w.mu.Lock()
	w.ok = false
	w.mu.Unlock()
	return nil
}

func (w *WorkBuddy) State() State {
	w.mu.RLock()
	ok, nick, lastErr := w.ok, w.nick, w.lastErr
	w.mu.RUnlock()
	st := State{Running: ok, LoggedIn: ok}
	if ok {
		st.Accounts = 1
		if nick != "" {
			st.Message = nick
		} else {
			st.Message = "已就绪"
		}
	} else if lastErr != "" {
		st.Message = lastErr
	} else {
		st.Message = "未检测到登录态"
	}
	return st
}

// wbRefreshToken 用 refreshToken 换新 accessToken（照 DSH workbuddy
// /v2/plugin/auth/token/refresh）。WorkBuddy 的 accessToken 是分钟级过期的东西，
// 不刷新就会拿过期 token 打目录被边缘 401。刷新失败（如 refresh token revoked）
// 返回错误，由调用方决定是否判会话失效。
func (w *WorkBuddy) wbRefreshToken(ctx context.Context) (string, error) {
	w.mu.RLock()
	region, refresh := w.region, w.refresh
	w.mu.RUnlock()
	if refresh == "" {
		return "", fmt.Errorf("无 refreshToken，请在客户端重新登录")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, wbChatBase(region)+"/v2/plugin/auth/token/refresh", strings.NewReader("{}"))
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	req.Header.Set("Origin", wbBillingBase(region))
	req.Header.Set("Referer", wbBillingBase(region)+"/")
	req.Header.Set("User-Agent", wbClientUA)
	req.Header.Set("X-Refresh-Token", refresh)
	req.Header.Set("X-Auth-Refresh-Source", "workbuddy")
	resp, err := w.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	var env struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			AccessToken  string `json:"accessToken"`
			RefreshToken string `json:"refreshToken"`
			ExpiresIn    int64  `json:"expiresIn"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &env) != nil {
		return "", fmt.Errorf("刷新响应非 JSON（HTTP %d）", resp.StatusCode)
	}
	if resp.StatusCode >= 400 || env.Code != 0 || env.Data.AccessToken == "" {
		return "", fmt.Errorf("刷新失败（HTTP %d, code %d）：%s", resp.StatusCode, env.Code, truncate(env.Msg, 120))
	}
	w.mu.Lock()
	w.access = env.Data.AccessToken
	if env.Data.RefreshToken != "" {
		w.refresh = env.Data.RefreshToken
	}
	if env.Data.ExpiresIn > 0 {
		w.expires = time.Now().Unix() + env.Data.ExpiresIn
	}
	w.mu.Unlock()
	return env.Data.AccessToken, nil
}

// wbFetchCatalog 拉模型目录原始响应；401/403 时尝试刷新一次再重试。
// 不依赖 w.ok（登录探活阶段也要用它判定会话是否真可用）。
func (w *WorkBuddy) wbFetchCatalog(ctx context.Context) ([]byte, int, error) {
	w.mu.RLock()
	region, at, uid, domain := w.region, w.access, w.uid, w.domain
	w.mu.RUnlock()
	base := wbChatBase(region)
	path := "/v2/enterprises/personal/models"
	if region == "global" {
		path = "/v3/config"
	}
	do := func(token string) ([]byte, int, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
		if err != nil {
			return nil, 0, err
		}
		wbCatalogHeaders(req, region, token, uid, domain)
		resp, err := w.client.Do(req)
		if err != nil {
			return nil, 0, err
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return b, resp.StatusCode, nil
	}
	body, status, err := do(at)
	if err != nil {
		return nil, 0, err
	}
	if status == 401 || status == 403 {
		if newTok, rerr := w.wbRefreshToken(ctx); rerr == nil && newTok != "" {
			body, status, err = do(newTok)
			if err != nil {
				return nil, 0, err
			}
		}
	}
	return body, status, nil
}

// Models 照 DSH workbuddy 插件：CN 用 /v2/enterprises/personal/models（国际版只答 /v2），
// global 用 /v3/config。401/403 自动刷新 token 重试（见 wbFetchCatalog）。
func (w *WorkBuddy) Models(ctx context.Context) ([]Model, error) {
	w.mu.RLock()
	ok := w.ok
	w.mu.RUnlock()
	if !ok {
		return nil, nil
	}
	body, status, err := w.wbFetchCatalog(ctx)
	if err != nil {
		return nil, err
	}
	if status >= 400 {
		return nil, fmt.Errorf("WorkBuddy 模型目录 HTTP %d：%s", status, truncate(string(body), 140))
	}
	// 结构未固定：抓 id/name 出来，抓不到就返回空（不编造）
	var doc any
	if json.Unmarshal(body, &doc) != nil {
		return nil, nil
	}
	seen := map[string]bool{}
	var out []Model
	enabledSet := w.enabledModelIDSet()
	var walk func(any)
	walk = func(v any) {
		switch t := v.(type) {
		case map[string]any:
			if id, ok := t["id"].(string); ok && id != "" && !strings.ContainsAny(id, " ") {
				// 照 DSH workbuddy 插件：auto / default-model 是路由决策，不是真模型，
				// 价格/上下文/行为都在请求时由网关决定；列出来会与真实模型重复且不准。
				if id == "auto" || id == "default-model" {
					for _, vv := range t {
						walk(vv)
					}
					return
				}
				if !seen[id] && (enabledSet == nil || enabledSet[id]) {
					seen[id] = true
					label, _ := t["name"].(string)
					var mult *float64
					for _, k := range []string{"creditMultiplier", "credits", "credit", "multiplier", "creditRate", "credit_rate", "rate"} {
						if p := parseMultiplierValue(t[k]); p != nil {
							mult = p
							break
						}
					}
					if mult == nil {
						mult = multiplierFromText(label)
					}
					var ctxWindow int
					// 上游字段：maxInputTokens → contextWindow，maxOutputTokens → maxTokens
					// （照 DSH workbuddy 插件 host-heartbeat 的 parseUpstreamModel）。
					for _, k := range []string{"maxInputTokens", "contextWindow", "context_window", "contextLength", "maxContext", "total_window_size"} {
						if n, ok := numberValue(t[k]); ok && n > 0 {
							ctxWindow = int(n)
							break
						}
					}
					// 用户自选预算：只缩不放（effectiveContextBudget），0=未设置。
					budget := w.contextBudgetFor(id)
					if budget > 0 && ctxWindow > 0 && budget > ctxWindow {
						budget = ctxWindow
					}
					// 识图能力：照 DSH workbuddy 的 supportsImages + imageModelIds 用户开关。
					supportsImages, _ := t["supportsImages"].(bool)
					platformNo, hasPlatformFlag := t["supportsImages"].(bool)
					inputModalities := w.wbInputModalities(id, supportsImages, hasPlatformFlag && !platformNo)
					// reasoning 档位：照 DSH parseReasoning，支持复数 supportedEfforts 与单数 effort 两种形态。
					var reasoning *ModelReasoning
					if rv, ok := t["reasoning"].(map[string]any); ok {
						r := &ModelReasoning{}
						if arr, ok := rv["supportedEfforts"].([]any); ok {
							for _, e := range arr {
								if s, ok := e.(string); ok {
									r.SupportedEfforts = append(r.SupportedEfforts, s)
								}
							}
						}
						r.DefaultEffort, _ = rv["defaultEffort"].(string)
						r.CanDisableThinking, _ = rv["canDisableThinking"].(bool)
						// 单数 effort 形态：折叠为全阶梯，并把 effort 作为默认档。
						if len(r.SupportedEfforts) == 0 {
							if e, ok := rv["effort"].(string); ok && e != "" {
								r.SupportedEfforts = []string{"minimal", "low", "medium", "high", "xhigh", "max"}
								if r.DefaultEffort == "" {
									r.DefaultEffort = e
								}
							}
						}
						if len(r.SupportedEfforts) > 0 || r.DefaultEffort != "" {
							// 用户默认思考档位覆盖上游默认。
							if saved := w.defaultThinkingEffortFor(id); saved != "" {
								r.DefaultEffort = saved
							}
							// offModelIds + 拒绝名单决定能否关思考。
							r.CanDisableThinking = w.offModelAllowed(id)
							reasoning = r
						}
					}
					out = append(out, Model{ID: "workbuddy/" + id, Raw: id, Bridge: "workbuddy", Label: label, CreditMultiplier: mult, ContextWindow: ctxWindow, ContextBudget: budget, Reasoning: reasoning, InputModalities: inputModalities})
				}
			}
			for _, vv := range t {
				walk(vv)
			}
		case []any:
			for _, vv := range t {
				walk(vv)
			}
		}
	}
	walk(doc)
	sort.Slice(out, func(i, j int) bool { return out[i].Raw < out[j].Raw })
	return out, nil
}

// Chat 转发对话。照抄 chat.js：上游只吃 stream=true，所以发 SSE 再聚合成非流式返回。
// 头按 2026-11-28 对齐 5.11.x 实包（官方必发的 X-Stainless-* / X-Agent-* / X-Client-* 等）。
func (w *WorkBuddy) Chat(ctx context.Context, req ChatRequest) ([]byte, error) {
	w.mu.RLock()
	region, at, uid, domain := w.region, w.access, w.uid, w.domain
	w.mu.RUnlock()
	if at == "" {
		return nil, fmt.Errorf("WorkBuddy 未登录")
	}
	msgs := sanitizeWB(req.Messages)
	conv := newUUID()
	rawModel := strings.TrimPrefix(req.Model, "workbuddy/")
	body := map[string]any{
		"model":           req.Model,
		"messages":        msgs,
		"stream":          true,
		"conversation_id": conv,
		"cache_retention": "long",
	}
	if req.MaxTokens != nil {
		// DSH workbuddy 的吞吐探测也用 max_tokens（实测端点接受该字段）。
		body["max_tokens"] = *req.MaxTokens
	}
	// 思考档位：调用方传的优先；否则用用户在 defaultThinkingEfforts 里选的默认档。
	effort := strings.TrimSpace(req.ReasoningEffort)
	if effort == "" {
		effort = w.defaultThinkingEffortFor(rawModel)
	}
	if effort != "" {
		// DSH REFUSES_OFF_MODEL_IDS：这些模型即使选 off 也会被上游 400 拒绝，不下发。
		if strings.EqualFold(effort, "off") && wbRefusesOff(rawModel) {
			effort = ""
		}
		if effort != "" {
			body["reasoning_effort"] = effort
		}
	}
	raw, _ := json.Marshal(body)

	hr, err := http.NewRequestWithContext(ctx, http.MethodPost, wbChatBase(region)+"/v2/chat/completions", strings.NewReader(string(raw)))
	if err != nil {
		return nil, err
	}
	hr.Header.Set("Accept", "application/json")
	hr.Header.Set("Content-Type", "application/json")
	hr.Header.Set("User-Agent", "WorkBuddy")
	wbChatHeaders(hr, at, uid, domain, conv)

	resp, err := w.client.Do(hr)
	if err != nil {
		return nil, fmt.Errorf("WorkBuddy 对话请求失败：%w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == 401 || resp.StatusCode == 403 {
		return nil, fmt.Errorf("WorkBuddy 登录态被拒（HTTP %d），请在客户端重新登录", resp.StatusCode)
	}
	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("WorkBuddy 上游 HTTP %d：%s", resp.StatusCode, truncate(string(b), 200))
	}

	// 聚合 SSE：累加 delta.content，取最后一个 usage
	var content, reasoning, model, id string
	usage := map[string]any(nil)
	finish := "stop"
	br := bufio.NewReader(resp.Body)
	for {
		line, err := br.ReadString('\n')
		if t := strings.TrimSpace(line); t != "" {
			if strings.HasPrefix(t, "data:") {
				payload := strings.TrimSpace(strings.TrimPrefix(t, "data:"))
				if payload != "" && payload != "[DONE]" {
					var ch struct {
						ID      string         `json:"id"`
						Model   string         `json:"model"`
						Usage   map[string]any `json:"usage"`
						Choices []struct {
							Delta struct {
								Content          string `json:"content"`
								ReasoningContent string `json:"reasoning_content"`
							} `json:"delta"`
							FinishReason string `json:"finish_reason"`
						} `json:"choices"`
					}
					if json.Unmarshal([]byte(payload), &ch) == nil {
						if ch.ID != "" {
							id = ch.ID
						}
						if ch.Model != "" {
							model = ch.Model
						}
						if ch.Usage != nil {
							usage = ch.Usage
						}
						for _, c := range ch.Choices {
							content += c.Delta.Content
							reasoning += c.Delta.ReasoningContent
							if c.FinishReason != "" {
								finish = c.FinishReason
							}
						}
					}
				}
			}
		}
		if err != nil {
			break
		}
	}

	out := map[string]any{
		"id":      firstNonEmpty(id, "chatcmpl-"+newUUID()),
		"object":  "chat.completion",
		"created": time.Now().Unix(),
		"model":   firstNonEmpty(model, req.Model),
		"choices": []map[string]any{{
			"index":         0,
			"finish_reason": finish,
			"message":       map[string]any{"role": "assistant", "content": content},
		}},
	}
	if reasoning != "" {
		out["reasoning_content"] = reasoning
	}
	if usage != nil {
		out["usage"] = usage
	}
	return json.Marshal(out)
}

// sanitizeWB 最小清洗：developer→system，首条必须 system（上游硬校验）。
func sanitizeWB(in []map[string]any) []map[string]any {
	out := make([]map[string]any, 0, len(in)+1)
	for _, m := range in {
		c := make(map[string]any, len(m))
		for k, v := range m {
			c[k] = v
		}
		if r, _ := c["role"].(string); r == "developer" {
			c["role"] = "system"
		}
		out = append(out, c)
	}
	if len(out) == 0 || out[0]["role"] != "system" {
		out = append([]map[string]any{{"role": "system", "content": "You are a helpful assistant."}}, out...)
	}
	return out
}

// wbChatHeaders 设官方客户端那套头（对齐 5.11.x 实包）。
func wbChatHeaders(h *http.Request, at, uid, domain, conv string) {
	msgID := newUUID()
	set := func(k, v string) { h.Header.Set(k, v) }
	set("X-Product", "SaaS")
	set("X-Agent-Purpose", "conversation")
	set("X-Agent-Intent", "craft")
	set("X-Agent-Type", "main")
	set("X-Agent-Runtime", "local-agent")
	set("X-Private-Data", "true")
	set("X-Client-Version", wbVersion)
	set("X-Client-Platform", "macos")
	set("X-Client-Product", "WorkBuddy")
	set("X-IDE-Type", "WorkBuddy")
	set("X-IDE-Name", "WorkBuddy")
	set("X-IDE-Version", wbVersion)
	set("X-Stainless-Retry-Count", "0")
	set("X-Stainless-Timeout", "1200")
	set("X-Stainless-Lang", "js")
	set("X-Stainless-Package-Version", "6.25.0")
	set("X-Stainless-OS", "MacOS")
	set("X-Stainless-Arch", "arm64")
	set("X-Stainless-Runtime", "node")
	set("X-Stainless-Runtime-Version", "v22.21.1")
	set("X-Conversation-ID", conv)
	set("X-Conversation-Request-ID", newUUID())
	set("X-Conversation-Message-ID", msgID)
	set("X-Request-ID", newUUID())
	set("X-Root-Request-ID", msgID)
	set("X-CodeBuddy-Request", "1")
	set("traceparent", newTraceparent())
	wbSetAuth(h, at, uid, domain)
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func (w *WorkBuddy) Login(ctx context.Context) (map[string]any, error) {
	if ok, msg := w.AutoCapture(ctx); ok {
		return map[string]any{"mode": "auto", "message": msg}, nil
	} else {
		return map[string]any{"mode": "manual", "message": msg}, nil
	}
}

// AutoCapture 读认证文件 → 向客户端要密钥 → 解密 → 用 /v2/chat/busy 验活。
func (w *WorkBuddy) AutoCapture(ctx context.Context) (bool, string) {
	for _, region := range []string{"cn", "global"} {
		path, file, err := wbReadAuth(region)
		if err != nil {
			continue
		}
		secret, err := wbAtRestSecret()
		if err != nil {
			w.set(false, err.Error())
			return false, err.Error()
		}
		access, err := wbDecryptEnvelope(file.Auth.AccessToken, secret)
		if err != nil {
			w.set(false, "accessToken "+err.Error())
			return false, "accessToken " + err.Error()
		}
		refresh, _ := wbDecryptEnvelope(file.Auth.RefreshToken, secret)
		nick := ""
		if s, ok := file.Account.Nickname.(string); ok {
			nick = s
		}
		domain := file.Auth.Domain
		if domain == "" {
			if region == "global" {
				domain = "www.workbuddy.ai"
			} else {
				domain = "www.workbuddy.cn"
			}
		}
		w.mu.Lock()
		w.access, w.refresh, w.uid, w.nick = access, refresh, file.Account.UID, nick
		w.domain, w.region, w.expires = domain, region, file.Auth.ExpiresAt
		w.mu.Unlock()

		// 真实探活：/v2/chat/busy 是唯一免费不扣额度的接口
		if err := w.probeBusy(ctx); err != nil {
			w.set(false, err.Error())
			continue
		}
		// busy 只验签名+有效期（chat 网关宽松）：会话被服务端吊销时 busy 仍 200、
		// 目录/计费网关却 401。再用目录接口确认会话真可用，避免误报"已就绪"。
		if _, status, cerr := w.wbFetchCatalog(ctx); cerr == nil && (status == 401 || status == 403) {
			msg := "WorkBuddy 登录态已失效（会话被服务端吊销，refresh token revoked），请在客户端重新登录"
			w.set(false, msg)
			return false, msg
		}
		w.set(true, "")
		label := nick
		if label == "" {
			label = maskTail(file.Account.UID)
		}
		where := "国内版"
		if region == "global" {
			where = "国际版"
		}
		return true, fmt.Sprintf("已读取 WorkBuddy 登录态（%s · %s · %s）", label, where, filepath.Base(path))
	}
	msg := "没找到可用的 WorkBuddy 登录态：请打开 WorkBuddy 客户端登录一次"
	w.set(false, msg)
	return false, msg
}

func (w *WorkBuddy) set(ok bool, errMsg string) {
	w.mu.Lock()
	w.ok, w.lastErr = ok, errMsg
	w.mu.Unlock()
}

// probeBusy 打 /v2/chat/busy 验 token（免费、不扣额度、不动账号状态）。
func (w *WorkBuddy) probeBusy(ctx context.Context) error {
	w.mu.RLock()
	region, at, uid, domain := w.region, w.access, w.uid, w.domain
	w.mu.RUnlock()
	body := []byte(`{"models":["claude-sonnet-4"]}`)
	do := func(token string) (int, []byte, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, wbChatBase(region)+"/v2/chat/busy", strings.NewReader(string(body)))
		if err != nil {
			return 0, nil, err
		}
		req.Header.Set("Accept", "application/json, text/plain, */*")
		req.Header.Set("Accept-Language", "zh-CN")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CodeBuddy-Request", "1")
		req.Header.Set("X-Requested-With", "XMLHttpRequest")
		req.Header.Set("X-Product", "SaaS")
		req.Header.Set("Origin", wbBillingBase(region))
		req.Header.Set("Referer", wbBillingBase(region)+"/")
		req.Header.Set("User-Agent", wbClientUA)
		wbSetAuth(req, token, uid, domain)
		resp, err := w.client.Do(req)
		if err != nil {
			return 0, nil, fmt.Errorf("WorkBuddy 探活失败：%w", err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, raw, nil
	}
	status, raw, err := do(at)
	if err != nil {
		return err
	}
	if status == 401 || status == 403 {
		// accessToken 分钟级过期：刷新一次再探（refresh 有效则自愈，吊销则下面判失效）。
		if newTok, rerr := w.wbRefreshToken(ctx); rerr == nil && newTok != "" {
			status, raw, err = do(newTok)
			if err != nil {
				return err
			}
		}
	}
	if status == 401 || status == 403 {
		return fmt.Errorf("WorkBuddy 登录态被拒（HTTP %d），请在客户端重新登录", status)
	}
	if status == 404 {
		return nil // 国际版没这个端点，视为可用
	}
	if status >= 400 {
		return fmt.Errorf("WorkBuddy 探活 HTTP %d：%s", status, truncate(string(raw), 120))
	}
	return nil
}

// wbReadAuth 读认证文件（返回路径与解析结果）。
func wbReadAuth(region string) (string, wbAuthFile, error) {
	var file wbAuthFile
	for _, p := range wbAuthFileCandidates(region) {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		if err := json.Unmarshal(b, &file); err != nil {
			continue
		}
		if file.Auth.AccessToken.Envelope == "" && file.Auth.AccessToken.Plain == "" {
			continue
		}
		return p, file, nil
	}
	return "", file, fmt.Errorf("没有认证文件")
}

// wbSetAuth 设认证头（照抄 billing.js authHeaders）。
func wbSetAuth(req *http.Request, access, uid, domain string) {
	req.Header.Set("Authorization", "Bearer "+access)
	if uid != "" {
		req.Header.Set("X-User-Id", uid)
	}
	if domain != "" {
		req.Header.Set("X-Domain", domain)
	}
}

// wbCatalogHeaders 模型目录/元数据读请求头（照 DSH workbuddy fetchModels 的
// legacyCommonHeaders + catalogIdentityHeaders + X-Product）。目录 GET 缺这套客户端头
// 时 APISIX 边缘会直接 401（与 chat 的 X-Stainless 会话头不同；探活 /v2/chat/busy 正是
// 靠 X-Requested-With/X-Product/Origin/Referer 才过边缘）。
func wbCatalogHeaders(req *http.Request, region, at, uid, domain string) {
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("Accept-Language", "zh-CN")
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	req.Header.Set("X-Product", "SaaS")
	req.Header.Set("X-CodeBuddy-Request", "1")
	req.Header.Set("Origin", wbBillingBase(region))
	req.Header.Set("Referer", wbBillingBase(region)+"/")
	req.Header.Set("User-Agent", wbClientUA)
	wbSetAuth(req, at, uid, domain)
}

// ---- 额度与签到（照抄 88lin/workbuddy-auto-signin 的 signin.py） ----
//
// 路径都在 billing 域（cn=www.codebuddy.cn，但实测 copilot.tencent.com 同源可用）：
//   POST /v2/billing/meter/get-user-resource-summary   额度汇总
//   POST /v2/billing/meter/checkin-activity-status     签到状态（today_checked_in）
//   POST /v2/billing/meter/daily-checkin               领取今日积分
//
// ⚠️ 实测提示：若会话在服务端已被标记失效（refreshToken revoked），
// billing 网关会回 401（chat 网关只验签名+有效期，仍 200）。此时需在客户端重新登录。

// wbBillingPost 打 billing 域接口，body 恒为 {}。
func (w *WorkBuddy) wbBillingPost(ctx context.Context, path string) (map[string]any, int, error) {
	w.mu.RLock()
	region, at, uid, domain := w.region, w.access, w.uid, w.domain
	w.mu.RUnlock()
	body := []byte("{}")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, wbChatBase(region)+path, strings.NewReader(string(body)))
	if err != nil {
		return nil, 0, err
	}
	// 照抄 signin.py build_headers（注意 UA 是 "WorkBuddy"，不是 CLI）
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "WorkBuddy")
	wbSetAuth(req, at, uid, domain)

	resp, err := w.client.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("WorkBuddy 接口不可达：%w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)

	if resp.StatusCode == 401 || resp.StatusCode == 403 {
		return nil, resp.StatusCode, fmt.Errorf("WorkBuddy 会话已被服务端标记失效（HTTP %d）——chat 能用但 billing 不行，请在客户端重新登录一次", resp.StatusCode)
	}
	if resp.StatusCode >= 400 {
		return nil, resp.StatusCode, fmt.Errorf("WorkBuddy HTTP %d：%s", resp.StatusCode, truncate(string(raw), 140))
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, resp.StatusCode, fmt.Errorf("返回不是 JSON：%s", truncate(string(raw), 140))
	}
	if d, ok := doc["data"].(map[string]any); ok {
		return d, resp.StatusCode, nil
	}
	return doc, resp.StatusCode, nil
}

// Quota 查 WorkBuddy 积分（get-user-resource-summary）。
func (w *WorkBuddy) Quota(ctx context.Context) (map[string]any, error) {
	// signin.py 里额度不带 /v2（带 /v2 实测 404 Route Not Found）
	d, _, err := w.wbBillingPost(ctx, "/billing/meter/get-user-resource-summary")
	if err != nil {
		return nil, err
	}
	pickNum := func(keys ...string) any {
		for _, k := range keys {
			if v, ok := d[k]; ok {
				switch t := v.(type) {
				case float64:
					return t
				case string:
					var f float64
					if _, e := fmt.Sscan(t, &f); e == nil {
						return f
					}
				default:
					return v
				}
			}
		}
		return nil
	}
	// 实测结构：{TotalCredits:531.09, CreditGroups:[{CycleTotalCapacity,CycleUsedCapacity,CycleRemainCapacity,...}]}
	total := pickNum("TotalCredits", "totalCredits", "totalPoints")
	// 各组剩余相加（不含团队池单独口径，避免虚报）
	var remainSum, usedSum float64
	hasGroups := false
	if gs, ok := d["CreditGroups"].([]any); ok && len(gs) > 0 {
		hasGroups = true
		for _, g := range gs {
			gm, ok := g.(map[string]any)
			if !ok {
				continue
			}
			str2f := func(v any) float64 {
				switch t := v.(type) {
				case float64:
					return t
				case string:
					var f float64
					if _, e := fmt.Sscan(t, &f); e == nil {
						return f
					}
				}
				return 0
			}
			remainSum += str2f(gm["CycleRemainCapacity"])
			usedSum += str2f(gm["CycleUsedCapacity"])
		}
	}
	out := map[string]any{"total": total, "raw": d}
	if hasGroups {
		out["left"] = remainSum
		out["used"] = usedSum
	} else {
		out["used"] = pickNum("usedPoints", "used")
		out["left"] = pickNum("availablePoints", "left", "remaining")
	}
	// 额度单位是 credits；说明里带上套餐名，避免误读成"没额度"
	if name, ok := d["SubscriptionPackageName"].(string); ok && name != "" {
		out["plan"] = name
	}
	return out, nil
}

// Checkin 每日签到：先查状态，未签才领取（幂等）。
func (w *WorkBuddy) Checkin(ctx context.Context) (map[string]any, error) {
	st, code, err := w.wbBillingPost(ctx, "/v2/billing/meter/checkin-activity-status")
	if err != nil {
		return map[string]any{"state": "failed", "message": err.Error(), "http": code}, nil
	}
	done := false
	for _, k := range []string{"today_checked_in", "todayCheckedIn"} {
		if v, ok := st[k]; ok {
			if b, ok2 := v.(bool); ok2 {
				done = b
			} else if f, ok2 := v.(float64); ok2 {
				done = f != 0
			}
		}
	}
	if done {
		return map[string]any{
			"state": "already", "message": "今天已经签到过了",
			"rewards": map[string]any{"raw": st},
		}, nil
	}
	res, code2, err := w.wbBillingPost(ctx, "/v2/billing/meter/daily-checkin")
	if err != nil {
		return map[string]any{"state": "failed", "message": err.Error(), "http": code2}, nil
	}
	return map[string]any{"state": "done", "message": "签到成功", "rewards": res}, nil
}

// QuotaAccount WorkBuddy 只有单登录态：只接受 "workbuddy-main"（或空）。
func (w *WorkBuddy) QuotaAccount(ctx context.Context, accountID string) (map[string]any, error) {
	if accountID != "" && accountID != "workbuddy-main" {
		return nil, fmt.Errorf("没有这个账号：%s", accountID)
	}
	return w.Quota(ctx)
}

// CheckinAccount WorkBuddy 单登录态按账号签到。
func (w *WorkBuddy) CheckinAccount(ctx context.Context, accountID string) (map[string]any, error) {
	if accountID != "" && accountID != "workbuddy-main" {
		return nil, fmt.Errorf("没有这个账号：%s", accountID)
	}
	return w.Checkin(ctx)
}

// ListAccounts WorkBuddy 单登录态、无号池——返回一个占位账号，UI 卡内不再空白。
func (w *WorkBuddy) ListAccounts() []map[string]any {
	w.mu.RLock()
	ok := w.ok
	w.mu.RUnlock()
	if !ok {
		return nil
	}
	return []map[string]any{{"id": "workbuddy-main", "name": "本机 WorkBuddy", "enabled": true, "single": true, "active": true}}
}
