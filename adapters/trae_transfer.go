package adapters

// Trae 账号转移文件（与 DSH dsh-connect-trae 的批量导出/导入格式兼容）：
//   JSON 数组，每项是账号记录：access_token / refresh_token / uid / nickname /
//   domain / expiresAt / auth_raw{auth:{...}, account:{...}}。
// hub 的导出只导出 CN 区域的 Trae 账号（hub Trae 桥目前只接 CN）；导入会校验区域，
// 其它区域的记录计入 skipped，不会混入 CN 账号池。

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

func (t *Trae) ExportAccounts(ids []string) ([]map[string]any, error) {
	want := map[string]bool{}
	for _, id := range ids {
		if s := strings.TrimSpace(id); s != "" {
			want[s] = true
		}
	}
	if len(want) == 0 {
		return nil, fmt.Errorf("请指定要导出的账号 id（如 trae-0）")
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	out := []map[string]any{}
	for i, c := range t.creds {
		if c == nil {
			continue
		}
		if !want[fmt.Sprintf("trae-%d", i)] && !want[c.UserID] && !want[c.AccountName] {
			continue
		}
		out = append(out, traeTransferRecordOf(c))
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("没有匹配的 Trae 账号")
	}
	return out, nil
}

func traeTransferRecordOf(c *traeCredential) map[string]any {
	region := c.UserRegion
	if region == "" {
		region = "cn"
	}
	auth := map[string]any{"accessToken": c.AccessToken, "host": c.Host, "userRegion": region}
	if c.RefreshToken != "" {
		auth["refreshToken"] = c.RefreshToken
	}
	if c.ExpiresAtMs > 0 {
		auth["expiresAt"] = c.ExpiresAtMs / 1000
	}
	if c.RefreshExpiresMs > 0 {
		auth["refreshExpiresAt"] = c.RefreshExpiresMs / 1000
	}
	account := map[string]any{"userId": c.UserID}
	if c.AccountName != "" {
		account["username"] = c.AccountName
	}
	if c.Edition != "" {
		account["edition"] = c.Edition
	}
	rec := map[string]any{
		"access_token": c.AccessToken, "uid": c.UserID,
		"auth_raw": map[string]any{"auth": auth, "account": account},
	}
	if c.RefreshToken != "" {
		rec["refresh_token"] = c.RefreshToken
	}
	if c.AccountName != "" {
		rec["nickname"] = c.AccountName
	}
	if c.Host != "" {
		rec["domain"] = c.Host
	}
	if c.ExpiresAtMs > 0 {
		rec["expiresAt"] = c.ExpiresAtMs
	}
	if c.RefreshExpiresMs > 0 {
		rec["refreshExpiresAt"] = c.RefreshExpiresMs
	}
	return rec
}

// traeParseTransferFile 接收数组、{accounts:[...]} 或 {text:"<数组>"} 三种形态。
func traeParseTransferFile(data []byte) ([]map[string]any, error) {
	return traeParseTransferFileDepth(data, 0)
}

func traeParseTransferFileDepth(data []byte, depth int) ([]map[string]any, error) {
	if depth > 3 {
		return nil, fmt.Errorf("账号转移文件嵌套过深")
	}
	data = bytes.TrimSpace(data)
	if len(data) == 0 {
		return nil, fmt.Errorf("账号转移文件为空")
	}
	var arr []map[string]any
	if err := json.Unmarshal(data, &arr); err == nil {
		return arr, nil
	}
	var wrap struct {
		Accounts []map[string]any `json:"accounts"`
		Text     string           `json:"text"`
	}
	if err := json.Unmarshal(data, &wrap); err == nil {
		if strings.TrimSpace(wrap.Text) != "" {
			return traeParseTransferFileDepth([]byte(wrap.Text), depth+1)
		}
		if wrap.Accounts != nil {
			return wrap.Accounts, nil
		}
	}
	return nil, fmt.Errorf("账号转移文件格式不对：需要 JSON 数组（或 {accounts:[...]} / {text:\"<数组>\"}）")
}

func traeNestedMap(v any) map[string]any {
	switch t := v.(type) {
	case map[string]any:
		return t
	case string:
		s := strings.TrimSpace(t)
		if strings.HasPrefix(s, "{") {
			var m map[string]any
			if json.Unmarshal([]byte(s), &m) == nil {
				return m
			}
		}
	}
	return nil
}

func traeFirstStringField(vs ...any) string {
	for _, v := range vs {
		if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

func traeRegionFromAny(v any) string {
	switch t := v.(type) {
	case string:
		return traeRegionOfUserRegion(t)
	case map[string]any:
		return traeRegionOfUserRegion(t)
	}
	return ""
}

// traeTransferCredential 把一条转移记录解析成凭据；缺 token 返回 nil。
func traeTransferCredential(rec map[string]any) *traeCredential {
	root := traeNestedMap(rec["auth_raw"])
	auth, account := map[string]any{}, map[string]any{}
	if root != nil {
		if a := traeNestedMap(root["auth"]); a != nil {
			auth = a
		}
		if a := traeNestedMap(root["account"]); a != nil {
			account = a
		}
	}
	if len(auth) == 0 {
		// 有些文件直接把 auth 字段平铺在记录里
		auth = rec
	}
	access := traeFirstStringField(rec["access_token"], rec["accessToken"], auth["accessToken"], auth["token"], rec["token"])
	if access == "" {
		return nil
	}
	refresh := traeFirstStringField(rec["refresh_token"], rec["refreshToken"], auth["refreshToken"])
	uid := traeFirstStringField(rec["uid"], rec["userId"], account["userId"], auth["userId"], root["userId"])
	name := traeFirstStringField(rec["nickname"], rec["accountName"], account["username"], root["username"])
	host := traeFirstStringField(rec["domain"], rec["host"], auth["host"])
	edition := traeFirstStringField(account["edition"], rec["edition"], auth["edition"])
	expires := traeExpiryMs(rec["expiresAt"])
	if expires == 0 {
		expires = traeExpiryMs(auth["expiresAt"])
	}
	refreshExpires := traeExpiryMs(rec["refreshExpiresAt"])
	if refreshExpires == 0 {
		refreshExpires = traeExpiryMs(auth["refreshExpiresAt"])
	}
	region := ""
	for _, v := range []any{rec["userRegion"], auth["userRegion"], root["userRegion"], rec["region"]} {
		if r := traeRegionFromAny(v); r != "" {
			region = r
			break
		}
	}
	c := &traeCredential{
		AccessToken: access, RefreshToken: refresh, UserID: uid, AccountName: name,
		Host: host, UserRegion: region, ExpiresAtMs: expires, RefreshExpiresMs: refreshExpires,
		Edition: edition,
	}
	if c.UserRegion == "" {
		c.UserRegion = traeTransferRegion(c)
	}
	if c.Edition == "" {
		switch c.UserRegion {
		case "ai":
			c.Edition = "sg"
		case "us":
			c.Edition = "us"
		default:
			c.Edition = "cn"
		}
	}
	return c
}

// traeTransferRegion 判定记录的区域；无法确定时返回空（导入会跳过，不默认归到 CN）。
func traeTransferRegion(c *traeCredential) string {
	if c == nil {
		return ""
	}
	if c.UserRegion != "" {
		return c.UserRegion
	}
	h := strings.ToLower(c.Host)
	switch {
	case strings.Contains(h, "traeapi.us") || strings.Contains(h, ".us"):
		return "us"
	case strings.Contains(h, "trae.ai") || strings.Contains(h, "growsg"):
		return "ai"
	case strings.Contains(h, "trae.cn") || strings.Contains(h, "mchost.guru"):
		return "cn"
	}
	switch c.Edition {
	case "sg", "solo-sg":
		return "ai"
	case "us":
		return "us"
	case "cn", "solo":
		return "cn"
	}
	return ""
}

func (t *Trae) ImportAccounts(data []byte) (map[string]any, error) {
	records, err := traeParseTransferFile(data)
	if err != nil {
		return nil, err
	}
	var incoming []*traeCredential
	skipped := 0
	for _, rec := range records {
		c := traeTransferCredential(rec)
		if c == nil {
			skipped++
			continue
		}
		region := traeTransferRegion(c)
		if region != "cn" {
			skipped++ // hub Trae 桥只接 CN 区域凭据，避免跨区误用
			continue
		}
		c.UserRegion = "cn"
		if c.Edition == "" {
			c.Edition = "cn"
		}
		if c.Host == "" {
			c.Host = "https://api.trae.cn"
		}
		c.SourcePath = "import"
		incoming = append(incoming, c)
	}
	t.refreshMu.Lock()
	defer t.refreshMu.Unlock()
	t.mu.RLock()
	existing := make([]*traeCredential, len(t.creds))
	copy(existing, t.creds)
	t.mu.RUnlock()
	merged := traeMergeCredentialLists(existing, incoming)
	t.mu.Lock()
	t.creds = merged
	if t.pickIdx >= len(merged) {
		t.pickIdx = 0
	}
	t.mu.Unlock()
	t.saveOwnPool(merged)
	if len(incoming) > 0 {
		t.set(true, "")
	}
	return map[string]any{"imported": len(incoming), "skipped": skipped, "total": len(merged)}, nil
}
