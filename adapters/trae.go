package adapters

// Trae 适配器 —— 纯 Go，零运行时依赖。移植自本机 DSH 插件 dsh-connect-trae（MIT）。
//
// 登录态来源：Trae 桌面端（VSCode 系）的
//   %APPDATA%/<Trae CN|TRAE SOLO CN|Trae|TRAE SOLO>/User/globalStorage/storage.json
// 里的键 `iCubeAuthInfo://icube.cloudide`，值是加密的：
//   base64( [6字节header][32字节random][AES-128-CBC密文] )
//   key/IV = sha512(sha512(random) || salt) 的前16/次16字节；salt 为固定常量异或。
//   明文 = sha512(body) || body（前64字节是完整性校验）。
// 解出 JSON 凭据：token/accessToken、refreshToken、userRegion、userId、account.username、
//   expiredAt/expiresAt、host（或 account.saasBootConfig.apiHost）。
//
// 区域网关（照插件 REGION_GATEWAYS）：
//   cn  chat=https://trae-api-cn.mchost.guru  remote=https://solo.trae.cn/api/remote/v1  pay=https://api.trae.cn
// 对话走 agent-v3：POST {chat}/api/agent/v3/create_agent_task，请求体 AES-256-GCM 加密
//   （x-request-pin / x-requested-at），SSE 返回 thought/tool_call/token_usage/turn_completion。
//
// 本桥当前只做国内版（CN）；企业版/国际版暂缓（照用户范围）。

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ---- 登录态解密（照插件 src/decrypt.ts，固定盐） ----

var traeSaltA = []byte{82, 9, 106, 213, 48, 54, 165, 56, 191, 64, 163, 158, 129, 243, 215, 251, 124, 227, 57, 130, 155, 47, 255, 135, 52, 142, 67, 68, 196, 222, 233, 203, 84, 123, 148, 50, 166, 194, 35, 61, 238, 76, 149, 11, 66, 250, 195, 78, 8, 46, 161, 102, 40, 217, 36, 178, 118, 91, 162, 73, 109, 139, 209, 37}
var traeSaltB = []byte{31, 221, 168, 51, 136, 7, 199, 49, 177, 18, 16, 89, 39, 128, 236, 95, 96, 81, 127, 169, 25, 181, 74, 13, 45, 229, 122, 159, 147, 201, 156, 239, 160, 224, 59, 77, 174, 42, 245, 176, 200, 235, 187, 60, 131, 83, 153, 97, 23, 43, 4, 126, 186, 119, 214, 38, 225, 105, 20, 99, 85, 33, 12, 125}
var traeSaltC = []byte{191, 192, 216, 250, 122, 246, 220, 97, 31, 254, 98, 27, 8, 72, 71, 176, 135, 99, 96, 18, 127, 101, 203, 104, 211, 102, 191, 125, 37, 72, 150, 156, 51, 229, 121, 35, 17, 153, 141, 177, 110, 131, 150, 128, 172, 255, 254, 6, 18, 140, 55, 62, 236, 249, 135, 64, 135, 12, 117, 4, 89, 149, 168, 209}
var traeSaltD = []byte{246, 204, 26, 232, 232, 70, 129, 109, 223, 146, 169, 242, 23, 241, 105, 145, 50, 196, 165, 42, 254, 120, 3, 54, 244, 207, 209, 85, 53, 6, 138, 106, 175, 148, 31, 204, 186, 186, 165, 182, 87, 142, 49, 10, 39, 110, 26, 154, 86, 56, 173, 125, 18, 64, 198, 225, 99, 99, 83, 82, 191, 134, 76, 170}

func traeXor(a, b []byte) []byte {
	out := make([]byte, len(a))
	for i := range a {
		var bv byte
		if i < len(b) {
			bv = b[i]
		}
		out[i] = a[i] ^ bv
	}
	return out
}

// traeDecryptStorageValue 解 base64 的 iCubeAuthInfo 值，返回明文 JSON 字符串。
func traeDecryptStorageValue(encoded string) (string, error) {
	buf, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
	if err != nil {
		return "", fmt.Errorf("Trae 登录态 base64 解码失败: %w", err)
	}
	if len(buf) <= 102 {
		return "", fmt.Errorf("Trae 登录态密文太短")
	}
	header := buf[0:6]
	var salt []byte
	switch {
	case bytes.Equal(header, []byte{116, 99, 5, 16, 0, 0}): // "aes"
		salt = traeXor(traeSaltA, traeSaltB)
	case bytes.Equal(header, []byte{18, 57, 32, 32, 2, 3}): // "aes-private"
		salt = traeXor(traeSaltC, traeSaltD)
	default:
		return "", fmt.Errorf("Trae 登录态加密头不支持")
	}
	random := buf[6:38]
	encrypted := buf[38:]
	first := sha512.Sum512(random)
	derived := sha512.Sum512(append(first[:], salt...))
	block, err := aes.NewCipher(derived[0:16])
	if err != nil {
		return "", err
	}
	if len(encrypted)%aes.BlockSize != 0 {
		return "", fmt.Errorf("Trae 登录态密文长度非块整数")
	}
	plain := make([]byte, len(encrypted))
	cipher.NewCBCDecrypter(block, derived[16:32]).CryptBlocks(plain, encrypted)
	// 去 PKCS7 填充
	if n := len(plain); n > 0 {
		pad := int(plain[n-1])
		if pad > 0 && pad <= aes.BlockSize && pad <= n {
			plain = plain[:n-pad]
		}
	}
	if len(plain) < 64 {
		return "", fmt.Errorf("Trae 登录态明文太短")
	}
	expected := plain[0:64]
	body := plain[64:]
	actual := sha512.Sum512(body)
	if !bytes.Equal(expected, actual[:]) {
		return "", fmt.Errorf("Trae 登录态完整性校验失败")
	}
	return string(body), nil
}

// ---- 凭据 ----

type traeCredential struct {
	AccessToken      string
	RefreshToken     string
	UserID           string
	AccountName      string
	TenantID         string
	Host             string
	UserRegion       string
	ExpiresAtMs      int64
	RefreshExpiresMs int64
	Edition          string // cn / solo / sg / solo-sg
	SourcePath       string
}

func traeOptionalString(v any) string {
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s)
	}
	return ""
}

