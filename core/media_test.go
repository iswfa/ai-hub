package core

import (
	"encoding/base64"
	"strings"
	"testing"

	"walingo-ai-hub/adapters"
)

func testMediaBaseCaps() adapters.MediaCapabilities {
	return adapters.MediaCapabilities{SupportsFiles: true, MaxFiles: 3, MaxFileBytes: 8 << 20, MaxTextFallbackChars: 6000, FileTextFallback: true}
}

func testMediaCapsWithImages(maxImages int, maxBytes int64) adapters.MediaCapabilities {
	c := testMediaBaseCaps()
	c.SupportsImages = true
	c.MaxImages = maxImages
	c.MaxImageBytes = maxBytes
	c.SupportsHistoryImages = true
	return c
}

func mediaTestImagePart(url string) map[string]any {
	return map[string]any{"type": "image_url", "image_url": map[string]any{"url": url}}
}

func mediaTestDataImage(payload []byte) string {
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(payload)
}

func mediaTestFilePart(name, mime string, data []byte) map[string]any {
	return map[string]any{"type": "file", "file": map[string]any{
		"filename": name, "mime_type": mime,
		"file_data": "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data),
	}}
}

func mediaTestTextMsg(role, text string) map[string]any {
	return map[string]any{"role": role, "content": text}
}

func mediaTestCollectImageURLs(messages []map[string]any) []string {
	var out []string
	for _, msg := range messages {
		parts, ok := mediaContentParts(msg["content"])
		if !ok {
			continue
		}
		for _, p := range parts {
			pm, _ := p.(map[string]any)
			if pm != nil && mediaPartIsImage(pm) {
				out = append(out, mediaImagePartURL(pm))
			}
		}
	}
	return out
}

func mediaTestCollectFileNames(messages []map[string]any) []string {
	var out []string
	for _, msg := range messages {
		parts, ok := mediaContentParts(msg["content"])
		if !ok {
			continue
		}
		for _, p := range parts {
			pm, _ := p.(map[string]any)
			if pm != nil && mediaPartIsFile(pm) {
				name, _, _, _ := mediaParseFilePart(pm)
				out = append(out, name)
			}
		}
	}
	return out
}

func mediaTestCollectTexts(messages []map[string]any) string {
	var sb strings.Builder
	for _, msg := range messages {
		parts, ok := mediaContentParts(msg["content"])
		if !ok {
			continue
		}
		for _, p := range parts {
			pm, _ := p.(map[string]any)
			if pm != nil && pm["type"] == "text" {
				if s, ok := pm["text"].(string); ok {
					sb.WriteString(s)
				}
			}
		}
	}
	return sb.String()
}

func TestPrepareMediaCollectsImagesFromAllMessages(t *testing.T) {
	caps := testMediaCapsWithImages(6, 24<<20)
	url1, url2 := mediaTestDataImage([]byte("one")), mediaTestDataImage([]byte("two"))
	msgs := []map[string]any{
		{"role": "user", "content": []any{map[string]any{"type": "text", "text": "看看这个"}, mediaTestImagePart(url1)}},
		mediaTestTextMsg("assistant", "收到"),
		{"role": "user", "content": []any{mediaTestImagePart(url2), map[string]any{"type": "text", "text": "还有这个"}}},
	}
	out, rc, err := prepareMedia(msgs, caps, "", "req-1", "doubao")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rc.RequestID != "req-1" || rc.Received.Images != 2 || rc.Delivered.Images != 2 || len(rc.Dropped) != 0 {
		t.Fatalf("receipt unexpected: %+v", rc)
	}
	got := mediaTestCollectImageURLs(out)
	if len(got) != 2 || got[0] != url1 || got[1] != url2 {
		t.Fatalf("images not preserved in order: %v", got)
	}
	if rc.TextFallback == nil || rc.Dropped == nil || rc.Errors == nil {
		t.Fatalf("receipt slices must be non-nil: %+v", rc)
	}
}

