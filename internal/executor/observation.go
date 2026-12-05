package executor

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/V3teran/liusha/internal/approval"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/core"
)

// createObservationNode 为观察结果创建 observation 节点。
//
// 字段按类别结构化约束（契约的唯一执行点，不依赖模型自觉）：
//   - 所有观察：statement / category / reasoning；
//   - hypothesis（待验证主张）专属：repro（必带）、impact、suggestion、priority、
//     验证状态 pending —— 进复现门验证；
//   - 其余五类事实：写入即终态（可信来自产出它的动作），只带上面三项，
//     不带任何假设专属字段。模型若给事实误填这些字段，在此一并丢弃。
func (e *Engine) createObservationNode(
	ctx context.Context,
	taskID string,
	actionID string,
	obs Observation,
	ac *approvalContext,
) (*explorationgraph.Node, error) {
	contentMap := map[string]interface{}{
		"statement": obs.Statement,
		"category":  obs.Category,
		"reasoning": obs.Reasoning,
	}

	node := explorationgraph.Node{
		ID:         uuid.New().String(),
		TaskID:     taskID,
		Kind:       core.KindObservation,
		SourceType: explorationgraph.SourceExecutor,
		CreatedAt:  time.Now(),
		UpdatedAt:  time.Now(),
	}

	var gate *approval.Draft
	switch obs.Category {
	case explorationgraph.CategoryHypothesis:
		// hypothesis 必带 repro，并携带主张专属字段与待验证状态
		if len(obs.Repro) == 0 {
			return nil, fmt.Errorf("hypothesis observation requires repro")
		}
		contentMap["repro"] = obs.Repro
		if obs.Impact != "" {
			contentMap["impact"] = obs.Impact
		}
		if obs.Suggestion != "" {
			contentMap["suggestion"] = obs.Suggestion
		}
		node.Priority = explorationgraph.NormalizePriority(obs.Priority)
		status := explorationgraph.VerificationPending
		// 复现配方含有审批规则所指的操作：人批准后才待验证；本动作已批准过这条规则的随那次批准
		draft, inherited := ac.claimGate(obs)
		switch {
		case draft != nil:
			status, gate = explorationgraph.VerificationAwaitingApproval, draft
		case inherited != "":
			node.Metadata = explorationgraph.MustJSON(map[string]string{"approval_id": inherited})
		}
		node.VerificationStatus = &status

	case explorationgraph.CategoryEntity, explorationgraph.CategoryAccess, explorationgraph.CategoryStructure, explorationgraph.CategoryBehavior, explorationgraph.CategoryNote:
		// 事实只带 statement/category/reasoning —— 无 repro/impact/suggestion/priority/验证状态。
		// 线索是事实专属的（Node.Lead）：本条观察揭示了一条走得通、尚未推进到结论的路径。
		// 成不成线索由 leadSpec 把关（三样都写才是）。
		node.Lead = e.leadSpec(obs)

	default:
		return nil, fmt.Errorf("unknown observation category: %s", obs.Category)
	}

	content, err := json.Marshal(contentMap)
	if err != nil {
		return nil, fmt.Errorf("marshal content: %w", err)
	}
	node.Content = content

	// 「动作 → 观察」边与节点原子落库，以动作仍由本 run 持有为前提：落图前的持有核对之后、
	// 写入之前被收回（否决、收口、被新 run 回收并重新认领）的，旧 run 的观察不得落到图上
	edge := explorationgraph.Edge{
		TaskID:    taskID,
		SrcID:     actionID,
		Rel:       explorationgraph.RelGenerates,
		DstID:     node.ID,
		CreatedAt: time.Now(),
	}
	if gate != nil {
		req, err := e.graph.CreateClaimForApproval(ctx, node, []explorationgraph.Edge{edge}, actionID, e.agentRunID, *gate)
		if err != nil {
			return nil, fmt.Errorf("create observation: %w", err)
		}
		e.logger.Info().Str("action_id", actionID).Str("observation_id", node.ID).Str("rule", req.RuleCode).
			Msg("假设的复现配方含审批规则所指的操作，等人批准后验证")
		if e.onApproval != nil {
			e.onApproval(context.WithoutCancel(ctx), req)
		}
		return &node, nil
	}
	if err := e.graph.CreateNodeWhileHeld(ctx, node, []explorationgraph.Edge{edge}, actionID, e.agentRunID); err != nil {
		return nil, fmt.Errorf("create observation: %w", err)
	}
	return &node, nil
}

