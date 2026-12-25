package adapters

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

func TestDoubaoCooldownClassification(t *testing.T) {
	if d, code, ok := doubaoErrorCooldown(fmt.Errorf("豆包上游错误 710022004: 风控")); !ok || code != "710022004" || d <= 0 {
		t.Fatalf("risk classification = %v,%q,%v", d, code, ok)
	}
	if d, code, ok := doubaoErrorCooldown(fmt.Errorf("豆包上游 HTTP 429: slow down")); !ok || code != "HTTP_429" || d <= 0 {
		t.Fatalf("429 classification = %v,%q,%v", d, code, ok)
	}
	if _, _, ok := doubaoErrorCooldown(fmt.Errorf("普通网络错误")); ok {
		t.Fatal("ordinary error must not trigger cooldown")
	}

	d := NewDoubaoNative(filepath.Join(t.TempDir(), "bridge-state.json"), "")
	d.noteCooldown("acct-1", "710022004", 2*time.Minute)
	if rem, code := d.cooldownRemaining("acct-1"); rem <= 0 || code != "710022004" {
		t.Fatalf("cooldown = %v,%q", rem, code)
	}
	if rem, _ := d.cooldownRemaining("acct-2"); rem != 0 {
		t.Fatalf("cooldown leaked to other account: %v", rem)
	}
	d.clearCooldown("acct-1")
	if rem, _ := d.cooldownRemaining("acct-1"); rem != 0 {
		t.Fatalf("cooldown not cleared: %v", rem)
	}
}
