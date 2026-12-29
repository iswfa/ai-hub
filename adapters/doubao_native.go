package adapters

// 豆包适配器——**原生 Go，零子进程**。
// 协议/账号池/DPAPI Cookie 解密全部来自 doubaolib（原 doubao2api 源码，58 个 go 文件复制进本仓库）。
// 不再 spawn doubao2api.exe：hub.exe 一个进程包含全部桥。

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"walingo-ai-hub/doubaolib/doubao"
	"walingo-ai-hub/doubaolib/registry"
	"walingo-ai-hub/doubaolib/store"
	"walingo-ai-hub/doubaolib/workturn"
)

// DoubaoNative 实现 Adapter 接口，内部直接用 doubaolib 的 Store + Client。
type DoubaoNative struct {
	mu       sync.RWMutex
	store    *store.Store
	client   *doubao.Client
	stateDir string
	dataDir  string
	ok       bool
	lastErr  string
	order    []string // 用户排的账号 id 顺序（号级前台排序）

	// 客户端菜单里的实时模型清单（读 Preferences 缓存；5 分钟缓存）。
	clientMu     sync.Mutex
	clientModels []doubao.ClientModel
	clientAt     time.Time

	// 豆包设置（Web UI/API 可编辑；存 <data>/doubao-settings.json）。
	settingsMu     sync.RWMutex
	settings       doubaoBridgeSettings
	settingsLoaded bool

	// 进程内调用/token 统计（/api/bridges/doubao/stats）。
	statsMu sync.Mutex
	stats   doubaoStats

	// 豆包 429/风控冷却（按账号；避免重复请求把惩罚窗口拖长）。
	coolMu sync.Mutex
	cool   map[string]doubaoCooldown
}

func NewDoubaoNative(stateFile, dataDir string) *DoubaoNative {
	if dataDir == "" {
		dataDir = findDoubaoUserData()
	}
	return &DoubaoNative{stateDir: stateFile, dataDir: dataDir, client: doubao.NewClient()}
}

func (d *DoubaoNative) Info() Info {
	return Info{ID: "doubao", Label: "豆包", Hint: "打开豆包客户端登录一次即可，本组件直接读取本机登录态"}
}

// findDoubaoUserData 探测本机豆包目录（Doubao / DoubaoWork 都试，LOCALAPPDATA / APPDATA 都试）。
func findDoubaoUserData() string {
	bases := []string{os.Getenv("LOCALAPPDATA"), os.Getenv("APPDATA")}
	for _, b := range bases {
		if b == "" {
			continue
		}
		for _, name := range []string{"Doubao", "DoubaoWork"} {
			dir := filepath.Join(b, name, "User Data")
			if st, err := os.Stat(filepath.Join(dir, "Local State")); err == nil && !st.IsDir() {
				if st2, err2 := os.Stat(filepath.Join(dir, "Default", "Network", "Cookies")); err2 == nil && !st2.IsDir() {
					return dir
				}
			}
		}
	}
	return ""
}

// stateFile 解析：stateDir 可以是完整 .json 路径或目录。
func (d *DoubaoNative) stateFile() string {
	p := d.stateDir
	if !strings.HasSuffix(strings.ToLower(p), ".json") {
		_ = os.MkdirAll(p, 0o755)
		return filepath.Join(p, "bridge-state.json")
	}
	if dir := filepath.Dir(p); dir != "" {
		_ = os.MkdirAll(dir, 0o755)
	}
	return p
}

// importAccounts 从桌面端导入全部 profile 的 cookie 到 store（DPAPI 在 doubaolib 里）。
func (d *DoubaoNative) importAccounts(ctx context.Context) error {
	results, err := doubao.ImportAllFromDesktop(d.dataDir)
	if err != nil || len(results) == 0 {
		return fmt.Errorf("没读到豆包桌面端登录态：%v", err)
	}
	// 组装 store.State（账号）+ 保留已有 settings
	cur, _ := d.store.Export()
	var existing store.State
	if len(cur) > 0 {
		_ = json.Unmarshal(cur, &existing)
	}
	// 直接用 Import(merge=true)：把每个导入的 Account 写进 store
	for _, r := range results {
		if r == nil || r.Account == nil {
			continue
		}
		doc := map[string]any{"accounts": []any{r.Account}, "settings": existing.Settings}
		b, _ := json.Marshal(doc)
		if _, _, e := d.store.Import(b, true); e != nil {
			continue
		}
	}
	// 合并历史遗留的重复账号（旧版按 sessionid 去重，退出再登录会追加假账号）。
	d.store.DedupByStableUser()
	return d.store.Save()
}

