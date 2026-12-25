package adapters

// 常量严格照抄 loomy2api/loomy2api/constants.py。
// 这些是**官方桌面客户端自带的通用常量**（逆向自 resources/.env.prod），不是任何个人凭据；
// 用于给讯飞账号服务的请求做签名，把"手机号登录"变成一次普通 HTTP 调用。

const (
	// 上游
	loomyModelBase   = "https://loomyad.xunfei.cn/api/v1" // 模型网关（OpenAI 兼容）
	loomyAccountBase = "https://account.xfinfr.com"       // 账号服务（登录 / userinfo）
	loomyAppID       = "GM3LOOMY"

	// 客户端内置的账号服务签名常量。
	//
	// 这两个值随官方桌面客户端分发，所有 Loomy 用户共用同一对，
	// 不是任何人的账号凭据，也不因某个用户泄露而需要轮换——
	// 它只用于给"手机号登录"这一步请求做签名，本身不能换取任何人的会话。
	loomyKeyID     = "2thryby66wxi53sk"
	loomyKeySecret = "zsak6eadrbawz683wf5r3m2snrwj868r"

	loomyVersion = "0.9.38" // 只校验存在

	// 会话始终 14 天，没有 refresh token
	loomySessionExpire = 14 * 24 * 3600

	// 设备身份默认值
	loomyDeviceID  = "web"
	loomyWebModel  = "Web"
	loomyClientVer = "1.0.0"
	loomyClientUA  = "Loomy|Desktop|Electron|macOS"

	loomyClientRoot = `C:\Users\Public\Loomy`

	loomyDefaultModel = "deepseek-v4-flash-0731"
)

// loomyFallbackModels 是上游 /models 失败时的兜底清单（照抄 constants.py）。
var loomyFallbackModels = []struct {
	ID      string
	Name    string
	Mult    float64
	Context int
}{
	{"spark-x", "Spark X2.5 (x0.1)", 0.1, 1048576},
	{"GLM-5.3-Flash", "GLM 5.3 Flash (x0.8)", 0.8, 1048576},
	{"qwen3.8-flash", "qwen 3.8 flash (x0.8)", 0.8, 1000000},
	{"deepseek-v4-flash-0731", "DeepSeek V4 Flash 0731 (x3.0)", 3.0, 1048576},
	{"mimo-v2.5", "MiMo V2.5 (x3.3)", 3.3, 1048576},
	{"MiniMax-M3", "MiniMax M3 (x4.0)", 4.0, 1048576},
	{"Kimi-k2.6", "Kimi k2.6 (x6.5)", 6.5, 262144},
	{"qwen-3.8-max", "Qwen 3.8 Max (x12.0)", 12.0, 1000000},
	{"Hy-Image-3.5-preview", "Hy image 3.5 preview", 0, 100000},
	{"doubao-seedream-5-lite", "Doubao seedream 5 lite", 0, 128000},
	{"qwen-image-3.0-pro", "qwen image 3.0 pro", 0, 0},
}
