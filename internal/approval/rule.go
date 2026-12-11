// Package approval 实现人工审批：审批规则（哪些操作做之前要先经人批准）与审批（人对被拦下的
// 一次调用的决定）。
//
// 规则由人写（出厂带几条，可停用、修改、删除），写的是「哪个工具、参数满足什么条件」：会作用到
// 外部的调用执行之前，系统把它整理成操作（registry.Operation）、拿规则逐条比——比中了就停下来
// 问人，不调用模型。人对一个操作的决定在本任务里作数：批准过的同一个操作不再问，驳回过的同一个
// 操作不再做（见 Assess）。没有比中任何规则的调用照常执行。代码不认识任何领域：工具名、参数名与
// 条件都来自规则本身与工具的声明。
package approval

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/V3teran/liusha/internal/registry"
)

// codePrefix 是审批规则编号的前缀。
const codePrefix = "H"

// 长度上限。单条的名称与说明与库表 CHECK 一致。
const (
	MaxRuleNameRunes        = 40
	MaxRuleDescriptionRunes = 300
	MaxTriggers             = 10
	MaxConditions           = 10
	MaxValues               = 30
	MaxValueRunes           = 500

	// MaxRulesTotalRunes 是启用的审批规则（名称加说明）合计的上限。规则块拼在执行者与评估者的
	// 系统提示词里，条数不设限、只限单条的话，堆多了就把系统提示词顶过单条消息的硬上限——每一次
	// 推理都在发出去之前失败（理由同 constraint.MaxStandingTotalRunes）。所以在写入时核对合计。
	MaxRulesTotalRunes = 3000
)

