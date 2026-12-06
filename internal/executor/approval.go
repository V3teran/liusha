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
//     那一次调用。本次推理随之挂起（runtime 的挂起与检查点），审批带着检查点落库、动作转入
//     待批准；人决定后动作回到待执行，重新认领时取走决定，这次运行从检查点接着跑：批准则系统
//     先原样执行被批准的调用、它的输出作为 approval_request 的结果交回，驳回则不执行、交回
//     人的理由（驳回的是这一次调用，动作照常做完其余部分）。
//   - 上报假设：复现配方含有规则所指的操作时，假设写明引用的规则，以待批准写入。动作里批准
//     过的调用不顶替——人批准的是那一次调用，复现要人单独批准。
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

// prepareApproval 读本次执行的审批上下文：适用的规则；这个动作上人已决定、还没续跑过的审批
// （取走在一切就绪之后，见 resume）；上一次的决定已经续跑过、而那次执行被中断时，把它读出来
// ——重新执行时输入里如实说明：批准的调用不再执行，驳回的照旧不做。
func (e *Engine) prepareApproval(ctx context.Context, action explorationgraph.Node) (*approvalContext, error) {
	ac := &approvalContext{}
	if e.approvalRules != nil {
		rules, err := e.approvalRules(ctx)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrContextUnavailable, err)
		}
		ac.rules = rules
	}
	if action.ApprovalID() == "" {
		return ac, nil
	}
	last, err := e.graph.Approval(ctx, action.ApprovalID())
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrContextUnavailable, err)
	}
	switch {
	case last.Call == nil:
	case last.ResumedAt != nil:
		ac.interrupted = &last
	case last.Status == approval.StatusApproved || last.Status == approval.StatusRejected:
		ac.decision = &last
	}
	return ac, nil
}

// resume 取走人已决定的审批（每个决定至多续跑一次），把这次运行接成从断点继续。放在一切就绪
// 之后：取走了就一定续跑——约束、线索读不到时动作交还待执行，决定还挂在原处，不会被一次
// 没开始的执行白白用掉。
func (e *Engine) resume(ctx context.Context, rt runtime.ReActRuntime, action explorationgraph.Node, config *runtime.ReActConfig) error {
	cont, err := e.graph.TakeDecision(ctx, action.TaskID, action.ID, e.agentRunID)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrContextUnavailable, err)
	}
	if cont == nil {
		return fmt.Errorf("动作 %s 的审批 %s 已不待续跑，这次执行无法从断点继续", action.ID, action.ApprovalID())
	}
	config.Resume = &runtime.Resume{Checkpoint: cont.Checkpoint, Result: e.decisionResult(ctx, rt, cont.Approval)}
	return nil
}

func toolNames(tools []registry.Tool) map[string]bool {
	names := make(map[string]bool, len(tools))
	for _, t := range tools {
		names[t.Name()] = true
	}
	return names
}

// approvalContext 是一次执行里与审批有关的状态。
type approvalContext struct {
	rules []approval.Rule // 本次执行开始时适用于本任务的规则
	// decision 是人已决定、还没续跑过的审批：这次执行从断点继续（见 resume）。
	decision *approval.Request
	// interrupted 是上一次已经续跑、但那次执行被中断的决定（重新执行时如实说明）。
	interrupted *approval.Request
}

// claimGate 判定一条假设要不要等人批准：没引用规则、或引用不成立（没有这条适用的规则就没有
// 审批）的照常待验证；其余以待批准写入（返回要建的审批）。动作里批准过的调用不顶替：人批准
// 的是那一次调用，复现会按配方再做其中的操作、可能不止一次，要人单独批准。
func (c *approvalContext) claimGate(obs Observation) *approval.Draft {
	if c == nil || obs.Approval == nil {
		return nil
	}
	rule, reason, err := approval.Cite(c.rules, obs.Approval.Rule, obs.Approval.Reason)
	if err != nil {
		return nil
	}
	return &approval.Draft{Rule: rule, Reason: reason}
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

// suspend 把挂起的执行落图：动作转入待批准，审批带着要执行的调用与运行时交出的检查点。
func (e *Engine) suspend(ctx context.Context, action explorationgraph.Node, result *runtime.ReActResult) error {
	var s approvalSuspension
	if err := json.Unmarshal(result.Suspension.Payload, &s); err != nil {
		return fmt.Errorf("解析审批申请: %w", err)
	}
	call := s.Call
	req, err := e.graph.SuspendForApproval(ctx, action.TaskID, action.ID, e.agentRunID, approval.Draft{
		Rule: s.Rule, Reason: s.Reason, Call: &call,
		Checkpoint: result.Suspension.Checkpoint,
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

// decisionResult 是人的决定作为 approval_request 的结果交还给执行者：批准则原样执行被批准的调用、
// 交还它的输出（经运行时执行，口径与循环内相同），驳回则不执行、交还人的理由——驳回的是这一次
// 调用，动作已经做的不丢，其余部分照常做完。
func (e *Engine) decisionResult(ctx context.Context, rt runtime.ReActRuntime, a approval.Request) string {
	if a.Status == approval.StatusRejected {
		return fmt.Sprintf("未获批准（%s「%s」），理由：%s。这一调用没有执行。不要执行它或等效的操作；"+
			"不需要它的部分照常做完，因此做不成的在观察里如实写明。", a.RuleCode, a.RuleName, strings.TrimSpace(a.Note))
	}
	head := fmt.Sprintf("已获批准（%s「%s」）", a.RuleCode, a.RuleName)
	if note := strings.TrimSpace(a.Note); note != "" {
		head += "，批注：" + note
	}
	output, err := rt.ExecuteTool(ctx, llm.ToolCall{Name: a.Call.Tool, Arguments: a.Call.Arguments})
	if err != nil {
		return head + fmt.Sprintf("。被批准的调用没有执行：%v。", err)
	}
	return head + "。系统已按申请原样执行：\n\n" + output
}

// interruptedApprovalNote 是动作重新执行时的说明：上一次的决定已经续跑过，但那次执行被中断、
// 结果没有保留——被批准的调用至多执行一次，被驳回的照旧不做。决定被取走之后运行才中断的，
// 被批准的调用执行过没有无从确认（可能执行到了，也可能还没开始），说明里如实写「可能已经
// 执行过」：宁可让执行者重新申请，也不让它把同一次操作做两遍。
func interruptedApprovalNote(a approval.Request) string {
	if a.Status == approval.StatusRejected {
		return fmt.Sprintf("\n## 被驳回的申请\n此前申请的调用 %s（%s「%s」）被人驳回，理由：%s。"+
			"不要执行它或等效的操作；不需要它的部分照常做完。\n", a.Call.Tool, a.RuleCode, a.RuleName, strings.TrimSpace(a.Note))
	}
	return fmt.Sprintf("\n## 上次续跑被中断的批准调用\n此前经批准（%s「%s」）的调用 %s：那次续跑被中断，执行结果没有保留，它可能已经执行过。"+
		"不要再执行同一操作；确实需要重做时重新申请批准。\n", a.RuleCode, a.RuleName, a.Call.Tool)
}