func TestPrepareMediaKeepsNewestImages(t *testing.T) {
	caps := testMediaCapsWithImages(6, 24<<20)
	var urls []string
	for i := 0; i < 7; i++ {
		urls = append(urls, mediaTestDataImage([]byte{byte('a' + i)}))
	}
	parts1 := []any{map[string]any{"type": "text", "text": "first"}}
	for _, u := range urls[:2] {
		parts1 = append(parts1, mediaTestImagePart(u))
	}
	parts2 := []any{map[string]any{"type": "text", "text": "second"}}
	for _, u := range urls[2:] {
		parts2 = append(parts2, mediaTestImagePart(u))
	}
	msgs := []map[string]any{
		{"role": "user", "content": parts1},
		{"role": "user", "content": parts2},
	}
	out, rc, err := prepareMedia(msgs, caps, "", "req-2", "doubao")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rc.Received.Images != 7 || rc.Delivered.Images != 6 {
		t.Fatalf("counts wrong: %+v", rc)
	}
	if len(rc.Dropped) != 1 || rc.Dropped[0].Kind != "image" || rc.Dropped[0].Reason != mediaDropTooManyImages {
		t.Fatalf("dropped wrong: %+v", rc.Dropped)
	}
	got := mediaTestCollectImageURLs(out)
	if len(got) != 6 || got[0] != urls[1] || got[5] != urls[6] {
		t.Fatalf("should keep newest 6 in order: %v", got)
	}
}

func TestPrepareMediaTextFileFallback(t *testing.T) {
	caps := testMediaBaseCaps()
	caps.MaxTextFallbackChars = 10
	msgs := []map[string]any{{
		"role": "user",
		"content": []any{
			map[string]any{"type": "text", "text": "看日志"},
			mediaTestFilePart("app.log", "text/plain", []byte("0123456789ABCDEF")),
		},
	}}
	out, rc, err := prepareMedia(msgs, caps, "", "req-3", "doubao")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rc.Received.Files != 1 || rc.Delivered.Files != 0 || len(rc.Dropped) != 0 {
		t.Fatalf("receipt unexpected: %+v", rc)
	}
	if len(rc.TextFallback) != 1 {
		t.Fatalf("textFallback missing: %+v", rc.TextFallback)
	}
	fb := rc.TextFallback[0]
	if fb.Filename != "app.log" || fb.Chars != 10 || !fb.Truncated {
		t.Fatalf("textFallback wrong: %+v", fb)
	}
	if len(mediaTestCollectFileNames(out)) != 0 {
		t.Fatalf("file part should be replaced by text fallback")
	}
	txt := mediaTestCollectTexts(out)
	if !strings.Contains(txt, "app.log") || !strings.Contains(txt, "6789ABCDEF") {
		t.Fatalf("injected text missing filename/tail: %q", txt)
	}
	if strings.Contains(txt, "0123") {
		t.Fatalf("should keep tail only: %q", txt)
	}
}

func TestPrepareMediaTextFileShortNotTruncated(t *testing.T) {
	caps := testMediaBaseCaps()
	caps.MaxTextFallbackChars = 100
	msgs := []map[string]any{{"role": "user", "content": []any{
		mediaTestFilePart("notes.txt", "text/plain", []byte("hello world")),
	}}}
	_, rc, err := prepareMedia(msgs, caps, "", "req-4", "doubao")
	if err != nil {
		t.Fatal(err)
	}
	if len(rc.TextFallback) != 1 || rc.TextFallback[0].Truncated || rc.TextFallback[0].Chars != 11 {
		t.Fatalf("text fallback wrong: %+v", rc.TextFallback)
	}
}

func TestPrepareMediaBinaryFileDropped(t *testing.T) {
	caps := testMediaBaseCaps()
	msgs := []map[string]any{{"role": "user", "content": []any{
		map[string]any{"type": "text", "text": "看这份 PDF"},
		mediaTestFilePart("photo.pdf", "application/pdf", []byte("%PDF-1.7\x00\x01\x02binary")),
	}}}
	out, rc, err := prepareMedia(msgs, caps, "", "req-5", "doubao")
	if err != nil {
		t.Fatalf("non-strict should not error: %v", err)
	}
	if rc.Received.Files != 1 || rc.Delivered.Files != 0 || len(rc.TextFallback) != 0 {
		t.Fatalf("receipt unexpected: %+v", rc)
	}
	if len(rc.Dropped) != 1 || rc.Dropped[0].Kind != "file" || rc.Dropped[0].Filename != "photo.pdf" || rc.Dropped[0].Reason != mediaDropUnsupportedFile {
		t.Fatalf("dropped wrong: %+v", rc.Dropped)
	}
	if len(mediaTestCollectFileNames(out)) != 0 {
		t.Fatalf("binary file part should be removed")
	}
	if !strings.Contains(mediaTestCollectTexts(out), "看这份 PDF") {
		t.Fatalf("text part should remain")
	}
}

