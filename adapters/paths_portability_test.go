package adapters

import (
	"path/filepath"
	"testing"
)

// Loomy 公共目录应随 %PUBLIC% 走（Windows 可能不在 C 盘），并支持 HUB_LOOMY_DIR 覆盖。
func TestLoomyClientRootDir(t *testing.T) {
	t.Setenv("HUB_LOOMY_DIR", "")
	t.Setenv("PUBLIC", `D:\Users\Public`)
	if got := loomyClientRootDir(); got != filepath.Join(`D:\Users\Public`, "Loomy") {
		t.Fatalf("PUBLIC drive: got %q", got)
	}
	t.Setenv("HUB_LOOMY_DIR", `E:\CustomLoomy`)
	if got := loomyClientRootDir(); got != `E:\CustomLoomy` {
		t.Fatalf("override: got %q", got)
	}
}

// 搭子目录应随 %APPDATA% 走（当前用户），并支持 HUB_DUMATE_DIR 覆盖。
func TestDumateAppDir(t *testing.T) {
	t.Setenv("HUB_DUMATE_DIR", "")
	t.Setenv("APPDATA", `C:\Users\ZhangSan\AppData\Roaming`)
	if got := dumateAppDir(); got != filepath.Join(`C:\Users\ZhangSan\AppData\Roaming`, "qianfan-desktop-app") {
		t.Fatalf("APPDATA user: got %q", got)
	}
	t.Setenv("HUB_DUMATE_DIR", `E:\CustomDumate`)
	if got := dumateAppDir(); got != `E:\CustomDumate` {
		t.Fatalf("override: got %q", got)
	}
}

// Trae storage 候选应随 %APPDATA% 走（非 Administrator 用户），支持 HUB_TRAE_STORAGE 覆盖。
func TestTraeStorageCandidates(t *testing.T) {
	t.Setenv("HUB_TRAE_STORAGE", "")
	t.Setenv("APPDATA", `D:\Users\ZhangSan\AppData\Roaming`)
	t.Setenv("LOCALAPPDATA", "")
	cands := traeStorageCandidates()
	want := filepath.Join(`D:\Users\ZhangSan\AppData\Roaming`, "Trae CN", "User", "globalStorage", "storage.json")
	found := false
	for _, c := range cands {
		if c.path == want {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing candidate %q in %d candidates", want, len(cands))
	}
	// 覆盖：直接指向 storage.json
	t.Setenv("HUB_TRAE_STORAGE", `E:\Custom\storage.json`)
	cands = traeStorageCandidates()
	if len(cands) == 0 || cands[0].path != `E:\Custom\storage.json` {
		t.Fatalf("override json: got %+v", cands)
	}
	// 覆盖：指向 edition 根目录
	t.Setenv("HUB_TRAE_STORAGE", `E:\Custom\Trae CN`)
	cands = traeStorageCandidates()
	wantOverride := filepath.Join(`E:\Custom\Trae CN`, "User", "globalStorage", "storage.json")
	if len(cands) == 0 || cands[0].path != wantOverride {
		t.Fatalf("override dir: got %+v", cands)
	}
}