func (d *DoubaoNative) Start(ctx context.Context, port int) error {
	p := d.stateFile()
	st, err := store.Open(p)
	if err != nil {
		return fmt.Errorf("打开豆包状态文件失败：%w", err)
	}
	d.mu.Lock()
	d.store = st
	d.mu.Unlock()
	if err := d.importAccounts(ctx); err != nil {
		// 导入失败（常见：豆包客户端开着锁住 Cookie）→ 回退用 state 里**已导入过的账号**
		if len(st.Accounts()) == 0 {
			d.mu.Lock()
			d.ok, d.lastErr = false, err.Error()
			d.mu.Unlock()
			return err
		}
		d.mu.Lock()
		d.lastErr = "客户端 Cookie 被占用，沿用已保存的登录态：" + err.Error()
		d.mu.Unlock()
	}
	// 有可用账号就算就绪（不额外发探测请求烧额度；真失败在 Chat 时由号池处理）
	d.mu.Lock()
	d.ok = len(st.Accounts()) > 0
	if !d.ok {
		d.lastErr = "state 里没有可用账号，请在豆包客户端登录并退出后重读"
	}
	d.mu.Unlock()
	return nil
}

func (d *DoubaoNative) Stop() error {
	d.mu.Lock()
	d.ok = false
	d.mu.Unlock()
	return nil
}

func (d *DoubaoNative) State() State {
	d.mu.RLock()
	defer d.mu.RUnlock()
	st := State{Running: d.ok, LoggedIn: d.ok}
	if d.store != nil {
		st.Accounts = len(d.store.Accounts())
	}
	if st.Accounts == 0 && d.ok {
		st.Accounts = 1
	}
	if d.ok {
		if st.Accounts > 1 {
			st.Message = fmt.Sprintf("已就绪 · %d 个账号（自动轮换）", st.Accounts)
		} else {
			st.Message = "已就绪"
		}
	} else if d.lastErr != "" {
		st.Message = d.lastErr
	} else {
		st.Message = "未检测到登录态"
	}
	return st
}

// liveClientModels 读菜单模型（照 DSH doubao-plus：Preferences 优先，读不到走 HTTP brief_list 并落盘）。
func (d *DoubaoNative) liveClientModels(ctx context.Context) []doubao.ClientModel {
	d.clientMu.Lock()
	if len(d.clientModels) > 0 && time.Since(d.clientAt) < 5*time.Minute {
		out := append([]doubao.ClientModel(nil), d.clientModels...)
		d.clientMu.Unlock()
		return out
	}
	d.clientMu.Unlock()
	if lists, err := doubao.ReadAllClientModels(d.dataDir); err == nil && len(lists) > 0 {
		if out := mergeClientModels(lists); len(out) > 0 {
			d.rememberClientModels(out)
			return out
		}
	}
	// Preferences 不可用（客户端没打开过对话页/清过缓存）：先用 10 分钟内的 HTTP 菜单缓存。
	if ms, ok := d.readHTTPMenuCache(); ok {
		d.rememberClientModels(ms)
		return ms
	}
	// 再走 HTTP brief_list（与 DSH 相同的端点），成功就落盘。
	d.mu.RLock()
	client := d.client
	d.mu.RUnlock()
	if client != nil {
		if acct := d.pickAccount(nil); acct != nil {
			hctx, cancel := context.WithTimeout(ctx, 8*time.Second)
			ms, err := client.BriefList(hctx, acct)
			cancel()
			if err == nil && len(ms) > 0 {
				d.writeHTTPMenuCache(ms)
				d.rememberClientModels(ms)
				return ms
			}
		}
	}
	return nil
}

func (d *DoubaoNative) rememberClientModels(out []doubao.ClientModel) {
	d.clientMu.Lock()
	d.clientModels = out
	d.clientAt = time.Now()
	d.clientMu.Unlock()
}

