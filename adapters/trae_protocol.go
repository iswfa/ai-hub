package adapters

// Trae 协议纯函数（移植自 dsh-connect-trae，MIT）。不依赖活凭据/网络，便于单测。
// 涵盖：模型目录解析、促销(activity_discount)判定、agent-v3 请求体 GCM 加密与 SSE 解析、
// 签到 9074 退避/错峰。真机接线在 trae.go（待活凭据验证）。

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
	_ "time/tzdata" // 内嵌时区库，保证促销闲时窗判定跨平台可用
)

// ---- 小工具 ----

func traeFinite(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		if !math.IsNaN(n) && !math.IsInf(n, 0) {
			return n, true
		}
	case float32:
		f := float64(n)
		if !math.IsNaN(f) && !math.IsInf(f, 0) {
			return f, true
		}
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case json.Number:
		if f, err := n.Float64(); err == nil {
			return f, true
		}
	}
	return 0, false
}

func traeFinitePositive(v any) (float64, bool) {
	f, ok := traeFinite(v)
	return f, ok && f > 0
}

func traeRecord(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return nil
}

func traeStr(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

// ---- 模型目录解析（remote /models 真实响应：data.list[].models[]） ----

type TraeCatalogModel struct {
	ID               string
	Name             string
	ContextWindow    int
	MaxContextWindow int
	MaxTokens        int
	CreditMultiplier *float64
	ActivityDiscount *TraeActivityDiscount
	Multimodal       bool
	Reasoning        *TraeReasoning
	Usage            string
	ConfigSource     int
	Function         string
}

// TraeReasoning 模型推理档位（reasoning_effort_config）。
type TraeReasoning struct {
	SupportedEfforts []string
	DefaultEffort    string
}

// traeFeatures 解模型 features 字段（JSON 字符串，含 consumption_rate/activity_discount 等）。
func traeFeatures(m map[string]any) map[string]any {
	raw := traeStr(m["features"])
	if raw == "" {
		return nil
	}
	var f map[string]any
	if json.Unmarshal([]byte(raw), &f) != nil {
		return nil
	}
	return f
}

// traeFeaturesCreditMultiplier 从 features.consumption_rate.data.rate 取倍率。
func traeFeaturesCreditMultiplier(features map[string]any) *float64 {
	cr := traeRecord(features["consumption_rate"])
	if cr == nil || cr["enable"] != true {
		return nil
	}
	data := traeRecord(cr["data"])
	if data == nil {
		return nil
	}
	if f, ok := traeFinitePositive(data["rate"]); ok {
		return &f
	}
	return nil
}

// TraeParseCatalog 把 remote /models 的 models 数组解析成模型表（first-wins 去重）。
// 真实字段：name(id)/display_name/context_window_tokens/features/multimodal/reasoning_effort_config。
func TraeParseCatalog(rawModels []any, function string) []TraeCatalogModel {
	byID := map[string]*TraeCatalogModel{}
	var order []string
	for _, raw := range rawModels {
		m := traeRecord(raw)
		if m == nil {
			continue
		}
		id := traeStr(m["name"])
		if id == "" {
			continue
		}
		displayName := traeStr(m["display_name"])
		if existing, ok := byID[id]; ok {
			if existing.Name == id && displayName != "" && displayName != "-" {
				existing.Name = displayName
			}
			continue
		}
		name := id
		if displayName != "" && displayName != "-" {
			name = displayName
		}
		contextWindow := 0
		maxContextWindow := 0
		if cwt := traeRecord(m["context_window_tokens"]); cwt != nil {
			dev, devOK := traeFinitePositive(cwt["dev"])
			max, maxOK := traeFinitePositive(cwt["max"])
			maxMode, _ := m["max_mode"].(bool)
			if devOK {
				contextWindow = int(dev)
			} else if maxMode && maxOK {
				contextWindow = int(max)
			}
			// 照 DSH trae：只有 max_mode===true 时 max 才是可选的 Max 档（否则 max 字段不可信/等于 dev）。
			if maxMode && maxOK {
				maxContextWindow = int(max)
			}
		}
		features := traeFeatures(m)
		multimodal, _ := m["multimodal"].(bool)
		var reasoning *TraeReasoning
		if rec := traeRecord(m["reasoning_effort_config"]); rec != nil {
			if st, _ := rec["support_thinking"].(bool); st {
				r := &TraeReasoning{DefaultEffort: traeStr(rec["default_level"])}
				if opts, ok := rec["options"].([]any); ok {
					for _, o := range opts {
						if s, ok := o.(string); ok {
							r.SupportedEfforts = append(r.SupportedEfforts, s)
						}
					}
				}
				reasoning = r
			}
		}
		cm := &TraeCatalogModel{
			ID: id, Name: name, ContextWindow: contextWindow, MaxContextWindow: maxContextWindow,
			CreditMultiplier: traeFeaturesCreditMultiplier(features),
			ActivityDiscount: TraeParseActivityDiscount(features["activity_discount"]),
			Multimodal:       multimodal,
			Reasoning:        reasoning,
			Function:         function,
		}
		if cs, ok := traeFinite(m["config_source"]); ok {
			cm.ConfigSource = int(cs)
		}
		byID[id] = cm
		order = append(order, id)
	}
	out := make([]TraeCatalogModel, 0, len(order))
	for _, id := range order {
		out = append(out, *byID[id])
	}
	return out
}

// traeMergeCatalogRows 合并同一模型在不同 function 分组里的行（照 DSH trae preferStrongerRow）：
// 有 Max 档的行胜过没有的；Max 大的胜；其次 dev 窗口大的胜。多模态标记取并集。
// 之前直接 first/后写覆盖会让列在后面的 chat_v3 行（max_mode=false, max=0）把
// solo_agent 里带 max=1M 的行覆盖掉，导致 /v1/models 丢掉 maxContextWindow 与上下文档位。
func traeMergeCatalogRows(prev, cand TraeCatalogModel) TraeCatalogModel {
	pick := prev
	switch {
	case cand.MaxContextWindow > 0 && prev.MaxContextWindow == 0:
		pick = cand
	case cand.MaxContextWindow == 0 && prev.MaxContextWindow > 0:
		pick = prev
	case cand.MaxContextWindow > 0 && prev.MaxContextWindow > 0 && cand.MaxContextWindow != prev.MaxContextWindow:
		if cand.MaxContextWindow > prev.MaxContextWindow {
			pick = cand
		}
	default:
		if cand.ContextWindow > prev.ContextWindow {
			pick = cand
		}
	}
	if prev.Multimodal || cand.Multimodal {
		pick.Multimodal = true
	}
	return pick
}

// traeContextBudgetOptions 可选的上下文预算档位（照 DSH trae contextBudgetOptions）：
// dev、500K（仅当 Max ≥ 500K 且比 dev 大）、Max；去重排序。只有一个选项=不可调。
func traeContextBudgetOptions(dev, max int) []int {
	var opts []int
	push := func(v int) {
		if v < 1 {
			return
		}
		for _, x := range opts {
			if x == v {
				return
			}
		}
		opts = append(opts, v)
	}
	push(dev)
	if max >= 500000 && (dev == 0 || 500000 > dev) {
		push(500000)
	}
	push(max)
	sort.Ints(opts)
	return opts
}

// ---- 促销 activity_discount（照 parseTraeActivityDiscount / selectTraePromoBadge） ----

type TraeRatePair struct {
	BeforeRate      *float64
	Rate            *float64
	DiscountPercent *float64
	DiscountType    string
}

type TraeOffPeakWindow struct {
	Weekdays    []int
	StartMinute int
	EndMinute   int
}

type TraeOffPeak struct {
	TraeRatePair
	TimeZone string
	Windows  []TraeOffPeakWindow
}

type TraeActivityDiscount struct {
	SubKey  string
	Current *TraeRatePair
	Member  *TraeRatePair
	Subsidy *TraeRatePair
	OffPeak *TraeOffPeak
}

func traePercent(v any) *float64 {
	if f, ok := traeFinite(v); ok && f > 0 && f < 100 {
		return &f
	}
	return nil
}

func traeRatePair(raw any) TraeRatePair {
	entry := traeRecord(raw)
	var rp TraeRatePair
	if entry == nil {
		return rp
	}
	if f, ok := traeFinite(entry["before_consumption_rate"]); ok && f > 0 {
		rp.BeforeRate = &f
	}
	rate, ok := traeFinite(entry["consumption_rate"])
	if !ok {
		rate, ok = traeFinite(entry["after_consumption_rate"])
	}
	if ok && rate > 0 {
		rp.Rate = &rate
	}
	rp.DiscountPercent = traePercent(entry["discount"])
	return rp
}

func traeWindows(raw any) []TraeOffPeakWindow {
	list, _ := raw.([]any)
	var out []TraeOffPeakWindow
	for _, item := range list {
		entry := traeRecord(item)
		if entry == nil {
			continue
		}
		var weekdays []int
		if arr, ok := entry["weekdays"].([]any); ok {
			for _, d := range arr {
				if f, ok := traeFinite(d); ok {
					n := int(f)
					if float64(n) == f && n >= 1 && n <= 7 {
						weekdays = append(weekdays, n)
					}
				}
			}
		}
		start, ok1 := traeFinite(entry["start_minute"])
		end, ok2 := traeFinite(entry["end_minute"])
		if len(weekdays) == 0 || !ok1 || !ok2 {
			continue
		}
		s, e := int(start), int(end)
		if s < 0 || s > 1439 || e < 1 || e > 1440 || s >= e {
			continue
		}
		out = append(out, TraeOffPeakWindow{Weekdays: weekdays, StartMinute: s, EndMinute: e})
	}
	return out
}

// TraeParseActivityDiscount 解析 activity_discount（对象或 JSON 字符串）；enable!=true 视为无促销。
func TraeParseActivityDiscount(value any) *TraeActivityDiscount {
	source := value
	if s, ok := value.(string); ok {
		if s == "" {
			return nil
		}
		var m map[string]any
		if json.Unmarshal([]byte(s), &m) != nil {
			return nil
		}
		source = m
	}
	raw := traeRecord(source)
	if raw == nil || raw["enable"] != true {
		return nil
	}
	data := traeRecord(raw["data"])
	if data == nil {
		return nil
	}
	d := &TraeActivityDiscount{SubKey: traeStr(raw["subKey"])}
	if cur := traeRecord(data["current"]); cur != nil {
		rp := traeRatePair(cur)
		rp.DiscountType = traeStr(cur["discount_type"])
		d.Current = &rp
	}
	if mem := traeRecord(data["member"]); mem != nil {
		rp := traeRatePair(mem)
		d.Member = &rp
	}
	if sub := traeRecord(data["subsidy"]); sub != nil {
		rp := traeRatePair(sub)
		d.Subsidy = &rp
	}
	if op := traeRecord(data["off_peak"]); op != nil {
		rp := traeRatePair(op)
		d.OffPeak = &TraeOffPeak{TraeRatePair: rp, TimeZone: traeStr(op["time_zone"]), Windows: traeWindows(op["time_windows"])}
	}
	if d.Current == nil && d.Member == nil && d.OffPeak == nil && d.Subsidy == nil {
		return nil
	}
	return d
}

// traeZonedClock 返回某时区的 isoWeekday(1=Mon..7=Sun) 与当日分钟数。
func traeZonedClock(now time.Time, zone string) (weekday, minutes int, ok bool) {
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return 0, 0, false
	}
	t := now.In(loc)
	wd := int(t.Weekday()) // Sunday=0
	if wd == 0 {
		wd = 7
	}
	return wd, t.Hour()*60 + t.Minute(), true
}