func TestPrepareMediaStrictUnsupportedBinaryFile(t *testing.T) {
	caps := testMediaBaseCaps()
	msgs := []map[string]any{{"role": "user", "content": []any{
		mediaTestFilePart("photo.pdf", "application/pdf", []byte("%PDF\x00binary")),
	}}}
	_, rc, err := prepareMedia(msgs, caps, "strict", "req-6", "doubao")
	if err == nil {
		t.Fatalf("strict should error")
	}
	if err.Code != "unsupported_media" || err.HTTPStatus != 400 {
		t.Fatalf("error wrong: %+v", err)
	}
	if len(rc.Dropped) != 1 || rc.Dropped[0].Reason != mediaDropUnsupportedFile {
		t.Fatalf("receipt dropped wrong: %+v", rc)
	}
}

func TestPrepareMediaTextOnlyModelRejectsImage(t *testing.T) {
	caps := testMediaBaseCaps() // 无图片能力
	msgs := []map[string]any{{"role": "user", "content": []any{
		map[string]any{"type": "text", "text": "hi"},
		mediaTestImagePart(mediaTestDataImage([]byte("x"))),
	}}}
	_, rc, err := prepareMedia(msgs, caps, "", "req-7", "trae")
	if err == nil || err.Code != "unsupported_media" || err.HTTPStatus != 400 {
		t.Fatalf("expected unsupported_media: %+v", err)
	}
	if len(rc.Dropped) != 1 || rc.Dropped[0].Reason != mediaDropUnsupportedImage {
		t.Fatalf("receipt dropped wrong: %+v", rc)
	}
	if rc.Delivered.Images != 0 {
		t.Fatalf("nothing delivered: %+v", rc)
	}
}

func TestPrepareMediaUnsupportedFilesWhenBridgeSaysNo(t *testing.T) {
	caps := testMediaBaseCaps()
	caps.SupportsFiles = false
	caps.FileTextFallback = false
	msgs := []map[string]any{{"role": "user", "content": []any{
		mediaTestFilePart("a.txt", "text/plain", []byte("hello")),
	}}}
	_, rc, err := prepareMedia(msgs, caps, "", "req-8", "x")
	if err == nil || err.Code != "unsupported_media" {
		t.Fatalf("expected unsupported_media: %+v", err)
	}
	if len(rc.Dropped) != 1 || rc.Dropped[0].Reason != mediaDropUnsupportedFile {
		t.Fatalf("dropped wrong: %+v", rc)
	}
}

func TestPrepareMediaStrictImageCountExceeded(t *testing.T) {
	caps := testMediaCapsWithImages(2, 24<<20)
	msgs := []map[string]any{{"role": "user", "content": []any{
		mediaTestImagePart(mediaTestDataImage([]byte("a"))),
		mediaTestImagePart(mediaTestDataImage([]byte("b"))),
		mediaTestImagePart(mediaTestDataImage([]byte("c"))),
	}}}
	_, rc, err := prepareMedia(msgs, caps, "strict", "req-9", "doubao")
	if err == nil || err.Code != "media_count_exceeded" || err.HTTPStatus != 400 {
		t.Fatalf("expected media_count_exceeded: %+v", err)
	}
	if len(rc.Dropped) != 1 || rc.Dropped[0].Reason != mediaDropTooManyImages {
		t.Fatalf("dropped wrong: %+v", rc)
	}
}

