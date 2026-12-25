package doubao

// 「工作任务 · 本地电脑」请求参数（对照 DSH doubao-plus buildGeneralTaskParam）。
//
// 缺 general_task_param 时服务端不会把这个回合挂到本机 tool_local 通道上：
// 任务回合拿不到 unique_key/msg_id 路由，msg/ack 直接 710010702，流还可能一直等。

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
)

// taskClientEnvID 每个进程一个（DSH 的 CLIENT_ENV_ID 也是 per-process）。
var taskClientEnvID = NewUUID()

// AgentWorkspaceFor 返回工作区里给豆包 agent 自己用的目录（对齐 DSH 的 agent_mode/workspace）。
func AgentWorkspaceFor(workspace string) string {
	if workspace == "" {
		if wd, err := os.Getwd(); err == nil {
			workspace = wd
		} else {
			workspace = os.TempDir()
		}
	}
	return filepath.Join(workspace, ".doubao", "agent_mode", "workspace")
}

// BuildGeneralTaskParam 构造 option.general_task_param / ext.general_task_param。
func BuildGeneralTaskParam(a *Account, localMessageID, workspace, text, projectID, projectName string) map[string]any {
	if workspace == "" {
		workspace = os.Getenv("HUB_DOUBAO_WORKSPACE")
	}
	if workspace == "" {
		if wd, err := os.Getwd(); err == nil {
			workspace = wd
		} else {
			workspace = os.TempDir()
		}
	}
	agentWorkspace := AgentWorkspaceFor(workspace)
	deviceID := ""
	aid := ""
	if a != nil {
		deviceID = a.DeviceID
		aid = a.AppIDValue()
	}
	taskInputMap := map[string]any{
		"text":   text,
		"files":  []any{},
		"skills": []any{},
	}
	if projectID != "" {
		taskInputMap["agents_md"] = map[string]any{"files": []any{}, "state": 2}
		taskInputMap["project_context"] = map[string]any{
			"project_id":      projectID,
			"project_name":    projectName,
			"projectUserRole": "owner",
			"folders":         []any{},
		}
	}
	taskInput := ""
	if raw, err := json.Marshal(taskInputMap); err == nil {
		taskInput = string(raw)
	}
	osName := runtime.GOOS
	if osName == "windows" {
		osName = "Windows"
	}
	out := map[string]any{
		"thread_local_message_id": []any{localMessageID},
		"client_option": map[string]any{
			"shared_folder_path": []any{workspace, agentWorkspace},
			"enable_sandbox":     true,
			"os":                 osName,
			"client_env_id":      taskClientEnvID,
			"sandbox_id":         "route-" + NewUUID(),
			"workspace":          workspace,
			"agent_workspace": map[string]any{
				"agent_workspace":   agentWorkspace,
				"local_skill_paths": []any{},
			},
			"sandbox_auth_type": 2,
		},
		"runtime_type":             2,
		"need_modify_conversation": false,
		"agent_task_param": map[string]any{
			"runtime_type":      2,
			"device_name":       hostname(),
			"workspace":         workspace,
			"local_device_id":   deviceID,
			"local_app_id":      aid,
			"sandbox_auth_type": 2,
		},
		"agent_task_param_change": map[string]any{
			"runtime_changed":           false,
			"device_changed":            false,
			"sandbox_auth_type_changed": false,
		},
	}
	if taskInput != "" {
		out["task_input_json"] = taskInput
	}
	if projectID != "" {
		out["project_id"] = projectID
		out["project_version"] = "0"
	}
	return out
}

func hostname() string {
	h, err := os.Hostname()
	if err != nil || h == "" {
		return "windows"
	}
	return h
}