// traeRunningWindow 按当前时钟匹配闲时窗（照 runningWindow）。
func traeRunningWindow(d *TraeActivityDiscount, now time.Time, defaultZone string) *TraeOffPeakWindow {
	if d.OffPeak == nil || len(d.OffPeak.Windows) == 0 {
		return nil
	}
	declared := d.OffPeak.TimeZone
	if declared == "" {
		declared = defaultZone
	}
	usedZone := declared
	wd, mins, ok := traeZonedClock(now, declared)
	if !ok && declared != defaultZone {
		usedZone = defaultZone
		wd, mins, ok = traeZonedClock(now, defaultZone)
	}
	if !ok {
		return nil
	}
	for _, w := range d.OffPeak.Windows {
		hasDay := false
		for _, x := range w.Weekdays {
			if x == wd {
				hasDay = true
				break
			}
		}
		if hasDay && mins >= w.StartMinute && mins < w.EndMinute {
			win := w
			_ = usedZone
			return &win
		}
	}
	return nil
}

func traeKindOf(d *TraeActivityDiscount) string {
	key := d.SubKey
	switch {
	case strings.Contains(key, "off_peak"):
		return "offPeak"
	case strings.Contains(key, "subsidy"):
		return "subsidy"
	case strings.Contains(key, "limited"):
		return "limited"
	}
	t := ""
	if d.Current != nil {
		t = d.Current.DiscountType
	}
	if strings.Contains(t, "off") {
		return "offPeak"
	}
	if strings.Contains(t, "limited") {
		return "limited"
	}
	return "subsidy"
}

