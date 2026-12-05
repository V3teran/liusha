package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/V3teran/liusha/internal/approval"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/framework/runtime"
	"github.com/V3teran/liusha/internal/registry"
)

// 人工审批在执行者这一侧的两处：
//
//   - 执行前：下一步操作符合审批规则时，执行者不直接调用工具，而是调用 approval_request 提交
//     那一次调用。本次推理随之挂起（runtime 的 Suspension），动作转入待批准、对话历史随审批
//     存下；人决定后动作回到待执行，重新认领时人的决定作为 approval_request 的返回值交回，
//     执行者从断点继续——批准则系统先原样执行被批准的调用、交回它的输出，驳回则不执行、交回
//     人的理由（驳回的是这一次调用，动作照常做完其余部分）。
//   - 上报假设：复现配方含有规则所指的操作时，假设写明引用的规则，以待批准写入；同一个动作
//     已经批准过这条规则的，随那次批准直接进入待验证。
//
// 申请必须引用一条适用于本任务的规则，由这里当场校验——没有规则就没有这个工具，也没有审批。

// approvalRequestTool 是执行者申请人工批准一次工具调用的工具。只在本任务有适用的审批规则时
// 装配；校验不过的申请当场把原因交还模型，不挂起。
type approvalRequestTool struct {
	rules []approval.Rule // 本次执行开始时适用于本任务的规则
	tools map[string]bool // 可以申请执行的工具（本次执行装配的工具，不含自己）
}

const approvalRequestName = "approval_request"

// approvalSuspension 是 approval_request 挂起运行时交给执行者的内容。
type approvalSuspension struct {
	Rule   approval.Rule `json:"rule"`
	Reason string        `json:"reason"`
	Call   approval.Call `json:"call"`
}

var approvalRequestSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "rule":      {"type": "string", "description": "引用的审批规则编号（审批规则清单里的 H 编号）"},
    "reason":    {"type": "string", "description": "这一步为什么属于该规则、为什么要做、做了会怎样"},
    "tool":      {"type": "string", "description": "批准后要执行的工具名"},
    "arguments": {"type": "object", "description": "那一次调用的参数，批准后原样执行"}
  },
  "required": ["rule", "reason", "tool", "arguments"]
}`)

func (t *approvalRequestTool) Name() string { return approvalRequestName }
func (t *approvalRequestTool) ShortDesc() string {
	return "申请人工批准一次工具调用（下一步操作符合审批规则时用）"
}
func (t *approvalRequestTool) Desc() string {
	return "下一步操作符合审批规则时，不要直接调用工具，用本工具提交那一次调用（工具名与参数）。提交后本次执行暂停，" +
		"等人决定，决定作为本工具的返回值交给你，你从这里继续：批准则系统已原样执行这次调用、附上它的输出；" +
		"驳回则这次调用没有执行、附上人的理由，动作并未结束。一次只申请一个调用；不属于任何审批规则的操作不要申请，直接执行。"
}
func (t *approvalRequestTool) Schema() json.RawMessage { return approvalRequestSchema }
func (t *approvalRequestTool) Timeout() time.Duration  { return 0 }

func (t *approvalRequestTool) Execute(_ context.Context, args json.RawMessage) (registry.ToolResult, error) {
	var a struct {
		Rule      string          `json:"rule"`
		Reason    string          `json:"reason"`
		Tool      string          `json:"tool"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return registry.ToolResult{Error: "approval_request: 解析参数失败: " + err.Error()}, nil
	}
	rule, reason, err := approval.Cite(t.rules, a.Rule, a.Reason)
	if err != nil {
		return registry.ToolResult{Error: "approval_request: " + err.Error()}, nil
	}
	tool := strings.TrimSpace(a.Tool)
	if tool == approvalRequestName || !t.tools[tool] {
		return registry.ToolResult{Error: fmt.Sprintf("approval_request: %q 不是本次能用的工具，申请的必须是一次真实的工具调用", tool)}, nil
	}
	var probe map[string]any
	if len(a.Arguments) == 0 || json.Unmarshal(a.Arguments, &probe) != nil {
		return registry.ToolResult{Error: "approval_request: arguments 须是那次调用的参数对象"}, nil
	}
	payload, err := json.Marshal(approvalSuspension{
		Rule: rule, Reason: reason, Call: approval.Call{Tool: tool, Arguments: a.Arguments},
	})
	if err != nil {
		return registry.ToolResult{}, fmt.Errorf("编码审批申请: %w", err)
	}
	return registry.ToolResult{
		Output:  fmt.Sprintf("已申请批准（%s「%s」）：执行 %s，等人决定", rule.Code, rule.Name, tool),
		Suspend: payload,
	}, nil
}

// ErrContextUnavailable 标记执行开始前读不到约束、审批规则或本动作的审批：这一步不在不知道
// 约束与规则的情况下做，动作交还待执行（与瞬时故障同类，不记失败）。
var ErrContextUnavailable = errors.New("读不到执行所需的约束与审批规则")