// leadSpec 把模型给的线索收成图上的写法。下一步、要弄清的结论、推进价值三样都写了才是
// 线索——写不出「沿这条事实再走一步具体做什么、要弄清什么、走通了能换来什么」的，只是
// 环境里的一件事实，不是线索（章程的标准，在这里是硬约束）。不成的按普通事实写入并留一条
// 日志：观察是动作收尾时整批写入的，不因其中一条不成线索而让整个动作失败。假设带线索
// 同样忽略——它本身就在复现门里推进。
func (e *Engine) leadSpec(obs Observation) *explorationgraph.LeadSpec {
	if obs.Lead == nil {
		return nil
	}
	if obs.Category == explorationgraph.CategoryHypothesis {
		e.logger.Warn().Msg("假设带了线索，已忽略：线索只属于事实观察")
		return nil
	}
	spec := explorationgraph.LeadSpec{
		Next:      strings.TrimSpace(obs.Lead.Next),
		Question:  strings.TrimSpace(obs.Lead.Question),
		Potential: strings.TrimSpace(obs.Lead.Potential),
	}
	if spec.Next == "" || spec.Question == "" || spec.Potential == "" {
		e.logger.Warn().
			Str("category", string(obs.Category)).
			Bool("has_next", spec.Next != "").Bool("has_question", spec.Question != "").Bool("has_potential", spec.Potential != "").
			Msg("线索缺下一步、要弄清的结论或推进价值，按普通事实写入")
		return nil
	}
	return &spec
}

// ─────────────────────────────────────────────────────────────
// 观察载荷（Observation）
// ─────────────────────────────────────────────────────────────

// Observation 是执行器从环境感知到的一条断言（Category 语义见 explorationgraph.ObservationCategory）。
// 验证状态由 createObservationNode 按 Category 设置，不由执行器给出。
type Observation struct {
	// Statement：观察的陈述
	Statement string `json:"statement"`

	// Category：观察分类（决定生命周期）
	Category explorationgraph.ObservationCategory `json:"category"`

	// Reasoning：为什么做出这个观察
	Reasoning string `json:"reasoning"`

	// 以下四项是 hypothesis（待验证主张）专属，事实不带（createObservationNode 按类别约束）。

	// Priority：主张的优先级（low/medium/high/critical），与图级 Priority 同一概念。
	Priority string `json:"priority,omitempty"`

	// Impact：主张为真时的影响与波及面（中性因果陈述）。
	Impact string `json:"impact,omitempty"`

	// Suggestion：处理建议（若要改变这一局面可以怎么做）。
	Suggestion string `json:"suggestion,omitempty"`

	// Repro：复现配方 —— hypothesis 必带（无配方的推测无从验证），事实不带。
	// 形式：信封 {kind, recipe, assert}，recipe/assert 的形状由 kind 定义（http=HTTP 请求，steps=自然语言步骤）
	Repro json.RawMessage `json:"repro,omitempty"`

	// Lead 是事实观察专属的线索：本条观察揭示了一条走得通、但尚未推进到结论的路径——
	// Next 是沿它再走一步具体做什么，Question 是走完要弄清的结论，Potential 是走通了能
	// 换来什么。三样都写才是线索（见 leadSpec）；事实类写入即终态，线索让规划层把它单列
	// 为待深挖的优先处理。假设不带（它本身就在复现门里推进）。
	Lead *explorationgraph.LeadSpec `json:"lead,omitempty"`

	// Approval 是 hypothesis 专属：复现配方含有审批规则所指的操作时，引用那条规则——复现验证
	// 会原样重放配方，人批准后假设才进入待验证。
	Approval *ClaimApproval `json:"approval,omitempty"`
}

// ClaimApproval 是假设对审批规则的引用：规则编号与理由。
type ClaimApproval struct {
	Rule   string `json:"rule"`
	Reason string `json:"reason"`
}