func traeTimeToMs(v any) int64 {
	switch n := v.(type) {
	case float64:
		if n > 1e12 {
			return int64(n)
		}
		if n > 0 {
			return int64(n * 1000)
		}
	case string:
		var f float64
		if _, err := fmt.Sscanf(n, "%g", &f); err == nil && f > 0 {
			if f > 1e12 {
				return int64(f)
			}
			return int64(f * 1000)
		}
	}
	return 0
}

// traeRegionOfUserRegion 归一 userRegion（对象 {region:CN} 或裸字符串），返回 cn/ai/us。
func traeRegionOfUserRegion(v any) string {
	raw := v
	if m, ok := v.(map[string]any); ok {
		raw = m["region"]
	}
	s := strings.ToLower(traeOptionalString(raw))
	switch s {
	case "cn":
		return "cn"
	case "sg", "ai", "international":
		return "ai"
	case "us":
		return "us"
	}
	return ""
}

func parseTraeCredential(raw map[string]any, edition, source string) *traeCredential {
	token := traeOptionalString(raw["token"])
	if token == "" {
		token = traeOptionalString(raw["accessToken"])
	}
	if token == "" {
		return nil
	}
	c := &traeCredential{
		AccessToken:      token,
		RefreshToken:     traeOptionalString(raw["refreshToken"]),
		UserID:           traeOptionalString(raw["userId"]),
		Host:             traeOptionalString(raw["host"]),
		Edition:          edition,
		SourcePath:       source,
		ExpiresAtMs:      traeTimeToMs(raw["expiredAt"]),
		RefreshExpiresMs: traeTimeToMs(raw["refreshExpiredAt"]),
	}
	if c.ExpiresAtMs == 0 {
		c.ExpiresAtMs = traeTimeToMs(raw["expiresAt"])
	}
	if c.RefreshExpiresMs == 0 {
		c.RefreshExpiresMs = traeTimeToMs(raw["refreshExpiresAt"])
	}
	c.UserRegion = traeRegionOfUserRegion(raw["userRegion"])
	if c.AccountName == "" {
		c.AccountName = traeOptionalString(raw["accountName"])
	}
	if acc, ok := raw["account"].(map[string]any); ok {
		c.AccountName = traeOptionalString(acc["username"])
		c.TenantID = traeOptionalString(acc["tenant_id"])
		if c.Host == "" {
			if boot, ok := acc["saasBootConfig"].(map[string]any); ok {
				c.Host = traeOptionalString(boot["apiHost"])
			}
		}
	}
	if c.ExpiresAtMs == 0 {
		c.ExpiresAtMs = traeTimeToMs(raw["expiresAtMs"])
	}
	if c.RefreshExpiresMs == 0 {
		c.RefreshExpiresMs = traeTimeToMs(raw["refreshExpiresAtMs"])
	}
	return c
}

// ---- 本机登录态扫描 ----

// traeStorageCandidates 返回 Windows 上各 edition 的 storage.json 候选路径。
// 优先 HUB_TRAE_STORAGE 覆盖（指向 storage.json 或 edition 根目录）；否则在
// %APPDATA%（主）与 %LOCALAPPDATA%（兜底）下按多产品名探测，均随当前用户/盘符动态解析。
func traeStorageCandidates() []struct{ edition, path string } {
	var out []struct{ edition, path string }
	if v := strings.TrimSpace(os.Getenv("HUB_TRAE_STORAGE")); v != "" {
		p := v
		if !strings.HasSuffix(strings.ToLower(p), ".json") {
			p = filepath.Join(p, "User", "globalStorage", "storage.json")
		}
		out = append(out, struct{ edition, path string }{"cn", p})
	}
	names := []struct {
		edition string
		dirs    []string
	}{
		{"cn", []string{"Trae CN", "trae-cn"}},
		{"solo", []string{"TRAE SOLO CN", "trae-solo-cn"}},
		{"sg", []string{"Trae"}},
		{"solo-sg", []string{"TRAE SOLO"}},
	}
	for _, base := range []string{os.Getenv("APPDATA"), os.Getenv("LOCALAPPDATA")} {
		if base == "" {
			continue
		}
		for _, n := range names {
			for _, d := range n.dirs {
				out = append(out, struct{ edition, path string }{n.edition, filepath.Join(base, d, "User", "globalStorage", "storage.json")})
			}
		}
	}
	return out
}

const traeAuthStorageKey = "iCubeAuthInfo://icube.cloudide"

// traeReadCredentials 扫描本机 Trae 桌面客户端登录态（各 edition 的 storage.json，
// iCubeAuthInfo 解密）；解出全部可用凭据（CN 优先）。不依赖任何其它软件（如 DSH 插件）。
func traeReadCredentials() []*traeCredential {
	var out []*traeCredential
	seen := map[string]bool{}
	add := func(c *traeCredential) {
		if c == nil || c.AccessToken == "" || seen[c.AccessToken] {
			return
		}
		seen[c.AccessToken] = true
		out = append(out, c)
	}
	for _, cand := range traeStorageCandidates() {
		raw, err := os.ReadFile(cand.path)
		if err != nil {
			continue
		}
		var doc map[string]any
		if json.Unmarshal(raw, &doc) != nil {
			continue
		}
		val, ok := doc[traeAuthStorageKey].(string)
		if !ok || strings.TrimSpace(val) == "" {
			continue
		}
		plain := strings.TrimSpace(val)
		if !strings.HasPrefix(plain, "{") {
			plain, err = traeDecryptStorageValue(plain)
			if err != nil {
				continue
			}
		}
		var auth map[string]any
		if json.Unmarshal([]byte(plain), &auth) != nil {
			continue
		}
		c := parseTraeCredential(auth, cand.edition, cand.path)
		add(c)
	}
	// CN 优先（本桥只做 CN）
	sort.SliceStable(out, func(i, j int) bool {
		ri, rj := traeRegionRank(out[i]), traeRegionRank(out[j])
		return ri < rj
	})
	// 未过期优先、到期更晚优先（本机多份安装/旧凭据里先用最可能有效的那个）。
	nowMs := time.Now().UnixMilli()
	sort.SliceStable(out, func(i, j int) bool {
		vi, vj := out[i].ExpiresAtMs > nowMs, out[j].ExpiresAtMs > nowMs
		if vi != vj {
			return vi
		}
		return out[i].ExpiresAtMs > out[j].ExpiresAtMs
	})
	return out
}

func traeRegionRank(c *traeCredential) int {
	r := c.UserRegion
	if r == "" {
		if c.Edition == "sg" || c.Edition == "solo-sg" {
			r = "ai"
		} else {
			r = "cn"
		}
	}
	switch r {
	case "cn":
		return 0
	case "ai":
		return 1
	default:
		return 2
	}
}

