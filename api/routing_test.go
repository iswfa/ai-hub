package api

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"testing"
)

func TestRoutingAPIContract(t *testing.T) {
	srv := newAPIForTest(t, false, nil)
	defer srv.Close()

	// GET /api/routing 声明
	resp, err := http.Get(srv.URL + "/api/routing")
	if err != nil {
		t.Fatal(err)
	}
	var decl map[string]any
	if json.NewDecoder(resp.Body).Decode(&decl) != nil {
		t.Fatal("bad declaration")
	}
	resp.Body.Close()
	caps, _ := decl["capabilities"].(map[string]any)
	if caps == nil || caps["schemaVersion"] == nil || caps["endpoints"] == nil {
		t.Fatalf("capabilities missing: %+v", decl)
	}
	bridges, _ := caps["bridges"].([]any)
	if len(bridges) != 1 {
		t.Fatalf("should auto-discover 1 bridge: %v", bridges)
	}

	// PUT /api/routing/gates 部分更新：只改 maxConcurrentGlobal
	req, _ := http.NewRequest(http.MethodPut, srv.URL+"/api/routing/gates", bytes.NewBufferString(`{"maxConcurrentGlobal":1,"onSaturated":"fail"}`))
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("update gates failed: %d %s", resp.StatusCode, body)
	}
	var gatesResp map[string]any
	_ = json.Unmarshal(body, &gatesResp)
	pol, _ := gatesResp["policy"].(map[string]any)
	gates, _ := pol["gates"].(map[string]any)
	if gates["maxConcurrentGlobal"] != float64(1) || gates["onSaturated"] != "fail" {
		t.Fatalf("gates not applied: %v", gates)
	}

	// PUT /api/routing/enabled：白名单必须生效
	req, _ = http.NewRequest(http.MethodPut, srv.URL+"/api/routing/enabled", bytes.NewBufferString(`{"enabledBridges":["fake"]}`))
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !bytes.Contains(body, []byte(`"fake"`)) {
		t.Fatalf("enabled not applied: %d %s", resp.StatusCode, body)
	}

	// 未知字段 / 未知桥应 400
	req, _ = http.NewRequest(http.MethodPut, srv.URL+"/api/routing", bytes.NewBufferString(`{"enabledBridges":["nope"]}`))
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Fatalf("unknown bridge should be 400, got %d", resp.StatusCode)
	}
}