// prepareApproval 读本次执行的审批上下文：适用的规则、本动作已批准过的规则，以及人决定后待
// 继续的那次挂起（取走即记为已续跑，见 TakeDecision）。没有待继续的挂起、而动作上一次的决定
// 已经续跑过（那次执行被中断）时，执行输入里如实说明：批准的调用不再执行，驳回的照旧不做。
func (e *Engine) prepareApproval(ctx context.Context, action explorationgraph.Node) (*approvalContext, *explorationgraph.Resumption, error) {
	ac := &approvalContext{}
	if e.approvalRules != nil {
		rules, err := e.approvalRules(ctx)
		if err != nil {
			return nil, nil, fmt.Errorf("%w: %w", ErrContextUnavailable, err)
		}
		ac.rules = rules
	}
	if action.ApprovalID() == "" {
		return ac, nil, nil
	}
	approved, err := e.graph.ApprovedRules(ctx, action.TaskID, action.ID)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %w", ErrContextUnavailable, err)
	}
	ac.approved = approved
	res, err := e.graph.TakeDecision(ctx, action.TaskID, action.ID, e.agentRunID)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %w", ErrContextUnavailable, err)
	}
	if res == nil {
		last, err := e.graph.Approval(ctx, action.ApprovalID())
		if err != nil {
			return nil, nil, fmt.Errorf("%w: %w", ErrContextUnavailable, err)
		}
		if last.ResumedAt != nil && last.Call != nil {
			ac.interrupted = &last
		}
	}
	return ac, res, nil
}

func toolNames(tools []registry.Tool) map[string]bool {
	names := make(map[string]bool, len(tools))
	for _, t := range tools {
		names[t.Name()] = true
	}
	return names
}

// approvalContext 是一次执行里与审批有关的状态：开始时适用的规则，与本动作已经批准过的规则
// （假设引用其中之一时随那次批准进入待验证）。
type approvalContext struct {
	rules    []approval.Rule
	approved map[string]string // 已批准的规则编号 → 审批 ID
	// interrupted 是上一次已经续跑、但那次执行被中断的决定（重新执行时如实说明）。
	interrupted *approval.Request
}

// claimGate 判定一条假设要不要等人批准：没引用规则、或引用不成立（没有这条适用的规则就没有
// 审批）的照常待验证；引用的规则本动作已批准过的，随那次批准待验证（返回那次审批的 ID）；
// 其余以待批准写入（返回要建的审批）。
func (c *approvalContext) claimGate(obs Observation) (draft *approval.Draft, inheritedFrom string) {
	if c == nil || obs.Approval == nil {
		return nil, ""
	}
	rule, reason, err := approval.Cite(c.rules, obs.Approval.Rule, obs.Approval.Reason)
	if err != nil {
		return nil, ""
	}
	if id, ok := c.approved[rule.Code]; ok {
		return nil, id
	}
	return &approval.Draft{Rule: rule, Reason: reason}, ""
}

// outputCheckFor 是带审批引用校验的终稿验收：输出 JSON 取得到之外，假设引用的审批规则须成立
// ——不成立的交还模型重述（改正引用，或去掉不属于任何规则的引用）。
func outputCheckFor(ac *approvalContext) func(string) error {
	return func(answer string) error {
		output, ok := outputInText(answer)
		if !ok {
			return errors.New("取不到带 status 的输出 JSON")
		}
		var rules []approval.Rule
		if ac != nil {
			rules = ac.rules
		}
		var problems []string
		for i, obs := range output.Observations {
			if obs.Approval == nil {
				continue
			}
			if _, _, err := approval.Cite(rules, obs.Approval.Rule, obs.Approval.Reason); err != nil {
				problems = append(problems, fmt.Sprintf("第 %d 条观察的 approval：%v", i+1, err))
			}
		}
		if len(problems) > 0 {
			return errors.New(strings.Join(problems, "；"))
		}
		return nil
	}
}

// suspend 把挂起的执行落图：动作转入待批准，审批带着要执行的调用与对话历史。
func (e *Engine) suspend(ctx context.Context, action explorationgraph.Node, result *runtime.ReActResult) error {
	var s approvalSuspension
	if err := json.Unmarshal(result.Suspension.Payload, &s); err != nil {
		return fmt.Errorf("解析审批申请: %w", err)
	}
	checkpoint, err := json.Marshal(result.MessageHistory)
	if err != nil {
		return fmt.Errorf("保存挂起时的对话历史: %w", err)
	}
	call := s.Call
	req, err := e.graph.SuspendForApproval(ctx, action.TaskID, action.ID, e.agentRunID, approval.Draft{
		Rule: s.Rule, Reason: s.Reason, Call: &call,
		Checkpoint: checkpointOf(checkpoint, result.Suspension.ToolCallID),
	})
	if err != nil {
		if errors.Is(err, explorationgraph.ErrActionNotHeld) {
			return fmt.Errorf("%w: %w", ErrActionRevoked, err)
		}
		return err
	}
	e.logger.Info().Str("action_id", action.ID).Str("approval_id", req.ID).Str("rule", req.RuleCode).
		Str("tool", call.Tool).Msg("执行者申请批准，动作挂起等人决定")
	if e.onApproval != nil {
		e.onApproval(context.WithoutCancel(ctx), req)
	}
	return nil
}