func mergeClientModels(lists []*doubao.ClientModelList) []doubao.ClientModel {
	seen := map[string]bool{}
	var out []doubao.ClientModel
	for _, list := range lists {
		for _, m := range list.Models {
			if m.ModelItemKey == "" || seen[m.ModelItemKey] {
				continue
			}
			seen[m.ModelItemKey] = true
			out = append(out, m)
		}
	}
	return out
}

type doubaoMenuCacheFile struct {
	FetchedAt int64                `json:"fetchedAt"`
	Entries   []doubao.ClientModel `json:"entries"`
}

func (d *DoubaoNative) httpMenuCachePath() string {
	return filepath.Join(filepath.Dir(d.stateFile()), "doubao-models-http.json")
}

func (d *DoubaoNative) readHTTPMenuCache() ([]doubao.ClientModel, bool) {
	raw, err := os.ReadFile(d.httpMenuCachePath())
	if err != nil {
		return nil, false
	}
	var f doubaoMenuCacheFile
	if json.Unmarshal(raw, &f) != nil || len(f.Entries) == 0 {
		return nil, false
	}
	if time.Since(time.UnixMilli(f.FetchedAt)) >= 10*time.Minute {
		return nil, false
	}
	return f.Entries, true
}

func (d *DoubaoNative) writeHTTPMenuCache(entries []doubao.ClientModel) {
	// 只存模型 id/名称/菜单展示字段，不存任何凭据。
	f := doubaoMenuCacheFile{FetchedAt: time.Now().UnixMilli(), Entries: entries}
	raw, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return
	}
	dir := filepath.Dir(d.httpMenuCachePath())
	_ = os.MkdirAll(dir, 0o755)
	_ = os.WriteFile(d.httpMenuCachePath(), raw, 0o600)
}

// liveModelEntries 把客户端菜单模型映射成 hub 的 Model；同时返回"未在内置表里"的
// 动态模型（raw id = model_item_key），供 Chat 组装请求用。
func (d *DoubaoNative) liveModelEntries(ctx context.Context) ([]Model, map[string]doubao.ClientModel) {
	live := d.liveClientModels(ctx)
	if len(live) == 0 {
		return nil, nil
	}
	builtin := map[string]registry.Model{}
	for _, b := range registry.Builtin {
		if b.ModelItemKey != "" {
			if _, ok := builtin[b.ModelItemKey]; !ok {
				builtin[b.ModelItemKey] = b
			}
		}
	}
	seen := map[string]bool{}
	dynamic := map[string]doubao.ClientModel{}
	out := make([]Model, 0, len(live))
	for _, cm := range live {
		var raw, label string
		if bm, ok := builtin[cm.ModelItemKey]; ok {
			raw, label = bm.ID, bm.Name
		} else {
			raw, label = cm.ModelItemKey, cm.Name
			if raw != "" {
				dynamic[raw] = cm
			}
		}
		if raw == "" || seen[raw] {
			continue
		}
		if label == "" {
			label = cm.Name
		}
		if label == "" {
			label = raw
		}
		seen[raw] = true
		entry := Model{ID: "doubao/" + raw, Raw: raw, Bridge: "doubao", Label: label}
		// 上下文窗口：菜单项的 total_window_size 优先；否则用内置表里的 Context。
		if cm.TotalWindow > 0 {
			entry.ContextWindow = cm.TotalWindow
		} else if bm, ok := builtin[cm.ModelItemKey]; ok {
			entry.ContextWindow = bm.Context
		}
		if rateText := strings.TrimSpace(cm.CreditRateText); rateText != "" {
			entry.CreditRateText = rateText
			entry.CreditMultiplier = multiplierFromRateText(rateText)
		}
		if len(cm.ReasoningLevels) > 0 {
			entry.ReasoningLevels = append([]string(nil), cm.ReasoningLevels...)
		}
		// 识图能力：照 DSH doubao-plus 的 VISION_MODEL_IDS（0/3/9）。
		entry.InputModalities = doubaoInputModalities(cm.ModelItemKey)
		out = append(out, entry)
	}
	// DSH doubao-plus 还会在模型清单末尾固定开放「豆包 生图（Seedream 5.5）」。
	if !seen["image-gen"] {
		out = append(out, Model{
			ID: "doubao/image-gen", Raw: "image-gen", Bridge: "doubao",
			Label: "豆包 生图（Seedream 5.5）", ReasoningLevels: []string{"低", "中", "高"},
			InputModalities: []string{"text"},
		})
	}
	return out, dynamic
}

