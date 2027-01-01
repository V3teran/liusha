// Package builtin 承载随程序发布的出厂内容：四个 agent 的出厂配置、内置技能、内置场景与出厂
// 审批规则。
//
// 内容编译进程序（go:embed）。agent 的出厂值在读取时叠加用户自定义层（见 internal/override）；
// 技能、场景与审批规则的出厂内容是种子，由 internal/builtinsync 在迁移后同步进 skill / scenario /
// approval_rule 表（用户没改过的跟随新版，改过的不动）。
//
// 目录约定：
//   - agents/<code>.md            ：frontmatter（出厂配置）+ 正文（章程）
//   - skills/<category>/<code>/SKILL.md：frontmatter（名称/描述）+ 正文
//   - scenarios/<code>.md         ：frontmatter（名称/描述）+ 正文（场景内容）
//   - approval_rules.yaml         ：出厂审批规则（字段见文件开头）
//
// 章程只承载可自定义的角色指导；程序解析所依赖的输出契约随解析代码放在各
// agent 包内（planner/executor/evaluator 的 contract.md），不在这里。
package builtin

import (
	"bytes"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"

	"github.com/V3teran/liusha/internal/approval"
	"github.com/V3teran/liusha/internal/constants"
)

//go:embed agents/*.md
var agentFS embed.FS

//go:embed skills
var skillFS embed.FS

//go:embed scenarios/*.md
var scenarioFS embed.FS

//go:embed approval_rules.yaml
var approvalRulesYAML []byte

// ApprovalRule 是一条出厂审批规则。Code 是同步用的标识（定了不改）；出厂启用、适用于全部任务。
type ApprovalRule struct {
	Code        string             `yaml:"code"`
	Name        string             `yaml:"name"`
	Description string             `yaml:"description"`
	Triggers    []approval.Trigger `yaml:"triggers"`
}

// ParseApprovalRules 解析出厂审批规则：code 不能重复，名称、说明与触发条件不能为空（规则内容
// 本身的校验见 approval.RuleDraft.Normalize，由测试对照工具目录守住）。
func ParseApprovalRules(data []byte) ([]ApprovalRule, error) {
	var rules []ApprovalRule
	if err := yaml.Unmarshal(data, &rules); err != nil {
		return nil, fmt.Errorf("解析出厂审批规则: %w", err)
	}
	seen := map[string]bool{}
	for _, r := range rules {
		switch {
		case strings.TrimSpace(r.Code) == "":
			return nil, errors.New("出厂审批规则缺 code")
		case seen[r.Code]:
			return nil, fmt.Errorf("出厂审批规则 code 重复: %s", r.Code)
		case strings.TrimSpace(r.Name) == "" || strings.TrimSpace(r.Description) == "" || len(r.Triggers) == 0:
			return nil, fmt.Errorf("出厂审批规则 %s 缺名称、说明或触发条件", r.Code)
		}
		seen[r.Code] = true
	}
	return rules, nil
}

// Agent 是一个 agent 角色的出厂配置。
type Agent struct {
	Code          string   // 角色身份（planner/executor/evaluator/monitor）
	Name          string   // 显示名
	Description   string   // 调度摘要：planner 规划时读取的角色分工
	Charter       string   // 章程：角色定位、原则、策略（可自定义）
	FunctionTools []string // 内置函数工具白名单（"*" = 全部）
	CliTools      []string // 沙箱 CLI 工具白名单（"*" = 全部）
	Skills        []string // 技能白名单（"*" = 全部）
	MaxIterations int      // 一轮最多几步（ReAct 迭代上限）；0 = 不限
}

// Skill 是一个内置技能的出厂内容。Code 取 SKILL.md 所在目录名，
// Category 取其上一级目录名（vuln = 漏洞知识 / tool = 工具使用知识）。
type Skill struct {
	Code        string
	Category    string
	Name        string
	Description string
	Body        string
	// Tools 是这份技能所讲的工具（工具清单里的名字；不填 = 与具体工具无关的知识）。
	// 精简档不发布讲了它没有的工具的技能（见 shippedSkills）。
	Tools []string
}

// Scenario 是一个内置场景的出厂内容。Code 取文件名（去 .md）。
type Scenario struct {
	Code        string
	Name        string
	Description string
	Body        string
}