// checkpoint 是挂起时存下的东西：对话历史，与要补结果的那个 approval_request 调用。
type checkpoint struct {
	ToolCallID string          `json:"tool_call_id"`
	History    json.RawMessage `json:"history"`
}

func checkpointOf(history json.RawMessage, toolCallID string) json.RawMessage {
	b, _ := json.Marshal(checkpoint{ToolCallID: toolCallID, History: history}) // 两个字段都已是合法 JSON
	return b
}

// resumeHistory 由挂起时的对话历史接出继续执行的初始历史：系统提示换成这一次组装的（约束与
// 规则可能已经改了），补上 approval_request 的结果——人的决定（见 decisionResult）。
func resumeHistory(raw json.RawMessage, systemPrompt, observation string) ([]llm.Message, error) {
	var cp checkpoint
	if err := json.Unmarshal(raw, &cp); err != nil {
		return nil, fmt.Errorf("解析挂起时的对话历史: %w", err)
	}
	var history []llm.Message
	if err := json.Unmarshal(cp.History, &history); err != nil {
		return nil, fmt.Errorf("解析挂起时的对话历史: %w", err)
	}
	out := make([]llm.Message, 0, len(history)+2)
	out = append(out, llm.Message{Role: llm.RoleSystem, Content: systemPrompt})
	for _, m := range history {
		if m.Role == llm.RoleSystem {
			continue
		}
		out = append(out, m)
	}
	return append(out, llm.Message{Role: llm.RoleTool, ToolCallID: cp.ToolCallID, Content: observation}), nil
}

// decisionResult 是交还给执行者的 approval_request 结果：批准则原样执行被批准的调用、交还它的
// 输出，驳回则不执行、交还人的理由——驳回的是这一次调用，动作已经做的不丢，其余部分照常做完。
func (e *Engine) decisionResult(ctx context.Context, tools []registry.Tool, res *explorationgraph.Resumption) string {
	a := res.Approval
	if a.Status == approval.StatusRejected {
		return fmt.Sprintf("未获批准（%s「%s」），理由：%s。这一调用没有执行。不要执行它或等效的操作；"+
			"不需要它的部分照常做完，因此做不成的在观察里如实写明。", a.RuleCode, a.RuleName, strings.TrimSpace(a.Note))
	}
	return e.runApprovedCall(ctx, tools, a)
}

// runApprovedCall 原样执行被批准的调用，返回交给执行者的那段结果。工具已不在本次装配里（智能体
// 配置改了）时如实说明没有执行。
func (e *Engine) runApprovedCall(ctx context.Context, tools []registry.Tool, a approval.Request) string {
	head := fmt.Sprintf("已获批准（%s「%s」）", a.RuleCode, a.RuleName)
	if note := strings.TrimSpace(a.Note); note != "" {
		head += "，批注：" + note
	}
	var tool registry.Tool
	for _, t := range tools {
		if t.Name() == a.Call.Tool {
			tool = t
			break
		}
	}
	if tool == nil {
		return head + fmt.Sprintf("。但工具 %s 已不在本次可用的工具里，被批准的调用没有执行。", a.Call.Tool)
	}
	callCtx := ctx
	if timeout := tool.Timeout(); timeout > 0 {
		var cancel context.CancelFunc
		callCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	out, err := tool.Execute(callCtx, a.Call.Arguments)
	var body string
	switch {
	case err != nil:
		body = "执行失败：" + err.Error()
	case out.Error != "":
		body = "执行失败：" + out.Error
	default:
		body = out.Output
	}
	return runtime.WindowToolOutput(head+"。系统已按申请原样执行：\n\n"+body, e.toolOutputWindowBytes)
}

// resumeObjective 是继续执行时的输入：说明审批已决定、决定在上面，接着做完这个动作。
const resumeObjective = "人已决定你的审批申请，决定见上一条工具结果（批准则被批准的调用已按申请原样执行、附上它的输出）。接着完成这个动作，最后按输出契约交出终稿。"

// interruptedApprovalNote 是动作重新执行时的说明：上一次的决定已经续跑过，但那次执行被中断、
// 结果没有保留——被批准的调用至多执行一次，被驳回的照旧不做。
func interruptedApprovalNote(a approval.Request) string {
	if a.Status == approval.StatusRejected {
		return fmt.Sprintf("\n## 被驳回的申请\n此前申请的调用 %s（%s「%s」）被人驳回，理由：%s。"+
			"不要执行它或等效的操作；不需要它的部分照常做完。\n", a.Call.Tool, a.RuleCode, a.RuleName, strings.TrimSpace(a.Note))
	}
	return fmt.Sprintf("\n## 已执行过的批准调用\n此前经批准（%s「%s」）的调用 %s 已经执行过一次，那次执行被中断，结果没有保留。"+
		"不要再执行同一操作；确实需要重做时重新申请批准。\n", a.RuleCode, a.RuleName, a.Call.Tool)
}
