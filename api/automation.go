package api

// 自动签到 / 自动抽奖：照 DSH 插件的定时任务，但按 hub 的形态做成
// "进程内调度 + 配置文件 + HTTP 开关"。
//
//   · 默认全部关闭（opt-in），不启用就绝不碰上游；
//   · 按北京时间、逐账号每天一次（done 集合持久化在 hub-automation.json）；
//   · 只对此刻已登录的桥 + 有账号列表的桥执行；没就绪就跳过、下个 tick 再检查；
//   · 失败的账号不记"今天完成"，10 分钟后重试；成功/已签/已抽/待确认才记完成；
//   · tick 用 TryLock：手动"立即执行"正在跑时不会被自动任务撞上；
//   · 只记录模型/账号/结果等非敏感元数据，不存任何登录凭据。

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"walingo-ai-hub/core"
)

// AutomationTask 是一个定时任务（签到或抽奖）的配置。
type AutomationTask struct {
	Enabled bool     `json:"enabled"`
	Hour    int      `json:"hour"`              // 0-23，北京时间；到点后若当天未跑则跑一次
	Bridges []string `json:"bridges,omitempty"` // 空 = 所有支持该能力的桥
}

// AutomationConfig 是自动任务配置。
type AutomationConfig struct {
	Checkin AutomationTask `json:"checkin"`
	Draw    AutomationTask `json:"draw"`
}

// AutomationState 是自动任务的运行记录（不存凭据）。
type AutomationState struct {
	CheckinDay        string           `json:"checkinDay,omitempty"`
	CheckinDone       map[string]bool  `json:"checkinDone,omitempty"` // key: bridge|account
	CheckinNext       map[string]int64 `json:"checkinNext,omitempty"` // 失败后下次重试时间（unix 秒）
	LastCheckinAt     int64            `json:"lastCheckinAt,omitempty"`
	LastCheckinResult any              `json:"lastCheckinResult,omitempty"`

	DrawDay        string           `json:"drawDay,omitempty"`
	DrawDone       map[string]bool  `json:"drawDone,omitempty"`
	DrawNext       map[string]int64 `json:"drawNext,omitempty"`
	LastDrawAt     int64            `json:"lastDrawAt,omitempty"`
	LastDrawResult any              `json:"lastDrawResult,omitempty"`
}

type automationFile struct {
	Config AutomationConfig `json:"config"`
	State  AutomationState  `json:"state"`
}

type automation struct {
	mu      sync.Mutex
	reg     *core.Registry
	path    string
	cfg     AutomationConfig
	state   AutomationState
	loaded  bool
	started bool

	checkinMu sync.Mutex
	drawMu    sync.Mutex
}

var autoBeijing = time.FixedZone("CST", 8*3600)

const autoRetryAfter = 10 * time.Minute

func newAutomation(reg *core.Registry, dataDir string) *automation {
	a := &automation{reg: reg}
	if dataDir != "" {
		a.path = filepath.Join(dataDir, "hub-automation.json")
	}
	a.load()
	if !a.loaded {
		a.cfg.Checkin.Hour = 8
		a.cfg.Draw.Hour = 9
	}
	if a.cfg.Checkin.Hour < 0 || a.cfg.Checkin.Hour > 23 {
		a.cfg.Checkin.Hour = 8
	}
	if a.cfg.Draw.Hour < 0 || a.cfg.Draw.Hour > 23 {
		a.cfg.Draw.Hour = 9
	}
	return a
}

func (a *automation) load() {
	if a.path == "" {
		return
	}
	b, err := os.ReadFile(a.path)
	if err != nil {
		return
	}
	var f automationFile
	if json.Unmarshal(b, &f) != nil {
		return
	}
	a.cfg = f.Config
	a.state = f.State
	a.loaded = true
}

func (a *automation) saveLocked() {
	if a.path == "" {
		return
	}
	_ = os.MkdirAll(filepath.Dir(a.path), 0o755)
	b, err := json.MarshalIndent(automationFile{Config: a.cfg, State: a.state}, "", "  ")
	if err != nil {
		return
	}
	_ = os.WriteFile(a.path, b, 0o600)
}

// save 在 a.mu 保护下写文件。
func (a *automation) save() {
	a.mu.Lock()
	a.saveLocked()
	a.mu.Unlock()
}

func (a *automation) snapshot() (AutomationConfig, AutomationState) {
	a.mu.Lock()
	defer a.mu.Unlock()
	st := a.state
	// 返回副本，避免调用方读 map 时和 tick 并发写。
	st.CheckinDone = copyBoolMap(a.state.CheckinDone)
	st.CheckinNext = copyIntMap(a.state.CheckinNext)
	st.DrawDone = copyBoolMap(a.state.DrawDone)
	st.DrawNext = copyIntMap(a.state.DrawNext)
	return a.cfg, st
}