type agentFront struct {
	Code          string   `yaml:"code"`
	Name          string   `yaml:"name"`
	Description   string   `yaml:"description"`
	FunctionTools []string `yaml:"function_tools"`
	CliTools      []string `yaml:"cli_tools"`
	Skills        []string `yaml:"skills"`
	MaxIterations int      `yaml:"max_iterations"`
}

type skillFront struct {
	Name        string   `yaml:"name"`
	Description string   `yaml:"description"`
	Tools       []string `yaml:"tools"`
}

type catalog struct {
	agents        []Agent
	skills        []Skill
	scenarios     []Scenario
	approvalRules []ApprovalRule
}

// load 解析全部出厂内容。内容随编译固定，解析失败是构建产物缺陷——
// 单元测试保证其不发生，运行期遇到即 panic（同模板 Must 语义）。
var load = sync.OnceValue(func() catalog {
	agents, err := ParseAgents(agentFS)
	if err != nil {
		panic(fmt.Sprintf("builtin: 解析出厂 agent 失败: %v", err))
	}
	skills, err := ParseSkills(skillFS)
	if err != nil {
		panic(fmt.Sprintf("builtin: 解析内置技能失败: %v", err))
	}
	scenarios, err := ParseScenarios(scenarioFS)
	if err != nil {
		panic(fmt.Sprintf("builtin: 解析内置场景失败: %v", err))
	}
	approvalRules, err := ParseApprovalRules(approvalRulesYAML)
	if err != nil {
		panic(fmt.Sprintf("builtin: %v", err))
	}
	return catalog{agents: agents, skills: skills, scenarios: scenarios, approvalRules: approvalRules}
})

// ApprovalRules 返回全部出厂审批规则（按文件里的顺序，返回副本）。
func ApprovalRules() []ApprovalRule {
	return slices.Clone(load().approvalRules)
}

// Agents 返回全部出厂 agent（按工作流顺序，返回副本）。
func Agents() []Agent {
	src := load().agents
	out := make([]Agent, len(src))
	for i, a := range src {
		out[i] = a.clone()
	}
	slices.SortStableFunc(out, func(a, b Agent) int { return agentRank(a.Code) - agentRank(b.Code) })
	return out
}

// agentOrder 是智能体的呈现顺序：工作流的先后（规划 → 执行 → 评估），监察者在旁监督排最后。
// 配置页、团队名册等按它排列，而不是按标识的字母序。
var agentOrder = []string{constants.AgentCodePlanner, constants.AgentCodeExecutor, constants.AgentCodeEvaluator, constants.AgentCodeMonitor}

func agentRank(code string) int {
	if i := slices.Index(agentOrder, code); i >= 0 {
		return i
	}
	return len(agentOrder)
}

// AgentByCode 按角色 code 取出厂 agent。
func AgentByCode(code string) (Agent, bool) {
	for _, a := range load().agents {
		if a.Code == code {
			return a.clone(), true
		}
	}
	return Agent{}, false
}

// Skills 返回随本档程序发布的内置技能（按 category、code 升序，返回副本）。
func Skills() []Skill {
	return shippedSkills(slices.Clone(load().skills))
}

// SkillByCode 按 code 取随本档程序发布的内置技能。
func SkillByCode(code string) (Skill, bool) {
	for _, s := range Skills() {
		if s.Code == code {
			return s, true
		}
	}
	return Skill{}, false
}

// Scenarios 返回全部内置场景（按 code 升序，返回副本）。
func Scenarios() []Scenario {
	return slices.Clone(load().scenarios)
}

// ScenarioByCode 按 code 取内置场景。
func ScenarioByCode(code string) (Scenario, bool) {
	for _, s := range load().scenarios {
		if s.Code == code {
			return s, true
		}
	}
	return Scenario{}, false
}

func (a Agent) clone() Agent {
	a.FunctionTools = slices.Clone(a.FunctionTools)
	a.CliTools = slices.Clone(a.CliTools)
	a.Skills = slices.Clone(a.Skills)
	return a
}

