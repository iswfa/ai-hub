package adapters

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDumateClientVersion(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("APPDATA", dir)

	// no app.json → fallback
	if got := dumateClientVersion(); got != "1.0.102.652" {
		t.Fatalf("fallback version = %q", got)
	}

	appDir := filepath.Join(dir, "qianfan-desktop-app")
	if err := os.MkdirAll(appDir, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(body string) {
		if err := os.WriteFile(filepath.Join(appDir, "app.json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"pendingLaunchReports":[{"version":"1.0.92"},{"version":"1.0.102.652"}],"fileAssociationSyncVersion":"1.0.102"}`)
	if got := dumateClientVersion(); got != "1.0.102.652" {
		t.Fatalf("max version = %q", got)
	}
	write(`{"fileAssociationSyncVersion":"1.0.102"}`)
	if got := dumateClientVersion(); got != "1.0.102" {
		t.Fatalf("sync version = %q", got)
	}
	write(`{"pendingLaunchReports":[{"version":"not-a-version"}]}`)
	if got := dumateClientVersion(); got != "1.0.102.652" {
		t.Fatalf("invalid version fallback = %q", got)
	}
}
