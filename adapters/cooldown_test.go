package adapters

import (
	"strings"
	"testing"
	"time"
)

func TestTraeUpstreamResetAt(t *testing.T) {
	// 英文：reset at 2026-11-01 08:00:00 UTC+8 → UTC 2026-11-01 00:00:00
	got := traeUpstreamResetAt(`We're sorry, quota exhausted, reset at 2026-11-01 08:00:00 UTC+8.`)
	want := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC).UnixMilli()
	if got != want {
		t.Fatalf("EN reset = %d, want %d", got, want)
	}
	// 中文：将在 2026-11-01 08:00:00 UTC+8 重置
	got = traeUpstreamResetAt(`额度将在 2026-11-01 08:00:00 UTC+8 重置`)
	if got != want {
		t.Fatalf("ZH reset = %d, want %d", got, want)
	}
	if traeUpstreamResetAt(`Please wait and try again later`) != 0 {
		t.Fatalf("no timestamp should yield 0")
	}
	if traeUpstreamResetAt(`reset at 2026-13-01 08:00:00 UTC+8`) != 0 {
		t.Fatalf("invalid date should yield 0")
	}
}

func TestTraeCooldownsExposesUpstreamAndBackoff(t *testing.T) {
	tr := NewTrae(t.TempDir())
	reset := time.Now().Add(2*time.Hour).UTC().Format("2006-01-02 15:04:05") + " UTC+0"
	tr.markPoolFailure(0, "credit", `4008 额度耗尽，重置时间 reset at `+reset)
	tr.markPoolFailure(1, "rate", `4011 access_rejected`)
	states := tr.Cooldowns()
	if len(states) != 2 {
		t.Fatalf("want 2 cooldowns: %v", states)
	}
	s0 := states["trae-0"]
	if s0.Code != "4008" || s0.Source != "upstream-message" || s0.RemainingMs < 90*60*1000 {
		t.Fatalf("upstream cooldown wrong: %+v", s0)
	}
	s1 := states["trae-1"]
	if s1.Code != "4011" || s1.Source != "local-exponential-backoff" || s1.RemainingMs <= 0 {
		t.Fatalf("local cooldown wrong: %+v", s1)
	}
	// 冷却中账号被 usableCredIdx 跳过
	if idx := tr.usableCredIdx(0); idx != -1 {
		t.Fatalf("unexpected usable idx %d", idx)
	}
	tr.markPoolSuccess(0)
	if _, ok := tr.Cooldowns()["trae-0"]; ok {
		t.Fatalf("cooldown should be cleared on success")
	}
}

func TestTraeCooldownCodeRedactsMessage(t *testing.T) {
	if got := traeCooldownCode("Trae v5 上游错误：eyJhbGciOiJIUzI1NiJ9... 4011 access_rejected"); got != "4011" {
		t.Fatalf("code = %q", got)
	}
	if got := traeCooldownCode("We're sorry, your requests have exceeded the rate limit."); got != "rate_limited" {
		t.Fatalf("code = %q", got)
	}
	if strings.Contains(traeCooldownCode("token=abc.def 402 quota"), "abc") {
		t.Fatalf("message leaked")
	}
}