// ---- 身份指纹（照插件 readTraeIdentity） ----

type traeIdentity struct {
	MachineID    string
	DeviceID     string
	AppVersion   string
	BuildVersion string
	Platform     string
	// 设备中心条目里的 RSA keypair（刷新 token 时用于 DeviceProof 签名；没有也不影响普通聊天）。
	DeviceKeyPrivatePEM string
	DeviceKeyPublicPEM  string
}

func traeReadIdentity(storagePath string) traeIdentity {
	id := traeIdentity{Platform: "win32"}
	raw, err := os.ReadFile(storagePath)
	if err != nil {
		return id
	}
	var storage map[string]any
	if json.Unmarshal(raw, &storage) != nil {
		return id
	}
	appRoot := filepath.Dir(filepath.Dir(filepath.Dir(storagePath)))
	// 照 DSH trae：telemetry.machineId 优先，storage.json 旁的 machineid 文件兜底。
	machineID := ""
	if s := traeOptionalString(storage["telemetry.machineId"]); s != "" {
		machineID = s
	}
	if machineID == "" {
		if b, err := os.ReadFile(filepath.Join(appRoot, "machineid")); err == nil {
			machineID = strings.TrimSpace(string(b))
		}
	}
	id.MachineID = machineID
	// 设备 ID 同样照 DSH trae：优先 device-center 条目（iCubeAuthInfo://icube-dc:<id>，
	// 有且仅有一个纯数字后缀时用它），其次 telemetry.devDeviceId，最后 sha256(machineId)[:32]。
	const dcPrefix = "iCubeAuthInfo://icube-dc:"
	var dcAll, dcNumeric []string
	for k := range storage {
		if strings.HasPrefix(k, dcPrefix) {
			suffix := strings.TrimPrefix(k, dcPrefix)
			if suffix == "" {
				continue
			}
			dcAll = append(dcAll, suffix)
			num := true
			for _, r := range suffix {
				if r < '0' || r > '9' {
					num = false
					break
				}
			}
			if num {
				dcNumeric = append(dcNumeric, suffix)
			}
		}
	}
	dcKeyChosen := ""
	switch {
	case len(dcNumeric) == 1:
		id.DeviceID = dcNumeric[0]
		dcKeyChosen = dcPrefix + dcNumeric[0]
	case len(dcAll) == 1:
		id.DeviceID = dcAll[0]
		dcKeyChosen = dcPrefix + dcAll[0]
	}
	if id.DeviceID == "" {
		id.DeviceID = traeOptionalString(storage["telemetry.devDeviceId"])
	}
	if id.DeviceID == "" && machineID != "" {
		sum := sha256.Sum256([]byte(machineID))
		id.DeviceID = fmt.Sprintf("%x", sum)[:32]
	}
	if dcKeyChosen != "" {
		if rawKey, ok := storage[dcKeyChosen].(string); ok && strings.TrimSpace(rawKey) != "" {
			plainKey := strings.TrimSpace(rawKey)
			if !strings.HasPrefix(plainKey, "{") {
				if dec, derr := traeDecryptStorageValue(plainKey); derr == nil {
					plainKey = dec
				}
			}
			var pair map[string]any
			if json.Unmarshal([]byte(plainKey), &pair) == nil {
				id.DeviceKeyPrivatePEM = traeOptionalString(pair["privateKeyPEM"])
				id.DeviceKeyPublicPEM = traeOptionalString(pair["publicKeyPEM"])
			}
		}
	}
	id.BuildVersion = traeOptionalString(storage["iCubeLastVersion"])
	// appVersion 从安装目录 product.json（可选，读不到用 buildVersion 兜底）
	id.AppVersion = id.BuildVersion
	return id
}

// ---- 区域网关 ----

type traeGateway struct{ chat, remote, pay string }

var traeCN = traeGateway{
	chat:   "https://trae-api-cn.mchost.guru",
	remote: "https://solo.trae.cn/api/remote/v1",
	pay:    "https://api.trae.cn",
}

// ---- 适配器 ----

type Trae struct {
	mu      sync.RWMutex
	creds   []*traeCredential
	pickIdx int
	ident   traeIdentity
	ok      bool
	lastErr string
	client  *http.Client
	dataDir string

	poolMu sync.Mutex
	pool   map[int]traePoolEntry // 按账号下标的失败冷却（账号池换号用）

	// 凭据池文件读写锁 + token 刷新单飞锁（并发请求不能同时刷新同一个账号）。
	storeMu   sync.Mutex
	refreshMu sync.Mutex

	settingsMu       sync.Mutex
	settings         traeBridgeSettings
	settingsLoaded   bool
	imageModelIDsSet bool

	// 模型目录里各模型的上游 multimodal 标记（供 /v1/models 与聊天前的媒体能力判定）。
	mediaMu         sync.RWMutex
	mediaMultimodal map[string]bool
}

// traePoolEntry 单个账号的失败冷却状态。
type traePoolEntry struct {
	cooldownUntil time.Time
	failures      int
	lastErr       string
	retryAtMs     int64  // 上游明确给出重置时间时优先用（0 表示本地指数退避）
	source        string // upstream-message / local-exponential-backoff
}

func NewTrae(dataDir string) *Trae {
	return &Trae{client: &http.Client{Timeout: 120 * time.Second}, dataDir: dataDir}
}

func (t *Trae) Info() Info {
	return Info{ID: "trae", Label: "Trae", Hint: "打开 Trae 国内版客户端登录一次即可，本组件直接读本机登录态"}
}

func (t *Trae) Start(ctx context.Context, port int) error {
	ok, msg := t.AutoCapture(ctx)
	if !ok {
		return fmt.Errorf("%s", msg)
	}
	return nil
}

func (t *Trae) Stop() error { return nil }

func (t *Trae) State() State {
	t.mu.RLock()
	ok, lastErr, n := t.ok, t.lastErr, len(t.creds)
	activeName := ""
	if n > 0 {
		c := t.creds[t.pickIdx%n]
		activeName = c.AccountName
		if activeName == "" {
			activeName = c.UserID
		}
	}
	t.mu.RUnlock()
	st := State{Running: ok, LoggedIn: ok}
	if ok {
		st.Accounts = n
		if activeName != "" {
			st.Message = activeName
		} else {
			st.Message = "已就绪"
		}
		if n > 1 {
			st.Message += fmt.Sprintf(" +%d 账号（自动轮换）", n-1)
		}
	} else if lastErr != "" {
		st.Message = lastErr
	} else {
		st.Message = "未检测到 Trae 登录态"
	}
	return st
}

