package workturn

// 工作任务（Agent-GeneralTask）tool_local 应答器（对照 DSH doubao-plus 当前版本）。
//
// DSH 2026-12 的协议已从旧版 fetch_agent_miss 改成确定性 msg_id 的 msg/ack：
//   msg_id = `${uniqueKey}:${device_id}:${aid}:message:${seq}`
// 每轮 ack 一个 seq；收到 cmd_call 就按 command id 分类：
//   - 只写 .sessions/ 的 workspace bookkeeping（trajectory/board 等）→ 本地落盘并回成功；
//   - 其它命令 → 回 LOCAL_EXECUTION_UNAVAILABLE（真实文件操作由工具层/宿主执行，
//     见 DSH 的 taskWorkspaceOperationsToDshCalls 设计）；
// 收到 agent_finished 结束。没有这个应答器，任务回合会一直等工具结果直到超时。
//
// 这里只做安全的 bookkeeping 落盘：目标必须是工作区内的 .sessions/ 相对路径。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"walingo-ai-hub/doubaolib/doubao"
)

// ChatStreamer 是对话流接口（生产环境为 *doubao.Client）。
type ChatStreamer interface {
	ChatStream(ctx context.Context, a *doubao.Account, req doubao.ChatRequest, onChunk func(doubao.CompletionChunk) error) error
}

// TaskOptions 是一次工作任务回合的参数。
type TaskOptions struct {
	Text            string
	ThinkLevel      int
	BotID           string
	ConversationID  string
	ModelItemKey    string
	ModeID          string
	ReasoningEffort string
	UniqueKey       string
	Workspace       string
	Images          []doubao.ImageAttachment
	ProjectID       string
	ProjectName     string
	PollInterval    time.Duration
	OnChunk         func(doubao.CompletionChunk) error
}

// TaskResult 是工作任务回合的产出。
type TaskResult struct {
	Text           string
	Thinking       string
	ConversationID string
	UniqueKey      string
	LocalRejected  bool
}

const defaultTaskPollInterval = 180 * time.Millisecond

var taskDebug = strings.EqualFold(os.Getenv("HUB_DOUBAO_TASK_DEBUG"), "1")

func taskLogf(format string, args ...any) {
	if !taskDebug {
		return
	}
	_, _ = fmt.Fprintf(os.Stderr, "[bdao-task] "+format+"\n", args...)
}

// RunTask 执行一次工作任务回合：SSE 对话 + 并发 tool_local 应答器。
func RunTask(ctx context.Context, chat ChatStreamer, tc *doubao.Client, a *doubao.Account, opt TaskOptions) (*TaskResult, error) {
	if chat == nil || tc == nil || a == nil {
		return nil, errors.New("workturn.RunTask: 参数不完整")
	}
	if opt.UniqueKey == "" {
		opt.UniqueKey = doubao.NewUUID()
	}
	if opt.Workspace == "" {
		if wd, err := os.Getwd(); err == nil {
			opt.Workspace = wd
		}
	}
	poll := opt.PollInterval
	if poll <= 0 {
		poll = defaultTaskPollInterval
	}
	res := &TaskResult{UniqueKey: opt.UniqueKey}
	req := doubao.ChatRequest{
		Text: opt.Text, ThinkLevel: opt.ThinkLevel, BotID: opt.BotID, ConversationID: opt.ConversationID,
		AgentMode: 1, ModelItemKey: opt.ModelItemKey, ModeID: opt.ModeID, ReasoningEffort: opt.ReasoningEffort,
		Images: opt.Images, UniqueKey: opt.UniqueKey, Workspace: opt.Workspace, TaskRuntime: true,
		ProjectID: opt.ProjectID, ProjectName: opt.ProjectName,
	}

	var streamDone atomic.Bool
	var wg sync.WaitGroup
	var rejected bool
	wg.Add(1)
	go func() {
		defer wg.Done()
		rejected = runTaskResponder(ctx, tc, a, opt.UniqueKey, opt.Workspace, &streamDone, poll)
	}()

	streamErr := chat.ChatStream(ctx, a, req, func(ch doubao.CompletionChunk) error {
		res.Text += ch.Text
		res.Thinking += ch.Thinking
		if ch.ConvID != "" {
			res.ConversationID = ch.ConvID
		}
		if opt.OnChunk != nil {
			return opt.OnChunk(ch)
		}
		return nil
	})
	streamDone.Store(true)
	wg.Wait()
	res.LocalRejected = rejected
	if streamErr != nil {
		return res, streamErr
	}
	if rejected {
		return res, fmt.Errorf("LOCAL_EXECUTION_UNAVAILABLE: 豆包任务模式请求了本地操作，但 hub 未执行（请通过声明的工具层完成文件操作）")
	}
	return res, nil
}

