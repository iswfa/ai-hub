package adapters

// 媒体接口公共类型（对宿主的标准契约）。
//
// 设计原则：
//   - 宿主（WaLingo 或未来任何接入方）→ hub 统一用 OpenAI 多模态 messages 形状；
//   - hub → 每个桥由各自适配器翻译（有的桥原生收图、有的要上传成资源、有的只能收文本）；
//   - 「能不能收」以适配器实测为准：不能收就不声明，绝不让宿主以为能收后又静默丢；
//   - 所有宿主都从 /v1/models 的 media 字段与 chat 响应的 media 回执读同一套语义。

// MediaCapabilities 描述「某个桥 + 某个模型」经 hub 端到端可用的媒体能力。
// 字段与 /v1/models 的 media 对象一一对应；宿主只能按这里声明的能力送媒体。
type MediaCapabilities struct {
	// SupportsImages 表示经 hub 这条桥能把图片真正送到模型（适配器已翻译/上传）。
	SupportsImages bool `json:"-"`
	// SupportsFiles 表示 hub 能接收该模型的 file 分块（原生透传或文本兜底）。
	SupportsFiles bool `json:"-"`
	// MaxImages 最多送几张图（0=不支持）。
	MaxImages int `json:"maxImages"`
	// MaxImageBytes 单张图片字节上限（仅对 data URI 可预检；http 外链由适配器处理）。
	MaxImageBytes int64 `json:"maxImageBytes"`
	// MaxFiles 最多送几个文件（0=不支持）。
	MaxFiles int `json:"maxFiles"`
	// MaxFileBytes 单个文件字节上限。
	MaxFileBytes int64 `json:"maxFileBytes"`
	// MaxTextFallbackChars 文本类文件转文本时保留的末尾字符数。
	MaxTextFallbackChars int `json:"maxTextFallbackChars"`
	// SupportsHistoryImages 表示 hub 会把历史消息里的图也送到模型（不是只看最后一条）。
	SupportsHistoryImages bool `json:"supportsHistoryImages"`
	// SupportsNativeFiles 表示桥原生能收文件（hub 透传 file 分块）。
	SupportsNativeFiles bool `json:"supportsNativeFiles"`
	// FileTextFallback 表示 hub 会把文本类文件抽成文本注入上下文。
	FileTextFallback bool `json:"fileTextFallback"`
}

// hub 层统一的文件策略（所有桥共享；各适配器可覆盖）。
const (
	hubMaxFiles             = 3
	hubMaxFileBytes         = 8 << 20 // 8MB
	hubMaxTextFallbackChars = 6000
	hubMaxImageBytesDefault = 8 << 20 // 8MB（图片能力已确认的桥的保守默认）
)

// baseMediaCapabilities 是所有桥都能享受的 hub 层文件兜底：文本类抽文本，二进制明确回执。
// 图片能力必须由各适配器按真实情况开启；这里默认不支持。
func baseMediaCapabilities() MediaCapabilities {
	return MediaCapabilities{
		SupportsFiles:        true,
		MaxFiles:             hubMaxFiles,
		MaxFileBytes:         hubMaxFileBytes,
		MaxTextFallbackChars: hubMaxTextFallbackChars,
		SupportsNativeFiles:  false,
		FileTextFallback:     true,
	}
}

// withImages 给已确认能读图的模型开启图片能力。
func withImages(c MediaCapabilities, maxImages int, maxBytes int64, history bool) MediaCapabilities {
	if maxImages <= 0 {
		return c
	}
	if maxBytes <= 0 {
		maxBytes = hubMaxImageBytesDefault
	}
	c.SupportsImages = true
	c.MaxImages = maxImages
	c.MaxImageBytes = maxBytes
	c.SupportsHistoryImages = history
	return c
}

// MediaInputModalities 由媒体能力推导 /v1/models 的 inputModalities：
// 只有能力真实的模态才会被声明（不按上游 metadata 虚报）。
func MediaInputModalities(c MediaCapabilities) []string {
	out := []string{"text"}
	if c.SupportsImages {
		out = append(out, "image")
	}
	if c.FileTextFallback || c.SupportsNativeFiles {
		out = append(out, "file")
	}
	return out
}

// MediaCounts 是媒体计数。
type MediaCounts struct {
	Images int `json:"images"`
	Files  int `json:"files"`
}

// MediaTextFallback 是一条文本类文件转文本的记录。
type MediaTextFallback struct {
	Filename  string `json:"filename"`
	Chars     int    `json:"chars"`
	Truncated bool   `json:"truncated"`
}

// MediaDropped 是一条未送达模型的媒体记录（不允许静默丢弃）。
type MediaDropped struct {
	Kind     string `json:"kind"`
	Filename string `json:"filename,omitempty"`
	Reason   string `json:"reason"`
}

// MediaIssue 是处理媒体时的错误记录。
type MediaIssue struct {
	Kind     string `json:"kind"`
	Filename string `json:"filename,omitempty"`
	Stage    string `json:"stage"`
	Message  string `json:"message"`
}

// MediaReceipt 是每次 /v1/chat/completions 的媒体回执（成功响应 media 字段、错误响应 media 字段同形）。
type MediaReceipt struct {
	RequestID    string              `json:"requestId"`
	Received     MediaCounts         `json:"received"`
	Delivered    MediaCounts         `json:"delivered"`
	TextFallback []MediaTextFallback `json:"textFallback"`
	Dropped      []MediaDropped      `json:"dropped"`
	Errors       []MediaIssue        `json:"errors"`
}

// NewMediaReceipt 返回带空数组（而非 null）的回执，拿不到 requestId 时可先建再填。
func NewMediaReceipt(requestID string) MediaReceipt {
	return MediaReceipt{
		RequestID:    requestID,
		TextFallback: []MediaTextFallback{},
		Dropped:      []MediaDropped{},
		Errors:       []MediaIssue{},
	}
}

// MediaError 是带稳定 code 的媒体错误（宿主按 code 分支）。
// 上传失败时带 Adapter / Media / Stage / RequestID，不缺上下文。
type MediaError struct {
	Code       string
	Message    string
	Type       string
	Adapter    string
	Media      string
	Stage      string
	HTTPStatus int
	Err        error
}

func (e *MediaError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	if e.Err != nil {
		return e.Err.Error()
	}
	return e.Code
}

func (e *MediaError) Unwrap() error { return e.Err }
