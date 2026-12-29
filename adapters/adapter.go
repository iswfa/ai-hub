// Package adapters 定义"桥适配器"的统一接口。
//
// 一个适配器 = 把某个 AI 平台的本地桥（豆包/搭子/Loomy/WorkBuddy…）拉起来、
// 盯住它、把它的能力对齐成统一形状。桥本身用什么语言写都无所谓——
// 适配器只负责 spawn 子进程 + 走 HTTP 跟它说话。
package adapters

import "context"

// Info 是给宿主 UI 看的静态信息（不含任何密钥）。
type Info struct {
	ID    string `json:"id"`    // 稳定标识，如 "loomy"
	Label string `json:"label"` // 显示名，如 "讯飞 Loomy"
	Hint  string `json:"hint"`  // 一句话说明登录方式，如 "手机号+密码或短信登录"
}

// AccountOrderSetter 是可选接口：支持号级排序的桥实现它（豆包号池）。
type AccountOrderSetter interface {
	SetAccountOrder(ids []string)
}

// AccountLister 是可选接口：有号池的桥实现它，返回账号明细给宿主 UI 展开。
type AccountLister interface {
	ListAccounts() []map[string]any
}

// State 是桥的运行时状态。
type State struct {
	Running  bool   `json:"running"`
	LoggedIn bool   `json:"loggedIn"`
	Port     int    `json:"port"`     // 实际分配到的端口（0 = 未启动）
	Accounts int    `json:"accounts"` // 账号数
	Quota    string `json:"quota"`    // 积分/额度描述，桥给什么显示什么
	Message  string `json:"message"`  // 人话状态，如 "未就绪 · 请在客户端登录"
}

// Model 是一个可调用的模型。
type Model struct {
	ID     string `json:"id"`     // 对外 id（带桥前缀，如 "loomy/spark-x"）
	Raw    string `json:"raw"`    // 上游原始 id，转发时还原
	Bridge string `json:"bridge"` // 所属桥 id
	Label  string `json:"label"`  // 显示名（可选）
	// Doubao 是兼容 WaLingo 旧客户端读取习惯的附加字段（它读 m.doubao.name/context）
	Doubao map[string]any `json:"doubao,omitempty"`
	// CreditMultiplier 是模型积分倍率（上游有就带，没有为 nil；0 表示免费）。
	CreditMultiplier *float64 `json:"creditMultiplier,omitempty"`
	// CreditRateText 是上游菜单里的计费/活动原文（例："限时优惠 0.05x"）。
	CreditRateText string `json:"creditRateText,omitempty"`
	// ContextWindow 是模型上下文窗口（tokens）；上游有就带，0=未知。
	ContextWindow int `json:"-"`
	// ContextBudget 是用户自选的上下文预算（tokens）；0=未设置（跟随原生）。
	ContextBudget int `json:"-"`
	// MaxContextWindow 是上游声明的最大上下文窗口（Trae 等）；0=未知。
	MaxContextWindow int `json:"-"`
	// ContextBudgetOptions 是可选的上下文预算档位（Trae：dev/500K/Max）；空=不可调。
	ContextBudgetOptions []int `json:"-"`
	// ReasoningLevels 是上游菜单/模型声明的推理档位名（例：低/中/高）。
	ReasoningLevels []string `json:"reasoningLevels,omitempty"`
	// Reasoning 是模型声明的推理能力详情（WorkBuddy 等）；nil=未声明。
	Reasoning *ModelReasoning `json:"-"`
	// InputModalities 是模型声明的输入模态（"text"/"image"）；上游有就带。
	InputModalities []string `json:"-"`
	// CapabilitySource 说明能力来源：upstream=/models 声明，catalog=公开模型家族识图表，manual=宿主手动声明，unknown=未知。
	CapabilitySource string `json:"-"`
}

// ModelReasoning 描述模型支持的思考档位（对齐 DSH workbuddy 的 reasoning）。
type ModelReasoning struct {
	SupportedEfforts   []string `json:"supportedEfforts,omitempty"`
	DefaultEffort      string   `json:"defaultEffort,omitempty"`
	CanDisableThinking bool     `json:"canDisableThinking,omitempty"`
}