// traeDiscountOf 折扣百分比（优先 discount，否则 rate/beforeRate*100 取整）。
func traeDiscountOf(rp TraeRatePair) *float64 {
	if rp.DiscountPercent != nil {
		return rp.DiscountPercent
	}
	if rp.BeforeRate == nil || rp.Rate == nil || *rp.BeforeRate <= 0 || *rp.Rate >= *rp.BeforeRate {
		return nil
	}
	v := math.Round(*rp.Rate / *rp.BeforeRate * 100)
	return &v
}

type TraePromoBadge struct {
	Kind            string
	DiscountPercent float64
	PercentOff      float64
	BeforeRate      *float64
	Rate            *float64
	MemberPercent   *float64
	MemberRate      *float64
	FromClock       string
	UntilClock      string
	TimeZone        string
}

func traeClockOf(minute int) string {
	return fmt.Sprintf("%02d:%02d", minute/60, minute%60)
}

func traeBadgeOf(kind string, rp TraeRatePair, d *TraeActivityDiscount, win *TraeOffPeakWindow, winZone string) *TraePromoBadge {
	dp := traeDiscountOf(rp)
	if dp == nil {
		return nil
	}
	b := &TraePromoBadge{Kind: kind, DiscountPercent: *dp, PercentOff: 100 - *dp, BeforeRate: rp.BeforeRate, Rate: rp.Rate}
	if d.Member != nil && d.Member.Rate != nil && rp.Rate != nil && *d.Member.Rate < *rp.Rate {
		if mp := traeDiscountOf(*d.Member); mp != nil {
			b.MemberPercent = mp
			b.MemberRate = d.Member.Rate
		}
	}
	if win != nil {
		b.FromClock = traeClockOf(win.StartMinute)
		b.UntilClock = traeClockOf(win.EndMinute)
		b.TimeZone = winZone
	}
	return b
}