func TestPrepareMediaImageTooLarge(t *testing.T) {
	caps := testMediaCapsWithImages(6, 10)
	msgs := []map[string]any{{"role": "user", "content": []any{
		map[string]any{"type": "text", "text": "big"},
		mediaTestImagePart(mediaTestDataImage([]byte("0123456789abcdef"))),
	}}}
	out, rc, err := prepareMedia(msgs, caps, "", "req-10", "doubao")
	if err != nil {
		t.Fatalf("non-strict should not error: %v", err)
	}
	if rc.Delivered.Images != 0 || len(rc.Dropped) != 1 || rc.Dropped[0].Reason != mediaDropImageTooLarge {
		t.Fatalf("image should be dropped as too large: %+v", rc)
	}
	if len(mediaTestCollectImageURLs(out)) != 0 {
		t.Fatalf("oversized image part should be removed")
	}
}

func TestPrepareMediaStrictFileTooLarge(t *testing.T) {
	caps := testMediaBaseCaps()
	caps.MaxFileBytes = 4
	msgs := []map[string]any{{"role": "user", "content": []any{
		mediaTestFilePart("a.txt", "text/plain", []byte("hello world")),
	}}}
	_, rc, err := prepareMedia(msgs, caps, "strict", "req-11", "doubao")
	if err == nil || err.Code != "media_too_large" || err.HTTPStatus != 413 {
		t.Fatalf("expected media_too_large: %+v", err)
	}
	if len(rc.Dropped) != 1 || rc.Dropped[0].Reason != mediaDropFileTooLarge {
		t.Fatalf("dropped wrong: %+v", rc)
	}
}

func TestPrepareMediaNativeFilePassthrough(t *testing.T) {
	caps := testMediaBaseCaps()
	caps.SupportsNativeFiles = true
	caps.FileTextFallback = false
	msgs := []map[string]any{{"role": "user", "content": []any{
		mediaTestFilePart("photo.pdf", "application/pdf", []byte("%PDF\x00binary")),
	}}}
	out, rc, err := prepareMedia(msgs, caps, "", "req-12", "x")
	if err != nil {
		t.Fatal(err)
	}
	if rc.Delivered.Files != 1 || len(rc.Dropped) != 0 || len(rc.TextFallback) != 0 {
		t.Fatalf("native file should be delivered: %+v", rc)
	}
	if got := mediaTestCollectFileNames(out); len(got) != 1 || got[0] != "photo.pdf" {
		t.Fatalf("native file part should stay: %v", got)
	}
}

func TestPrepareMediaInvalidParts(t *testing.T) {
	caps := testMediaCapsWithImages(6, 24<<20)
	cases := [][]map[string]any{
		{{"role": "user", "content": []any{map[string]any{"type": "image_url", "image_url": map[string]any{}}}}},
		{{"role": "user", "content": []any{map[string]any{"type": "image_url", "image_url": map[string]any{"url": "ftp://x/a.png"}}}}},
		{{"role": "user", "content": []any{map[string]any{"type": "image_url", "image_url": map[string]any{"url": "data:image/png;base64,!!!"}}}}},
		{{"role": "user", "content": []any{map[string]any{"type": "file", "file": map[string]any{"filename": "a.txt"}}}}},
	}
	for i, msgs := range cases {
		_, _, err := prepareMedia(msgs, caps, "", "req-x", "doubao")
		if err == nil || err.Code != "invalid_media_part" || err.HTTPStatus != 400 {
			t.Fatalf("case %d: expected invalid_media_part, got %+v", i, err)
		}
	}
}

func TestPrepareMediaPlainTextUnchanged(t *testing.T) {
	caps := testMediaBaseCaps()
	msgs := []map[string]any{mediaTestTextMsg("system", "sys"), mediaTestTextMsg("user", "hello")}
	out, rc, err := prepareMedia(msgs, caps, "", "req-13", "doubao")
	if err != nil {
		t.Fatal(err)
	}
	if rc.Received.Images != 0 || rc.Received.Files != 0 || len(rc.Dropped) != 0 {
		t.Fatalf("expected empty receipt: %+v", rc)
	}
	if len(out) != 2 || out[1]["content"] != "hello" {
		t.Fatalf("plain messages should be unchanged: %+v", out)
	}
}