func (t *Trae) set(ok bool, errMsg string) {
	t.mu.Lock()
	t.ok, t.lastErr = ok, errMsg
	t.mu.Unlock()
}

// AutoCapture 读本机 Trae 登录态（只读，不打上游）。
func (t *Trae) AutoCapture(ctx context.Context) (bool, string) {
	// 与 token 刷新串行，避免「重新读取登录态」合并出的旧 token 覆盖刚刚刷新好的新 token。
	t.refreshMu.Lock()
	defer t.refreshMu.Unlock()
	desktop := traeReadCredentials()
	owned := t.loadOwnPool()
	creds := traeMergeCredentialLists(desktop, owned)
	if len(creds) == 0 {
		msg := "没找到可用的 Trae 登录态：请打开 Trae 国内版客户端登录一次"
		t.set(false, msg)
		return false, msg
	}
	// 身份指纹（machineid / 设备中心 id / 设备私钥）从桌面客户端 storage.json 读。
	identSrc := ""
	for _, cand := range traeStorageCandidates() {
		if _, err := os.Stat(cand.path); err == nil {
			identSrc = cand.path
			break
		}
	}
	if identSrc == "" {
		identSrc = creds[0].SourcePath
		for _, c := range creds {
			if strings.HasSuffix(strings.ToLower(c.SourcePath), "storage.json") {
				identSrc = c.SourcePath
				break
			}
		}
	}
	ident := traeReadIdentity(identSrc)
	t.mu.Lock()
	t.creds, t.ident, t.pickIdx = creds, ident, 0
	t.mu.Unlock()
	t.saveOwnPool(creds)
	t.set(true, "")
	return true, fmt.Sprintf("已读取 Trae 登录态（%d 个账号）", len(creds))
}

func (t *Trae) Login(ctx context.Context) (map[string]any, error) {
	if ok, msg := t.AutoCapture(ctx); ok {
		return map[string]any{"mode": "auto", "message": msg}, nil
	}
	return map[string]any{"mode": "manual", "message": "请打开 Trae 客户端登录"}, nil
}

// activeCred 返回当前服务凭据（CN）。
func (t *Trae) activeCred() *traeCredential {
	t.mu.RLock()
	defer t.mu.RUnlock()
	if len(t.creds) == 0 {
		return nil
	}
	cp := *t.creds[t.pickIdx%len(t.creds)]
	return &cp
}

func (t *Trae) ListAccounts() []map[string]any {
	t.mu.RLock()
	defer t.mu.RUnlock()
	out := make([]map[string]any, 0, len(t.creds))
	for i, c := range t.creds {
		name := c.AccountName
		if name == "" {
			name = c.UserID
		}
		out = append(out, map[string]any{
			"id":      fmt.Sprintf("trae-%d", i),
			"name":    name,
			"region":  c.UserRegion,
			"enabled": true,
			"active":  i == t.pickIdx%traeMax(1, len(t.creds)),
		})
	}
	return out
}

