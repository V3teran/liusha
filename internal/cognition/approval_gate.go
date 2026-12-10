// approval_gate.go 审批规则在工具链上的执行点。执行者、评估者与规划者的每次工具调用执行之前，系统
// 把调用整理成操作（会作用到外部的工具 registry.Acting 按各自的统一写法，其余工具按参数原样，见
// registry.ParamOperation）、过审批的门（approval.Gate）：
//
//   - 照常做：没有比中任何规则，或比中规则的操作人在本任务里批准过；
//   - 停下来问人：有比中规则、人还没决定过的操作——执行者与评估者挂起本次运行
//     （registry.ToolResult.Suspend），挂起的内容（approval.Suspension）由被拦下的一方落成审批；
//     规划者不停下来等：一轮规划停着，整个任务就排不出新的动作，所以这次调用不做，需要它就排成
//     动作——动作停在等批准上只停它自己，其余工作照常推进；
//   - 不做：比中规则的操作人在本任务里驳回过——把人的理由交还模型，不再问第二遍。
//
// 监察者只读图面，它的调用不过门，也不能做会作用到外部的调用。
//
// 判断不调用模型，只认规则里写明的。读不到规则或人的决定时这次调用不做（不知道该不该问人）。没有
// 执行的调用按工具执行失败的写法交还：审计里如实记作失败，连着撞驳回的调用受运行时原有的连续失败
// 止损约束。被拦下的调用在时间线与工具调用记录里照常留痕：本拦截器排在它们的里层，它们看到的是
// 拦截的结论。
package cognition

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/rs/zerolog"

	"github.com/V3teran/liusha/internal/approval"
	"github.com/V3teran/liusha/internal/constants"
	"github.com/V3teran/liusha/internal/registry"
)

// approvalGate 把审批的门接进工具链。
type approvalGate struct {
	gate   approval.Gate
	logger zerolog.Logger
}

func newApprovalGate(gate approval.Gate, logger zerolog.Logger) *approvalGate {
	return &approvalGate{gate: gate, logger: logger.With().Str("component", "approval_gate").Logger()}
}

// interceptor 返回接进工具链的拦截器。
func (g *approvalGate) interceptor() registry.Interceptor {
	return func(ctx context.Context, tool registry.Tool, args []byte, next registry.ExecuteFunc) (registry.ToolResult, error) {
		acting, isActing := tool.(registry.Acting)
		agent := AgentFromContext(ctx)
		switch agent {
		case constants.AgentCodeExecutor, constants.AgentCodeEvaluator, constants.AgentCodePlanner:
		default:
			// 监察者只读图面，审批规则不管它；会作用到外部的调用它不能做
			if isActing {
				return registry.ToolResult{Error: fmt.Sprintf("这次调用没有执行：%s 会作用到外部，只有执行者、评估者与规划者的运行可以做这类调用。", tool.Name())}, nil
			}
			return next(ctx, tool, args)
		}
		var ops []registry.Operation
		var err error
		if isActing {
			ops, err = acting.Operations(args)
		} else {
			var op registry.Operation
			op, err = registry.ParamOperation(tool.Name(), args)
			ops = []registry.Operation{op}
		}
		if err != nil {
			// 参数取不出操作就比不了规则：这次调用不做。不交给工具自己报错——那要靠工具与门对参数
			// 的解析始终一致，哪天工具宽容了一种门解不开的写法，这里就成了绕过审批的口子。
			return registry.ToolResult{Error: fmt.Sprintf("这次调用没有执行：参数解析失败（%v）。", err)}, nil
		}
		a, err := g.gate.Assess(ctx, ops)
		if err != nil {
			g.logger.Warn().Err(err).Str("agent", agent).Str("tool", tool.Name()).Msg("读不到审批规则或人的决定，这次调用不做")
			return registry.ToolResult{Error: fmt.Sprintf("这次调用没有执行：%v。", err)}, nil
		}
		switch a.Outcome {
		case approval.Clear:
			return next(ctx, tool, args)
		case approval.Denied:
			g.logger.Info().Str("agent", agent).Str("tool", tool.Name()).Str("approval", a.Decision.ID).
				Msg("人驳回过这个操作，这次调用不做")
			if agent == constants.AgentCodePlanner {
				return registry.ToolResult{Error: plannerDeniedNote(a)}, nil
			}
			return registry.ToolResult{Error: approval.DeniedNote(a)}, nil
		}
		if agent == constants.AgentCodePlanner {
			g.logger.Info().Str("agent", agent).Str("tool", tool.Name()).Str("rule", a.Rule.Code).
				Msg("这次调用比中审批规则，规划不停下来等人决定，这次调用不做")
			return registry.ToolResult{Error: plannerAskNote(a)}, nil
		}
		payload, err := json.Marshal(approval.Suspension{
			Rule: a.Rule, Reason: a.Reason, Call: approval.Call{Tool: tool.Name(), Arguments: args}, Operations: a.Operations,
		})
		if err != nil {
			return registry.ToolResult{}, fmt.Errorf("编码挂起的内容: %w", err)
		}
		g.logger.Info().Str("agent", agent).Str("tool", tool.Name()).Str("rule", a.Rule.Code).
			Msg("这次调用比中审批规则，运行停在这次调用上等人决定")
		return registry.ToolResult{Output: approval.AskNote(a), Suspend: payload}, nil
	}
}

// 规划者交出的是规划，不是执行结果：交还它的说明落在「排不排动作」上，执行者与评估者的说明
// （approval.AskNote / DeniedNote）落在本次运行怎么继续上。

// plannerAskNote 是规划者的调用要先经人决定时交还模型的说明：这次不做，需要它就排成动作。
func plannerAskNote(a approval.Assessment) string {
	return fmt.Sprintf("这次调用没有执行：%s。这个操作要先经人决定，规划不停下来等；确实需要它，就把它排成动作，"+
		"执行时会请人决定。", a.Reason)
}

// plannerDeniedNote 是规划者的调用因人驳回过同一个操作而不执行时交还模型的说明。
func plannerDeniedNote(a approval.Assessment) string {
	d := a.Decision
	return fmt.Sprintf("这次调用没有执行：人驳回过这个操作（%s「%s」），理由：%s。这是人的决定；不要换个写法去做，"+
		"也不要排出需要它或等效操作的动作。", d.RuleCode, d.RuleName, approval.Sentence(d.Note))
}