// TraeSelectPromoBadge 按当前时钟判定此刻唯一促销徽标（照 selectTraePromoBadge）。
func TraeSelectPromoBadge(d *TraeActivityDiscount, now time.Time, defaultZone string) *TraePromoBadge {
	if d == nil {
		return nil
	}
	if defaultZone == "" {
		defaultZone = "Asia/Shanghai"
	}
	if cur := d.Current; cur != nil {
		dt := cur.DiscountType
		if dt == "" {
			dt = "none"
		}
		if dt != "none" && (cur.BeforeRate == nil || cur.Rate == nil || *cur.Rate < *cur.BeforeRate) {
			kind := traeKindOf(d)
			var win *TraeOffPeakWindow
			zone := ""
			if kind == "offPeak" {
				win = traeRunningWindow(d, now, defaultZone)
				if win != nil {
					zone = d.OffPeak.TimeZone
					if zone == "" {
						zone = defaultZone
					}
				}
			}
			if b := traeBadgeOf(kind, *cur, d, win, zone); b != nil {
				return b
			}
		}
	}
	win := traeRunningWindow(d, now, defaultZone)
	if win != nil && d.OffPeak != nil {
		curType := "none"
		if d.Current != nil && d.Current.DiscountType != "" {
			curType = d.Current.DiscountType
		}
		if curType == "none" || traeDiscountOf(d.OffPeak.TraeRatePair) != nil {
			zone := d.OffPeak.TimeZone
			if zone == "" {
				zone = defaultZone
			}
			return traeBadgeOf("offPeak", d.OffPeak.TraeRatePair, d, win, zone)
		}
	}
	return nil
}

// ---- agent-v3 请求体 GCM 加密（照 encryptAgentV3Body） ----

const TraeAgentV3DefaultBaseKeyHex = "6195f24ca4d430f8a4833de7db8dac37d148a084e7464a351ffa68585c16b955"

// TraeEncryptAgentV3Body 用 baseKey+salt+nonce 加密请求体。
// 返回 base64(nonce||ciphertext||authTag)、pin=salt.hex、requestedAt（AAD）。
// salt/nonce/requestedAt 由调用方注入以便单测；生产用随机值。
func TraeEncryptAgentV3Body(plaintext, baseKeyHex string, salt, nonce []byte, requestedAt string) (bodyB64, pin string, err error) {
	key, err := hex.DecodeString(strings.TrimSpace(baseKeyHex))
	if err != nil || len(key) != 32 {
		return "", "", fmt.Errorf("Trae agent-v3 base key 必须是 32 字节 hex")
	}
	if len(salt) != 8 || len(nonce) != 12 {
		return "", "", fmt.Errorf("Trae agent-v3 salt/nonce 长度需 8/12")
	}
	for i := 0; i < 8; i++ {
		key[i] ^= salt[i]
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", "", err
	}
	ct := gcm.Seal(nil, nonce, []byte(plaintext), []byte(requestedAt))
	// ct = ciphertext||tag；拼 nonce||ct
	out := append(append([]byte{}, nonce...), ct...)
	return base64.StdEncoding.EncodeToString(out), hex.EncodeToString(salt), nil
}

// ---- agent-v3 SSE 解析（照 runTraeAgentV3Chat 的事件处理） ----

