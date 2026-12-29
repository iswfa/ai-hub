package adapters

// Trae 自己的账号池（替代 DSH 插件的账号池）：hub 不再依赖 DSH 的
// ~/.dsh/.trae-auth.cn.json；凭据来源是 Trae 桌面客户端各 edition 的 storage.json，
// 以及 hub 自己的 <dataDir>/trae-auth-pool.json（刷新后的 token 与历史账号落在
// 这里，便于在没有 DSH 的机器上多账号/刷新后继续使用）。

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

const traeOwnPoolVersion = 1

type traeOwnPoolCredential struct {
	AccessToken        string `json:"accessToken"`
	RefreshToken       string `json:"refreshToken,omitempty"`
	UserID             string `json:"userId"`
	AccountName        string `json:"accountName,omitempty"`
	TenantID           string `json:"tenantId,omitempty"`
	Host               string `json:"host,omitempty"`
	UserRegion         string `json:"userRegion,omitempty"`
	Edition            string `json:"edition,omitempty"`
	ExpiresAtMs        int64  `json:"expiresAtMs,omitempty"`
	RefreshExpiresAtMs int64  `json:"refreshExpiresAtMs,omitempty"`
	Source             string `json:"source,omitempty"`
}

type traeOwnPoolFile struct {
	Version     int                     `json:"version"`
	Credentials []traeOwnPoolCredential `json:"credentials"`
}

func (t *Trae) ownPoolPath() string {
	if t == nil || strings.TrimSpace(t.dataDir) == "" {
		return ""
	}
	return filepath.Join(t.dataDir, "trae-auth-pool.json")
}

func (t *Trae) loadOwnPool() []*traeCredential {
	p := t.ownPoolPath()
	if p == "" {
		return nil
	}
	t.storeMu.Lock()
	defer t.storeMu.Unlock()
	raw, err := os.ReadFile(p)
	if err != nil {
		return nil
	}
	var doc struct {
		Credentials []map[string]any `json:"credentials"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return nil
	}
	out := make([]*traeCredential, 0, len(doc.Credentials))
	for _, item := range doc.Credentials {
		edition := traeOptionalString(item["edition"])
		if edition == "" {
			edition = "cn"
		}
		c := parseTraeCredential(item, edition, p)
		if c == nil {
			continue
		}
		if c.SourcePath == "" {
			c.SourcePath = p
		}
		out = append(out, c)
	}
	return out
}

func (t *Trae) saveOwnPool(creds []*traeCredential) {
	p := t.ownPoolPath()
	if p == "" {
		return
	}
	t.storeMu.Lock()
	defer t.storeMu.Unlock()
	doc := traeOwnPoolFile{Version: traeOwnPoolVersion, Credentials: make([]traeOwnPoolCredential, 0, len(creds))}
	for _, c := range creds {
		if c == nil || c.AccessToken == "" {
			continue
		}
		doc.Credentials = append(doc.Credentials, traeOwnPoolCredential{
			AccessToken: c.AccessToken, RefreshToken: c.RefreshToken, UserID: c.UserID,
			AccountName: c.AccountName, TenantID: c.TenantID, Host: c.Host,
			UserRegion: c.UserRegion, Edition: c.Edition, ExpiresAtMs: c.ExpiresAtMs,
			RefreshExpiresAtMs: c.RefreshExpiresMs, Source: "hub-pool",
		})
	}
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return
	}
	if err := os.Rename(tmp, p); err != nil {
		_ = os.Remove(tmp)
		_ = os.WriteFile(p, b, 0o600)
	}
}

// traeMergeCredentialLists 把多个来源的凭据按账号（userId；缺失时用 token）合并：
// 同一账号取到期更晚（通常更新）的那份，但保留另一份里有效的 refreshToken。
func traeMergeCredentialLists(groups ...[]*traeCredential) []*traeCredential {
	var out []*traeCredential
	index := map[string]int{}
	keyOf := func(c *traeCredential) string {
		if c.UserID != "" {
			return "u:" + c.UserID
		}
		return "t:" + c.AccessToken
	}
	for _, group := range groups {
		for _, c := range group {
			if c == nil || c.AccessToken == "" {
				continue
			}
			k := keyOf(c)
			if i, ok := index[k]; ok {
				out[i] = traePickCredential(out[i], c)
				continue
			}
			cp := *c
			index[k] = len(out)
			out = append(out, &cp)
		}
	}
	return out
}

func traePickCredential(a, b *traeCredential) *traeCredential {
	pick, other := a, b
	if b.ExpiresAtMs > a.ExpiresAtMs || (b.ExpiresAtMs == a.ExpiresAtMs && a.RefreshToken == "" && b.RefreshToken != "") {
		pick, other = b, a
	}
	cp := *pick
	if cp.RefreshToken == "" {
		cp.RefreshToken = other.RefreshToken
	}
	if cp.RefreshExpiresMs == 0 {
		cp.RefreshExpiresMs = other.RefreshExpiresMs
	}
	if cp.AccountName == "" {
		cp.AccountName = other.AccountName
	}
	if cp.TenantID == "" {
		cp.TenantID = other.TenantID
	}
	if cp.Host == "" {
		cp.Host = other.Host
	}
	if cp.UserRegion == "" {
		cp.UserRegion = other.UserRegion
	}
	if cp.Edition == "" {
		cp.Edition = other.Edition
	}
	return &cp
}