func traeMax(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// ---- 请求头（照插件 buildTraeHeaders / identityHeaders / remoteDressing） ----

func traeDeviceCPU() string {
	if strings.Contains(strings.ToLower(os.Getenv("PROCESSOR_IDENTIFIER")), "amd") {
		return "AMD"
	}
	return "Intel"
}

func traeIdentityHeaders(id traeIdentity) map[string]string {
	h := map[string]string{
		"x-machine-id":  id.MachineID,
		"x-device-id":   id.DeviceID,
		"x-device-type": "windows",
	}
	if id.AppVersion != "" {
		h["x-app-version"] = id.AppVersion
		h["x-ide-version"] = id.AppVersion
	}
	if id.BuildVersion != "" {
		h["x-app-version-code"] = id.BuildVersion
		h["x-ide-version-code"] = id.BuildVersion
	}
	return h
}

// traeRemoteHeaders 目录/remote 用的 web 头（Cloud-IDE-JWT）。
func traeRemoteHeaders(c *traeCredential) map[string]string {
	return map[string]string{
		"Authorization":          "Cloud-IDE-JWT " + c.AccessToken,
		"Content-Type":           "application/json",
		"x-trae-client-type":     "web",
		"x-trae-user-timezone":   "Asia/Shanghai",
		"x-preferenced-language": "zh-cn",
		"Referer":                "https://solo.trae.cn/",
		"User-Agent":             "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36",
	}
}

// ---- 上游端点 ----

const (
	traeAgentV3Origin = "https://api5-normal.mchost.guru"
	traeAgentTaskPath = "/api/agent/v3/create_agent_task"
)

var traeCNFunctions = []string{"solo_agent", "solo_agent_remote", "solo_work_remote", "solo_work_lite", "chat_v3", "solo_coder", "builder_v3", "chat", "inline_chat", "solo_agent_lite", "solo_design_lite", "solo_design_remote"}

// traeAuthedHeaders pay/用量/签到用的头（照 authedHeaders）。
func traeAuthedHeaders(c *traeCredential) map[string]string {
	return map[string]string{
		"Authorization": "Cloud-IDE-JWT " + c.AccessToken,
		"Content-Type":  "application/json",
		"User-Agent":    "Mozilla/5.0",
		"Origin":        "https://www.trae.cn",
		"Referer":       "https://www.trae.cn/",
	}
}

// traeAgentV3Headers 对话用的完整头（照 buildAgentV3Headers）。
func traeAgentV3Headers(c *traeCredential, id traeIdentity, pin, requestedAt string) map[string]string {
	requestID := traeRandHex(16)
	traceID := requestID[:32]
	version := id.AppVersion
	if version == "" {
		version = "3.4.38"
	}
	h := map[string]string{
		"Authorization":        "Cloud-IDE-JWT " + c.AccessToken,
		"X-Ide-Token":          c.AccessToken,
		"X-Cloudide-Token":     c.AccessToken,
		"Content-Type":         "application/json",
		"Accept":               "text/event-stream",
		"User-Agent":           "TraeClient/TTNet",
		"x-plugin-channel":     "stable_cn",
		"Package-Type":         "stable_cn",
		"x-app-id":             "6eefa01c-1036-4c7e-9ca5-d891f63bfcd8",
		"x-machine-id":         id.MachineID,
		"x-device-id":          id.DeviceID,
		"x-device-type":        "windows",
		"x-app-version":        version,
		"x-ide-version":        version,
		"App-Version":          version,
		"x-app-version-code":   id.BuildVersion,
		"x-ide-version-code":   id.BuildVersion,
		"x-uid":                c.UserID,
		"x-request-id":         requestID,
		"x-trae-request-id":    requestID,
		"x-custom-trace-id":    traceID,
		"x-flow-traceparent":   "04-" + traceID + "-" + traceID[:16] + "-01",
		"Traceparent":          "00-" + traceID + "-" + traceID[:16] + "-01",
		"request-traffic-type": "prod",
		"X-User-Region":        "CN",
		"X-Harness":            "1",
		"X-Bridge-Transport":   "aha",
		"X-Agent-Host-Type":    "0",
		"X-Lgw-Req-Sdk-Type":   "3",
		"X-Helios":             "1",
		"X-Medusa":             "1",
		"x-device-cpu":         traeDeviceCPU(),
		"x-device-brand":       url.PathEscape("All Series"),
		"x-os-version":         url.PathEscape("Windows 11 Pro"),
		"X-Request-Pin":        pin,
		"X-Requested-At":       requestedAt,
		"X-Requested-At-Ms":    strconv.FormatInt(time.Now().UnixMilli(), 10),
	}
	return h
}

func traeApplyHeaders(req *http.Request, h map[string]string) {
	for k, v := range h {
		req.Header.Set(k, v)
	}
}

// Models 拉 remote 目录（只读），合并各 function 的 config_info_list。
func (t *Trae) Models(ctx context.Context) ([]Model, error) {
	t.refreshActiveIfNeeded(ctx)
	c := t.activeCred()
	if c == nil {
		return nil, nil
	}
	merged := map[string]TraeCatalogModel{}
	var order []string
	var lastErr error
	for _, fn := range traeCNFunctions {
		url := traeCN.remote + "/models?functions=" + fn
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			continue
		}
		traeApplyHeaders(req, traeRemoteHeaders(c))
		resp, err := t.client.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode >= 400 {
			lastErr = fmt.Errorf("Trae 目录 HTTP %d：%s", resp.StatusCode, truncate(string(body), 120))
			continue
		}
		var doc struct {
			Code int `json:"code"`
			Data struct {
				List []struct {
					Function string `json:"function"`
					Models   []any  `json:"models"`
				} `json:"list"`
			} `json:"data"`
		}
		if json.Unmarshal(body, &doc) != nil {
			continue
		}
		if doc.Code != 0 {
			lastErr = fmt.Errorf("Trae 目录业务码 %d", doc.Code)
			continue
		}
		for _, entry := range doc.Data.List {
			for _, m := range TraeParseCatalog(entry.Models, fn) {
				if prev, ok := merged[m.ID]; ok {
					m = traeMergeCatalogRows(prev, m)
				} else {
					order = append(order, m.ID)
				}
				merged[m.ID] = m
			}
		}
	}
	if len(merged) == 0 {
		if lastErr != nil {
			return nil, lastErr
		}
		return nil, nil
	}
	now := time.Now()
	out := make([]Model, 0, len(order))
	t.mediaMu.Lock()
	t.mediaMultimodal = make(map[string]bool, len(merged))
	for id, m := range merged {
		t.mediaMultimodal[id] = m.Multimodal
	}
	t.mediaMu.Unlock()
	enabledSet := t.enabledModelIDSet()
	for _, id := range order {
		m := merged[id]
		if enabledSet != nil && !enabledSet[id] && !enabledSet["trae/"+id] {
			continue
		}
		label := m.Name
		if b := TraeSelectPromoBadge(m.ActivityDiscount, now, "Asia/Shanghai"); b != nil {
			label = fmt.Sprintf("%s · %s%.0f折", label, traePromoKindLabel(b.Kind), b.DiscountPercent/10)
		}
		mod := []string{"text"}
		if t.imageAllowed(m.ID, m.Multimodal) {
			mod = []string{"text", "image"}
		}
		var reasoning *ModelReasoning
		if m.Reasoning != nil {
			reasoning = &ModelReasoning{SupportedEfforts: m.Reasoning.SupportedEfforts, DefaultEffort: m.Reasoning.DefaultEffort}
		}
		budgetOptions := traeContextBudgetOptions(m.ContextWindow, m.MaxContextWindow)
		budget := t.contextBudgetFor(m.ID)
		effectiveBudget := 0
		for _, o := range budgetOptions {
			if o == budget {
				effectiveBudget = budget
				break
			}
		}
		out = append(out, Model{
			ID: "trae/" + m.ID, Raw: m.ID, Bridge: "trae", Label: label,
			ContextWindow: m.ContextWindow, MaxContextWindow: m.MaxContextWindow,
			ContextBudget: effectiveBudget, ContextBudgetOptions: budgetOptions,
			CreditMultiplier: m.CreditMultiplier,
			InputModalities:  mod, Reasoning: reasoning,
		})
	}
	return out, nil
}

func traePromoKindLabel(kind string) string {
	switch kind {
	case "offPeak":
		return "闲时"
	case "limited":
		return "限时"
	default:
		return ""
	}
}

// traeClassifyFailure 把上游失败分成账号级（可换号）与请求级（不换号）。
// 照 classifyAgentV3Failure：1001/401=鉴权，402=额度，429/403+4011=限流，5xx=服务端。
func traeClassifyFailure(status int, body string) string {
	code := ""
	var doc map[string]any
	if json.Unmarshal([]byte(body), &doc) == nil {
		switch c := doc["code"].(type) {
		case float64:
			code = strconv.Itoa(int(c))
		case string:
			code = c
		}
	}
	if code == "1001" || status == 401 {
		return "auth"
	}
	if status == 402 || code == "4008" {
		return "credit"
	}
	if status == 429 || code == "4011" || code == "4017" || code == "3004" || (status == 403 && strings.Contains(body, "access_rejected")) {
		return "rate"
	}
	if status >= 500 {
		return "server"
	}
	return "client"
}

// usableCredIdx 从 start 起找第一个未冷却的账号下标（环形），无可用返回 -1。
func (t *Trae) usableCredIdx(start int) int {
	t.mu.RLock()
	n := len(t.creds)
	t.mu.RUnlock()
	if n == 0 {
		return -1
	}
	now := time.Now()
	t.poolMu.Lock()
	defer t.poolMu.Unlock()
	for i := 0; i < n; i++ {
		idx := (start + i) % n
		if e, ok := t.pool[idx]; ok && traePoolRetryAt(e).After(now) {
			continue
		}
		return idx
	}
	return -1
}

