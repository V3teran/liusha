// Package approval 实现人工审批：审批规则（哪类操作执行前要先经人批准）与审批（智能体引用
// 一条规则发起的一次申请，由人决定）。
//
// 审批在具体操作要发生的那一刻发起，发起的是智能体：执行者执行前申请执行一个具体的工具
// 调用，或上报复现配方里含有规则所指操作的假设；执行者没申请的假设，由评估者在复现之前核对
// 配方、替它补上。申请必须引用一条存在、启用且适用于本任务的规则，由系统当场校验——没有
// 规则就没有审批，智能体不能随意发起。规则的内容（什么操作要批）由人写，代码不认识任何
// 领域。
package approval

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// codePrefix 是审批规则编号的前缀。
const codePrefix = "H"

// 长度上限。单条的与库表 CHECK 一致。
const (
	MaxRuleNameRunes      = 40
	MaxRuleConditionRunes = 500

	// MaxRulesTotalRunes 是启用的审批规则（名称加触发条件）合计的上限。条数不设限、只限单条的话，
	// 堆多了规则块就把系统提示词顶过单条消息的硬上限——每一次推理都在发出去之前失败（理由同
	// constraint.MaxStandingTotalRunes）。所以在写入时核对合计。
	MaxRulesTotalRunes = 3000
)

// Rule 是一条审批规则。
type Rule struct {
	ID        string `json:"id"`
	Code      string `json:"code"` // H<seq>
	Name      string `json:"name"`
	Condition string `json:"condition"` // 触发条件：什么样的操作要先申请批准
	// Scenarios 是适用场景的 code；nil = 全部任务（含无场景的任务）。
	Scenarios []string  `json:"scenarios"`
	Enabled   bool      `json:"enabled"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// RuleDraft 是新建或修改一条规则的入参。
type RuleDraft struct {
	Name      string
	Condition string
	Scenarios []string // nil = 全部任务
	Enabled   bool
}

// ErrInvalid 标记规则内容不合法（接口层映射为 400）。
var ErrInvalid = errors.New("审批规则不合法")

// ErrRuleNotFound 标记规则不存在（接口层映射为 404）。
var ErrRuleNotFound = errors.New("审批规则不存在")

// Normalize 校验并归一规则草稿：去首尾空白；适用场景去重排序，给了空列表视为不合法（全部
// 任务用 nil 表达，不让「空列表」与「全部」混用）。
func (d RuleDraft) Normalize() (RuleDraft, error) {
	d.Name = strings.TrimSpace(d.Name)
	d.Condition = strings.TrimSpace(d.Condition)
	switch {
	case d.Name == "":
		return d, fmt.Errorf("%w：名称不能为空", ErrInvalid)
	case utf8.RuneCountInString(d.Name) > MaxRuleNameRunes:
		return d, fmt.Errorf("%w：名称至多 %d 字", ErrInvalid, MaxRuleNameRunes)
	case d.Condition == "":
		return d, fmt.Errorf("%w：触发条件不能为空", ErrInvalid)
	case utf8.RuneCountInString(d.Condition) > MaxRuleConditionRunes:
		return d, fmt.Errorf("%w：触发条件至多 %d 字", ErrInvalid, MaxRuleConditionRunes)
	}
	if d.Scenarios != nil {
		var codes []string
		for _, c := range d.Scenarios {
			if c = strings.TrimSpace(c); c != "" {
				codes = append(codes, c)
			}
		}
		if len(codes) == 0 {
			return d, fmt.Errorf("%w：适用场景至少选一个（对全部任务生效时不选具体场景）", ErrInvalid)
		}
		slices.Sort(codes)
		d.Scenarios = slices.Compact(codes)
	}
	return d, nil
}

func ruleCode(seq int64) string { return codePrefix + strconv.FormatInt(seq, 10) }

// CheckRulesTotal 校验把一条规则计入之后，启用的审批规则合计仍不超过 MaxRulesTotalRunes。others
// 是其余的规则（修改时不含被改的那一条）；这一条停用时不占额度。
func CheckRulesTotal(others []Rule, d RuleDraft) error {
	if !d.Enabled {
		return nil
	}
	total := utf8.RuneCountInString(d.Name) + utf8.RuneCountInString(d.Condition)
	for _, r := range others {
		if r.Enabled {
			total += utf8.RuneCountInString(r.Name) + utf8.RuneCountInString(r.Condition)
		}
	}
	if total > MaxRulesTotalRunes {
		return fmt.Errorf("%w：启用的审批规则合计至多 %d 字，计入这一条后是 %d 字（停用几条，或把几条并成更短的）",
			ErrInvalid, MaxRulesTotalRunes, total)
	}
	return nil
}

// RuleSource 取适用于本任务的审批规则：执行者每次执行开始时调用，规则改了从下一次执行起生效。
type RuleSource func(ctx context.Context) ([]Rule, error)

// AppliesTo 报告规则是否适用于场景为 scenario（nil = 无场景）的任务：启用，且对全部任务
// 生效或点名了这个场景。
func (r Rule) AppliesTo(scenario *string) bool {
	if !r.Enabled {
		return false
	}
	if r.Scenarios == nil {
		return true
	}
	return scenario != nil && slices.Contains(r.Scenarios, *scenario)
}

// Applicable 从 rules 里挑出适用于场景为 scenario 的任务的规则（保持编号顺序）。
func Applicable(rules []Rule, scenario *string) []Rule {
	var out []Rule
	for _, r := range rules {
		if r.AppliesTo(scenario) {
			out = append(out, r)
		}
	}
	return out
}

// Find 按编号在 rules 里找规则。
func Find(rules []Rule, code string) (Rule, bool) {
	code = strings.TrimSpace(code)
	for _, r := range rules {
		if r.Code == code {
			return r, true
		}
	}
	return Rule{}, false
}

// RenderRules 把适用的规则渲染成拼在系统提示词末尾的块；没有规则时返回空串。只陈述数据：
// 何时、怎样申请写在执行者的章程里。
func RenderRules(rules []Rule) string {
	if len(rules) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("<approval_rules>\n")
	for _, r := range rules {
		fmt.Fprintf(&b, "- %s「%s」：%s\n", r.Code, r.Name, r.Condition)
	}
	b.WriteString("</approval_rules>")
	return b.String()
}
