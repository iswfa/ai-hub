package adapters

import (
	"context"
	"encoding/base64"
	"strings"
	"testing"
)

func doubaoTestImageURL() string {
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte("fakepng"))
}

func TestCollectDoubaoImagesFromAllMessages(t *testing.T) {
	d := &DoubaoNative{}
	url := doubaoTestImageURL()
	msgs := []map[string]any{
		{"role": "system", "content": []any{map[string]any{"type": "image_url", "image_url": map[string]any{"url": url}}}},
		{"role": "user", "content": []any{
			map[string]any{"type": "image_url", "image_url": map[string]any{"url": url}},
			map[string]any{"type": "text", "text": "a"},
		}},
		{"role": "assistant", "content": "ok"},
		{"role": "user", "content": []any{
			map[string]any{"type": "text", "text": "b"},
			map[string]any{"type": "image_url", "image_url": map[string]any{"url": url}},
		}},
	}
	imgs, err := d.collectDoubaoImages(context.Background(), msgs)
	if err != nil {
		t.Fatal(err)
	}
	if len(imgs) != 3 {
		t.Fatalf("should collect images from all messages, got %d", len(imgs))
	}
	for i, want := range []string{"image-1.png", "image-2.png", "image-3.png"} {
		if imgs[i].Name != want {
			t.Fatalf("image %d name=%q want %q", i, imgs[i].Name, want)
		}
	}
}

func TestCollectDoubaoImagesEnforcesMax(t *testing.T) {
	d := &DoubaoNative{}
	url := doubaoTestImageURL()
	parts := make([]any, 0, doubaoMaxImages+1)
	for i := 0; i < doubaoMaxImages+1; i++ {
		parts = append(parts, map[string]any{"type": "image_url", "image_url": map[string]any{"url": url}})
	}
	_, err := d.collectDoubaoImages(context.Background(), []map[string]any{{"role": "user", "content": parts}})
	if err == nil || !strings.Contains(err.Error(), "最多") {
		t.Fatalf("expected max-images error, got %v", err)
	}
}
