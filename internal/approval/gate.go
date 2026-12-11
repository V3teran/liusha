package approval

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/V3teran/liusha/internal/registry"
	"github.com/V3teran/liusha/internal/textx"
)

// Gate 是会作用到外部的操作执行之前的那道门：执行者与评估者的调用都经它，评估者复现之前的机器
// 预跑也经它。规则取本任务适用的；比中规则时才去读本任务的审批（人做过的决定），没有比中就什么
// 都不读、不调用模型。
type Gate struct {
	// Rules 取适用于本任务的审批规则。
	Rules RuleSource
	// Approvals 取本任务的审批（人对哪些操作批准过、驳回过）。
	Approvals HistorySource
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

// 交还模型的文字只陈述发生了什么（人的决定、它的范围、系统的处置）。智能体拿到驳回的理由之后
// 怎么做，写在执行者、评估者与规划者的章程里（提示词分层）。

// AskNote 是调用被拦下、等人决定时的说明（审计与时间线里看得到；模型看不到——运行停在这里）。
func AskNote(a Assessment) string {
	return fmt.Sprintf("这次调用没有执行：%s。已请人决定，本次运行停在这里。", a.Reason)
}

// DeniedNote 是调用因人驳回过同一个操作而不执行时交还模型的说明。
func DeniedNote(a Assessment) string {
	d := a.Decision
	return fmt.Sprintf("这次调用没有执行：人驳回过这个操作（%s「%s」），理由：%s。这是人的决定，不是目标在拦你。",
		d.RuleCode, d.RuleName, Sentence(d.Note))
}

// DecisionResult 是人的决定作为被拦下的那次调用的结果交还模型：批准则附上系统执行它的结果，驳回
// 则写明理由。output 是批准后系统执行那次调用得到的结果（驳回时不用）。人连动作一起否决的
// （VetoAction）再写明动作的余下部分不再做、这次运行没有提供工具。
func DecisionResult(a Request, output string) string {
	if a.Status == StatusRejected {
		s := fmt.Sprintf("人驳回了这一调用（%s「%s」），理由：%s。这一调用没有执行。",
			a.RuleCode, a.RuleName, Sentence(a.Note))
		if a.VetoAction {
			s += "人同时否决了这个动作：余下的步骤不再做，这次运行没有提供工具。"
		}
		return s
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

// RejectedNote 是「人驳回的操作」这段数据的说明句：只陈述系统的处置——门只认工具与参数都相同的
// 操作。智能体据此怎么做（不换个写法、换个工具去做同样的事）写在章程里。
const RejectedNote = "本任务里人驳回过下面的调用；工具与参数都与它们相同的操作，系统不再执行。"

// rejectedCallMaxRunes 是一条被驳回的调用在清单里至多占的字数。
const rejectedCallMaxRunes = 300

// rejectedShown 是「人驳回的操作」里逐条列出的条数上限（最新的这些）：清单拼在执行者的输入与评估者
// 的系统提示里，条数不设上限的话，驳回多了会把消息顶过单条消息的字节硬上限。更早的折叠成一行计数。
const rejectedShown = 30

// RejectedBlock 把仍然作数的驳回读成一块：说明句（RejectedNote）与逐条清单（RenderRejected，至多
// rejectedShown 条，更早的折叠成一行计数）。执行者与评估者的输入、规划摘要共用这一种写法，标题随
// 各处自己的写法；没有时为空。
func RejectedBlock(rejected []Request) string {
	if len(rejected) == 0 {
		return ""
	}
	folded := 0
	if len(rejected) > rejectedShown {
		folded = len(rejected) - rejectedShown
		rejected = rejected[folded:]
	}
	b := RejectedNote + "\n" + RenderRejected(rejected)
	if folded > 0 {
		b += fmt.Sprintf("- （更早的 %d 条人驳回的操作已折叠）\n", folded)
	}
	return b
}

// RenderRejected 把仍然作数的驳回（RejectedInForce）逐条读成一行：被驳回的操作（工具与参数，过长的
// 截断）、拦下它的规则与人的理由。条数由调用方收着（见 RejectedBlock）。
func RenderRejected(rejected []Request) string {
	var b strings.Builder
	for _, r := range rejected {
		b.WriteString("- ")
		b.WriteString(RejectedLine(r))
		b.WriteString("\n")
	}
	return b.String()
}

// RejectedLine 是一条被驳回的调用读成的一行（不带行首的列表符号）。
func RejectedLine(r Request) string {
	return fmt.Sprintf("%s（%s「%s」），理由：%s",
		textx.TruncateRunes(operationLines(r.Operations), rejectedCallMaxRunes, "…（截断）"),
		r.RuleCode, r.RuleName, Sentence(r.Note))
}

// operationLines 把一次调用里被驳回的操作读成一行：每个操作是工具与它的参数，参数按名排序、
// 值里的换行压成空格（一行一条，不撑开清单）；几个操作之间用分号隔开。
func operationLines(ops []registry.Operation) string {
	lines := make([]string, 0, len(ops))
	for _, op := range ops {
		keys := make([]string, 0, len(op.Fields))
		for k := range op.Fields {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			parts = append(parts, k+"："+strings.Join(strings.Fields(op.Fields[k]), " "))
		}
		if len(parts) == 0 {
			lines = append(lines, op.Tool)
			continue
		}
		lines = append(lines, op.Tool+"（"+strings.Join(parts, "，")+"）")
	}
	return strings.Join(lines, "；")
}