func copyBoolMap(in map[string]bool) map[string]bool {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]bool, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func copyIntMap(in map[string]int64) map[string]int64 {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]int64, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// update 合并一次宿主提交的配置（只改提交了的任务）。
func (a *automation) update(patch struct {
	Checkin *AutomationTask `json:"checkin"`
	Draw    *AutomationTask `json:"draw"`
}) (AutomationConfig, AutomationState, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if patch.Checkin != nil {
		if patch.Checkin.Hour < 0 || patch.Checkin.Hour > 23 {
			return a.cfg, a.state, fmt.Errorf("checkin.hour 必须在 0-23 之间")
		}
		a.cfg.Checkin = *patch.Checkin
	}
	if patch.Draw != nil {
		if patch.Draw.Hour < 0 || patch.Draw.Hour > 23 {
			return a.cfg, a.state, fmt.Errorf("draw.hour 必须在 0-23 之间")
		}
		a.cfg.Draw = *patch.Draw
	}
	a.saveLocked()
	st := a.state
	st.CheckinDone = copyBoolMap(a.state.CheckinDone)
	st.CheckinNext = copyIntMap(a.state.CheckinNext)
	st.DrawDone = copyBoolMap(a.state.DrawDone)
	st.DrawNext = copyIntMap(a.state.DrawNext)
	return a.cfg, st, nil
}

// autoTarget 是一个待执行的 (桥, 账号)。
type autoTarget struct {
	bridge  string
	account string
}

// targets 只选此刻已登录、且实现了对应按账号能力的桥。
func (a *automation) targets(capFlag string, bridges []string) []autoTarget {
	out := []autoTarget{}
	for _, b := range a.reg.Bridges() {
		id, _ := b["id"].(string)
		if id == "" || b["loggedIn"] != true || b[capFlag] != true {
			continue
		}
		if len(bridges) > 0 && !containsStr(bridges, id) {
			continue
		}
		for _, acct := range a.reg.ListAccounts(id) {
			aid, _ := acct["id"].(string)
			if aid != "" {
				out = append(out, autoTarget{bridge: id, account: aid})
			}
		}
	}
	return out
}

func autoKey(t autoTarget) string { return t.bridge + "|" + t.account }

// pendingTargets 从目标里筛出"今天还没完成、也不在失败退避期"的账号。
// manual=true 时忽略失败退避（但当天已完成的不再重复）。
func (a *automation) pendingTargets(which, today string, capFlag string, cfg AutomationTask, manual bool) []autoTarget {
	targets := a.targets(capFlag, cfg.Bridges)
	now := time.Now().Unix()
	a.mu.Lock()
	defer a.mu.Unlock()
	if which == "checkin" {
		if a.state.CheckinDay != today {
			a.state.CheckinDay = today
			a.state.CheckinDone = nil
			a.state.CheckinNext = nil
		}
	} else {
		if a.state.DrawDay != today {
			a.state.DrawDay = today
			a.state.DrawDone = nil
			a.state.DrawNext = nil
		}
	}
	if manual {
		if which == "checkin" {
			a.state.CheckinNext = nil
		} else {
			a.state.DrawNext = nil
		}
	}
	var out []autoTarget
	for _, t := range targets {
		key := autoKey(t)
		if which == "checkin" {
			if a.state.CheckinDone[key] {
				continue
			}
			if !manual && a.state.CheckinNext[key] > now {
				continue
			}
		} else {
			if a.state.DrawDone[key] {
				continue
			}
			if !manual && a.state.DrawNext[key] > now {
				continue
			}
		}
		out = append(out, t)
	}
	return out
}

func (a *automation) markCheckin(key string, res map[string]any, err error) {
	state, _ := res["state"].(string)
	done := err == nil && (state == "done" || state == "already" || state == "pending")
	a.mu.Lock()
	if a.state.CheckinDone == nil {
		a.state.CheckinDone = map[string]bool{}
	}
	if done {
		a.state.CheckinDone[key] = true
		delete(a.state.CheckinNext, key)
	} else {
		if a.state.CheckinNext == nil {
			a.state.CheckinNext = map[string]int64{}
		}
		a.state.CheckinNext[key] = time.Now().Add(autoRetryAfter).Unix()
	}
	a.mu.Unlock()
}

func (a *automation) markDraw(key string, res map[string]any, err error) {
	state, _ := res["state"].(string)
	// skipped（今日次数用完 / 本地占位已抽）、done、already、unconfirmed 都记完成，
	// 避免重复 POST；login_required / status_unavailable / failed 留待稍后重试。
	done := err == nil && (state == "done" || state == "already" || state == "skipped" || state == "unconfirmed")
	a.mu.Lock()
	if a.state.DrawDone == nil {
		a.state.DrawDone = map[string]bool{}
	}
	if done {
		a.state.DrawDone[key] = true
		delete(a.state.DrawNext, key)
	} else {
		if a.state.DrawNext == nil {
			a.state.DrawNext = map[string]int64{}
		}
		a.state.DrawNext[key] = time.Now().Add(autoRetryAfter).Unix()
	}
	a.mu.Unlock()
}