func (t *Trae) markPoolFailure(idx int, kind, msg string) {
	t.poolMu.Lock()
	defer t.poolMu.Unlock()
	if t.pool == nil {
		t.pool = map[int]traePoolEntry{}
	}
	e := t.pool[idx]
	e.failures++
	e.lastErr = msg
	var d time.Duration
	switch kind {
	case "rate":
		d = time.Duration(math.Min(float64(10*time.Minute)*math.Pow(2, float64(e.failures-1)), float64(6*time.Hour)))
	case "auth", "credit":
		d = 30 * time.Minute
	case "server":
		d = 1 * time.Minute
	default:
		d = 0
	}
	e.cooldownUntil = time.Now().Add(d)
	if reset := traeUpstreamResetAt(msg); reset > time.Now().UnixMilli() {
		e.retryAtMs = reset
		e.source = "upstream-message"
	} else {
		e.retryAtMs = 0
		if d > 0 {
			e.source = "local-exponential-backoff"
		} else {
			e.source = ""
		}
	}
	t.pool[idx] = e
}

// traePoolRetryAt 取该账号实际恢复时间（上游明确给出的重置时间优先）。
func traePoolRetryAt(e traePoolEntry) time.Time {
	if e.retryAtMs > 0 {
		return time.UnixMilli(e.retryAtMs)
	}
	return e.cooldownUntil
}

func (t *Trae) markPoolSuccess(idx int) {
	t.poolMu.Lock()
	defer t.poolMu.Unlock()
	delete(t.pool, idx)
}

// Chat 优先 agent-v5（回退 agent-v3），账号池失败换号（账号级失败最多换 6 个；请求级错误不换号）。
func (t *Trae) Chat(ctx context.Context, req ChatRequest) ([]byte, error) {
	t.mu.RLock()
	ident := t.ident
	n := len(t.creds)
	start := t.pickIdx
	t.mu.RUnlock()
	if n == 0 {
		return nil, fmt.Errorf("Trae 未登录")
	}
	if ident.DeviceID == "" {
		return nil, fmt.Errorf("Trae 缺少设备指纹（machineid），无法构造请求")
	}
	var lastErr error
	// 全部账号都失败时，优先保留「限流/额度/服务端」这类有信息量的错误，
	// 避免被最后一个无效凭据的 401 盖住（账号池里常见过期/被吊销的旧号）。
	var informativeErr error
	limit := n
	if limit > 6 {
		limit = 6
	}
	for attempt := 0; attempt < limit; attempt++ {
		idx := t.usableCredIdx(start + attempt)
		if idx < 0 {
			break
		}
		c := t.ensureCredentialFresh(ctx, idx)
		out, kind, err := t.chatOnce(ctx, c, ident, req)
		if err != nil && kind == "auth" {
			// token 被吊销/服务端提前判过期时，刷新一次再试同一账号（不换号）。
			if rerr := t.refreshCredentialSeen(ctx, idx, c.AccessToken); rerr == nil {
				if c2 := t.credAt(idx); c2 != nil {
					out, kind, err = t.chatOnce(ctx, c2, ident, req)
				}
			}
		}
		if err == nil {
			t.markPoolSuccess(idx)
			t.mu.Lock()
			t.pickIdx = idx
			t.mu.Unlock()
			return out, nil
		}
		lastErr = err
		if kind == "auth" || kind == "credit" || kind == "rate" || kind == "server" {
			if kind == "credit" || kind == "rate" || kind == "server" {
				informativeErr = err
			}
			t.markPoolFailure(idx, kind, err.Error())
			continue
		}
		return nil, err
	}
	if informativeErr != nil {
		return nil, informativeErr
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("Trae 所有账号都在冷却中")
	}
	return nil, lastErr
}

