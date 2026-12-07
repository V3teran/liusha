package approval

import (
	"context"
	"fmt"
	"strings"

	"github.com/V3teran/liusha/internal/registry"
)

// Gate 是会作用到外部的操作执行之前的那道门：执行者与评估者的调用都经它，评估者复现之前的机器
// 预跑也经它。规则取本任务适用的；比中规则时才去读本任务的审批（人做过的决定），没有比中就什么
// 都不读、不调用模型。
type Gate struct {
	// Rules 取适用于本任务的审批规则。
	Rules RuleSource
	// Approvals 取本任务的审批（人对哪些操作批准过、驳回过）。
	Approvals func(ctx context.Context) ([]Request, error)
}

// Assess 判断这些操作要不要先经人批准（见 Assess）。读不到规则或人的决定时返回错误：不知道该不该
// 问人，就不做。
func (g Gate) Assess(ctx context.Context, ops []registry.Operation) (Assessment, error) {
	if g.Rules == nil || len(ops) == 0 {
		return Assessment{Outcome: Clear}, nil
	}
	rules, err := g.Rules(ctx)
	if err != nil {
		return Assessment{}, fmt.Errorf("读取审批规则: %w", err)
	}
	if first := Assess(rules, nil, ops); first.Outcome == Clear || g.Approvals == nil {
		return first, nil
	}
	history, err := g.Approvals(ctx)
	if err != nil {
		return Assessment{}, fmt.Errorf("读取人对操作的决定: %w", err)
	}
	return Assess(rules, history, ops), nil
}

// 交还模型的说明：被拦下的一方（执行者或评估者）看到的都是这几句。

// AskNote 是调用被拦下、等人决定时的说明（审计与时间线里看得到；模型看不到——运行停在这里）。
func AskNote(a Assessment) string {
	return fmt.Sprintf("这次调用没有执行：%s。已请人决定，本次运行停在这里。", a.Reason)
}

// DeniedNote 是调用因人驳回过同一个操作而不执行时交还模型的说明。
func DeniedNote(a Assessment) string {
	d := a.Decision
	return fmt.Sprintf("这次调用没有执行：人驳回过这个操作（%s「%s」），理由：%s。这是人的决定，不是目标在拦你；"+
		"不要换个写法去做同样的事，不需要它的部分照常做完，因此做不成的如实写明。", d.RuleCode, d.RuleName, Sentence(d.Note))
}

// DecisionResult 是人的决定作为被拦下的那次调用的结果交还模型：批准则附上系统执行它的结果，驳回
// 则写明理由。output 是批准后系统执行那次调用得到的结果（驳回时不用）。
func DecisionResult(a Request, output string) string {
	if a.Status == StatusRejected {
		return fmt.Sprintf("人驳回了这一调用（%s「%s」），理由：%s。这一调用没有执行。这是人的决定，不是目标在拦你；"+
			"不要执行它或等效的操作，不需要它的部分照常做完，因此做不成的如实写明。", a.RuleCode, a.RuleName, Sentence(a.Note))
	}
	head := fmt.Sprintf("人批准了这一调用（%s「%s」）", a.RuleCode, a.RuleName)
	if note := Sentence(a.Note); note != "" {
		head += "，批注：" + note
	}
	return head + "。系统已把它交付执行，结果：\n\n" + output
}

// Sentence 规整人写的话再拼进句子：去首尾空白，去掉句末的句号——句子后面还有下文，留着会拼出
// 「。。」。人的批注与理由拼进交还模型的文字时都经它。
func Sentence(note string) string {
	return strings.TrimRight(strings.TrimSpace(note), "。．.")
}
