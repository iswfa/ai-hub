package doubao

// 豆包额度摘要（对齐 DSH doubao-plus 的 fetchQuota / normalizeWindow）。
//
// 端点：POST https://www.doubao.com/alice/commerce/sale/subscription/quota/summary/
//  body：{"product_line":"membership"}
// 这是客户端「可用额度」面板的来源；老的 CreditSummary 只给一个 total_credit_num，
// 在部分账号上恒为 0，不能代表套餐/活动额度。

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// QuotaWindow 是某个滚动窗口（月度 / 活动赠送）的额度。
type QuotaWindow struct {
	Type             string   `json:"type"` // monthly / incentive
	WindowType       int      `json:"windowType,omitempty"`
	UsedPercent      float64  `json:"usedPercent"`
	RemainingPercent float64  `json:"remainingPercent"`
	Label            string   `json:"label,omitempty"`
	UsedAmount       *float64 `json:"usedAmount,omitempty"`
	TotalAmount      *float64 `json:"totalAmount,omitempty"`
	ResetsAt         int64    `json:"resetsAt,omitempty"`
	StartedAt        int64    `json:"startedAt,omitempty"`
	WindowMs         int64    `json:"windowMs,omitempty"`
	ResetUnknown     bool     `json:"resetUnknown,omitempty"`
	StartsOnUse      bool     `json:"startsOnUse,omitempty"`
}

// QuotaSummary 是额度接口的归一化结果。
type QuotaSummary struct {
	Exhausted  bool
	Windows    []QuotaWindow
	FetchedAt  int64
	Plan       string
	PlanActive *bool
	// 汇总（只统计同时给出 used/total 的窗口；没有则 nil，不编造 0）。
	Available *float64
	Total     *float64
	Used      *float64
}

func parseQuotaAmount(v any) *float64 {
	switch t := v.(type) {
	case float64:
		return &t
	case int:
		f := float64(t)
		return &f
	case string:
		s := strings.TrimSpace(strings.ReplaceAll(t, ",", ""))
		if s == "" {
			return nil
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return nil
		}
		return &f
	}
	return nil
}

func quotaNum(v any) (float64, bool) {
	f := parseQuotaAmount(v)
	if f == nil {
		return 0, false
	}
	return *f, true
}

func quotaInt(v any) int64 {
	f, ok := quotaNum(v)
	if !ok {
		return 0
	}
	return int64(f)
}

func mapQuotaWindowType(v int) string {
	switch v {
	case 3:
		return "incentive"
	case 4:
		return "monthly"
	}
	return ""
}

func hasActiveQuotaGroups(section map[string]any) bool {
	if section == nil {
		return false
	}
	groups, _ := section["window_limit_groups"].([]any)
	for _, g := range groups {
		gm, _ := g.(map[string]any)
		limits, _ := gm["window_limits"].([]any)
		if len(limits) > 0 {
			return true
		}
	}
	return false
}

// normalizeQuotaWindow 把服务端窗口归一化（对齐 DSH normalizeWindow）。
func normalizeQuotaWindow(raw map[string]any, label string) *QuotaWindow {
	wtNum, ok := quotaNum(raw["window_type"])
	if !ok {
		return nil
	}
	typ := mapQuotaWindowType(int(wtNum))
	if typ == "" {
		return nil
	}
	start := quotaInt(raw["start_time"])
	end := quotaInt(raw["end_time"])
	usedAmount := parseQuotaAmount(raw["used_amount"])
	totalAmount := parseQuotaAmount(raw["total_amount"])
	var fromAmounts *float64
	if usedAmount != nil && totalAmount != nil && *totalAmount > 0 {
		p := math.Min(100, math.Max(0, *usedAmount / *totalAmount * 100))
		fromAmounts = &p
	}
	used := float64(0)
	if p, ok := quotaNum(raw["used_percent"]); ok {
		used = p
	} else if fromAmounts != nil {
		used = *fromAmounts
	}
	w := &QuotaWindow{
		Type:             typ,
		WindowType:       int(wtNum),
		UsedPercent:      used,
		RemainingPercent: math.Max(0, 100-used),
		Label:            label,
		UsedAmount:       usedAmount,
		TotalAmount:      totalAmount,
	}
	if end <= 0 {
		w.ResetUnknown = true
		w.StartsOnUse = true
		return w
	}
	w.ResetsAt = end
	if start > 0 {
		w.StartedAt = start
		if end > start {
			w.WindowMs = end - start
		}
	} else {
		w.StartsOnUse = true
	}
	return w
}