type TraeAgentV3ToolCall struct {
	ID        string
	Name      string
	Arguments string
}

type TraeAgentV3Result struct {
	Content      string
	Reasoning    string
	FinishReason string
	ToolCalls    []TraeAgentV3ToolCall
	Usage        map[string]any
	Err          string
}

func traeTextValue(v any) string {
	if arr, ok := v.([]any); ok {
		var sb strings.Builder
		for _, part := range arr {
			if s, ok := part.(string); ok {
				sb.WriteString(s)
			} else if m := traeRecord(part); m != nil {
				sb.WriteString(traeStr(m["text"]))
			}
		}
		return sb.String()
	}
	return traeStr(v)
}

// TraeParseAgentV3SSE 解析 agent-v3 SSE 文本，累积 output/thought/tool_call/usage/终止。
func TraeParseAgentV3SSE(sseText string) TraeAgentV3Result {
	var res TraeAgentV3Result
	toolIdx := map[string]int{}
	var content, reasoning strings.Builder

	emitOutput := func(text, think string) {
		content.WriteString(text)
		reasoning.WriteString(think)
	}

	// 按空行分事件块
	blocks := strings.Split(strings.ReplaceAll(sseText, "\r\n", "\n"), "\n\n")
	for _, block := range blocks {
		block = strings.TrimSpace(block)
		if block == "" {
			continue
		}
		var name, dataText string
		for _, line := range strings.Split(block, "\n") {
			if strings.HasPrefix(line, "event:") {
				name = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			} else if strings.HasPrefix(line, "data:") {
				dataText = strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			}
		}
		if name == "" {
			continue
		}
		var data any
		if dataText != "" {
			_ = json.Unmarshal([]byte(dataText), &data)
		}
		record := traeRecord(data)
		switch name {
		case "error":
			if record != nil {
				res.Err = traeStr(record["message"])
				if res.Err == "" {
					res.Err = dataText
				}
			} else {
				res.Err = dataText
			}
		case "thought":
			// 思考内容归入 reasoning（与正文分离，保证 OpenAI 输出干净）。
			if record != nil {
				reasoning.WriteString(traeTextValue(record["thought"]))
				reasoning.WriteString(traeTextValue(record["reasoning_content"]))
			}
		case "output", "message":
			if record != nil {
				text := record["response"]
				if text == nil {
					text = record["content"]
				}
				if text == nil {
					text = record["message"]
				}
				think := record["reasoning_content"]
				if think == nil {
					think = record["reasoning"]
				}
				emitOutput(traeTextValue(text), traeTextValue(think))
			}
		case "tool_call":
			if record == nil {
				continue
			}
			id := strings.TrimSpace(traeStr(record["toolcall_id"]))
			if id == "" {
				id = strings.TrimSpace(traeStr(record["tool_call_id"]))
			}
			if id == "" {
				id = strings.TrimSpace(traeStr(record["toolCallId"]))
			}
			toolName := strings.TrimSpace(traeStr(record["tool_name"]))
			if toolName == "" {
				toolName = strings.TrimSpace(traeStr(record["name"]))
			}
			if id == "" && toolName == "" {
				continue
			}
			key := id
			if key == "" {
				key = "name:" + toolName
			}
			idx, ok := toolIdx[key]
			if !ok {
				idx = len(res.ToolCalls)
				toolIdx[key] = idx
				res.ToolCalls = append(res.ToolCalls, TraeAgentV3ToolCall{ID: id, Name: toolName})
			}
			if toolName != "" {
				res.ToolCalls[idx].Name = toolName
			}
			args := record["arguments"]
			if args == nil {
				args = record["args"]
			}
			if args != nil {
				res.ToolCalls[idx].Arguments += traeTextValue(args)
			}
		case "token_usage":
			if record != nil {
				if res.Usage == nil {
					res.Usage = map[string]any{}
				}
				for k, v := range record {
					res.Usage[k] = v
				}
			}
		case "turn_completion", "done", "chat_done":
			if record != nil {
				reason := traeStr(record["finish_reason"])
				if reason == "" {
					reason = traeStr(record["stop_reason"])
				}
				if reason != "" {
					res.FinishReason = reason
				}
			}
			if res.FinishReason == "" {
				res.FinishReason = "stop"
			}
		}
	}
	res.Content = content.String()
	res.Reasoning = reasoning.String()
	return res
}

// ---- 签到 9074 退避/错峰（照 auto-checkin.ts） ----

const (
	traeCheckinFirstSpreadCapMs = 1200000 // 首发错峰 0~20min
	TraeCheckinRetrySpread      = 0.2     // 退避抖动比例（只增不减）
	TraeCheckinMaxStepMs        = 1800000 // 退避上限 30min
)

