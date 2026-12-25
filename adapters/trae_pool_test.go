package adapters

import (
	"testing"
	"time"
)

func TestTraeImageSizeValid(t *testing.T) {
	valid := []string{"2k", "3k", "4k", "square", "1920x1920", "2048x2048", "4096x4096"}
	for _, s := range valid {
		if !traeImageSizeValid(s) {
			t.Errorf("size %q should be valid", s)
		}
	}
	invalid := []string{"512x512", "1024x1024", "abc", "100x100", "99999x99999"}
	for _, s := range invalid {
		if traeImageSizeValid(s) {
			t.Errorf("size %q should be invalid", s)
		}
	}
}

func TestTraeClassifyFailure(t *testing.T) {
	cases := []struct {
		status int
		body   string
		want   string
	}{
		{401, `{"code":401}`, "auth"},
		{200, `{"code":1001}`, "auth"},
		{402, `{"code":402}`, "credit"},
		{200, `{"code":4008}`, "credit"},
		{429, `{"code":429}`, "rate"},
		{403, `{"code":4011}`, "rate"},
		{403, `{"message":"access_rejected"}`, "rate"},
		{500, ``, "server"},
		{400, `{"code":400}`, "client"},
	}
	for _, c := range cases {
		if got := traeClassifyFailure(c.status, c.body); got != c.want {
			t.Errorf("classify(%d,%s)=%s want %s", c.status, c.body, got, c.want)
		}
	}
}

func TestTraePoolFailover(t *testing.T) {
	tr := NewTrae("")
	tr.creds = []*traeCredential{
		{AccessToken: "a", UserID: "u0"},
		{AccessToken: "b", UserID: "u1"},
		{AccessToken: "c", UserID: "u2"},
	}
	// 初始：从 0 起第一个可用是 0
	if idx := tr.usableCredIdx(0); idx != 0 {
		t.Fatalf("initial usable want 0, got %d", idx)
	}
	// 账号 0 限流冷却 → 跳过到 1
	tr.markPoolFailure(0, "rate", "soft_rate")
	if idx := tr.usableCredIdx(0); idx != 1 {
		t.Fatalf("after fail0 usable want 1, got %d", idx)
	}
	// 账号 1 也冷却 → 跳到 2
	tr.markPoolFailure(1, "auth", "401")
	if idx := tr.usableCredIdx(0); idx != 2 {
		t.Fatalf("after fail01 usable want 2, got %d", idx)
	}
	// 全部冷却 → -1
	tr.markPoolFailure(2, "credit", "402")
	if idx := tr.usableCredIdx(0); idx != -1 {
		t.Fatalf("all cooled want -1, got %d", idx)
	}
	// 成功清除冷却
	tr.markPoolSuccess(0)
	if idx := tr.usableCredIdx(0); idx != 0 {
		t.Fatalf("after success0 usable want 0, got %d", idx)
	}
	// 冷却到期后重新可用
	tr.poolMu.Lock()
	e := tr.pool[1]
	e.cooldownUntil = time.Now().Add(-time.Second)
	tr.pool[1] = e
	tr.poolMu.Unlock()
	if idx := tr.usableCredIdx(1); idx != 1 {
		t.Fatalf("expired cooldown should be usable, got %d", idx)
	}
}