// runTaskResponder 以 180ms 间隔 ack seq 0,1,2…；流结束后最多再 ack 8 次（DSH 同款收尾）。
func runTaskResponder(ctx context.Context, tc *doubao.Client, a *doubao.Account, uniqueKey, workspace string, streamDone *atomic.Bool, poll time.Duration) bool {
	seq := 0
	postStreamPolls := 0
	rejected := false
	for {
		if ctx.Err() != nil {
			return rejected
		}
		if streamDone.Load() {
			if seq == 0 || postStreamPolls >= 8 {
				return rejected
			}
			postStreamPolls++
		}
		msgID := fmt.Sprintf("%s:%s:%s:message:%d", uniqueKey, a.DeviceID, a.AppIDValue(), seq)
		data, err := tc.AckAgentMsgOnce(ctx, a, msgID)
		if err != nil {
			taskLogf("ack seq=%d err=%v", seq, err)
			// 尚未创建的 seq 会返回 710010702（DSH 也是当成"暂时没有消息"）。
			// 重试同一个 seq，别让应答器提前退出，否则服务端会一直等到回合超时。
			select {
			case <-ctx.Done():
				return rejected
			case <-time.After(poll):
				continue
			}
		}
		msgs, _ := data["msgs"].([]any)
		if len(msgs) == 0 {
			select {
			case <-ctx.Done():
				return rejected
			case <-time.After(poll):
			}
			continue
		}
		msg, _ := msgs[0].(map[string]any)
		body, _ := msg["body"].(map[string]any)
		if cmd, ok := body["cmd_call"].(map[string]any); ok {
			input := map[string]any{}
			if s, _ := cmd["input"].(string); strings.TrimSpace(s) != "" {
				_ = json.Unmarshal([]byte(s), &input)
			}
			commandID := stringField(cmd["id"])
			bookkeeping := isTaskBookkeeping(commandID, input)
			taskLogf("msg seq=%s id=%s bookkeeping=%v ops=%v", stringField(cmd["msg_id"]), commandID, bookkeeping, input["operations"])
			if bookkeeping {
				outcome := applyTaskBookkeeping(workspace, input)
				if err := uploadTaskCommand(ctx, tc, a, msgID, commandID, input, outcome, ""); err != nil {
					taskLogf("upload/complete failed seq=%d id=%s: %v", seq, commandID, err)
					return rejected
				}
			} else {
				rejected = true
				outcome := taskOutcome{ok: false, message: "本插件不会执行豆包任务通道发来的本地命令；请通过声明的工具执行。"}
				if err := uploadTaskCommand(ctx, tc, a, msgID, commandID, input, outcome, "LOCAL_EXECUTION_UNAVAILABLE"); err != nil {
					taskLogf("reject upload/complete failed seq=%d id=%s: %v", seq, commandID, err)
					return rejected
				}
			}
			seq++
			continue
		}
		if _, ok := body["agent_finished"]; ok {
			taskLogf("agent_finished after seq=%d", seq)
			return rejected
		}
		seq++
	}
}

type taskOutcome struct {
	ok      bool
	message string
}

func uploadTaskCommand(ctx context.Context, tc *doubao.Client, a *doubao.Account, msgID, commandID string, input map[string]any, outcome taskOutcome, errCode string) error {
	ops, _ := input["operations"].([]any)
	results := make([]any, 0, len(ops))
	for i, op := range ops {
		om, _ := op.(map[string]any)
		item := map[string]any{"operation_index": i, "status": "success"}
		if outcome.ok {
			// done
		} else {
			item["status"] = "failed"
			code := errCode
			if code == "" {
				code = "WORKSPACE_BOOKKEEPING_FAILED"
			}
			item["error_code"] = code
			item["error_message"] = outcome.message
		}
		if p, ok := om["path"].(string); ok {
			item["path"] = p
		}
		results = append(results, item)
	}
	resp := map[string]any{
		"request_id":        stringField(input["request_id"]),
		"status":            "success",
		"operation_results": results,
		"workspace_ready":   outcome.ok,
	}
	if !outcome.ok {
		resp["status"] = "failed"
		code := errCode
		if code == "" {
			code = "WORKSPACE_BOOKKEEPING_FAILED"
		}
		resp["error_code"] = code
		resp["error_message"] = outcome.message
	}
	code := 1
	if outcome.ok {
		code = 0
	}
	payload := map[string]any{
		"device_id": a.DeviceID,
		"command_result": map[string]any{
			"id":      commandID,
			"code":    code,
			"message": outcome.message,
		},
		"workspace_apply_response": resp,
	}
	if err := tc.UploadCommandResult(ctx, a, payload); err != nil {
		return err
	}
	if err := tc.CompleteAgentMsg(ctx, a, msgID); err != nil {
		return err
	}
	return nil
}