// TraeCheckinDay 本地日期 YYYY-MM-DD（照 checkinDay）。
func TraeCheckinDay(now time.Time) string {
	return fmt.Sprintf("%04d-%02d-%02d", now.Year(), int(now.Month()), now.Day())
}

// TraeCheckinStepMs 退避步长：有 disabled 且无失败=30min；否则 min(30min, 30s*2^min(failures,6))。
func TraeCheckinStepMs(failures int, someDisabled bool) int64 {
	if someDisabled && failures == 0 {
		return TraeCheckinMaxStepMs
	}
	exp := failures
	if exp > 6 {
		exp = 6
	}
	step := int64(30000 * math.Pow(2, float64(exp)))
	if step > TraeCheckinMaxStepMs {
		step = TraeCheckinMaxStepMs
	}
	return step
}

// TraeCheckinSpreadMs 抖动（0~step*0.2，只增不减）。randomUnit∈[0,1]。
func TraeCheckinSpreadMs(stepMs int64, randomUnit float64) int64 {
	if randomUnit < 0 {
		randomUnit = 0
	}
	if randomUnit > 1 {
		randomUnit = 1
	}
	return int64(math.Round(float64(stepMs) * TraeCheckinRetrySpread * randomUnit))
}

// TraeCheckinFirstSpreadMs 首发错峰（0~20min）。
func TraeCheckinFirstSpreadMs(randomUnit float64) int64 {
	if randomUnit < 0 {
		randomUnit = 0
	}
	if randomUnit > 1 {
		randomUnit = 1
	}
	return int64(math.Round(traeCheckinFirstSpreadCapMs * randomUnit))
}

// ---- agent-v3 请求体构造（照 buildAgentV3TaskBody / renderVariables） ----

func traeRandHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// traeContentParts 把 message.content 拆成 part 列表（字符串/[]any/[]map 都接受）。
func traeContentParts(content any) []map[string]any {
	switch t := content.(type) {
	case []any:
		out := make([]map[string]any, 0, len(t))
		for _, p := range t {
			if m := traeRecord(p); m != nil {
				out = append(out, m)
			}
		}
		return out
	case []map[string]any:
		return t
	}
	return nil
}

// mediaImagePartURL 识别 image 分块并取 URL。第二个返回值为「这是不是一个图片分块」
// （即使 URL 为空也要占位编号，保证与上传顺序一致）。
func mediaImagePartURL(m map[string]any) (string, bool) {
	if m == nil {
		return "", false
	}
	typ := strings.ToLower(traeStr(m["type"]))
	isImage := typ == "image_url" || typ == "input_image" || typ == "image"
	if _, ok := m["image_url"]; ok {
		isImage = true
	}
	if !isImage {
		return "", false
	}
	switch v := m["image_url"].(type) {
	case string:
		return strings.TrimSpace(v), true
	case map[string]any:
		if s := traeStr(v["url"]); s != "" {
			return strings.TrimSpace(s), true
		}
	}
	for _, k := range []string{"url", "image", "data"} {
		if s := traeStr(m[k]); s != "" {
			return strings.TrimSpace(s), true
		}
		if nested, ok := m[k].(map[string]any); ok {
			if s := traeStr(nested["url"]); s != "" {
				return strings.TrimSpace(s), true
			}
		}
	}
	return "", true
}

// traeRenderContentCounter 把 message.content 渲染成文本；counter 非 nil 时图片分块
// 按出现顺序渲染成 [Image #N]（与上传给 agent-v3 的 image 列表顺序一致）。
func traeRenderContentCounter(content any, counter *int) string {
	if s, ok := content.(string); ok {
		return s
	}
	var sb strings.Builder
	for _, m := range traeContentParts(content) {
		if _, isImg := mediaImagePartURL(m); isImg {
			if counter != nil {
				*counter++
				sb.WriteString(fmt.Sprintf("[Image #%d]", *counter))
			}
			continue
		}
		if m["type"] == "text" || m["type"] == nil {
			sb.WriteString(traeStr(m["text"]))
		}
	}
	return sb.String()
}

// traeRenderContent 只渲染文本（图片不占位；用于 conversation_id 等不需要看图的地方）。
func traeRenderContent(content any) string {
	if s, ok := content.(string); ok {
		return s
	}
	var sb strings.Builder
	for _, m := range traeContentParts(content) {
		if _, isImg := mediaImagePartURL(m); isImg {
			continue
		}
		if m["type"] == "text" || m["type"] == nil {
			sb.WriteString(traeStr(m["text"]))
		}
	}
	return sb.String()
}