func (a *automation) runCheckinLocked(ctx context.Context, cfg AutomationTask, manual bool) map[string]any {
	today := time.Now().In(autoBeijing).Format("2006-01-02")
	pending := a.pendingTargets("checkin", today, "supportsAccountCheckin", cfg, manual)
	results := map[string]any{}
	for _, t := range pending {
		key := autoKey(t)
		res, err := a.reg.CheckinAccount(ctx, t.bridge, t.account)
		if err != nil {
			res = map[string]any{"state": "failed", "message": err.Error()}
		}
		entry, _ := results[t.bridge].(map[string]any)
		if entry == nil {
			entry = map[string]any{}
		}
		entry[t.account] = res
		results[t.bridge] = entry
		a.markCheckin(key, res, err)
	}
	a.mu.Lock()
	a.state.LastCheckinAt = time.Now().Unix()
	if len(results) > 0 {
		a.state.LastCheckinResult = results
	}
	a.saveLocked()
	a.mu.Unlock()
	return results
}

// runCheckin 给选中桥里"今天还没完成"的账号签到。
func (a *automation) runCheckin(ctx context.Context, cfg AutomationTask, manual bool) map[string]any {
	a.checkinMu.Lock()
	defer a.checkinMu.Unlock()
	return a.runCheckinLocked(ctx, cfg, manual)
}

func (a *automation) runDrawLocked(ctx context.Context, cfg AutomationTask, manual bool) map[string]any {
	today := time.Now().In(autoBeijing).Format("2006-01-02")
	pending := a.pendingTargets("draw", today, "supportsDraw", cfg, manual)
	results := map[string]any{}
	for _, t := range pending {
		key := autoKey(t)
		res, err := a.reg.DrawAccount(ctx, t.bridge, t.account)
		if err != nil {
			res = map[string]any{"state": "failed", "message": err.Error()}
		}
		entry, _ := results[t.bridge].(map[string]any)
		if entry == nil {
			entry = map[string]any{}
		}
		entry[t.account] = res
		results[t.bridge] = entry
		a.markDraw(key, res, err)
	}
	a.mu.Lock()
	a.state.LastDrawAt = time.Now().Unix()
	if len(results) > 0 {
		a.state.LastDrawResult = results
	}
	a.saveLocked()
	a.mu.Unlock()
	return results
}

// runDraw 给选中桥里"今天还没完成"的账号抽奖。
func (a *automation) runDraw(ctx context.Context, cfg AutomationTask, manual bool) map[string]any {
	a.drawMu.Lock()
	defer a.drawMu.Unlock()
	return a.runDrawLocked(ctx, cfg, manual)
}

// tick 检查是否到点：按北京时间、逐账号每天一次；失败 10 分钟后重试。
func (a *automation) tick(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	now := time.Now().In(autoBeijing)
	cfg, _ := a.snapshot()
	if cfg.Checkin.Enabled && now.Hour() >= cfg.Checkin.Hour {
		// TryLock：手动"立即执行"正在跑时不被自动任务撞上。
		if a.checkinMu.TryLock() {
			a.runCheckinLocked(ctx, cfg.Checkin, false)
			a.checkinMu.Unlock()
		}
	}
	if cfg.Draw.Enabled && now.Hour() >= cfg.Draw.Hour {
		if a.drawMu.TryLock() {
			a.runDrawLocked(ctx, cfg.Draw, false)
			a.drawMu.Unlock()
		}
	}
}

// start 起调度循环（30 秒一拍；默认关闭时只是空转，不做网络请求）。
func (a *automation) start(ctx context.Context) {
	a.mu.Lock()
	if a.started {
		a.mu.Unlock()
		return
	}
	a.started = true
	a.mu.Unlock()
	go func() {
		a.tick(ctx)
		t := time.NewTicker(30 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				a.tick(ctx)
			}
		}
	}()
}

// runNow 立即执行一次任务（宿主按钮）；同样使用每日 done 集合防重。
func (a *automation) runNow(ctx context.Context, task string) (map[string]any, error) {
	cfg, _ := a.snapshot()
	switch strings.ToLower(strings.TrimSpace(task)) {
	case "checkin":
		return a.runCheckin(ctx, cfg.Checkin, true), nil
	case "draw":
		return a.runDraw(ctx, cfg.Draw, true), nil
	default:
		return nil, fmt.Errorf("task 必须是 checkin 或 draw")
	}
}

func containsStr(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
