package adapters

// Trae token 刷新（照 DSH dsh-connect-trae 的 ExchangeToken 实现）：
//   - 当前契约：POST /trae/api/v3/oauth/ExchangeToken，必须带设备 RSA 签名的 DeviceProof；
//   - 回退契约：POST /cloudide/api/v3/trae/oauth/ExchangeToken，只需 ClientID/RefreshToken/UserID；
//   - 成功后的凭据写入 hub 自己的 trae-auth-pool.json（不依赖 DSH 插件，也不改 Trae 客户端文件）。

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

const traeLegacyExchangePath = "/cloudide/api/v3/trae/oauth/ExchangeToken"

type traeRefreshContract struct {
	Path         string
	ClientID     string
	PlatformCode string
}

func traeRefreshContractFor(edition string) traeRefreshContract {
	switch edition {
	case "solo", "solo-sg":
		return traeRefreshContract{Path: "/trae/api/v3/oauth/ExchangeToken", ClientID: "en1oxy7wnw8j9n", PlatformCode: "SOLO_PC"}
	default:
		return traeRefreshContract{Path: "/trae/api/v3/oauth/ExchangeToken", ClientID: "ono9krqynydwx5", PlatformCode: "IDE_PC"}
	}
}

func traeRefreshHostFor(c *traeCredential) string {
	if h := strings.TrimSpace(c.Host); h != "" {
		return strings.TrimRight(h, "/")
	}
	return "https://api.trae.cn"
}

func traeParsePrivateKeyPEM(pemText string) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode([]byte(pemText))
	if block == nil {
		return nil, fmt.Errorf("设备私钥不是 PEM")
	}
	if k, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return k, nil
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	rk, ok := k.(*rsa.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("设备私钥不是 RSA")
	}
	return rk, nil
}

func traeRefreshDeviceProof(privateKeyPEM, path, clientID, refreshToken string) (signature string, timestamp int64, nonce string, err error) {
	key, err := traeParsePrivateKeyPEM(privateKeyPEM)
	if err != nil {
		return "", 0, "", err
	}
	timestamp = time.Now().Unix()
	nb := make([]byte, 16)
	if _, err := rand.Read(nb); err != nil {
		return "", 0, "", err
	}
	nonce = hex.EncodeToString(nb)
	// 官方客户端签的字符串以 NEWLINE 连接；空格连接会被 20403 Token device not match。
	message := "POST\n" + path + "\n" + clientID + "\n" + refreshToken + "\n" +
		strconv.FormatInt(timestamp, 10) + "\n" + nonce
	digest := sha256.Sum256([]byte(message))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		return "", 0, "", err
	}
	return base64.StdEncoding.EncodeToString(sig), timestamp, nonce, nil
}

func traeExpiryMs(v any) int64 {
	switch t := v.(type) {
	case float64:
		if t > 1e11 {
			return int64(t)
		}
		if t > 1e9 {
			return int64(t * 1000)
		}
	case string:
		s := strings.TrimSpace(t)
		if s == "" {
			return 0
		}
		if n, err := strconv.ParseFloat(s, 64); err == nil {
			return traeExpiryMs(n)
		}
		for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04:05", "2006-01-02T15:04:05Z07:00"} {
			if ts, err := time.Parse(layout, s); err == nil {
				return ts.UnixMilli()
			}
		}
	}
	return 0
}

type traeRefreshResult struct {
	AccessToken        string
	RefreshToken       string
	ExpiresAtMs        int64
	RefreshExpiresAtMs int64
}

