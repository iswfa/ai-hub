package adapters

// 豆包设置（对齐 DSH doubao-plus 设置卡里可写的开关）：toolEmulation、enabledModelIds、
// 项目 id/名称。存储位置是 hub 的 --data 目录（0600），不依赖 DSH 宿主设置服务。

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type doubaoBridgeSettings struct {
	ToolEmulation   *bool    `json:"toolEmulation,omitempty"`
	EnabledModelIDs []string `json:"enabledModelIds,omitempty"`
	ProjectID       string   `json:"projectId,omitempty"`
	ProjectName     string   `json:"projectName,omitempty"`
	AutoCheckin     *bool    `json:"autoCheckin,omitempty"`
}

func (s *doubaoBridgeSettings) toolEmulationEnabled() bool {
	if s.ToolEmulation == nil {
		return true // DSH shim 默认开启；显式 false 才关
	}
	return *s.ToolEmulation
}

func (d *DoubaoNative) settingsFilePath() string {
	return filepath.Join(filepath.Dir(d.stateFile()), "doubao-settings.json")
}

// loadSettingsLocked 需要调用方持有 d.settingsMu。
func (d *DoubaoNative) loadSettingsLocked() {
	if d.settingsLoaded {
		return
	}
	d.settingsLoaded = true
	raw, err := os.ReadFile(d.settingsFilePath())
	if err != nil {
		return
	}
	var s doubaoBridgeSettings
	if json.Unmarshal(raw, &s) == nil {
		d.settings = s
	}
}

func (d *DoubaoNative) saveSettingsLocked() error {
	raw, err := json.MarshalIndent(d.settings, "", "  ")
	if err != nil {
		return err
	}
	path := d.settingsFilePath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o600)
}

// Settings 实现 adapters.SettingsProvider。
func (d *DoubaoNative) Settings() map[string]any {
	d.settingsMu.Lock()
	d.loadSettingsLocked()
	s := d.settings
	d.settingsMu.Unlock()
	ids := append([]string(nil), s.EnabledModelIDs...)
	if ids == nil {
		ids = []string{}
	}
	return map[string]any{
		"toolEmulation":   s.toolEmulationEnabled(),
		"enabledModelIds": ids,
		"projectId":       s.ProjectID,
		"projectName":     s.ProjectName,
		"autoCheckin":     s.AutoCheckin != nil && *s.AutoCheckin,
	}
}

// UpdateSettings 实现 adapters.SettingsProvider；只接受白名单字段。
func (d *DoubaoNative) UpdateSettings(patch map[string]any) error {
	d.settingsMu.Lock()
	defer d.settingsMu.Unlock()
	d.loadSettingsLocked()
	next := d.settings
	for k, v := range patch {
		switch k {
		case "toolEmulation":
			b, ok := v.(bool)
			if !ok {
				return fmt.Errorf("toolEmulation 必须是布尔值")
			}
			next.ToolEmulation = &b
		case "enabledModelIds":
			ids, err := parseStringListSetting(v)
			if err != nil {
				return fmt.Errorf("enabledModelIds %w", err)
			}
			next.EnabledModelIDs = ids
		case "projectId":
			s, ok := v.(string)
			if !ok {
				return fmt.Errorf("projectId 必须是字符串")
			}
			next.ProjectID = strings.TrimSpace(s)
		case "projectName":
			s, ok := v.(string)
			if !ok {
				return fmt.Errorf("projectName 必须是字符串")
			}
			next.ProjectName = strings.TrimSpace(s)
		case "autoCheckin":
			b, ok := v.(bool)
			if !ok {
				return fmt.Errorf("autoCheckin 必须是布尔值")
			}
			next.AutoCheckin = &b
		default:
			return fmt.Errorf("未知设置项：%s", k)
		}
	}
	d.settings = next
	return d.saveSettingsLocked()
}

func parseStringListSetting(v any) ([]string, error) {
	var raw []string
	switch t := v.(type) {
	case nil:
		return []string{}, nil
	case []string:
		raw = t
	case []any:
		for _, it := range t {
			s, ok := it.(string)
			if !ok {
				return nil, fmt.Errorf("必须是字符串数组")
			}
			raw = append(raw, s)
		}
	default:
		return nil, fmt.Errorf("必须是字符串数组")
	}
	out := make([]string, 0, len(raw))
	seen := map[string]bool{}
	for _, s := range raw {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out, nil
}

func (d *DoubaoNative) toolEmulationEnabled() bool {
	d.settingsMu.Lock()
	d.loadSettingsLocked()
	on := d.settings.toolEmulationEnabled()
	d.settingsMu.Unlock()
	return on
}

func (d *DoubaoNative) enabledModelIDSet() map[string]bool {
	d.settingsMu.Lock()
	d.loadSettingsLocked()
	ids := append([]string(nil), d.settings.EnabledModelIDs...)
	d.settingsMu.Unlock()
	if len(ids) == 0 {
		return nil
	}
	set := make(map[string]bool, len(ids)*2)
	for _, id := range ids {
		set[id] = true
		set["doubao/"+id] = true
	}
	return set
}

func (d *DoubaoNative) filterEnabledModels(models []Model) []Model {
	set := d.enabledModelIDSet()
	if len(set) == 0 {
		return models
	}
	out := make([]Model, 0, len(models))
	for _, m := range models {
		if set[m.ID] || set[m.Raw] {
			out = append(out, m)
		}
	}
	return out
}

func (d *DoubaoNative) projectDefaults() (id, name string) {
	d.settingsMu.Lock()
	d.loadSettingsLocked()
	id, name = d.settings.ProjectID, d.settings.ProjectName
	d.settingsMu.Unlock()
	return id, name
}