func (d *DoubaoNative) Models(ctx context.Context) ([]Model, error) {
	// 优先用客户端菜单里的实时模型；读不到再退回静态内置表。
	if live, _ := d.liveModelEntries(ctx); len(live) > 0 {
		return d.filterEnabledModels(live), nil
	}
	d.mu.RLock()
	st := d.store
	d.mu.RUnlock()
	if st == nil {
		return nil, nil
	}
	var custom map[string]string
	if s, err := st.Export(); err == nil {
		var doc struct {
			Settings store.Settings `json:"settings"`
		}
		if json.Unmarshal(s, &doc) == nil {
			custom = doc.Settings.ModelAliases
		}
	}
	out := make([]Model, 0)
	for _, m := range registry.List(custom) {
		out = append(out, Model{
			ID: "doubao/" + m.ID, Raw: m.ID, Bridge: "doubao",
			Label: m.Name, ReasoningLevels: append([]string(nil), m.ReasoningLevels...),
			ContextWindow: m.Context, InputModalities: doubaoInputModalities(m.ModelItemKey),
		})
	}
	out = append(out, Model{
		ID: "doubao/image-gen", Raw: "image-gen", Bridge: "doubao",
		Label: "豆包 生图（Seedream 5.5）", ReasoningLevels: []string{"低", "中", "高"},
		InputModalities: []string{"text"},
	})
	return d.filterEnabledModels(out), nil
}

// chatRequestFor 解析上游请求参数：客户端菜单里新增（内置表没有）的模型用动态字段，
// 其余走原来的 registry.Resolve。
func (d *DoubaoNative) chatRequestFor(ctx context.Context, model, text, reasoningEffort string) doubao.ChatRequest {
	if model == "image-gen" {
		return doubao.ChatRequest{
			Text: doubaoImageSkillPrompt(text, "", ""), ThinkLevel: doubao.ThinkOff,
			SkillID: doubao.SkillImageGen,
		}
	}
	_, dynamic := d.liveModelEntries(ctx)
	var req doubao.ChatRequest
	if cm, ok := dynamic[model]; ok {
		req = doubao.ChatRequest{
			Text: text, ThinkLevel: doubao.ThinkOn,
			ModelItemKey: cm.ModelItemKey, AgentMode: cm.AgentMode,
		}
	} else {
		rm := registry.Resolve(model, nil)
		req = doubao.ChatRequest{
			Text: text, ThinkLevel: rm.ThinkLevel,
			ModelItemKey: rm.ModelItemKey, AgentMode: rm.AgentMode,
		}
	}
	// DSH doubao-plus 的 buildChatBody 默认推理档是 high（wire 值 5），
	// 这里保持同样默认；调用方给 reasoning_effort 时按 DSH 的档位映射覆盖。
	if strings.TrimSpace(reasoningEffort) == "" {
		req.ReasoningEffort = "5"
	}
	req.ThinkLevel, req.ReasoningEffort = doubaoReasoningFor(reasoningEffort, req.ThinkLevel, req.ReasoningEffort)
	req.Workspace = d.workspaceDir()
	return req
}

// doubaoReasoningFor 对齐 DSH doubao-plus 的 reasoning_effort 映射：
// minimal/low→3、medium→4、high→5、xhigh→6、max→7（wire 是档位序号）；
// off/none 关闭深度思考；空值只在调用方需要时保留默认（5=high）。
func doubaoReasoningFor(effort string, baseThink int, currentWire string) (thinkLevel int, wire string) {
	switch strings.ToLower(strings.TrimSpace(effort)) {
	case "off", "none":
		return doubao.ThinkOff, currentWire
	case "minimal", "low":
		return doubao.ThinkOn, "3"
	case "medium", "mid":
		return doubao.ThinkOn, "4"
	case "high":
		return doubao.ThinkOn, "5"
	case "xhigh":
		return doubao.ThinkOn, "6"
	case "max":
		return doubao.ThinkOn, "7"
	}
	return baseThink, currentWire
}

