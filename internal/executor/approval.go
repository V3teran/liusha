package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/V3teran/liusha/internal/approval"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/framework/runtime"
	"github.com/V3teran/liusha/internal/logx"
)

// 人工审批在执行者这一侧只有一处：执行之前。执行者要执行的工具调用比中审批规则、人还没对这个
// 操作决定过时，工具链上的审批门（approval.Gate，装配见 cognition 的 approval_gate）在调用执行
// 之前把它拦下、挂起本次运行（runtime 的挂起与检查点）。执行者把挂起的内容落成审批、动作转入
// 待批准；人决定后动作回到待执行，重新认领时取走决定，这次运行从检查点接着跑：
//
//   - 批准：系统先原样执行被拦下的调用（它照样过门——人批准过这个操作，门放行），输出作为这次
//     调用的结果交回，动作照常做完；
//   - 驳回：不执行，交回人的理由，动作的其余部分照常做完；
//   - 连动作一起否决：这一轮不装配工具，只为交回已经查明的事实（挂起之前做过的都只在检查点的
//     对话里），动作以被人否决结束（见 finishRejected）。
//
// 执行者不自己申请：它照常发出调用，拦与不拦在系统。评估者被拦下的方式与它完全相同。

// ErrContextUnavailable 标记执行开始前读不到约束、审批规则或本动作的审批：这一步不在不知道
// 约束与规则的情况下做，动作交还待执行（与瞬时故障同类，不记失败）。
var ErrContextUnavailable = errors.New("读不到执行所需的约束与审批规则")

// prepareApproval 读本次执行的审批上下文：适用的规则（拼进系统提示词——执行者据此把要先问人的
// 操作放在最后，见章程），本任务里人驳回、仍然作数的操作（输入里列出，见 rejectedOperationsNote；
// 规则后来一条都不剩时照样读、照样列），以及这个动作上人已决定、还没续跑过的审批（取走在一切
// 就绪之后，见 resume）；上一次的决定已经续跑过、而那次执行被中断时，把它读出来——重新执行时
// 输入里如实说明。
func (e *Engine) prepareApproval(ctx context.Context, action explorationgraph.Node) (*approvalContext, error) {
	ac := &approvalContext{}
	if e.approvalRules != nil {
		rules, err := e.approvalRules(ctx)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrContextUnavailable, err)
		}
		ac.rules = rules
		// 仍然作数的驳回不随规则走：拦下它的规则后来被停用或删除，人对其中的操作说过的话不作废
		// （规划者与评估者读的也是同一份，不按规则取舍）
		all, err := e.graph.TaskApprovals(ctx, action.TaskID)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrContextUnavailable, err)
		}
		ac.rejected = approval.RejectedInForce(all)
	}
	if action.ApprovalID() == "" {
		return ac, nil
	}
	last, err := e.graph.Approval(ctx, action.ApprovalID())
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrContextUnavailable, err)
	}
	switch {
	case last.ResumedAt != nil:
		ac.interrupted = &last
	case last.Decided():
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
	config.Resume = &runtime.Resume{Checkpoint: cont.Checkpoint, Result: DecisionResult(ctx, rt, cont.Approval)}
	return nil
}

// approvalContext 是一次执行里与审批有关的状态。
type approvalContext struct {
	rules []approval.Rule // 本次执行开始时适用于本任务的规则
	// decision 是人已决定、还没续跑过的审批：这次执行从断点继续（见 resume）。
	decision *approval.Request
	// interrupted 是上一次已经续跑、但那次执行被中断的决定（重新执行时如实说明）。
	interrupted *approval.Request
	// rejected 是这次执行的输入里列出的被驳回的调用（见 rejectedOperationsNote）。
	rejected []approval.Request
}

// vetoed 是人连动作一起否决、等着续跑的决定（这次执行不装配工具，只为交回已经查明的事实，
// 见 finishRejected）；没有为 nil。
func (ac *approvalContext) vetoed() *approval.Request {
	if ac.decision != nil && ac.decision.VetoAction {
		return ac.decision
	}
	return nil
}

// rejectedOperationsNote 列出人驳回、仍然作数的调用。只陈述系统的处置（门只认工具与参数都相同的
// 操作）与人的理由；人说了不之后怎么做（不换个写法、换个工具去做同样的事）写在章程里。评估者的
// 系统提示与规划摘要用同一种写法（approval.RenderRejected）。没有时为空。
func rejectedOperationsNote(rejected []approval.Request) string {
	if len(rejected) == 0 {
		return ""
	}
	return "\n## 人驳回的操作\n" + approval.RejectedBlock(rejected)
}

