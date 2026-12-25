package doubao

// 豆包项目（对齐 DSH doubao-plus 的 /im/project/* 命令）。
//
// 会话只能在创建时归属项目：option.conversation_init_option.project_id（并重复在
// general_task_param.task_input_json.project_context）。事后 move 会被 712017004 拒绝。
// 项目接口用的 content-type 必须是 "application/json; encoding=utf-8"。

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
)

// Project 是一个豆包项目。
type Project struct {
	ProjectID         string `json:"projectId"`
	Name              string `json:"name"`
	ConversationCount int    `json:"conversationCount,omitempty"`
}

func (c *Client) postImCommand(ctx context.Context, a *Account, path string, cmd int, uplinkKey string, uplinkBody map[string]any) (map[string]any, error) {
	payload := map[string]any{
		"cmd":         cmd,
		"uplink_body": map[string]any{uplinkKey: uplinkBody},
		"sequence_id": NewUUID(),
		"channel":     2,
		"version":     "1",
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	u := UpstreamBase + path
	if q := SecurityParams(a).Encode(); q != "" {
		u += "?" + q
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	setUpstreamHeaders(req, a)
	req.Header.Set("Content-Type", "application/json; encoding=utf-8")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("请求豆包项目接口失败: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("豆包项目接口 HTTP %d: %s", resp.StatusCode, truncate(string(raw), 200))
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("豆包项目接口响应解析失败: %s", truncate(string(raw), 200))
	}
	if code := intOf(doc["status_code"]); code != 0 {
		return nil, fmt.Errorf("豆包项目接口拒绝 (status_code=%d %v)", code, doc["status_desc"])
	}
	down, _ := doc["downlink_body"].(map[string]any)
	if down == nil {
		down = map[string]any{}
	}
	return down, nil
}

// ListProjects 列出当前账号的项目（cmd 4605）。
func (c *Client) ListProjects(ctx context.Context, a *Account) ([]Project, error) {
	down, err := c.postImCommand(ctx, a, "/im/project/list", 4605, "list_projects_uplink_body", map[string]any{
		"limit":                      50,
		"include_invisible_projects": true,
		"sort_type":                  1,
		"group_conversation_filter_param": map[string]any{
			"exclude_archive": true,
		},
	})
	if err != nil {
		return nil, err
	}
	body, _ := down["list_projects_downlink_body"].(map[string]any)
	rows, _ := body["projects"].([]any)
	out := make([]Project, 0, len(rows))
	for _, it := range rows {
		p, ok := it.(map[string]any)
		if !ok {
			continue
		}
		id, _ := p["project_id"].(string)
		if id == "" {
			continue
		}
		if st, ok := p["status"]; ok && intOf(st) != 1 {
			continue
		}
		name, _ := p["name"].(string)
		out = append(out, Project{ProjectID: id, Name: name, ConversationCount: intOf(p["conversation_count"])})
	}
	return out, nil
}

// CreateProject 新建项目（cmd 4600）。
func (c *Client) CreateProject(ctx context.Context, a *Account, name string) (*Project, error) {
	down, err := c.postImCommand(ctx, a, "/im/project/create", 4600, "create_project_uplink_body", map[string]any{"name": name})
	if err != nil {
		return nil, err
	}
	body, _ := down["create_project_downlink_body"].(map[string]any)
	row, _ := body["project"].(map[string]any)
	id, _ := row["project_id"].(string)
	if id == "" {
		return nil, fmt.Errorf("豆包创建项目但没有返回 project_id")
	}
	p := &Project{ProjectID: id, Name: name}
	if n, ok := row["name"].(string); ok && n != "" {
		p.Name = n
	}
	return p, nil
}

// EnsureProject 按名字查找项目，不存在则创建（对齐 DSH ensureProject）。
func (c *Client) EnsureProject(ctx context.Context, a *Account, name string) (*Project, error) {
	projects, err := c.ListProjects(ctx, a)
	if err != nil {
		return nil, err
	}
	for i := range projects {
		if projects[i].Name == name {
			return &projects[i], nil
		}
	}
	return c.CreateProject(ctx, a, name)
}

// DeleteProject 删除项目（cmd 4602；测试/显式清理用，对齐 DSH deleteProject）。
func (c *Client) DeleteProject(ctx context.Context, a *Account, projectID string) error {
	down, err := c.postImCommand(ctx, a, "/im/project/delete", 4602, "delete_project_uplink_body", map[string]any{
		"project_id": projectID,
	})
	if err != nil {
		return err
	}
	body, _ := down["delete_project_downlink_body"].(map[string]any)
	if ok, _ := body["success"].(bool); !ok {
		return fmt.Errorf("豆包拒绝删除该项目（success 不是 true）")
	}
	return nil
}
