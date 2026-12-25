package adapters

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDoubaoStatsRecording(t *testing.T) {
	d := NewDoubaoNative(filepath.Join(t.TempDir(), "bridge-state.json"), "")
	if s := d.Stats(); s["requests"].(int64) != 0 {
		t.Fatalf("initial stats = %#v", s)
	}
	d.recordChat(2*time.Second, []byte(`{"usage":{"prompt_tokens":10,"completion_tokens":5}}`), nil)
	s := d.Stats()
	if s["requests"].(int64) != 1 || s["errors"].(int64) != 0 {
		t.Fatalf("after one chat = %#v", s)
	}
	if s["promptTokens"].(int64) != 10 || s["completionTokens"].(int64) != 5 || s["totalTokens"].(int64) != 15 {
		t.Fatalf("token stats = %#v", s)
	}
	if got, _ := s["avgTps"].(float64); got < 2.4 || got > 2.6 {
		t.Fatalf("avgTps = %v, want ~2.5", got)
	}
	d.recordChat(time.Second, nil, os.ErrInvalid)
	s = d.Stats()
	if s["requests"].(int64) != 2 || s["errors"].(int64) != 1 {
		t.Fatalf("after error = %#v", s)
	}
}

func TestSaveGeneratedImage(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HUB_DOUBAO_IMAGES_DIR", dir)
	d := NewDoubaoNative(filepath.Join(t.TempDir(), "bridge-state.json"), "")
	p := d.saveGeneratedImage([]byte("fake-png"), 0, "https://example.com/a/b.jpeg~tplv-x.png")
	if p == "" {
		t.Fatal("saveGeneratedImage returned empty path")
	}
	if filepath.Dir(p) != dir || !strings.HasPrefix(filepath.Base(p), "20") {
		t.Fatalf("saved path = %q", p)
	}
	raw, err := os.ReadFile(p)
	if err != nil || string(raw) != "fake-png" {
		t.Fatalf("saved content err=%v raw=%q", err, string(raw))
	}
}
