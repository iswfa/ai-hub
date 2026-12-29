package core

import (
	"context"
	"errors"
	"strings"
	"testing"

	"walingo-ai-hub/adapters"
)

// mediaFakeAdapter 是带媒体能力的测试适配器。
type mediaFakeAdapter struct {
	images bool
	gotReq adapters.ChatRequest
	fail   error
}

func (f *mediaFakeAdapter) Info() adapters.Info {
	return adapters.Info{ID: "fake", Label: "Fake"}
}
func (f *mediaFakeAdapter) Start(ctx context.Context, port int) error { return nil }
func (f *mediaFakeAdapter) Stop() error                               { return nil }
func (f *mediaFakeAdapter) State() adapters.State {
	return adapters.State{Running: true, LoggedIn: true}
}
func (f *mediaFakeAdapter) Models(ctx context.Context) ([]adapters.Model, error) {
	return []adapters.Model{{ID: "fake/m1", Raw: "m1", Bridge: "fake", Label: "M1"}}, nil
}
func (f *mediaFakeAdapter) Chat(ctx context.Context, req adapters.ChatRequest) ([]byte, error) {
	f.gotReq = req
	if f.fail != nil {
		return nil, f.fail
	}
	return []byte(`{"id":"x","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"}}]}`), nil
}
func (f *mediaFakeAdapter) MediaCapabilities(model string) adapters.MediaCapabilities {
	if f.images {
		return testMediaCapsWithImages(2, 1024)
	}
	return testMediaBaseCaps()
}
func (f *mediaFakeAdapter) Login(ctx context.Context) (map[string]any, error) { return nil, nil }
func (f *mediaFakeAdapter) AutoCapture(ctx context.Context) (bool, string)    { return true, "ok" }

func mediaFakeMessages(n int) []map[string]any {
	parts := []any{map[string]any{"type": "text", "text": "look"}}
	for i := 0; i < n; i++ {
		parts = append(parts, mediaTestImagePart(mediaTestDataImage([]byte{byte('a' + i)})))
	}
	return []map[string]any{{"role": "user", "content": parts}}
}

func TestRegistryModelsExposeMediaCapabilities(t *testing.T) {
	reg := NewRegistry()
	reg.Register(&mediaFakeAdapter{images: true})
	ms := reg.Models(context.Background())
	if len(ms) != 1 {
		t.Fatalf("models = %v", ms)
	}
	entry := ms[0]
	caps, ok := entry["media"].(adapters.MediaCapabilities)
	if !ok {
		t.Fatalf("media missing/wrong type: %#v", entry["media"])
	}
	if !caps.SupportsImages || caps.MaxImages != 2 || caps.MaxImageBytes != 1024 {
		t.Fatalf("media caps wrong: %+v", caps)
	}
	mods, _ := entry["inputModalities"].([]string)
	if strings.Join(mods, ",") != "text,image,file" {
		t.Fatalf("inputModalities = %v", mods)
	}

	reg2 := NewRegistry()
	reg2.Register(&mediaFakeAdapter{images: false})
	entry2 := reg2.Models(context.Background())[0]
	mods2, _ := entry2["inputModalities"].([]string)
	if strings.Join(mods2, ",") != "text,file" {
		t.Fatalf("text-only inputModalities = %v", mods2)
	}
}

func TestRegistryChatWithMediaKeepsNewestAndReports(t *testing.T) {
	reg := NewRegistry()
	f := &mediaFakeAdapter{images: true}
	reg.Register(f)
	out, rc, err := reg.ChatWithMedia(context.Background(), adapters.ChatRequest{
		Model: "fake/m1", Messages: mediaFakeMessages(3),
	}, "req-t1")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(string(out), "assistant") {
		t.Fatalf("output unexpected: %s", out)
	}
	if rc.RequestID != "req-t1" || rc.Received.Images != 3 || rc.Delivered.Images != 2 {
		t.Fatalf("receipt wrong: %+v", rc)
	}
	if len(rc.Dropped) != 1 || rc.Dropped[0].Reason != mediaDropTooManyImages {
		t.Fatalf("dropped wrong: %+v", rc.Dropped)
	}
	// 适配器收到的是裁剪后的消息（只剩最新 2 张）
	got := mediaTestCollectImageURLs(f.gotReq.Messages)
	if len(got) != 2 {
		t.Fatalf("adapter should get 2 images, got %d", len(got))
	}
}

func TestRegistryChatWithMediaRejectsUnsupportedImage(t *testing.T) {
	reg := NewRegistry()
	f := &mediaFakeAdapter{images: false}
	reg.Register(f)
	_, rc, err := reg.ChatWithMedia(context.Background(), adapters.ChatRequest{
		Model: "fake/m1", Messages: mediaFakeMessages(1),
	}, "req-t2")
	if err == nil {
		t.Fatalf("expected unsupported_media error")
	}
	var me *adapters.MediaError
	if !errors.As(err, &me) || me.Code != "unsupported_media" || me.HTTPStatus != 400 {
		t.Fatalf("error wrong: %#v", err)
	}
	if rc.Received.Images != 1 || rc.Delivered.Images != 0 || len(rc.Dropped) != 1 {
		t.Fatalf("receipt wrong: %+v", rc)
	}
	if len(f.gotReq.Model) != 0 {
		t.Fatalf("adapter should not be called for unsupported media")
	}
}

func TestRegistryChatWithMediaWrapsAdapterError(t *testing.T) {
	reg := NewRegistry()
	f := &mediaFakeAdapter{images: true, fail: errors.New("provider 500 boom")}
	reg.Register(f)
	_, rc, err := reg.ChatWithMedia(context.Background(), adapters.ChatRequest{
		Model: "fake/m1", Messages: mediaFakeMessages(1),
	}, "req-t3")
	var me *adapters.MediaError
	if !errors.As(err, &me) || me.Code != "adapter_media_error" || me.Adapter != "fake" || me.Stage != "provider" {
		t.Fatalf("error wrong: %#v", err)
	}
	if rc.Delivered.Images != 0 || len(rc.Errors) != 1 {
		t.Fatalf("receipt wrong: %+v", rc)
	}
	if me.HTTPStatus != 502 {
		t.Fatalf("status=%d", me.HTTPStatus)
	}
}

func TestRegistryChatWithMediaPreservesTypedUploadError(t *testing.T) {
	reg := NewRegistry()
	up := &adapters.MediaError{Code: "media_upload_failed", Adapter: "fake", Media: "image-1.png", Stage: "upload", Message: "上传失败"}
	f := &mediaFakeAdapter{images: true, fail: up}
	reg.Register(f)
	_, rc, err := reg.ChatWithMedia(context.Background(), adapters.ChatRequest{
		Model: "fake/m1", Messages: mediaFakeMessages(1),
	}, "req-t4")
	var me *adapters.MediaError
	if !errors.As(err, &me) || me.Code != "media_upload_failed" || me.Media != "image-1.png" || me.Stage != "upload" {
		t.Fatalf("error wrong: %#v", err)
	}
	if me.HTTPStatus != 502 || len(rc.Errors) != 1 {
		t.Fatalf("status/receipt wrong: %+v / %+v", me, rc)
	}
}