// pickAccount 按用户排的号顺序挑账号（order 非空时优先），否则 store 自带轮询。
func (d *DoubaoNative) pickAccount(exclude map[string]bool) *doubao.Account {
	d.mu.RLock()
	order := append([]string(nil), d.order...)
	st := d.store
	d.mu.RUnlock()
	if st == nil {
		return nil
	}
	for _, id := range order {
		for _, a := range st.Accounts() {
			if a != nil && a.Enabled && a.ID == id && !exclude[id] {
				return a
			}
		}
	}
	return st.NextAccountExcluding(exclude)
}

// SetAccountOrder 设置号级排序（前台 ▲▼ 推送）。
func (d *DoubaoNative) SetAccountOrder(ids []string) {
	d.mu.Lock()
	d.order = append([]string(nil), ids...)
	d.mu.Unlock()
}

// doChat 用 doubaolib 的 Client.ChatStream 真发请求，账号池失败自动换号。
// messagesToText 把 OpenAI messages 压成一条豆包文本（沿用 hub 原有行为；支持 content 数组中的文本块）。
func (d *DoubaoNative) messagesToText(messages []map[string]any) string {
	var parts []string
	for _, m := range messages {
		role, _ := m["role"].(string)
		content := doubaoFlattenContent(m["content"])
		if role == "system" {
			parts = append([]string{content}, parts...)
		} else {
			parts = append(parts, content)
		}
	}
	return strings.Join(parts, "\n")
}

// workspaceDir 是工作任务模式 tool_local 沙箱的工作区（位于 hub 数据目录内；可用 HUB_DOUBAO_WORKSPACE 覆盖）。
func (d *DoubaoNative) workspaceDir() string {
	if v := strings.TrimSpace(os.Getenv("HUB_DOUBAO_WORKSPACE")); v != "" {
		return v
	}
	return filepath.Join(filepath.Dir(d.stateFile()), "doubao-workspace")
}

