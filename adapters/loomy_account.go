package adapters

// 账号服务客户端 —— 照抄 loomy2api/account.py 的 AccountClient。
// 用途：手机号+密码（或短信）登录换取 session；session 过期时自动续期。

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// loomyIdentity 是账号的设备身份（首次登录生成，之后固定复用，让账号始终像同一台设备）。
type loomyIdentity struct {
	DeviceID string `json:"devid"`
	UA       string `json:"ua"`
	ModelID  string `json:"modelid"`
	Version  string `json:"version"`
}

func newLoomyIdentity() loomyIdentity {
	return loomyIdentity{
		DeviceID: "web-" + randomHex(8),
		UA:       loomyClientUA,
		ModelID:  loomyWebModel,
		Version:  loomyClientVer,
	}
}

// loomyAccountClient 说账号服务的语言。
type loomyAccountClient struct {
	keyID     string
	keySecret string
	base      string
	identity  loomyIdentity
	client    *http.Client
}

func newLoomyAccountClient(ident loomyIdentity) *loomyAccountClient {
	if ident.DeviceID == "" {
		ident = newLoomyIdentity()
	}
	return &loomyAccountClient{
		keyID: loomyKeyID, keySecret: loomyKeySecret, base: loomyAccountBase,
		identity: ident, client: &http.Client{Timeout: 30 * time.Second},
	}
}

// baseBody 是每个账号服务请求都带的 base 字段。
func (c *loomyAccountClient) baseBody() map[string]any {
	return map[string]any{
		"appid":   loomyAppID,
		"modelid": c.identity.ModelID,
		"version": c.identity.Version,
		"devid":   c.identity.DeviceID,
		"ua":      c.identity.UA,
		"traceid": randomHex(16), // 真客户端每次请求都重新生成
	}
}

// call 发一次账号服务请求：签名 → POST → 解析 code。
func (c *loomyAccountClient) call(ctx context.Context, path string, body map[string]any) (map[string]any, error) {
	var raw string
	if body != nil {
		b, _ := json.Marshal(body)
		raw = string(b)
	}
	headers := loomyBuildHeaders(c.keyID, c.keySecret, "POST", path, raw)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.base, "/")+path,
		bytes.NewReader([]byte(raw)))
	if err != nil {
		return nil, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("账号服务不可达：%w", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)

	var payload map[string]any
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil, fmt.Errorf("账号服务返回 HTTP %d：%s", resp.StatusCode, truncate(string(data), 200))
	}
	// code 非 000000 即业务错误
	code := fmt.Sprint(payload["code"])
	if code == "<nil>" || code == "" {
		code = fmt.Sprint(payload["errorCode"])
	}
	if code != "" && code != "<nil>" && code != "000000" {
		msg := payload["desc"]
		if msg == nil {
			msg = payload["message"]
		}
		return nil, fmt.Errorf("%s 失败：%v（code %s）", path, msg, code)
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("%s HTTP %d：%s", path, resp.StatusCode, truncate(string(data), 200))
	}
	return payload, nil
}

// getPublicKey 取服务端下发的 RSA 公钥（无副作用，适合先探活）。
func (c *loomyAccountClient) getPublicKey(ctx context.Context) (pukey, rcode string, err error) {
	p, err := c.call(ctx, "/login/account/getPuKey", map[string]any{"base": c.baseBody()})
	if err != nil {
		return "", "", err
	}
	d, _ := p["data"].(map[string]any)
	if d == nil {
		return "", "", fmt.Errorf("getPuKey 没有返回 data")
	}
	pukey = fmt.Sprint(d["pukey"])
	rcode = fmt.Sprint(d["rcode"])
	if pukey == "" || pukey == "<nil>" {
		return "", "", fmt.Errorf("getPuKey 没有返回公钥")
	}
	return pukey, rcode, nil
}

// loginResult 是登录成功后的三件套。
type loginResult struct {
	Session string
	UserID  string
	Phone   string
}

// loginByPassword 密码登录（RSA 加密密码后提交）。
func (c *loomyAccountClient) loginByPassword(ctx context.Context, loginid, password string) (loginResult, error) {
	pukey, rcode, err := c.getPublicKey(ctx)
	if err != nil {
		return loginResult{}, err
	}
	enc, err := loomyRSAEncrypt(pukey, password)
	if err != nil {
		return loginResult{}, err
	}
	p, err := c.call(ctx, "/login/account/byPwd", map[string]any{
		"base": c.baseBody(),
		"param": map[string]any{
			"loginid":  loginid,
			"password": enc,
			"rcode":    rcode,
			"type":     1,
			"expire":   loomySessionExpire,
		},
	})
	if err != nil {
		return loginResult{}, err
	}
	return extractLoomySession(p)
}

// sendSmsCode 发短信验证码。
func (c *loomyAccountClient) sendSmsCode(ctx context.Context, phone string) (map[string]any, error) {
	return c.call(ctx, "/login/phone/sendMsgCode", map[string]any{
		"base":  c.baseBody(),
		"param": map[string]any{"ccode": "86", "phone": phone, "expire": 300},
	})
}

// loginBySms 短信验证码登录。
func (c *loomyAccountClient) loginBySms(ctx context.Context, phone, code, msgid string) (loginResult, error) {
	p, err := c.call(ctx, "/login/phone/checkCode", map[string]any{
		"base": c.baseBody(),
		"param": map[string]any{
			"ccode": "86", "phone": phone, "mcode": code, "msgid": msgid,
			"expire": loomySessionExpire,
		},
	})
	if err != nil {
		return loginResult{}, err
	}
	return extractLoomySession(p)
}

// queryBaseInfo 用 session 查用户信息（也能当"session 还有效吗"的探针）。
func (c *loomyAccountClient) queryBaseInfo(ctx context.Context, session string) (map[string]any, error) {
	return c.call(ctx, "/userinfo/query/baseInfo", map[string]any{
		"base":  c.baseBody(),
		"param": map[string]any{"session": session},
	})
}

// logout 注销 session。
func (c *loomyAccountClient) logout(ctx context.Context, session string) (map[string]any, error) {
	return c.call(ctx, "/login/account/logout", map[string]any{
		"base":  c.baseBody(),
		"param": map[string]any{"session": session},
	})
}

// extractLoomySession 从登录回包里挖出 session/userid/phone（服务端结构不完全一致）。
func extractLoomySession(payload map[string]any) (loginResult, error) {
	node, _ := payload["data"].(map[string]any)
	if node == nil {
		node = payload
	}
	session := fmt.Sprint(node["session"])
	if session == "" || session == "<nil>" {
		return loginResult{}, fmt.Errorf("登录成功但没返回 session")
	}
	userid := fmt.Sprint(node["userid"])
	if userid == "<nil>" || userid == "" {
		userid = fmt.Sprint(node["userId"])
	}
	phone := fmt.Sprint(node["phone"])
	if phone == "<nil>" || phone == "" {
		phone = fmt.Sprint(node["loginid"])
	}
	return loginResult{Session: session, UserID: userid, Phone: phone}, nil
}

// randomHex 生成 n 字节的 hex（traceid / devid 用）。
func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = readRand(b)
	const hexc = "0123456789abcdef"
	out := make([]byte, n*2)
	for i, v := range b {
		out[i*2] = hexc[v>>4]
		out[i*2+1] = hexc[v&0x0f]
	}
	return string(out)
}
