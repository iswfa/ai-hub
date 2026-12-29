package adapters

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestTraeTransferExportImport(t *testing.T) {
	expiry := time.Now().Add(24 * time.Hour).UnixMilli()
	tr := NewTrae(t.TempDir())
	tr.creds = []*traeCredential{{
		AccessToken: "at-1", RefreshToken: "rt-1", UserID: "u1", AccountName: "账号一",
		Host: "https://api.trae.cn", Edition: "cn", UserRegion: "cn", ExpiresAtMs: expiry,
	}}
	if _, err := tr.ExportAccounts(nil); err == nil {
		t.Fatalf("export without ids should fail")
	}
	recs, err := tr.ExportAccounts([]string{"trae-0"})
	if err != nil || len(recs) != 1 {
		t.Fatalf("export failed: %v %v", recs, err)
	}
	rec := recs[0]
	if rec["access_token"] != "at-1" || rec["refresh_token"] != "rt-1" || rec["uid"] != "u1" || rec["nickname"] != "账号一" {
		t.Fatalf("export record wrong: %v", rec)
	}
	authRaw, _ := rec["auth_raw"].(map[string]any)
	auth, _ := authRaw["auth"].(map[string]any)
	if auth["accessToken"] != "at-1" || auth["refreshToken"] != "rt-1" || auth["userRegion"] != "cn" {
		t.Fatalf("auth_raw wrong: %v", authRaw)
	}

	// 导入到另一个实例
	data, _ := json.Marshal(recs)
	tr2 := NewTrae(t.TempDir())
	res, err := tr2.ImportAccounts(data)
	if err != nil {
		t.Fatalf("import failed: %v", err)
	}
	if res["imported"] != 1 || res["skipped"] != 0 {
		t.Fatalf("import result wrong: %v", res)
	}
	if len(tr2.creds) != 1 || tr2.creds[0].AccessToken != "at-1" || tr2.creds[0].RefreshToken != "rt-1" || tr2.creds[0].AccountName != "账号一" {
		t.Fatalf("imported cred wrong: %+v", tr2.creds)
	}
	if tr2.creds[0].UserRegion != "cn" || tr2.creds[0].Edition != "cn" {
		t.Fatalf("region/edition wrong: %+v", tr2.creds[0])
	}

	// 非 CN 区域（SG）被跳过
	aiRecord := map[string]any{
		"access_token": "at-sg",
		"auth_raw": map[string]any{
			"auth":    map[string]any{"accessToken": "at-sg", "userRegion": "SG"},
			"account": map[string]any{"userId": "u-sg", "edition": "sg"},
		},
	}
	aiData, _ := json.Marshal([]map[string]any{aiRecord})
	res, err = tr2.ImportAccounts(aiData)
	if err != nil {
		t.Fatalf("sg import error: %v", err)
	}
	if res["imported"] != 0 || res["skipped"] != 1 || len(tr2.creds) != 1 {
		t.Fatalf("sg record should be skipped: %v creds=%d", res, len(tr2.creds))
	}

	// 支持 {accounts:[...]} 与 {text:"<数组>"}
	wrap, _ := json.Marshal(map[string]any{"accounts": recs})
	if res, err := tr2.ImportAccounts(wrap); err != nil || res["imported"] != 1 {
		t.Fatalf("wrapper accounts import failed: %v %v", res, err)
	}
	raw, _ := json.Marshal(recs)
	textWrap, _ := json.Marshal(map[string]any{"text": string(raw)})
	if res, err := tr2.ImportAccounts(textWrap); err != nil || res["imported"] != 1 {
		t.Fatalf("wrapper text import failed: %v %v", res, err)
	}

	// 坏文件
	if _, err := tr2.ImportAccounts([]byte("not json")); err == nil || !strings.Contains(err.Error(), "格式") {
		t.Fatalf("bad import should error: %v", err)
	}
}