// chatOnce 单账号一次对话：优先 agent-v5（Trae CN 3.4.44 官方主对话），
// 仅当 v5 端点/模型不可用（404 / 5900000）时回退 agent-v3。
func (t *Trae) chatOnce(ctx context.Context, c *traeCredential, ident traeIdentity, req ChatRequest) ([]byte, string, error) {
	imageIDs, imgErr := t.traePrepareImages(ctx, c, ident, req.Messages)
	if imgErr != nil {
		return nil, "client", imgErr
	}
	outV5, kindV5, errV5 := t.chatV5(ctx, c, ident, req, imageIDs)
	if errV5 == nil {
		return outV5, "", nil
	}
	if kindV5 != "fallback" {
		return nil, kindV5, errV5
	}
	// v5 不可用 → 回退 agent-v3（兼容旧端点/旧账号）。
	body := TraeBuildAgentV3Body(req.Messages, req.Model, c.AccessToken, c.UserID, ident.DeviceID, ident.AppVersion, req.ReasoningEffort, time.Now(), imageIDs)
	plain, _ := json.Marshal(body)
	salt := make([]byte, 8)
	nonce := make([]byte, 12)
	_, _ = rand.Read(salt)
	_, _ = rand.Read(nonce)
	requestedAt := strconv.FormatInt(time.Now().Unix(), 10)
	encBody, pin, err := TraeEncryptAgentV3Body(string(plain), TraeAgentV3DefaultBaseKeyHex, salt, nonce, requestedAt)
	if err != nil {
		return nil, "client", err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, traeAgentV3Origin+traeAgentTaskPath, strings.NewReader(encBody))
	if err != nil {
		return nil, "client", err
	}
	traeApplyHeaders(httpReq, traeAgentV3Headers(c, ident, pin, requestedAt))
	resp, err := t.client.Do(httpReq)
	if err != nil {
		return nil, "server", fmt.Errorf("Trae 对话请求失败：%w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 400 {
		return nil, traeClassifyFailure(resp.StatusCode, string(raw)), fmt.Errorf("Trae 对话 HTTP %d：%s", resp.StatusCode, truncate(string(raw), 200))
	}
	res := TraeParseAgentV3SSE(string(raw))
	if res.Err != "" {
		return nil, traeClassifyFailure(200, res.Err), fmt.Errorf("Trae 上游错误：%s", res.Err)
	}
	msg := map[string]any{"role": "assistant", "content": res.Content}
	if res.Reasoning != "" {
		msg["reasoning_content"] = res.Reasoning
	}
	finish := res.FinishReason
	if finish == "" {
		finish = "stop"
	}
	out := map[string]any{
		"id": "chatcmpl-" + traeRandHex(12), "object": "chat.completion",
		"created": time.Now().Unix(), "model": req.Model,
		"choices": []map[string]any{{"index": 0, "message": msg, "finish_reason": finish}},
	}
	if res.Usage != nil {
		out["usage"] = res.Usage
	}
	b, err := json.Marshal(out)
	return b, "", err
}

// Quota 查用量（get_session_usage，只读）。
func (t *Trae) Quota(ctx context.Context) (map[string]any, error) {
	t.refreshActiveIfNeeded(ctx)
	return t.quotaWithCred(ctx, t.activeCred())
}

func (t *Trae) quotaWithCred(ctx context.Context, c *traeCredential) (map[string]any, error) {
	if c == nil {
		return nil, fmt.Errorf("Trae 未登录")
	}
	// 额度总览（照 DSH trae 插件 usage.ts）：POST /trae/api/v2/pay/web_user_ent_usage
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, traeCN.pay+"/trae/api/v2/pay/web_user_ent_usage", strings.NewReader(`{"require_usage":true}`))
	if err != nil {
		return nil, err
	}
	traeApplyHeaders(req, traeAuthedHeaders(c))
	resp, err := t.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("Trae 用量 HTTP %d：%s", resp.StatusCode, truncate(string(raw), 160))
	}
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil {
		return nil, fmt.Errorf("Trae 用量响应非 JSON")
	}
	// 映射成宿主可展示的额度字段（total/used/left/expiring）；原始响应放 raw。
	out := map[string]any{"raw": doc}
	usage := traeRecord(doc["usage_summary"])
	var total, used, left float64
	hasTotal, hasUsed, hasLeft := false, false, false
	if usage != nil {
		if f, ok := traeFinite(usage["total_amount"]); ok {
			total, hasTotal = f, true
		}
		if f, ok := traeFinite(usage["consumed_amount"]); ok {
			used, hasUsed = f, true
		}
	}
	if !hasTotal {
		if f, ok := traeFinite(doc["total_quota"]); ok {
			total, hasTotal = f, true
		}
	}
	if f, ok := traeFinite(doc["total_balance"]); ok {
		left, hasLeft = f, true
	}
	if !hasLeft && hasTotal && hasUsed {
		left, hasLeft = total-used, true
	}
	if hasTotal {
		out["total"] = total
	}
	if hasUsed {
		out["used"] = used
	}
	if hasLeft {
		out["left"] = left
	}
	if arr, ok := doc["credit_category_summaries"].([]any); ok {
		for _, it := range arr {
			cm := traeRecord(it)
			if cm == nil {
				continue
			}
			amt, okA := traeFinite(cm["earliest_expiring_credits"])
			ms, okM := traeFinite(cm["earliest_expire_time_ms"])
			if okA && amt > 0 && okM && ms > 0 {
				exp := map[string]any{"amount": amt}
				loc, _ := time.LoadLocation("Asia/Shanghai")
				if loc == nil {
					loc = time.UTC
				}
				exp["expiresAt"] = time.UnixMilli(int64(ms)).In(loc).Format(time.RFC3339)
				out["expiring"] = exp
				break
			}
		}
	}
	return out, nil
}

// Checkin 每日签到（status→claim，pay 域，带 x-device-id）。
func (t *Trae) Checkin(ctx context.Context) (map[string]any, error) {
	t.refreshActiveIfNeeded(ctx)
	return t.checkinWithCred(ctx, t.activeCred())
}

// credAt 返回指定下标账号的当前指针（不存在返回 nil）。
func (t *Trae) credAt(idx int) *traeCredential {
	t.mu.RLock()
	defer t.mu.RUnlock()
	if idx < 0 || idx >= len(t.creds) {
		return nil
	}
	cp := *t.creds[idx]
	return &cp
}

// SetActiveAccount 手动切换 Trae 当前活跃账号（accountID 形如 trae-0，也接受 userId/账号名）。
func (t *Trae) SetActiveAccount(accountID string) error {
	accountID = strings.TrimSpace(accountID)
	if accountID == "" {
		return fmt.Errorf("账号 id 不能为空")
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	idx := -1
	if strings.HasPrefix(accountID, "trae-") {
		if n, err := strconv.Atoi(strings.TrimPrefix(accountID, "trae-")); err == nil {
			idx = n
		}
	}
	if idx < 0 || idx >= len(t.creds) {
		idx = -1
		for i, c := range t.creds {
			if c != nil && (c.UserID == accountID || c.AccountName == accountID) {
				idx = i
				break
			}
		}
	}
	if idx < 0 || idx >= len(t.creds) {
		return fmt.Errorf("没有 Trae 账号 %s", accountID)
	}
	t.pickIdx = idx
	return nil
}

func (t *Trae) checkinWithCred(ctx context.Context, c *traeCredential) (map[string]any, error) {
	if c == nil {
		return nil, fmt.Errorf("Trae 未登录")
	}
	t.mu.RLock()
	deviceID := t.ident.DeviceID
	t.mu.RUnlock()
	post := func(path string) (map[string]any, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, traeCN.pay+path, strings.NewReader("{}"))
		if err != nil {
			return nil, err
		}
		h := traeAuthedHeaders(c)
		if deviceID != "" {
			h["x-device-id"] = deviceID
		}
		traeApplyHeaders(req, h)
		resp, err := t.client.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		if resp.StatusCode >= 400 {
			return nil, fmt.Errorf("Trae 签到 HTTP %d：%s", resp.StatusCode, truncate(string(raw), 160))
		}
		var doc map[string]any
		if json.Unmarshal(raw, &doc) != nil {
			return nil, fmt.Errorf("Trae 签到响应非 JSON")
		}
		return doc, nil
	}
	status, err := post("/trae/api/v2/ug/checkin_credits/status")
	if err != nil {
		return nil, err
	}
	if status["checked_in"] == true || status["did_checked_in"] == true {
		return map[string]any{"state": "already", "message": "今天已经签到过了", "rewards": status}, nil
	}
	claim, err := post("/trae/api/v2/ug/checkin_credits/claim")
	if err != nil {
		return nil, err
	}
	code, _ := claim["code"].(float64)
	if code == 0 {
		return map[string]any{"state": "done", "message": "签到成功", "rewards": claim}, nil
	}
	return map[string]any{"state": "failed", "message": traeStr(claim["message"]), "code": code, "rewards": claim}, nil
}