func traeRefreshPOST(ctx context.Context, client *http.Client, url string, body any) (traeRefreshResult, error) {
	b, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(b))
	if err != nil {
		return traeRefreshResult{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return traeRefreshResult{}, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return traeRefreshResult{}, fmt.Errorf("HTTP %d：%s", resp.StatusCode, truncate(string(raw), 200))
	}
	var doc struct {
		Result struct {
			Token         string `json:"Token"`
			TokenExpireAt any    `json:"TokenExpireAt"`
			RefreshToken  string `json:"RefreshToken"`
			RefreshExpiry any    `json:"RefreshExpireAt"`
		} `json:"Result"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return traeRefreshResult{}, fmt.Errorf("响应不是 JSON：%s", truncate(string(raw), 160))
	}
	if strings.TrimSpace(doc.Result.Token) == "" {
		return traeRefreshResult{}, fmt.Errorf("响应没有 Token")
	}
	return traeRefreshResult{
		AccessToken: doc.Result.Token, RefreshToken: doc.Result.RefreshToken,
		ExpiresAtMs: traeExpiryMs(doc.Result.TokenExpireAt), RefreshExpiresAtMs: traeExpiryMs(doc.Result.RefreshExpiry),
	}, nil
}

func traeRefreshDeviceInfo(ident traeIdentity, platformCode, appVersion string) map[string]any {
	hostname, _ := os.Hostname()
	username := os.Getenv("USERNAME")
	if username == "" {
		username = os.Getenv("USER")
	}
	info := map[string]any{
		"DeviceID": ident.DeviceID, "MachineID": ident.MachineID, "PlatformCode": platformCode,
		"DeviceType": "PC", "DeviceCPU": traeDeviceCPU(), "OSInfo": "windows",
		"OSVersion": "windows " + hostname,
	}
	if username != "" {
		info["DeviceName"] = username
	}
	if appVersion != "" {
		info["ClientVersion"] = appVersion
	}
	if ident.DeviceKeyPublicPEM != "" {
		info["DevicePublicKey"] = ident.DeviceKeyPublicPEM
	}
	return info
}

func traeCredentialNeedsRefresh(c *traeCredential) bool {
	if c == nil || c.RefreshToken == "" {
		return false
	}
	if c.AccessToken == "" {
		return true
	}
	if c.ExpiresAtMs <= 0 {
		return false
	}
	return c.ExpiresAtMs <= time.Now().Add(2*time.Minute).UnixMilli()
}

func (t *Trae) applyRefreshedCredential(idx int, res traeRefreshResult) {
	t.mu.Lock()
	if idx >= 0 && idx < len(t.creds) && t.creds[idx] != nil {
		cur := t.creds[idx]
		cur.AccessToken = res.AccessToken
		if res.RefreshToken != "" {
			cur.RefreshToken = res.RefreshToken
		}
		if res.ExpiresAtMs > 0 {
			cur.ExpiresAtMs = res.ExpiresAtMs
		}
		if res.RefreshExpiresAtMs > 0 {
			cur.RefreshExpiresMs = res.RefreshExpiresAtMs
		}
	}
	creds := append([]*traeCredential(nil), t.creds...)
	t.mu.Unlock()
	t.saveOwnPool(creds)
}

// refreshCredential 刷新指定下标账号的 access token（当前契约优先，失败回退旧契约）。
func (t *Trae) refreshCredential(ctx context.Context, idx int) error {
	return t.refreshCredentialSeen(ctx, idx, "")
}

// refreshCredentialSeen 带「看到的旧 access token」做单飞去重：
// 并发请求都拿着同一个旧 token 来刷新时，只有第一个真的发 ExchangeToken，
// 后面的等锁后发现 token 已被换新就直接返回（避免 refresh token 被并发重复消费）。
func (t *Trae) refreshCredentialSeen(ctx context.Context, idx int, seenToken string) error {
	t.refreshMu.Lock()
	defer t.refreshMu.Unlock()
	t.mu.RLock()
	if idx < 0 || idx >= len(t.creds) || t.creds[idx] == nil {
		t.mu.RUnlock()
		return fmt.Errorf("Trae 账号下标非法")
	}
	c := *t.creds[idx]
	ident := t.ident
	t.mu.RUnlock()
	if seenToken != "" && c.AccessToken != seenToken {
		return nil // 别的请求已经刷新过了
	}
	if strings.TrimSpace(c.RefreshToken) == "" {
		return fmt.Errorf("Trae 账号缺少 refreshToken，请在客户端重新登录")
	}
	contract := traeRefreshContractFor(c.Edition)
	host := traeRefreshHostFor(&c)
	var errs []string
	if strings.TrimSpace(ident.DeviceKeyPrivatePEM) != "" {
		sig, ts, nonce, err := traeRefreshDeviceProof(ident.DeviceKeyPrivatePEM, contract.Path, contract.ClientID, c.RefreshToken)
		if err != nil {
			errs = append(errs, "current 签名失败："+err.Error())
		} else {
			body := map[string]any{
				"ClientID": contract.ClientID, "ClientSecret": "", "RefreshToken": c.RefreshToken,
				"DeviceInfo":  traeRefreshDeviceInfo(ident, contract.PlatformCode, ident.AppVersion),
				"DeviceProof": map[string]any{"Signature": sig, "Timestamp": ts, "Nonce": nonce},
			}
			if ident.AppVersion != "" {
				body["IDEVersion"] = ident.AppVersion
			}
			rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			res, err := traeRefreshPOST(rctx, t.client, host+contract.Path, body)
			cancel()
			if err == nil {
				t.applyRefreshedCredential(idx, res)
				return nil
			}
			errs = append(errs, "current："+err.Error())
		}
	} else {
		errs = append(errs, "current：登录态里没有设备私钥")
	}
	lctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	res, err := traeRefreshPOST(lctx, t.client, host+traeLegacyExchangePath, map[string]any{
		"ClientID": contract.ClientID, "ClientSecret": "-", "RefreshToken": c.RefreshToken, "UserID": c.UserID,
	})
	cancel()
	if err == nil {
		t.applyRefreshedCredential(idx, res)
		return nil
	}
	errs = append(errs, "legacy："+err.Error())
	return fmt.Errorf("Trae token 刷新失败（%s）", strings.Join(errs, "；"))
}

// ensureCredentialFresh 在过期前（2 分钟）尝试刷新一次，返回最新的凭据指针。
func (t *Trae) ensureCredentialFresh(ctx context.Context, idx int) *traeCredential {
	t.mu.RLock()
	if idx < 0 || idx >= len(t.creds) {
		t.mu.RUnlock()
		return nil
	}
	snapshot := *t.creds[idx]
	t.mu.RUnlock()
	if traeCredentialNeedsRefresh(&snapshot) {
		_ = t.refreshCredentialSeen(ctx, idx, snapshot.AccessToken)
	}
	t.mu.RLock()
	c := t.creds[idx]
	t.mu.RUnlock()
	if c == nil {
		return nil
	}
	cp := *c
	return &cp
}

// refreshActiveIfNeeded 在 Models/Quota/Checkin 等入口前刷新当前活跃账号的 token（若将过期）。
func (t *Trae) refreshActiveIfNeeded(ctx context.Context) {
	t.mu.RLock()
	n, idx := len(t.creds), t.pickIdx
	var c *traeCredential
	if n > 0 {
		c = t.creds[idx%n]
	}
	t.mu.RUnlock()
	if traeCredentialNeedsRefresh(c) {
		_ = t.refreshCredentialSeen(ctx, idx%n, c.AccessToken)
	}
}