func evaluateQuotaExhausted(data map[string]any) bool {
	getSection := func(k string) map[string]any {
		m, _ := data[k].(map[string]any)
		return m
	}
	winSec := getSection("window_limit_section")
	entSec := getSection("enterprise_window_limit_section")
	incSec := getSection("incentive_quota_section")
	flags := []bool{}
	addFlag := func(sec map[string]any, always bool) {
		if sec == nil {
			return
		}
		if !always && !hasActiveQuotaGroups(sec) {
			return
		}
		if v, ok := sec["usage_exhausted"].(bool); ok {
			flags = append(flags, v)
		}
	}
	addFlag(winSec, true)
	addFlag(entSec, false)
	addFlag(incSec, false)
	if len(flags) == 0 {
		for _, sec := range []map[string]any{winSec, entSec, incSec} {
			if v, ok := sec["usage_exhausted"].(bool); ok {
				flags = append(flags, v)
			}
		}
	}
	if len(flags) == 0 {
		return false
	}
	for _, f := range flags {
		if !f {
			return false
		}
	}
	return true
}

// QuotaSummary 读豆包额度摘要（客户端「可用额度」的同一接口）。
func (c *Client) QuotaSummary(ctx context.Context, a *Account) (*QuotaSummary, error) {
	raw, err := c.postJSON(ctx, a, "/alice/commerce/sale/subscription/quota/summary/", map[string]any{"product_line": "membership"})
	if err != nil {
		return nil, err
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("额度响应解析失败: %s", truncate(string(raw), 200))
	}
	if code, ok := quotaNum(doc["code"]); ok && code != 0 {
		msg, _ := doc["msg"].(string)
		if msg == "" {
			msg, _ = doc["message"].(string)
		}
		return nil, fmt.Errorf("豆包额度接口返回 code=%v%s", code, func() string {
			if msg != "" {
				return "：" + msg
			}
			return ""
		}())
	}
	data, ok := doc["data"].(map[string]any)
	if !ok || data == nil {
		return nil, fmt.Errorf("豆包额度响应缺少 data")
	}
	out := &QuotaSummary{FetchedAt: time.Now().UnixMilli(), Exhausted: evaluateQuotaExhausted(data)}
	// 对齐 DSH：窗口只取 window_limit_section 与 incentive_quota_section。
	for _, key := range []string{"window_limit_section", "incentive_quota_section"} {
		sec, _ := data[key].(map[string]any)
		if sec == nil {
			continue
		}
		groups, _ := sec["window_limit_groups"].([]any)
		for _, g := range groups {
			gm, _ := g.(map[string]any)
			label, _ := gm["feature_group_name"].(string)
			limits, _ := gm["window_limits"].([]any)
			for _, it := range limits {
				lm, _ := it.(map[string]any)
				if w := normalizeQuotaWindow(lm, label); w != nil {
					out.Windows = append(out.Windows, *w)
				}
			}
		}
	}
	// 汇总：只有同时给了 used/total 的窗口才计入；没有任何这样的窗口时为 nil。
	var avail, totalSum, usedSum float64
	sawAmount := false
	for _, w := range out.Windows {
		if w.UsedAmount == nil || w.TotalAmount == nil {
			continue
		}
		sawAmount = true
		usedSum += *w.UsedAmount
		totalSum += *w.TotalAmount
		avail += math.Max(0, *w.TotalAmount-*w.UsedAmount)
	}
	if sawAmount {
		out.Available = &avail
		out.Total = &totalSum
		out.Used = &usedSum
	}
	if cs, ok := data["current_subscription"].(map[string]any); ok {
		if disp, ok := cs["display"].(map[string]any); ok {
			if name, ok := disp["short_name"].(string); ok {
				out.Plan = name
			}
		}
	}
	if mi, ok := data["member_info"].(map[string]any); ok {
		if v, ok := mi["hasActiveSubscription"].(bool); ok {
			out.PlanActive = &v
		}
	}
	return out, nil
}