// complete 走一次豆包对话并返回纯文本 + 图片 URL。
// 工作任务模型（AgentMode>0）照 DSH 的运行方式跑 workturn：SSE + tool_local 并发应答 + 沙箱执行；
// 可用 HUB_DOUBAO_TASK_TOOLS=0 临时关闭。普通模型直接 ChatStream。
func (d *DoubaoNative) complete(ctx context.Context, model, text, reasoningEffort string, images []doubao.ImageAttachment, taskRuntime bool, projectID, projectName string) (string, []string, error) {
	d.mu.RLock()
	st, client := d.store, d.client
	d.mu.RUnlock()
	if st == nil || client == nil {
		return "", nil, fmt.Errorf("豆包桥未就绪")
	}
	req := d.chatRequestFor(ctx, model, text, reasoningEffort)
	if !taskRuntime {
		// 没有调用方工具层时不走 Agent-GeneralTask（DSH 宿主始终带工具；hub 的普通 AI 源调用没有）。
		// 任务模式在缺少本地工具时会让回合一直等工具结果；普通对话模式稳定返回。
		req.AgentMode = 0
	}

	exclude := map[string]bool{}
	var lastErr error
	useTaskTools := strings.TrimSpace(os.Getenv("HUB_DOUBAO_TASK_TOOLS")) != "0"
	for attempt := 0; attempt < 8; attempt++ {
		var a *doubao.Account
		for {
			a = d.pickAccount(exclude)
			if a == nil {
				break
			}
			if rem, code := d.cooldownRemaining(a.ID); rem > 0 {
				exclude[a.ID] = true
				if lastErr == nil {
					lastErr = fmt.Errorf("豆包账号 %s 冷却中（%s），约 %s后恢复", a.Name, code, formatWaitDuration(rem))
				}
				continue
			}
			break
		}
		if a == nil {
			break
		}
		real := a
		exclude[real.ID] = true
		reqForAccount := req
		acctProjectID, acctProjectName := projectID, projectName
		if acctProjectName != "" && acctProjectID == "" {
			proj, perr := client.EnsureProject(ctx, real, acctProjectName)
			if perr != nil {
				st.MarkAccountResult(real.ID, false, perr.Error())
				lastErr = perr
				continue
			}
			acctProjectID, acctProjectName = proj.ProjectID, proj.Name
		}
		reqForAccount.ProjectID = acctProjectID
		reqForAccount.ProjectName = acctProjectName
		if acctProjectID != "" {
			// DSH：归属项目的会话按「工作任务」形态发出（agent_mode=1 / mode_id=3）。
			reqForAccount.AgentMode = 1
			reqForAccount.ModeID = "3"
		}
		if len(images) > 0 {
			uploaded := make([]doubao.ImageAttachment, 0, len(images))
			var uploadErr error
			for _, img := range images {
				uri, uerr := client.UploadImage(ctx, real, img)
				if uerr != nil {
					uploadErr = &MediaError{
						Code: "media_upload_failed", Adapter: "doubao", Media: img.Name, Stage: "upload",
						Message: fmt.Sprintf("豆包图片上传失败（%s）: %v", img.Name, uerr), Err: uerr,
					}
					break
				}
				cp := img
				cp.URI = uri
				uploaded = append(uploaded, cp)
			}
			if uploadErr != nil {
				st.MarkAccountResult(real.ID, false, uploadErr.Error())
				lastErr = uploadErr
				continue
			}
			reqForAccount.Images = uploaded
		}
		var buf strings.Builder
		var imageURLs []string
		seenImage := map[string]bool{}
		captureImages := func(ch doubao.CompletionChunk) {
			for _, cr := range ch.Creations {
				if cr.URL == "" || seenImage[cr.ID] {
					continue
				}
				seenImage[cr.ID] = true
				imageURLs = append(imageURLs, cr.URL)
			}
		}
		var err error
		if taskRuntime && reqForAccount.AgentMode > 0 && useTaskTools {
			req.UniqueKey = doubao.NewUUID()
			var res *workturn.TaskResult
			res, err = workturn.RunTask(ctx, client, client, real, workturn.TaskOptions{
				Text:            reqForAccount.Text,
				ThinkLevel:      reqForAccount.ThinkLevel,
				BotID:           reqForAccount.BotID,
				ConversationID:  reqForAccount.ConversationID,
				ModelItemKey:    reqForAccount.ModelItemKey,
				ModeID:          reqForAccount.ModeID,
				ReasoningEffort: reqForAccount.ReasoningEffort,
				UniqueKey:       req.UniqueKey,
				Workspace:       d.workspaceDir(),
				Images:          reqForAccount.Images,
				ProjectID:       reqForAccount.ProjectID,
				ProjectName:     reqForAccount.ProjectName,
				OnChunk: func(ch doubao.CompletionChunk) error {
					captureImages(ch)
					return nil
				},
			})
			if res != nil {
				buf.WriteString(res.Text)
			}
		} else {
			err = client.ChatStream(ctx, real, reqForAccount, func(ch doubao.CompletionChunk) error {
				buf.WriteString(ch.Text)
				captureImages(ch)
				if ch.ErrorCode != 0 {
					return fmt.Errorf("豆包上游错误 %d: %s", ch.ErrorCode, ch.ErrorMsg)
				}
				return nil
			})
		}
		if err == nil {
			st.MarkAccountResult(real.ID, true, "")
			d.clearCooldown(real.ID)
			return buf.String(), imageURLs, nil
		}
		st.MarkAccountResult(real.ID, false, err.Error())
		lastErr = err
		if dur, code, ok := doubaoErrorCooldown(err); ok {
			d.noteCooldown(real.ID, code, dur)
			buf.Reset()
			continue
		}
		// 限流/风控/认证类错误值得换号（doubaolib 已有分类）；继续下一个账号/桥
		if doubao.ShouldRetryWithAnotherAccount(err) {
			buf.Reset()
			continue
		}
		break
	}
	if lastErr != nil {
		return "", nil, fmt.Errorf("豆包所有账号均失败：%w", lastErr)
	}
	return "", nil, fmt.Errorf("豆包没有可用账号（请先登录客户端）")
}

