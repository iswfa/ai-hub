package adapters

// 搭子设置：用户自选上下文预算（contextBudgets），对齐 DSH dumate-pro 插件。
//
// 语义（照 DSH dumate-pro 的 effectiveContextWindow / selectedBudget，与 workbuddy 不同）：
//   - 原生窗口 ≤ 200K 的模型：没有选择控件，直接用原生；
//   - 原生窗口 > 200K 的模型：两档——savedBudget == native 表示"选原生"，
//     其它任何值（含缺省）都按 200K 预算（DEFAULT_CONTEXT_BUDGET）；
//   - 删掉 key = 默认 200K（不是跟随原生）。
//
// 这是设置接口，不是 UI：接入方读写 contextBudgets 自己决定给用户什么选项。
// 存储位置是 hub 的 --data 目录（0600）。

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const dumateDefaultContextBudget = 200000

type dumateBridgeSettings struct {
	ContextBudgets  map[string]int    `json:"contextBudgets,omitempty"`
	EnabledModelIDs []string          `json:"enabledModelIds,omitempty"`
	AutoLevels      map[string]string `json:"autoLevels,omitempty"`
}

func (d *Dumate) settingsFilePath() string {
	return filepath.Join(d.dataDir, "dumate-settings.json")
}

func (d *Dumate) loadSettingsLocked() {
	if d.settingsLoaded {
		return
	}
	d.settingsLoaded = true
	raw, err := os.ReadFile(d.settingsFilePath())
	if err != nil {
		return
	}
	var s dumateBridgeSettings
	if json.Unmarshal(raw, &s) == nil {
		d.settings = s
	}
}

func (d *Dumate) saveSettingsLocked() error {
	raw, err := json.MarshalIndent(d.settings, "", "  ")
	if err != nil {
		return err
	}
	path := d.settingsFilePath()
	if path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o600)
}

// Settings 实现 adapters.SettingsProvider。
func (d *Dumate) Settings() map[string]any {
	d.settingsMu.Lock()
	d.loadSettingsLocked()
	budgets := make(map[string]int, len(d.settings.ContextBudgets))
	for k, v := range d.settings.ContextBudgets {
		budgets[k] = v
	}
	levels := make(map[string]string, len(d.settings.AutoLevels))
	for k, v := range d.settings.AutoLevels {
		levels[k] = v
	}
	enabled := append([]string(nil), d.settings.EnabledModelIDs...)
	if enabled == nil {
		enabled = []string{}
	}
	d.settingsMu.Unlock()
	return map[string]any{
		"contextBudgets":  budgets,
		"enabledModelIds": enabled,
		"autoLevels":      levels,
	}
}

// UpdateSettings 实现 adapters.SettingsProvider；只接受 contextBudgets 白名单字段。
func (d *Dumate) UpdateSettings(patch map[string]any) error {
	d.settingsMu.Lock()
	defer d.settingsMu.Unlock()
	d.loadSettingsLocked()
	for k, v := range patch {
		switch k {
		case "contextBudgets":
			budgets, err := parseDumateContextBudgets(v)
			if err != nil {
				return fmt.Errorf("contextBudgets %w", err)
			}
			d.settings.ContextBudgets = budgets
		case "enabledModelIds":
			ids, err := parseStringListSetting(v)
			if err != nil {
				return fmt.Errorf("enabledModelIds %w", err)
			}
			d.settings.EnabledModelIDs = ids
		case "autoLevels":
			levels, err := parseDumateAutoLevels(v)
			if err != nil {
				return fmt.Errorf("autoLevels %w", err)
			}
			d.settings.AutoLevels = levels
		default:
			return fmt.Errorf("未知设置项：%s", k)
		}
	}
	return d.saveSettingsLocked()
}

// parseDumateAutoLevels 解析 {text:L0/L1/L2, mm:L0/L1/L2}；只认两通道三档。
func parseDumateAutoLevels(v any) (map[string]string, error) {
	out := map[string]string{}
	switch t := v.(type) {
	case nil:
		return out, nil
	case map[string]any:
		for k, val := range t {
			s, ok := val.(string)
			if !ok {
				return nil, fmt.Errorf("%s 档位必须是字符串", k)
			}
			out[k] = strings.ToUpper(strings.TrimSpace(s))
		}
	case map[string]string:
		for k, s := range t {
			out[k] = strings.ToUpper(strings.TrimSpace(s))
		}
	default:
		return nil, fmt.Errorf("必须是 {text,mm}→L0/L1/L2 对象")
	}
	for k, level := range out {
		if k != "text" && k != "mm" {
			return nil, fmt.Errorf("通道 %q 非法（只认 text/mm）", k)
		}
		if level != "L0" && level != "L1" && level != "L2" {
			return nil, fmt.Errorf("档位 %q 非法（只认 L0/L1/L2）", level)
		}
	}
	return out, nil
}

// parseDumateContextBudgets 严格校验（照 DSH strictContextBudgets）：非空 id + 正整数，否则整批拒绝。
func parseDumateContextBudgets(v any) (map[string]int, error) {
	out := map[string]int{}
	switch t := v.(type) {
	case nil:
		return out, nil
	case map[string]any:
		for k, val := range t {
			n, ok := numberValue(val)
			if strings.TrimSpace(k) == "" || !ok || n <= 0 || n != float64(int(n)) {
				return nil, fmt.Errorf("模型 %q 的预算必须是正整数", k)
			}
			out[strings.TrimSpace(k)] = int(n)
		}
	case map[string]int:
		for k, n := range t {
			if strings.TrimSpace(k) == "" || n <= 0 {
				return nil, fmt.Errorf("模型 %q 的预算必须是正整数", k)
			}
			out[strings.TrimSpace(k)] = n
		}
	default:
		return nil, fmt.Errorf("必须是 modelId→budget 的对象")
	}
	return out, nil
}

// dumateEffectiveContextWindow 照 DSH：≤200K 用原生；>200K 时 saved==native 用原生，否则 200K。
func dumateEffectiveContextWindow(native int, saved int) int {
	if native <= 0 {
		return 0
	}
	if native <= dumateDefaultContextBudget {
		return native
	}
	if saved == native {
		return native
	}
	return dumateDefaultContextBudget
}

// contextBudgetFor 返回某模型保存的原始 budget（raw id，不带桥前缀）；0=未设置。
func (d *Dumate) contextBudgetFor(rawID string) int {
	d.settingsMu.Lock()
	d.loadSettingsLocked()
	b := d.settings.ContextBudgets[rawID]
	d.settingsMu.Unlock()
	return b
}

// enabledModelIDSet 返回启用模型集合；nil=未设置（全部启用）。
func (d *Dumate) enabledModelIDSet() map[string]bool {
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
		set["dumate/"+id] = true
	}
	return set
}

// autoLevelFor 返回某通道（text/mm）用户选的档位；缺省 L0（照 DSH DEFAULT_AUTO_LEVELS）。
func (d *Dumate) autoLevelFor(track string) string {
	d.settingsMu.Lock()
	d.loadSettingsLocked()
	lv := d.settings.AutoLevels[track]
	d.settingsMu.Unlock()
	if lv == "" {
		return "L0"
	}
	return lv
}