// ChatRequest 是统一对话请求（内部转发到某个桥时用）。
type ChatRequest struct {
	Model    string           `json:"model"`
	Messages []map[string]any `json:"messages"`
	Stream   bool             `json:"stream"`
	Extra    map[string]any   `json:"extra,omitempty"`
	// 以下参数从 OpenAI 兼容请求透传给桥；空值不写进上游 body。
	Temperature *float64         `json:"temperature,omitempty"`
	TopP        *float64         `json:"top_p,omitempty"`
	MaxTokens   *int             `json:"max_tokens,omitempty"`
	Tools       []map[string]any `json:"tools,omitempty"`
	ToolChoice  any              `json:"tool_choice,omitempty"`
	// ReasoningEffort 对齐 DSH 插件：Loomy 支持 reasoning_effort（none/low/medium/high/...）。
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
	// ProjectID / ProjectName 仅豆包项目模式使用（只能在创建会话时归属项目）。
	ProjectID   string `json:"project_id,omitempty"`
	ProjectName string `json:"project_name,omitempty"`
	// MediaPolicy 是宿主对媒体回执的严格度："strict" = 任一项未送达即报错；空/其他 = 尽量发送 + 回执。
	MediaPolicy string `json:"media_policy,omitempty"`
}

// ImageRequest 是 OpenAI Images API 形状的生图请求。
type ImageRequest struct {
	Model          string `json:"model"`
	Prompt         string `json:"prompt"`
	N              int    `json:"n"`
	Size           string `json:"size"`
	Style          string `json:"style"`
	ResponseFormat string `json:"response_format"`
}

// ImageProvider 是可选接口：支持生图的桥实现它（目前只有豆包）。
type ImageProvider interface {
	GenerateImage(ctx context.Context, req ImageRequest) (map[string]any, error)
}

// SettingsProvider 是可选接口：桥提供可在 hub Web UI 里编辑的设置。
type SettingsProvider interface {
	Settings() map[string]any
	UpdateSettings(patch map[string]any) error
}

// StatsProvider 是可选接口：桥暴露进程内的调用/token 统计。
type StatsProvider interface {
	Stats() map[string]any
}

// Adapter 是每个平台桥都要实现的接口。
// 实现方只需要保证：Start 能把桥拉到 Running，BaseURL 在 Running 后可用。
type Adapter interface {
	// Info 返回静态信息。
	Info() Info
	// Start 拉起桥。port 由 registry 预先找好的空闲端口，实现方应尽量使用它。
	Start(ctx context.Context, port int) error
	// Stop 停掉桥（幂等）。
	Stop() error
	// State 返回当前状态（自己在内部维护，不要每次去探）。
	State() State
	// Models 返回该桥当前可用模型（Raw 字段填上游原始 id）。
	Models(ctx context.Context) ([]Model, error)
	// Chat 把一次对话转发给桥的 /v1/chat/completions，返回原始 JSON 响应体。
	Chat(ctx context.Context, req ChatRequest) ([]byte, error)
	// MediaCapabilities 声明「该桥 + 该模型」经 hub 端到端可用的媒体能力（/v1/models 的 media 字段来源）。
	// model 是原始模型 id（不带桥前缀）；实现必须如实：无法确认支持就返回不支持。
	MediaCapabilities(model string) MediaCapabilities
	// Login 触发登录流程。返回给宿主 UI 的引导数据：
	//   {"mode":"qr","image":"data:image/png;base64,..."}  扫码
	//   {"mode":"form","fields":["phone","password"]}      表单
	//   {"mode":"auto","message":"已自动读取本机登录态"}    免交互
	Login(ctx context.Context) (map[string]any, error)

	// AutoCapture 尝试**无交互**抓取本机登录态（读本机客户端已登录的 Cookie 之类）。
	// 这是"扫描窗口"用的：用户在 180 秒里逐个打开 AI 客户端，hub 反复调它，
	// 谁就绪谁就算抓到了。返回 (是否已就绪, 人话说明)。
	AutoCapture(ctx context.Context) (bool, string)
}