// traeFlattenMessages 分离 system 与对话；prompt 取最后一条 user，先前回合拼成历史前缀。
// 图片按原消息顺序统一编号 [Image #N]（与 traeCollectImageInputs 的收集顺序一致）。
func traeFlattenMessages(messages []map[string]any) (prompt, systemPrompt string) {
	counter := 0
	var systems []string
	type traeTurn struct{ role, text string }
	var turns []traeTurn
	for _, m := range messages {
		role := strings.ToLower(strings.TrimSpace(traeStr(m["role"])))
		text := traeRenderContentCounter(m["content"], &counter)
		if role == "system" || role == "developer" {
			if text != "" {
				systems = append(systems, text)
			}
			continue
		}
		turns = append(turns, traeTurn{role: role, text: text})
	}
	systemPrompt = strings.Join(systems, "\n")
	if len(turns) == 0 {
		return "", systemPrompt
	}
	var history []string
	for _, turn := range turns[:len(turns)-1] {
		if turn.role == "assistant" {
			if turn.text != "" {
				history = append(history, "Assistant: "+turn.text)
			}
		} else if turn.role == "user" {
			history = append(history, "User: "+turn.text)
		}
	}
	last := turns[len(turns)-1]
	prompt = last.text
	if len(history) > 0 {
		prompt = strings.Join(history, "\n") + "\nUser: " + prompt
	}
	return prompt, systemPrompt
}

// traeDeriveConversationId 由首条 user 内容+uid 派生稳定 UUID（照 deriveConversationId）。
func traeDeriveConversationId(messages []map[string]any, uid string) string {
	basis := uid
	for _, m := range messages {
		if strings.ToLower(traeStr(m["role"])) == "user" {
			basis = traeRenderContent(m["content"]) + "|" + uid
			break
		}
	}
	sum := sha256.Sum256([]byte(basis))
	raw := make([]byte, 16)
	copy(raw, sum[:16])
	raw[6] = (raw[6] & 15) | 64
	raw[8] = (raw[8] & 63) | 128
	h := hex.EncodeToString(raw)
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

func traeRenderVariables(uid, deviceId, modelKey, prompt, systemPrompt, appVersion string, now time.Time) map[string]any {
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		loc = time.FixedZone("CST", 8*3600)
	}
	t := now.In(loc)
	date := fmt.Sprintf("%04d-%02d-%02d", t.Year(), int(t.Month()), t.Day())
	weekday := t.Weekday().String()
	var customAgent any
	if systemPrompt != "" {
		customAgent = systemPrompt
	}
	return map[string]any{
		"agent_name": "Agent", "agent_type": "solo_agent", "is_solo_mode": true,
		"is_in_chat_mode": false, "is_in_plan_v2": true, "finish_tool_name": "finish",
		"response_can_be_text": true, "native_function_call": true, "is_auto_mode": false,
		"powered_by": modelKey, "date": date,
		"current_time":  strings.ReplaceAll(date, "-", "") + " 00:00:00, " + weekday,
		"user_timezone": "Asia/Shanghai", "workspace_folder": "", "workspace_folders": "",
		"workspace_rule": "", "global_rule": "", "left_turns": nil,
		"enable_multi_agent_reader": false, "sub_agents": nil, "parent_agent_instruction": nil,
		"user_auto_run_prompt": nil, "custom_agent_prompt": customAgent,
		"system_type": "Windows", "locale": "zh-cn", "language_settings": "zh-cn",
		"environment_context": "", "os_version": "Windows", "available_commands": nil,
		"actived_environments": "", "supported_environments": "", "init_env_enabled": "true",
		"has_terminal_info": true, "max_terminals_count": 5, "available_terminals_count": 0,
		"available_terminals": "", "terminal_shell_type": "powershell7+", "memory_info": nil,
		"project_chat_memory_folder": "", "chat_memory_folder": "", "project_id_for_chat_memory": "",
		"enable_chat_memory_with_history": false, "enable_todo_list": true, "empty_todo_list": true,
		"current_filename": "", "brand": "Trae", "hash_workspace": false, "hash_code": 0,
		"hash_file": 0, "hash_folder": 0, "is_command": false, "identifier": "",
		"is_inline_chat": false, "badge_clickable": true, "workspace_path": "", "file_path": nil,
		"is_workspace_folder_changed": false, "is_worktree": false, "home_dir": "",
		"unique_user_id": deviceId, "workspace_id": "", "user_data_dir": "", "skills_dir": nil,
		"vm_session_base_dir": nil, "work_dir": nil, "upload_dir": nil, "design_libraries_dir": nil,
		"enable_terminal_tool": nil, "enable_plan_mode": nil, "language": "",
		"raw_input": prompt, "input": prompt, "user_input": prompt, "doc_type": "",
		"sandbox_mode_enabled": "true", "sandbox_filesystem_config": "", "sandbox_network_config": nil,
		"ralph_loop_context": nil, "is_scheduled_task": nil,
	}
}

