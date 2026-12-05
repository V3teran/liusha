package evaluator

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/V3teran/liusha/internal/approval"
	"github.com/V3teran/liusha/internal/framework/llm"
)

// 复现之前的审批核对。复现会按配方执行其中的操作、可能不止一次；配方里有审批规则所指的操作
// 时，要人先批准。执行者上报假设时本该写明引用的规则，它漏写了，这条假设就会被直接复现——
// 所以评估者在复现之前再核对一遍：配方含规则所指的操作、而这条假设没经人批准的，转给人决定，
// 人批准之前不复现。拿不准算属于：默认拒绝，交给人。核对本身失败的，这一轮不复现。

// RecipeScreen 在复现之前核对配方（见本文件开头）。
type RecipeScreen interface {
	// ScreenRecipe 返回要替这条假设补上的审批；不需要人批准时返回 nil。
	ScreenRecipe(ctx context.Context, claim Claim) (*approval.Draft, error)
}

const screenSystemPrompt = `你在复现一条主张之前做一次核对：复现会按配方执行其中的操作，可能不止一次。对照下面的审批规则，判断配方里有没有规则所指的操作。

只输出一个 JSON 对象：{"rule": "规则编号；配方里没有任何规则所指的操作时为空串", "reason": "配方里哪一步属于这条规则、为什么（rule 为空时写空串）"}
配方里有多处操作属于规则时，写最先遇到的那一条规则。拿不准是否属于时按属于处理——由人决定。`

// ScreenRecipe 实现 RecipeScreen：没有适用的规则、或这条假设已经人批准时不核对；否则请模型
// 对照规则读配方。模型的回复取不出、或引用了不存在的规则，按评估环节没跑通处理
// （ErrJudgeUnavailable）：核对不了就不复现。
func (j *RouterJudge) ScreenRecipe(ctx context.Context, claim Claim) (*approval.Draft, error) {
	if claim.Approved || j.approvalRules == nil {
		return nil, nil
	}
	rules, err := j.approvalRules(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w: 读取审批规则: %w", ErrContextUnavailable, err)
	}
	if len(rules) == 0 {
		return nil, nil
	}
	var content struct {
		Statement string `json:"statement"`
	}
	_ = json.Unmarshal(claim.Content, &content) // 载荷由 claimFromHypothesis 构造，读不出时只是少了陈述
	user := approval.RenderRules(rules) + "\n\n## 主张\n" + strings.TrimSpace(content.Statement) +
		"\n\n## 复现配方\n" + string(claim.Repro)

	provider, err := j.router.For(ctx, j.complexity)
	if err != nil {
		return nil, fmt.Errorf("%w: 审批核对: %w", ErrJudgeUnavailable, err)
	}
	resp, err := provider.Complete(ctx, llm.Request{Messages: []llm.Message{
		{Role: llm.RoleSystem, Content: screenSystemPrompt},
		{Role: llm.RoleUser, Content: user},
	}})
	if err != nil {
		return nil, fmt.Errorf("%w: 审批核对: %w", ErrJudgeUnavailable, err)
	}
	return screenVerdict(resp.Content, rules)
}

// screenVerdict 读核对的回复：规则编号为空 = 不需要人批准；引用的规则须成立。回复取不出、
// 或引用了不存在的规则，按评估环节没跑通处理（ErrJudgeUnavailable）。
func screenVerdict(reply string, rules []approval.Rule) (*approval.Draft, error) {
	var out struct {
		Rule   string `json:"rule"`
		Reason string `json:"reason"`
	}
	if err := llm.ParseJSON(reply, &out); err != nil {
		return nil, fmt.Errorf("%w: 审批核对的回复取不出 JSON: %w", ErrJudgeUnavailable, err)
	}
	if strings.TrimSpace(out.Rule) == "" {
		return nil, nil
	}
	rule, reason, err := approval.Cite(rules, out.Rule, out.Reason)
	if err != nil {
		return nil, fmt.Errorf("%w: 审批核对: %w", ErrJudgeUnavailable, err)
	}
	return &approval.Draft{Rule: rule, Reason: reason}, nil
}