func (d *DoubaoNative) Chat(ctx context.Context, req ChatRequest) (out []byte, err error) {
	started := time.Now()
	defer func() { d.recordChat(time.Since(started), out, err) }()
	var images []doubao.ImageAttachment
	if req.Model != "image-gen" {
		var err error
		images, err = d.collectDoubaoImages(ctx, req.Messages)
		if err != nil {
			return nil, err
		}
	}
	// 项目配置：请求字段优先，其次 hub 设置（doubao-settings.json），再其次环境变量。
	setProjectID, setProjectName := d.projectDefaults()
	if req.ProjectID == "" {
		req.ProjectID = setProjectID
	}
	if req.ProjectID == "" && req.ProjectName == "" {
		req.ProjectName = setProjectName
	}
	if req.ProjectID == "" {
		req.ProjectID = strings.TrimSpace(os.Getenv("HUB_DOUBAO_PROJECT_ID"))
	}
	if req.ProjectID == "" && req.ProjectName == "" {
		req.ProjectName = strings.TrimSpace(os.Getenv("HUB_DOUBAO_PROJECT_NAME"))
	}
	emulateTools := req.Model != "image-gen" && len(req.Tools) > 0 && d.toolEmulationEnabled()
	taskRuntime := emulateTools
	switch strings.ToLower(strings.TrimSpace(os.Getenv("HUB_DOUBAO_TASK_TOOLS"))) {
	case "1", "true", "on":
		taskRuntime = true
	case "0", "false", "off":
		taskRuntime = false
	}
	if emulateTools {
		// 豆包没有 function calling 通道，照 DSH doubao-plus 用提示词模拟 tools。
		return d.chatWithToolEmulation(ctx, req, images, taskRuntime)
	}
	content, imageURLs, err := d.complete(ctx, req.Model, d.messagesToText(req.Messages), req.ReasoningEffort, images, taskRuntime, req.ProjectID, req.ProjectName)
	if err != nil {
		return nil, err
	}
	if req.Model == "image-gen" && len(imageURLs) > 0 {
		// 与 /v1/images/generations 一样，把聊天方式生成的图片也落盘（DSH 也保存生图）。
		for i, u := range imageURLs {
			if b, _, ferr := doubao.FetchImage(ctx, u); ferr == nil && len(b) > 0 {
				d.saveGeneratedImage(b, i, u)
			}
		}
	}
	usage := doubaoChatUsage(req.Messages, nil, "", content, nil)
	return d.chatCompletionJSON(req.Model, content, imageURLs, nil, usage), nil
}

func (d *DoubaoNative) Login(ctx context.Context) (map[string]any, error) {
	if err := d.importAccounts(ctx); err != nil {
		return map[string]any{"mode": "manual", "message": err.Error()}, nil
	}
	return map[string]any{"mode": "auto", "message": "已重新读取豆包登录态"}, nil
}

func (d *DoubaoNative) AutoCapture(ctx context.Context) (bool, string) {
	if err := d.Start(ctx, 0); err != nil {
		return false, err.Error()
	}
	return true, "已读取豆包登录态"
}

// Quota 查豆包当前活跃账号的额度（对齐 DSH doubao-plus：订阅额度摘要接口）。
func (d *DoubaoNative) Quota(ctx context.Context) (map[string]any, error) {
	d.mu.RLock()
	st, client := d.store, d.client
	d.mu.RUnlock()
	if st == nil || client == nil {
		return nil, fmt.Errorf("豆包桥未就绪")
	}
	acct := d.pickAccount(nil)
	if acct == nil {
		return nil, fmt.Errorf("豆包没有可用账号")
	}
	return d.doubaoQuotaFor(ctx, client, acct)
}

// QuotaAccount 按账号查豆包额度。
func (d *DoubaoNative) QuotaAccount(ctx context.Context, accountID string) (map[string]any, error) {
	d.mu.RLock()
	st, client := d.store, d.client
	d.mu.RUnlock()
	if st == nil || client == nil {
		return nil, fmt.Errorf("豆包桥未就绪")
	}
	acct := st.Account(accountID)
	if acct == nil {
		return nil, fmt.Errorf("没有这个账号：%s", accountID)
	}
	return d.doubaoQuotaFor(ctx, client, acct)
}

func (d *DoubaoNative) doubaoQuotaFor(ctx context.Context, client *doubao.Client, acct *doubao.Account) (map[string]any, error) {
	out, err := client.QuotaSummary(ctx, acct)
	if err != nil {
		return nil, err
	}
	q := doubaoQuotaFrom(out)
	q["account"] = acct.ID
	q["name"] = acct.Name
	return q, nil
}

