package store

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// 退出再登录：sessionid 变但 uid_tt 不变，应更新原账号而非追加出重复账号。
func TestImportDedupByStableUser(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	mk := func(sessionid, uid, checkinDate string) []byte {
		a := map[string]any{
			"cookies": map[string]string{"sessionid": sessionid, "uid_tt": uid},
			"enabled": true, "status": "ok",
		}
		if checkinDate != "" {
			a["last_checkin_date"] = checkinDate
		}
		b, _ := json.Marshal(map[string]any{"accounts": []any{a}})
		return b
	}
	// 首次导入（带签到进度）
	added, updated, err := s.Import(mk("sess-A", "user-1", "2026-12-26"), true)
	if err != nil || added != 1 || updated != 0 {
		t.Fatalf("first: added=%d updated=%d err=%v", added, updated, err)
	}
	// 退出再登录：sessionid 变、uid_tt 同 → 更新而非追加
	added, updated, err = s.Import(mk("sess-B", "user-1", ""), true)
	if err != nil || added != 0 || updated != 1 {
		t.Fatalf("relogin same user: added=%d updated=%d err=%v", added, updated, err)
	}
	accts := s.Accounts()
	if len(accts) != 1 {
		t.Fatalf("should still be 1 account, got %d", len(accts))
	}
	if accts[0].SessionID() != "sess-B" {
		t.Fatalf("session should refresh to sess-B, got %s", accts[0].SessionID())
	}
	// 重登不应清掉当天签到进度
	if accts[0].LastCheckinDate != "2026-12-26" {
		t.Fatalf("checkin date should be preserved, got %q", accts[0].LastCheckinDate)
	}
	// 不同用户 → 追加
	added, updated, err = s.Import(mk("sess-C", "user-2", ""), true)
	if err != nil || added != 1 || updated != 0 {
		t.Fatalf("different user: added=%d updated=%d err=%v", added, updated, err)
	}
	if len(s.Accounts()) != 2 {
		t.Fatalf("should be 2 accounts, got %d", len(s.Accounts()))
	}
}

// 无稳定用户标识时退回 sessionid 去重（向后兼容）。
func TestImportDedupFallbackSession(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	mk := func(sessionid string) []byte {
		a := map[string]any{"cookies": map[string]string{"sessionid": sessionid}, "enabled": true, "status": "ok"}
		b, _ := json.Marshal(map[string]any{"accounts": []any{a}})
		return b
	}
	if _, _, err := s.Import(mk("sess-X"), true); err != nil {
		t.Fatal(err)
	}
	added, updated, err := s.Import(mk("sess-X"), true)
	if err != nil || added != 0 || updated != 1 {
		t.Fatalf("same session no uid_tt: added=%d updated=%d err=%v", added, updated, err)
	}
	if len(s.Accounts()) != 1 {
		t.Fatalf("should be 1, got %d", len(s.Accounts()))
	}
}

// 历史遗留重复账号（同 uid_tt 不同 sessionid）应被 DedupByStableUser 合并。
func TestDedupByStableUserMergesLegacyDuplicates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	legacy := map[string]any{"accounts": []any{
		map[string]any{"id": "old1", "cookies": map[string]string{"sessionid": "s1", "uid_tt": "u1"}, "enabled": true, "last_used": 100, "last_checkin_date": "2026-12-25"},
		map[string]any{"id": "old2", "cookies": map[string]string{"sessionid": "s2", "uid_tt": "u1"}, "enabled": true, "last_used": 200},
		map[string]any{"id": "other", "cookies": map[string]string{"sessionid": "s3", "uid_tt": "u2"}, "enabled": true, "last_used": 50},
	}}
	b, _ := json.Marshal(legacy)
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Accounts()) != 3 {
		t.Fatalf("seed should have 3, got %d", len(s.Accounts()))
	}
	if removed := s.DedupByStableUser(); removed != 1 {
		t.Fatalf("should merge 1 duplicate, removed=%d", removed)
	}
	accts := s.Accounts()
	if len(accts) != 2 {
		t.Fatalf("after dedup should be 2, got %d", len(accts))
	}
	// 保留最近使用的 s2，且签到日期取较新的 2026-12-25
	for _, a := range accts {
		if a.StableUserKey() == "uid_tt:u1" {
			if a.SessionID() != "s2" {
				t.Fatalf("should keep most-recent s2, got %s", a.SessionID())
			}
			if a.LastCheckinDate != "2026-12-25" {
				t.Fatalf("should preserve newer checkin date, got %q", a.LastCheckinDate)
			}
		}
	}
}
