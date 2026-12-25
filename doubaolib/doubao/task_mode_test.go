package doubao

import (
	"strings"
	"testing"
)

func TestBuildPayloadTaskRuntime(t *testing.T) {
	a := &Account{DeviceID: "dev-1", AppID: "1044603"}
	uk := "uk-fixed"
	ws := t.TempDir()
	p := BuildPayload(a, ChatRequest{
		Text: "hi", AgentMode: 1, TaskRuntime: true, UniqueKey: uk,
		ModelItemKey: "seed-2-2-preview", ModeID: "3", ReasoningEffort: "5", Workspace: ws,
	})
	option, _ := p["option"].(map[string]any)
	if option["unique_key"] != uk {
		t.Fatalf("unique_key = %v", option["unique_key"])
	}
	gtp, _ := option["general_task_param"].(map[string]any)
	if gtp == nil {
		t.Fatal("general_task_param missing when TaskRuntime=true")
	}
	clientOpt, _ := gtp["client_option"].(map[string]any)
	if clientOpt["workspace"] != ws {
		t.Fatalf("workspace = %v, want %q", clientOpt["workspace"], ws)
	}
	if _, ok := p["ext"].(map[string]any)["general_task_param"].(string); !ok {
		t.Fatal("ext.general_task_param missing")
	}

	p2 := BuildPayload(a, ChatRequest{Text: "hi", AgentMode: 1, UniqueKey: "uk2"})
	opt2, _ := p2["option"].(map[string]any)
	if _, exists := opt2["general_task_param"]; exists {
		t.Fatal("general_task_param must be absent when TaskRuntime=false")
	}
}

func TestBuildGeneralTaskParamIdentity(t *testing.T) {
	a := &Account{DeviceID: "dev-9", AppID: "1044603"}
	gtp := BuildGeneralTaskParam(a, "local-1", t.TempDir(), "hello", "", "")
	ap, _ := gtp["agent_task_param"].(map[string]any)
	if ap["local_device_id"] != "dev-9" || ap["local_app_id"] != "1044603" {
		t.Fatalf("agent_task_param = %#v", ap)
	}
	if gtp["runtime_type"] != 2 {
		t.Fatalf("runtime_type = %v", gtp["runtime_type"])
	}
}

func TestBuildPayloadProjectFields(t *testing.T) {
	a := &Account{DeviceID: "dev-1", AppID: "1044603"}
	ws := t.TempDir()
	p := BuildPayload(a, ChatRequest{
		Text: "hi", AgentMode: 1, TaskRuntime: true, UniqueKey: "uk-p",
		ModelItemKey: "seed-2-2-preview", ModeID: "3", ReasoningEffort: "5",
		Workspace: ws, ProjectID: "proj-1", ProjectName: "测试项目",
	})
	option, _ := p["option"].(map[string]any)
	cio, _ := option["conversation_init_option"].(map[string]any)
	if cio["project_id"] != "proj-1" {
		t.Fatalf("conversation_init_option = %#v", cio)
	}
	ext, _ := p["ext"].(map[string]any)
	if s, _ := ext["conversation_init_option"].(string); s == "" || !strings.Contains(s, "proj-1") {
		t.Fatalf("ext.conversation_init_option = %#v", ext["conversation_init_option"])
	}
	gtp, _ := option["general_task_param"].(map[string]any)
	if gtp["project_id"] != "proj-1" {
		t.Fatalf("general_task_param.project_id = %#v", gtp["project_id"])
	}
	taskInput, _ := gtp["task_input_json"].(string)
	if !strings.Contains(taskInput, "proj-1") || !strings.Contains(taskInput, "测试项目") {
		t.Fatalf("task_input_json = %s", taskInput)
	}
}