// Rule 是一条审批规则。
type Rule struct {
	ID   string `json:"id"`
	Code string `json:"code"` // H<seq>
	Name string `json:"name"`
	// Description 说明为什么这类操作要先问人：拼进执行者与评估者的提示词，也写在规则页上。
	Description string `json:"description"`
	// Triggers 是触发条件：一次操作满足其中任意一条，就要先经人批准。
	Triggers []Trigger `json:"triggers"`
	// Scenarios 是适用场景的 code；nil = 全部任务（含无场景的任务）。
	Scenarios []string `json:"scenarios"`
	Enabled   bool     `json:"enabled"`
	// Builtin 标记出厂规则：没改过的随新版更新，删除留标记、可恢复（见 internal/builtinsync）。
	Builtin bool `json:"builtin"`
	// Modified 报告出厂规则是否被改过（改过的不再随新版更新）。
	Modified bool `json:"modified"`
	// Deleted 标记被删除的出厂规则：留着可恢复，运行时不生效。
	Deleted bool `json:"deleted"`
	// SeedCode 是出厂规则在种子里的标识（同步与恢复按它对应）；自建规则为 nil。它不进 JSON：
	// 经缓存读回的规则上没有它，用到它的路径（同步、恢复）直接读库。
	SeedCode  *string   `json:"-"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Trigger 是一条触发条件：哪个工具的操作（空 = 任意工具），参数满足哪些条件（全部满足；没有
// 条件 = 这个工具的每一次操作）。
type Trigger struct {
	Tool       string      `json:"tool,omitempty"`
	Conditions []Condition `json:"conditions,omitempty"`
}

// Condition 是对一个参数的条件：参数（空 = 任意参数，其中一个满足即可）的值与给的值之一相符。
type Condition struct {
	Field  string   `json:"field,omitempty"`
	Match  Match    `json:"match"`
	Values []string `json:"values"`
}

// Match 是参数值与给的值怎样算相符。
type Match string

const (
	MatchIs       Match = "is"       // 是：相等，不分大小写
	MatchContains Match = "contains" // 包含：含有这段文字，不分大小写
	MatchRegex    Match = "regex"    // 正则：正则表达式能在值里找到匹配（区分大小写，要忽略写 (?i)）
)

// RuleDraft 是新建或修改一条规则的入参。
type RuleDraft struct {
	Name        string
	Description string
	Triggers    []Trigger
	Scenarios   []string // nil = 全部任务
	Enabled     bool
}

// ErrInvalid 标记规则内容不合法（接口层映射为 400）。
var ErrInvalid = errors.New("审批规则不合法")

// ErrRuleNotFound 标记规则不存在（接口层映射为 404）。
var ErrRuleNotFound = errors.New("审批规则不存在")

// Normalize 校验并归一规则草稿：去首尾空白；工具与参数须在 catalog（会作用到外部的工具与它们
// 的参数）里；「是」的值在参数有固定取值时须是其中之一；正则须写得对。适用场景去重排序，给了
// 空列表视为不合法（全部任务用 nil 表达，不让「空列表」与「全部」混用）。
func (d RuleDraft) Normalize(catalog []registry.OperationSpec) (RuleDraft, error) {
	d.Name = strings.TrimSpace(d.Name)
	d.Description = strings.TrimSpace(d.Description)
	switch {
	case d.Name == "":
		return d, fmt.Errorf("%w：名称不能为空", ErrInvalid)
	case utf8.RuneCountInString(d.Name) > MaxRuleNameRunes:
		return d, fmt.Errorf("%w：名称至多 %d 字", ErrInvalid, MaxRuleNameRunes)
	case d.Description == "":
		return d, fmt.Errorf("%w：说明不能为空（为什么这类操作要先问人）", ErrInvalid)
	case utf8.RuneCountInString(d.Description) > MaxRuleDescriptionRunes:
		return d, fmt.Errorf("%w：说明至多 %d 字", ErrInvalid, MaxRuleDescriptionRunes)
	case len(d.Triggers) == 0:
		return d, fmt.Errorf("%w：至少写一条触发条件", ErrInvalid)
	case len(d.Triggers) > MaxTriggers:
		return d, fmt.Errorf("%w：触发条件至多 %d 条", ErrInvalid, MaxTriggers)
	}
	triggers := make([]Trigger, len(d.Triggers))
	for i, t := range d.Triggers {
		nt, err := t.normalize(catalog)
		if err != nil {
			return d, fmt.Errorf("%w：第 %d 条触发条件%w", ErrInvalid, i+1, err)
		}
		triggers[i] = nt
	}
	d.Triggers = triggers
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

// normalize 校验一条触发条件（错误文字接在「第 N 条触发条件」之后）。
func (t Trigger) normalize(catalog []registry.OperationSpec) (Trigger, error) {
	t.Tool = strings.TrimSpace(t.Tool)
	var spec *registry.OperationSpec
	if t.Tool != "" {
		i := slices.IndexFunc(catalog, func(s registry.OperationSpec) bool { return s.Tool == t.Tool })
		if i < 0 {
			return t, fmt.Errorf("：工具 %s 不是会作用到外部的工具", t.Tool)
		}
		spec = &catalog[i]
	}
	if len(t.Conditions) > MaxConditions {
		return t, fmt.Errorf("：参数条件至多 %d 个", MaxConditions)
	}
	conds := make([]Condition, len(t.Conditions))
	for j, c := range t.Conditions {
		nc, err := c.normalize(spec)
		if err != nil {
			return t, fmt.Errorf("的第 %d 个参数条件%w", j+1, err)
		}
		conds[j] = nc
	}
	t.Conditions = conds
	return t, nil
}

// normalize 校验一个参数条件。spec 为 nil 表示任意工具：只能对任意参数写条件。
func (c Condition) normalize(spec *registry.OperationSpec) (Condition, error) {
	c.Field = strings.TrimSpace(c.Field)
	var field *registry.OperationField
	switch {
	case c.Field == "":
	case spec == nil:
		return c, fmt.Errorf("：任意工具只能对任意参数写条件")
	default:
		f, ok := spec.Field(c.Field)
		if !ok {
			return c, fmt.Errorf("：%s 没有参数 %s", spec.Tool, c.Field)
		}
		field = &f
	}
	if c.Match != MatchIs && c.Match != MatchContains && c.Match != MatchRegex {
		return c, fmt.Errorf("：匹配方式只能是「是」「包含」「正则」")
	}
	var values []string
	for _, v := range c.Values {
		if c.Match != MatchRegex {
			v = strings.TrimSpace(v)
		}
		if v == "" {
			continue
		}
		if utf8.RuneCountInString(v) > MaxValueRunes {
			return c, fmt.Errorf("：每个值至多 %d 字", MaxValueRunes)
		}
		switch {
		case c.Match == MatchRegex:
			if _, err := regexp.Compile(v); err != nil {
				return c, fmt.Errorf("：正则 %q 写得不对（%w）", v, err)
			}
		case c.Match == MatchIs && field != nil && len(field.Values) > 0:
			i := slices.IndexFunc(field.Values, func(x string) bool { return strings.EqualFold(x, v) })
			if i < 0 {
				return c, fmt.Errorf("：%s 的取值只有 %s", field.Name, strings.Join(field.Values, "、"))
			}
			v = field.Values[i]
		}
		if !slices.Contains(values, v) {
			values = append(values, v)
		}
	}
	switch {
	case len(values) == 0:
		return c, fmt.Errorf("：至少给一个值")
	case len(values) > MaxValues:
		return c, fmt.Errorf("：值至多 %d 个", MaxValues)
	}
	c.Values = values
	return c, nil
}

func ruleCode(seq int64) string { return codePrefix + strconv.FormatInt(seq, 10) }

// CheckRulesTotal 校验一次改动之后的全部规则里，启用的规则合计不超过 MaxRulesTotalRunes（停用的与
// 被删除的不占额度）。调用方按改完之后的样子给出全部规则：新建、修改一条，或一次启用多条。
func CheckRulesTotal(after []Rule) error {
	total := 0
	for _, r := range after {
		if r.Enabled && !r.Deleted {
			total += utf8.RuneCountInString(r.Name) + utf8.RuneCountInString(r.Description)
		}
	}
	if total > MaxRulesTotalRunes {
		return fmt.Errorf("%w：启用的审批规则（名称加说明）合计至多 %d 字，这次改动之后是 %d 字（停用几条，或把说明写短些）",
			ErrInvalid, MaxRulesTotalRunes, total)
	}
	return nil
}

// RuleSource 取适用于本任务的审批规则：执行者与评估者每次推理开始时取来拼进系统提示词，工具链
// 上的拦截每次调用前取来比对。规则改了从下一次起生效。
type RuleSource func(ctx context.Context) ([]Rule, error)

// HistorySource 取本任务的审批（人对哪些操作批准过、驳回过）：工具链上的门比中规则时读它，评估者
// 每次判定开始时读它来列出人驳回的操作。装配时绑定到一个任务。
type HistorySource func(ctx context.Context) ([]Request, error)

// AppliesTo 报告规则是否适用于场景为 scenario（nil = 无场景）的任务：启用，且对全部任务
// 生效或点名了这个场景。
func (r Rule) AppliesTo(scenario *string) bool {
	if !r.Enabled || r.Deleted {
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

// Match 报告操作是否满足规则的某条触发条件，返回满足的那一条。
func (r Rule) Match(op registry.Operation) (Trigger, bool) {
	for _, t := range r.Triggers {
		if t.matches(op) {
			return t, true
		}
	}
	return Trigger{}, false
}

func (t Trigger) matches(op registry.Operation) bool {
	if t.Tool != "" && t.Tool != op.Tool {
		return false
	}
	for _, c := range t.Conditions {
		if !c.matches(op) {
			return false
		}
	}
	return true
}

func (c Condition) matches(op registry.Operation) bool {
	if c.Field != "" {
		return c.accepts(op.Field(c.Field))
	}
	for _, v := range op.Fields {
		if c.accepts(v) {
			return true
		}
	}
	return false
}

// accepts 报告一个参数值是否与条件给的值之一相符。
func (c Condition) accepts(value string) bool {
	for _, want := range c.Values {
		switch c.Match {
		case MatchIs:
			if strings.EqualFold(value, want) {
				return true
			}
		case MatchContains:
			if strings.Contains(strings.ToLower(value), strings.ToLower(want)) {
				return true
			}
		case MatchRegex:
			if re := compiled(want); re != nil && re.MatchString(value) {
				return true
			}
		}
	}
	return false
}

// regexCache 记下编译过的正则：规则每次调用前都要比，正则只在第一次用到时编译。写不对的正则
// 记成 nil（规则写入时已校验过，这里只是不让一条坏数据拖垮拦截）。
var regexCache sync.Map

func compiled(pattern string) *regexp.Regexp {
	if v, ok := regexCache.Load(pattern); ok {
		re, _ := v.(*regexp.Regexp)
		return re
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		re = nil
	}
	regexCache.Store(pattern, re)
	return re
}

// Describe 用一句话写出触发条件，写进审批的理由（人看得到是哪条条件拦下的）。
func (t Trigger) Describe() string {
	tool := t.Tool
	if tool == "" {
		tool = "任意工具"
	}
	if len(t.Conditions) == 0 {
		return tool + " 的每一次操作"
	}
	parts := make([]string, len(t.Conditions))
	for i, c := range t.Conditions {
		field := c.Field
		if field == "" {
			field = "任意参数"
		}
		verb := map[Match]string{MatchIs: "是", MatchContains: "包含", MatchRegex: "匹配正则"}[c.Match]
		parts[i] = fmt.Sprintf("%s %s %s", field, verb, strings.Join(c.Values, " 或 "))
	}
	return tool + " 的 " + strings.Join(parts, "，且 ")
}

// RenderRules 把适用的规则渲染成拼在系统提示词末尾的块；没有规则时返回空串。只陈述数据：
// 规则怎样起作用（被拦下的调用怎样等人决定）写在执行者与评估者的章程里。
func RenderRules(rules []Rule) string {
	if len(rules) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("<approval_rules>\n")
	for _, r := range rules {
		fmt.Fprintf(&b, "- %s「%s」：%s\n", r.Code, r.Name, r.Description)
	}
	b.WriteString("</approval_rules>")
	return b.String()
}