func (t *Trae) QuotaAccount(ctx context.Context, accountID string) (map[string]any, error) {
	return t.quotaWithCred(ctx, t.credByAccountID(accountID))
}

func (t *Trae) CheckinAccount(ctx context.Context, accountID string) (map[string]any, error) {
	return t.checkinWithCred(ctx, t.credByAccountID(accountID))
}

// credByAccountID 按 ListAccounts 的 id（trae-<下标>）取对应凭据；解析失败退回活跃账号。
func (t *Trae) credByAccountID(accountID string) *traeCredential {
	t.mu.RLock()
	defer t.mu.RUnlock()
	if len(t.creds) == 0 {
		return nil
	}
	var idx int
	if _, err := fmt.Sscanf(accountID, "trae-%d", &idx); err == nil && idx >= 0 && idx < len(t.creds) {
		cp := *t.creds[idx]
		return &cp
	}
	cp := *t.creds[t.pickIdx%len(t.creds)]
	return &cp
}

// ---- 生图（照 image-tool.ts：tool_text_to_image → get_resource_url → 下载） ----

var traeImageSizePresets = []string{"2k", "3k", "4k", "square", "square_hd", "landscape", "portrait"}

// traeImageSizeValid 尺寸需为预设或 宽x高 且总像素 ∈ [3686400,16777216]。
func traeImageSizeValid(size string) bool {
	for _, p := range traeImageSizePresets {
		if size == p {
			return true
		}
	}
	var w, h int
	if _, err := fmt.Sscanf(size, "%dx%d", &w, &h); err != nil {
		return false
	}
	pixels := w * h
	return pixels >= 3686400 && pixels <= 16777216
}

// traeModelDetailHeaders 生图/取图用的头（照 buildTraeHeaders profile:model-detail）。
func traeModelDetailHeaders(c *traeCredential, id traeIdentity) map[string]string {
	requestID := traeRandHex(16)
	traceID := requestID[:32]
	version := id.AppVersion
	if version == "" {
		version = "3.4.38"
	}
	h := map[string]string{
		"Authorization":        "Cloud-IDE-JWT " + c.AccessToken,
		"X-Ide-Token":          c.AccessToken,
		"x-plugin-channel":     "icube-ai",
		"User-Agent":           "Trae/" + version,
		"x-app-id":             "6eefa01c-1036-4c7e-9ca5-d891f63bfcd8",
		"x-app-version-code":   id.BuildVersion,
		"x-ide-version-code":   id.BuildVersion,
		"x-custom-trace-id":    traceID,
		"x-flow-traceparent":   "04-" + traceID + "-" + traceID[:16] + "-01",
		"request-traffic-type": "prod",
		"Content-Type":         "application/json",
		"Accept":               "application/json",
	}
	for k, v := range traeIdentityHeaders(id) {
		h[k] = v
	}
	return h
}

// GenerateImage 文生图：生成拿 uri → 解析签名地址 → 下载字节。按张扣积分，失败不重试。
func (t *Trae) GenerateImage(ctx context.Context, req ImageRequest) (map[string]any, error) {
	c := t.activeCred()
	if c == nil {
		return nil, fmt.Errorf("Trae 未登录")
	}
	t.mu.RLock()
	ident := t.ident
	t.mu.RUnlock()
	prompt := strings.TrimSpace(req.Prompt)
	if prompt == "" {
		return nil, fmt.Errorf("Trae 生图：prompt 不能为空")
	}
	body := map[string]any{"prompt": prompt}
	if size := strings.ToLower(strings.TrimSpace(req.Size)); size != "" {
		if !traeImageSizeValid(size) {
			return nil, fmt.Errorf("Trae 生图：尺寸 %q 不被接受（需 宽x高 总像素∈[3686400,16777216] 或预设 2k/3k/4k 等）", size)
		}
		body["image_size"] = size
	}
	post := func(path string, payload map[string]any) (map[string]any, int, error) {
		b, _ := json.Marshal(payload)
		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, traeCN.chat+path, bytes.NewReader(b))
		if err != nil {
			return nil, 0, err
		}
		traeApplyHeaders(httpReq, traeModelDetailHeaders(c, ident))
		resp, err := t.client.Do(httpReq)
		if err != nil {
			return nil, 0, err
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		var doc map[string]any
		_ = json.Unmarshal(raw, &doc)
		return doc, resp.StatusCode, nil
	}
	// 1) 生成
	gen, status, err := post("/api/ide/v1/tool_text_to_image", body)
	if err != nil {
		return nil, fmt.Errorf("Trae 生图请求失败：%w", err)
	}
	if status >= 400 {
		return nil, fmt.Errorf("Trae 生图 HTTP %d：%s", status, truncate(traeStr(gen["message"]), 160))
	}
	uri := traeStr(gen["uri"])
	if uri == "" {
		return nil, fmt.Errorf("Trae 生图失败：%s", truncate(traeStr(gen["message"]), 160))
	}
	// 2) 解析签名地址（零成本，不再生成）
	res, status, err := post("/api/ide/v1/get_resource_url", map[string]any{"uri_list": []string{uri}})
	if err != nil {
		return nil, fmt.Errorf("Trae 取图解析失败：%w", err)
	}
	urlMap, _ := res["url_map"].(map[string]any)
	signed := traeStr(urlMap[uri])
	if status >= 400 || signed == "" {
		return nil, fmt.Errorf("Trae 图已生成但取图地址解析失败（HTTP %d）", status)
	}
	// 3) 下载字节
	dlReq, err := http.NewRequestWithContext(ctx, http.MethodGet, signed, nil)
	if err != nil {
		return nil, err
	}
	dlResp, err := t.client.Do(dlReq)
	if err != nil {
		return nil, fmt.Errorf("Trae 图已生成但下载失败：%w", err)
	}
	defer dlResp.Body.Close()
	imgBytes, _ := io.ReadAll(dlResp.Body)
	if dlResp.StatusCode >= 400 || len(imgBytes) == 0 {
		return nil, fmt.Errorf("Trae 图已生成但下载 HTTP %d", dlResp.StatusCode)
	}
	entry := map[string]any{"url": signed}
	if req.ResponseFormat == "b64_json" {
		entry["b64_json"] = base64.StdEncoding.EncodeToString(imgBytes)
	}
	return map[string]any{"created": time.Now().Unix(), "data": []map[string]any{entry}}, nil
}
