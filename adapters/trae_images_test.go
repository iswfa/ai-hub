package adapters

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

func traeTestPNGDataURI() string {
	png := []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A, 9, 8, 7, 6}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)
}

func TestTraeCollectImageInputs(t *testing.T) {
	url := traeTestPNGDataURI()
	msgs := []map[string]any{
		{"role": "system", "content": []any{map[string]any{"type": "image_url", "image_url": map[string]any{"url": url}}}},
		{"role": "user", "content": []any{
			map[string]any{"type": "text", "text": "look"},
			map[string]any{"type": "image_url", "image_url": map[string]any{"url": url}},
		}},
		{"role": "assistant", "content": "ok"},
		{"role": "user", "content": []any{
			map[string]any{"type": "input_image", "image_url": url},
		}},
	}
	imgs, err := traeCollectImageInputs(context.Background(), http.DefaultClient, msgs)
	if err != nil {
		t.Fatal(err)
	}
	if len(imgs) != 3 {
		t.Fatalf("images=%d want 3", len(imgs))
	}
	for i, img := range imgs {
		if img.mime != "image/png" || img.ext != "png" || len(img.data) == 0 {
			t.Fatalf("img %d wrong: %+v", i, img)
		}
	}
}

func TestTraeCollectImageInputsRejectsOversizeAndBadMime(t *testing.T) {
	// 伪造一个声称在 data URL 里但字节不是图片的数据
	bad := "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte("not-an-image"))
	msgs := []map[string]any{{"role": "user", "content": []any{
		map[string]any{"type": "image_url", "image_url": map[string]any{"url": bad}},
	}}}
	_, err := traeCollectImageInputs(context.Background(), http.DefaultClient, msgs)
	if err == nil {
		t.Fatalf("expected mime sniff failure")
	}
	me, ok := err.(*MediaError)
	if !ok || me.Code != "media_upload_failed" || me.Adapter != "trae" {
		t.Fatalf("error wrong: %#v", err)
	}
}

func TestTraeImagePlaceholdersAndBody(t *testing.T) {
	url := traeTestPNGDataURI()
	msgs := []map[string]any{
		{"role": "system", "content": "sys"},
		{"role": "user", "content": []any{
			map[string]any{"type": "text", "text": "look"},
			map[string]any{"type": "image_url", "image_url": map[string]any{"url": url}},
		}},
		{"role": "assistant", "content": "ok"},
		{"role": "user", "content": []any{
			map[string]any{"type": "text", "text": "again"},
			map[string]any{"type": "image_url", "image_url": map[string]any{"url": url}},
		}},
	}
	prompt, _ := traeFlattenMessages(msgs)
	if !strings.Contains(prompt, "[Image #1]") || !strings.Contains(prompt, "[Image #2]") {
		t.Fatalf("prompt placeholders missing: %q", prompt)
	}
	body := TraeBuildAgentV3Body(msgs, "m", "tok", "uid", "dev", "3.4.38", "", time.Now(), []string{"id1", "id2"})
	var q []map[string]any
	if err := json.Unmarshal([]byte(body["query"].(string)), &q); err != nil {
		t.Fatal(err)
	}
	if len(q) != 3 || q[0]["type"] != "text" {
		t.Fatalf("query wrong: %v", q)
	}
	if q[1]["type"] != "image" || q[1]["data"].(map[string]any)["image_id"] != "id1" {
		t.Fatalf("query image 1 wrong: %v", q[1])
	}
	if q[2]["data"].(map[string]any)["image_id"] != "id2" {
		t.Fatalf("query image 2 wrong: %v", q[2])
	}
	ui := body["user_input"].(map[string]any)
	umsgs := ui["messages"].([]map[string]any)
	if len(umsgs) != 3 || umsgs[1]["type"] != "image" || umsgs[1]["image_id"] != "id1" {
		t.Fatalf("user_input.messages wrong: %v", umsgs)
	}
	// 网关要求 mcp_tool_name 是对象；发数组会 400（cannot unmarshal array into ... map）。
	if _, ok := body["mcp_tool_name"].(map[string]any); !ok {
		t.Fatalf("mcp_tool_name must be a map, got %T", body["mcp_tool_name"])
	}
	// 无图时退回纯文本（保持旧行为）
	plain := TraeBuildAgentV3Body([]map[string]any{{"role": "user", "content": "hi"}}, "m", "tok", "uid", "dev", "", "", time.Now(), nil)
	var pq []map[string]any
	_ = json.Unmarshal([]byte(plain["query"].(string)), &pq)
	if len(pq) != 1 || pq[0]["type"] != "text" {
		t.Fatalf("plain query wrong: %v", pq)
	}
}

func TestTraeUploadEnvelopeHelpers(t *testing.T) {
	doc := map[string]any{
		"Result": map[string]any{
			"data": map[string]any{
				"store_infos":  []any{map[string]any{"store_uri": "/bucket/x.png", "auth": "auth-token"}},
				"upload_hosts": []any{map[string]any{"host": "https://upload.example.com"}},
				"session_key":  "sk-1",
			},
		},
	}
	info := traeUnwrapEnvelope(doc)
	store := traeFirstStoreInfo(info)
	if store == nil || traeFieldStr(store, "store_uri", "storeUri") != "/bucket/x.png" {
		t.Fatalf("store wrong: %v", store)
	}
	if h := traeFirstUploadHost(info["upload_hosts"]); h != "https://upload.example.com" {
		t.Fatalf("host wrong: %q", h)
	}
	if id := traeOverrideResourceID(map[string]any{"data": map[string]any{"override_resource_id": "rid-1"}}); id != "rid-1" {
		t.Fatalf("override id wrong: %q", id)
	}
}