// doubaoQuotaFrom 把订阅额度摘要归一成统一字段（left/available/total/windows，对齐 DSH）。
func doubaoQuotaFrom(out *doubao.QuotaSummary) map[string]any {
	q := map[string]any{"provider": "doubao"}
	if out == nil {
		return q
	}
	q["exhausted"] = out.Exhausted
	q["windows"] = out.Windows
	if out.Plan != "" {
		q["plan"] = out.Plan
	}
	if out.PlanActive != nil {
		q["planActive"] = *out.PlanActive
	}
	if out.Available != nil {
		q["available"] = *out.Available
		q["left"] = *out.Available
	}
	if out.Total != nil {
		q["total"] = *out.Total
	}
	if out.Used != nil {
		q["used"] = *out.Used
	}
	return q
}

// Checkin 豆包每日签到（天天领额度）。
func (d *DoubaoNative) Checkin(ctx context.Context) (map[string]any, error) {
	acct := d.pickAccount(nil)
	if acct == nil {
		return nil, fmt.Errorf("豆包没有可用账号")
	}
	return d.doubaoCheckin(ctx, acct)
}

// CheckinAccount 指定账号签到。
func (d *DoubaoNative) CheckinAccount(ctx context.Context, accountID string) (map[string]any, error) {
	d.mu.RLock()
	st := d.store
	d.mu.RUnlock()
	if st == nil {
		return nil, fmt.Errorf("豆包桥未就绪")
	}
	acct := st.Account(accountID)
	if acct == nil {
		return nil, fmt.Errorf("没有这个账号：%s", accountID)
	}
	return d.doubaoCheckin(ctx, acct)
}

func (d *DoubaoNative) doubaoCheckin(ctx context.Context, acct *doubao.Account) (map[string]any, error) {
	d.mu.RLock()
	st, client := d.store, d.client
	d.mu.RUnlock()
	if st == nil || client == nil {
		return nil, fmt.Errorf("豆包桥未就绪")
	}
	res, err := client.DailyCheckIn(ctx, acct, "")
	if err != nil {
		return map[string]any{"state": "failed", "message": err.Error(), "account": acct.ID, "name": acct.Name}, nil
	}
	today := doubaoBeijingDay()
	state, msg := "failed", "签到未确认"
	if res != nil {
		switch {
		case res.Pending:
			state, msg = "pending", "签到已受理，奖励确认中"
			_ = st.MarkCheckinPending(acct.ID, today)
		case res.CheckedIn && res.Idempotent:
			state, msg = "already", "今天已经签到过了"
		case res.CheckedIn:
			state, msg = "done", "签到成功"
			date := res.CheckinDate
			if date == "" {
				date = today
			}
			st.MarkCheckin(acct.ID, date, res.RewardAmount)
		}
	}
	_ = st.Save()
	return map[string]any{"state": state, "message": msg, "rewards": res, "account": acct.ID, "name": acct.Name}, nil
}

// doubaoBeijingDay 返回北京时间日期（签到日界按北京时间）。
func doubaoBeijingDay() string {
	return time.Now().In(time.FixedZone("CST", 8*3600)).Format("2006-01-02")
}

// SetActiveAccount 把账号排到号池队首（下一次 Chat/Quota 优先使用它）。
func (d *DoubaoNative) SetActiveAccount(accountID string) error {
	d.mu.RLock()
	st := d.store
	d.mu.RUnlock()
	if st == nil {
		return fmt.Errorf("豆包桥未就绪")
	}
	acct := st.Account(accountID)
	if acct == nil {
		return fmt.Errorf("没有这个账号：%s", accountID)
	}
	if !acct.Enabled {
		return fmt.Errorf("账号 %s 已停用，不能设为当前账号", accountID)
	}
	d.mu.Lock()
	next := []string{accountID}
	for _, id := range d.order {
		if id != accountID {
			next = append(next, id)
		}
	}
	d.order = next
	d.mu.Unlock()
	return nil
}

// ListAccounts 返回豆包号池明细（state 里的账号，含启用状态）。
func (d *DoubaoNative) ListAccounts() []map[string]any {
	d.mu.RLock()
	st := d.store
	order := append([]string(nil), d.order...)
	d.mu.RUnlock()
	if st == nil {
		return nil
	}
	out := make([]map[string]any, 0)
	for _, a := range st.Accounts() {
		if a == nil {
			continue
		}
		out = append(out, map[string]any{
			"id": a.ID, "name": a.Name,
			"enabled":  a.Enabled,
			"failures": a.Failures,
			"lastErr":  a.LastErr,
			"active":   len(order) > 0 && order[0] == a.ID,
		})
	}
	return out
}