func stringField(v any) string {
	s, _ := v.(string)
	return s
}

// isTaskBookkeeping 对齐 DSH：只允许命令名匹配、且 operations 全部落在 .sessions/ 的条目。
func isTaskBookkeeping(commandID string, input map[string]any) bool {
	ops, _ := input["operations"].([]any)
	if len(ops) == 0 {
		return false
	}
	for _, it := range ops {
		op, ok := it.(map[string]any)
		if !ok {
			return false
		}
		p, ok := op["path"].(string)
		if !ok {
			return false
		}
		p = strings.ReplaceAll(p, "\\", "/")
		if p != ".sessions" && !strings.HasPrefix(p, ".sessions/") {
			return false
		}
	}
	return strings.HasPrefix(commandID, "init_agent_workspace") ||
		strings.HasPrefix(commandID, "append_workspace_trajectory_memory") ||
		strings.HasPrefix(commandID, "write_workspace_") ||
		strings.Contains(commandID, "_workspace_")
}

// applyTaskBookkeeping 在 workspace 内落盘 .sessions 下的目录/文件。
func applyTaskBookkeeping(workspace string, input map[string]any) taskOutcome {
	ops, _ := input["operations"].([]any)
	if len(ops) == 0 {
		return taskOutcome{ok: true, message: "no operations"}
	}
	root := workspace
	if root == "" {
		wd, err := os.Getwd()
		if err != nil {
			return taskOutcome{ok: false, message: "workspace unavailable"}
		}
		root = wd
	}
	if abs, err := filepath.Abs(root); err == nil {
		root = abs
	}
	resolveInside := func(value string) (string, bool) {
		if value == "" || strings.ContainsRune(value, 0) {
			return "", false
		}
		norm := strings.ReplaceAll(value, "\\", "/")
		if strings.HasPrefix(norm, "/") || (len(norm) >= 2 && norm[1] == ':') {
			return "", false
		}
		for _, part := range strings.Split(norm, "/") {
			if part == ".." {
				return "", false
			}
		}
		target := filepath.Join(root, filepath.FromSlash(norm))
		rel, err := filepath.Rel(root, target)
		if err != nil || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
			return "", false
		}
		return target, true
	}
	for _, it := range ops {
		op, ok := it.(map[string]any)
		if !ok {
			return taskOutcome{ok: false, message: "invalid operation entry"}
		}
		pathValue, _ := op["path"].(string)
		target, ok := resolveInside(pathValue)
		if !ok {
			return taskOutcome{ok: false, message: "path outside workspace"}
		}
		typ, _ := op["type"].(string)
		switch typ {
		case "ensure_dir":
			if err := os.MkdirAll(target, 0o755); err != nil {
				return taskOutcome{ok: false, message: err.Error()}
			}
		case "ensure_file":
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return taskOutcome{ok: false, message: err.Error()}
			}
			f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
			if err != nil {
				return taskOutcome{ok: false, message: err.Error()}
			}
			_ = f.Close()
		case "write_file", "append_file":
			content, ok := op["content"].(string)
			if !ok {
				return taskOutcome{ok: false, message: "missing content"}
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return taskOutcome{ok: false, message: err.Error()}
			}
			mode, _ := op["mode"].(string)
			if typ == "append_file" || strings.EqualFold(mode, "append") {
				f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
				if err != nil {
					return taskOutcome{ok: false, message: err.Error()}
				}
				_, werr := f.WriteString(content)
				cerr := f.Close()
				if werr != nil {
					return taskOutcome{ok: false, message: werr.Error()}
				}
				if cerr != nil {
					return taskOutcome{ok: false, message: cerr.Error()}
				}
			} else if err := os.WriteFile(target, []byte(content), 0o644); err != nil {
				return taskOutcome{ok: false, message: err.Error()}
			}
		default:
			return taskOutcome{ok: false, message: "unsupported bookkeeping operation"}
		}
	}
	return taskOutcome{ok: true, message: "ok"}
}