// TraeBuildAgentV3Body 构造 create_agent_task 请求体（文本+图片对话，工具留空）。
// imageIDs 是按 [Image #N] 顺序上传后拿到的资源 id（空=纯文本）。
func TraeBuildAgentV3Body(messages []map[string]any, modelKey, accessToken, userID, deviceId, appVersion, reasoningEffort string, now time.Time, imageIDs []string) map[string]any {
	prompt, systemPrompt := traeFlattenMessages(messages)
	queryItems := []map[string]any{{"type": "text", "data": map[string]any{"content": prompt}}}
	userInputMsgs := []map[string]any{{"type": "text", "text_content": prompt}}
	for _, id := range imageIDs {
		queryItems = append(queryItems, map[string]any{"type": "image", "data": map[string]any{"image_id": id}})
		userInputMsgs = append(userInputMsgs, map[string]any{"type": "image", "image_id": id})
	}
	queryBytes, _ := json.Marshal(queryItems)
	query := string(queryBytes)
	variables := traeRenderVariables(userID, deviceId, modelKey, prompt, systemPrompt, appVersion, now)
	varBytes, _ := json.Marshal(variables)
	var rawRules []any
	if systemPrompt != "" {
		rawRules = []any{map[string]any{"file_path": "SYSTEM_INSTRUCTIONS.md", "content": systemPrompt, "rule_type": "always_apply"}}
	} else {
		rawRules = []any{}
	}
	if appVersion == "" {
		appVersion = "3.4.38"
	}
	// Trae CN 2026-12-26 起 create_agent_task 对 available_tool_list 做数量校验：
	// 0/9 项都会 HTTP 403 + 4011 access_rejected [U002]，10/16 项才 200。
	// 照 DSH trae 的 availableToolListForUpstream 补足到 16 个占位槽（未声明工具不会被调用）。
	toolSlots := make([]any, 0, 16)
	for i := 0; i < 16; i++ {
		toolSlots = append(toolSlots, fmt.Sprintf("__trae_client_tool_slot_%d", i))
	}
	body := map[string]any{
		"agent_id": nil, "tunnel_id": nil, "is_custom_model": false, "provider": "",
		"conversation_id": traeDeriveConversationId(messages, userID),
		"session_id":      traeRandHex(12), "user_id": userID, "device_id": deviceId,
		"ide_version": appVersion, "plugin_channel": "stable_cn",
		"agent_type": "solo_agent", "function": "solo_agent",
		"config_name": modelKey, "model_name": modelKey, "config_source": 1,
		"agent_version": "v3", "mode_type": 2, "is_solo_mode": true,
		"session_type": "side_chat", "permission_profile_id": "auto_approval",
		"extra": map[string]any{"auth_token": accessToken, "user_scope": "marscode"},
		"query": query,
		"user_input": map[string]any{
			"id":       traeRandHex(12),
			"messages": userInputMsgs,
			"query":    query,
		},
		"history_id_list": []any{}, "missing_history": nil,
		// mcp_tool_name 必须是 map（空为 {}）；发 [] 会被网关 400：cannot unmarshal array into ... map[string][]string。
		"available_tool_list": toolSlots, "mcp_tool_list": []any{}, "mcp_tool_name": map[string]any{},
		"render_context": map[string]any{"variables": string(varBytes), "references": map[string]any{}},
		"request_seq":    1, "queue_id": nil, "custom_agent_list": []any{}, "custom_subagent_info": map[string]any{},
		"extra_config": map[string]any{
			"disable_parallel_agent": true, "enable_todo_list": true, "enable_core_memory": false,
			"enable_ask_user_question_tool_user_config": true, "enable_init_command_user_config": false,
			"enable_chat_memory_user_config": false, "enable_cloud_memory_client_config": false,
			"disable_exit_plan_mode_tool": true, "visible_session_ids": nil, "hooks_configured": false,
		},
		"skill_list": []any{}, "skill_list_changed": false, "access_type": 0, "is_remote_req": false,
		"mcp_folder_base_path": "", "enable_decouple_model_extra_config": true,
		"history_message_limit": 600, "raw_rules": rawRules,
	}
	if reasoningEffort != "" {
		body["reasoning_effort_level"] = reasoningEffort
	}
	return body
}