// finishRejected 让被人连动作一起否决的动作以否决结束（explorationgraph.RejectHeldAction），记下
// 人的理由。带着一轮的结果时（续跑之后的那一轮），先把它交回的观察落图；这一轮无论怎么收场——
// 写成、出错、被打断——动作都以否决结束，人的否决不因收尾没成而作废。不带结果的是上一次的收尾
// 一轮被打断之后的重新认领：不再跑，直接结束。
func (e *Engine) finishRejected(ctx context.Context, action explorationgraph.Node, decided approval.Request, result *runtime.ReActResult, runErr error) (Outcome, error) {
	switch {
	case result != nil && runErr == nil:
		if _, err := e.processOutput(ctx, action, result); err != nil {
			if errors.Is(err, ErrActionRevoked) {
				return OutcomeDone, err
			}
			e.logger.Warn().Err(err).Str("action_id", action.ID).Msg("动作被人否决：交回的观察没有落图，动作照样以否决结束")
		}
	case runErr != nil:
		logx.WarnUnlessCanceled(e.logger, runErr).Err(runErr).Str("action_id", action.ID).Msg("动作被人否决：收尾没有完成，动作照样以否决结束")
	}
	// 否决写不进去（库故障）时把动作交还待执行：下一次认领读到的仍是「连动作一起否决、已续跑过」，
	// 照样以否决结束——不记成失败，那会让规划者把它读成「此路不通」而不是「人不许做」
	markCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), graphWriteTimeout)
	defer cancel()
	ok, err := e.graph.RejectHeldAction(markCtx, action.TaskID, action.ID, e.agentRunID,
		explorationgraph.SourceUser, explorationgraph.RejectStep, decided.Note)
	if err != nil {
		if _, rerr := e.graph.ReleaseAction(markCtx, action.TaskID, action.ID, e.agentRunID); rerr != nil {
			e.logger.Error().Err(rerr).Str("action_id", action.ID).Msg("被人否决的动作以否决结束失败，交还待执行也失败")
		}
		return OutcomeDone, fmt.Errorf("被人否决的动作 %s 以否决结束: %w", action.ID, err)
	}
	if !ok {
		return OutcomeDone, fmt.Errorf("%w: %w", ErrActionRevoked, explorationgraph.ErrActionNotHeld)
	}
	e.logger.Info().Str("action_id", action.ID).Str("approval_id", decided.ID).
		Msg("人连动作一起否决，动作以被人否决结束")
	return OutcomeRejected, nil
}

// suspend 把挂起的执行落图：动作转入待批准，审批带着被拦下的调用、比中规则的操作与运行时交出的
// 检查点。挂起的内容是工具链上的审批门给的（approval.Suspension）。
func (e *Engine) suspend(ctx context.Context, action explorationgraph.Node, result *runtime.ReActResult) error {
	var s approval.Suspension
	if err := json.Unmarshal(result.Suspension.Payload, &s); err != nil {
		return fmt.Errorf("解析挂起的内容: %w", err)
	}
	req, err := e.graph.SuspendAction(ctx, action.TaskID, action.ID, e.agentRunID, approval.Draft{
		Suspension: s, Checkpoint: result.Suspension.Checkpoint,
	})
	if err != nil {
		if errors.Is(err, explorationgraph.ErrActionNotHeld) {
			return fmt.Errorf("%w: %w", ErrActionRevoked, err)
		}
		return err
	}
	e.logger.Info().Str("action_id", action.ID).Str("approval_id", req.ID).Str("rule", req.RuleCode).
		Str("tool", s.Call.Tool).Msg("这次调用要先经人批准，动作挂起等人决定")
	if e.onApproval != nil {
		e.onApproval(context.WithoutCancel(ctx), req)
	}
	return nil
}

// DecisionResult 是人的决定作为被拦下的那次调用的结果：批准则经运行时原样执行被批准的调用（口径与
// 循环内相同；它照样过审批的门，人批准过这个操作，门放行），交还它的输出；驳回则不执行、交还人的
// 理由（连动作一起否决的再写明动作的余下部分不再做）。执行者与评估者从断点继续时都用它。
func DecisionResult(ctx context.Context, rt runtime.ReActRuntime, a approval.Request) string {
	if a.Status == approval.StatusRejected {
		return approval.DecisionResult(a, "")
	}
	output, err := rt.ExecuteTool(ctx, llm.ToolCall{Name: a.Call.Tool, Arguments: a.Call.Arguments})
	if err != nil {
		output = fmt.Sprintf("被批准的调用没有执行：%v。", err)
	}
	return approval.DecisionResult(a, output)
}

// interruptedApprovalNote 是动作重新执行时的说明：上一次经人批准的决定已经续跑过，但那次执行被
// 中断，结果没有保留。被批准的调用执行过没有无从确认（可能执行到了，也可能还没开始）；它再做
// 不会再问是系统的处置。被驳回的决定不在这里说明——被驳回的调用列在「人驳回的操作」里，那次
// 续跑被中断对它没有别的含义。
func interruptedApprovalNote(a approval.Request) string {
	if a.Status == approval.StatusRejected {
		return ""
	}
	return fmt.Sprintf("\n## 上次续跑被中断的批准调用\n此前经人批准（%s「%s」）的调用 %s：那次续跑被中断，执行结果没有保留，"+
		"它可能已经执行过，也可能还没开始。人批准过这个操作，它再做不会再问。\n", a.RuleCode, a.RuleName, a.Call.Tool)
}