// ParseAgents 解析 fsys 下 agents/*.md 的出厂 agent（按 code 升序）。程序内的出厂内容经它
// 从编译进来的文件系统加载；迁移测试用它读取冻结的历史快照。
func ParseAgents(fsys fs.FS) ([]Agent, error) {
	paths, err := fs.Glob(fsys, "agents/*.md")
	if err != nil {
		return nil, err
	}
	out := make([]Agent, 0, len(paths))
	for _, p := range paths {
		raw, err := fs.ReadFile(fsys, p)
		if err != nil {
			return nil, err
		}
		front, body, err := SplitFrontmatter(raw)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
		var f agentFront
		if err := yaml.Unmarshal(front, &f); err != nil {
			return nil, fmt.Errorf("%s: frontmatter: %w", p, err)
		}
		if want := strings.TrimSuffix(path.Base(p), ".md"); f.Code != want {
			return nil, fmt.Errorf("%s: frontmatter code %q 与文件名不一致", p, f.Code)
		}
		out = append(out, Agent{
			Code:          f.Code,
			Name:          f.Name,
			Description:   f.Description,
			Charter:       string(body),
			FunctionTools: orEmpty(f.FunctionTools),
			CliTools:      orEmpty(f.CliTools),
			Skills:        orEmpty(f.Skills),
			MaxIterations: f.MaxIterations,
		})
	}
	slices.SortFunc(out, func(a, b Agent) int { return strings.Compare(a.Code, b.Code) })
	return out, nil
}

// ParseSkills 解析 fsys 下 skills/<分类>/<code>/SKILL.md 的内置技能（按分类、code 升序）。
func ParseSkills(fsys fs.FS) ([]Skill, error) {
	paths, err := fs.Glob(fsys, "skills/*/*/SKILL.md")
	if err != nil {
		return nil, err
	}
	out := make([]Skill, 0, len(paths))
	for _, p := range paths {
		raw, err := fs.ReadFile(fsys, p)
		if err != nil {
			return nil, err
		}
		front, body, err := SplitFrontmatter(raw)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
		var f skillFront
		if err := yaml.Unmarshal(front, &f); err != nil {
			return nil, fmt.Errorf("%s: frontmatter: %w", p, err)
		}
		dir := path.Dir(p)
		out = append(out, Skill{
			Code:        path.Base(dir),
			Category:    path.Base(path.Dir(dir)),
			Name:        f.Name,
			Description: f.Description,
			Body:        string(body),
			Tools:       f.Tools,
		})
	}
	slices.SortFunc(out, func(a, b Skill) int {
		if c := strings.Compare(a.Category, b.Category); c != 0 {
			return c
		}
		return strings.Compare(a.Code, b.Code)
	})
	return out, nil
}

// ParseScenarios 解析 fsys 下 scenarios/<code>.md 的内置场景（按 code 升序）。
func ParseScenarios(fsys fs.FS) ([]Scenario, error) {
	paths, err := fs.Glob(fsys, "scenarios/*.md")
	if err != nil {
		return nil, err
	}
	out := make([]Scenario, 0, len(paths))
	for _, p := range paths {
		raw, err := fs.ReadFile(fsys, p)
		if err != nil {
			return nil, err
		}
		front, body, err := SplitFrontmatter(raw)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
		var f skillFront
		if err := yaml.Unmarshal(front, &f); err != nil {
			return nil, fmt.Errorf("%s: frontmatter: %w", p, err)
		}
		out = append(out, Scenario{
			Code:        strings.TrimSuffix(path.Base(p), ".md"),
			Name:        f.Name,
			Description: f.Description,
			Body:        string(body),
		})
	}
	slices.SortFunc(out, func(a, b Scenario) int { return strings.Compare(a.Code, b.Code) })
	return out, nil
}

// SplitFrontmatter 把 markdown 切成 (frontmatter, 正文)：开头 `---` 行与下一个
// `---` 行之间为 YAML，其后为正文（去掉紧随的空行）。
func SplitFrontmatter(raw []byte) (front, body []byte, err error) {
	r := bytes.TrimLeft(raw, "\n\r\t ")
	if !bytes.HasPrefix(r, []byte("---")) {
		return nil, nil, errors.New("缺 frontmatter：开头未发现 '---'")
	}
	r = r[len("---"):]
	idx := bytes.Index(r, []byte("\n---"))
	if idx < 0 {
		return nil, nil, errors.New("frontmatter 未闭合：缺 '\\n---'")
	}
	return r[:idx], bytes.TrimLeft(r[idx+len("\n---"):], "\n\r"), nil
}

func orEmpty(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
