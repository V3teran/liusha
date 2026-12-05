// Package evaluator 实现验证层：复现晋升门 + LLM 语义判定器（ReAct 形态）。
//
// judge.go 职责：分工铁律——复现门评估者经 repro_replay 工具自主重放取证、
// 按需多次验证，最终输出结构化判定。断言命中 ≠ 主张成立（命中内容可能
// 本就是常态输出），语义终判交给评估者——这是晋升门的最后一道闸。
package evaluator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/V3teran/liusha/internal/allowlist"
	"github.com/V3teran/liusha/internal/approval"
	"github.com/V3teran/liusha/internal/constraint"
	evaluatorcontract "github.com/V3teran/liusha/internal/evaluator/contract"

	"github.com/rs/zerolog"

	"github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/framework/runtime"
	"github.com/V3teran/liusha/internal/reasoning"
	"github.com/V3teran/liusha/internal/registry"
	"github.com/V3teran/liusha/internal/repro"
	"github.com/V3teran/liusha/internal/scenario"
	"github.com/V3teran/liusha/internal/skill"
	"github.com/V3teran/liusha/internal/tools/manifest"
)

// ReplayFunc 是评估者可调用的机器重放（由 PromotionGate 注入，绑定本 Claim 配方）。
type ReplayFunc func(ctx context.Context) (Result, error)

// JudgeInput 是一次判定的输入：被验证的假设、它的复现配方、机器预跑证据、评估者可调用的重放，
// 本任务已坐实的结果——评估者据它判断本次坐实是不是其中某一条的再次确认——以及人对这份配方
// 复现的批准。
type JudgeInput struct {
	Hypothesis string          // 被验证的假设陈述
	Recipe     json.RawMessage // 复现配方（信封）
	Evidence   json.RawMessage // 机器预跑证据
	Replay     ReplayFunc      // 评估者可调用的机器重放（nil = 没有通道）
	Confirmed  []ConfirmedResult
	Approval   *approval.Request // 人批准这份配方复现的那次审批（nil = 没经人批准）
}

// LLMJudge 是晋升门的语义判定器接口（ReAct 实现 + 测试 stub）。
type LLMJudge interface {
	Judge(ctx context.Context, in JudgeInput) (Verdict, error)
}

// RouterJudge 经 ReAct runtime 跑语义判定：工具（repro_replay）+ 终判 JSON。
type RouterJudge struct {
	router             *llm.Router
	logger             zerolog.Logger
	thoughts           reasoning.Tap                     // 思考流出口（认知循环注入；nil=不流式）
	functionTools      []string                          // function_tools 白名单（nil=拒绝；[]=空集；["*"]=全量；[...]=白名单）
	extraTools         []registry.Tool                   // 装配层注入的额外工具（command_run 等白名单工具——跨包工具由 cognition 构造）
	cliManifest        *manifest.ToolManifest            // CLI 工具目录（cli_tools 过滤后；渲染进 SystemPrompt 供 command_run 调用）
	skills             []*skill.Card                     // Tier 1 skill 索引（agent.skills 声明；与 executor 同口径渲染）
	charter            string                            // 角色章程（生效值：出厂叠加用户自定义）
	scenario           string                            // 任务场景块（scenario.Render；空 = 无场景）
	constraints        constraint.Source                 // 约束块（每次判定现取；nil = 无约束）
	approvalRules      approval.RuleSource               // 适用于本任务的审批规则（复现前核对配方；配方之外的取证不越过它们）
	complexity         llm.Complexity                    // LLM 档位（agent 生效配置的 complexity）
	maxIt              int                               // ReAct 迭代上限（agent.max_iterations；0=不设限）
	contextRatio       float64                           // 上下文历史预算占 provider.context_window 的比例（0=压缩器内置兜底）
	distiller          runtime.Distiller                 // 上下文压缩纪要蒸馏器（nil=压缩降级纯截断）
	compactionTimeouts runtime.CompactionTimeouts        // 压缩链的时间预算
	toolWindowBytes    int                               // 单条工具结果进上下文的窗口字节（0=不设窗口，仅测试）
	toolWrap           func(registry.Tool) registry.Tool // 装配层注入的工具包装器（共享拦截链；nil=不包装）
	repro              *repro.Registry                   // 可用的配方形状注册表（用于拼装契约里的复现通道说明）
}

// NewRouterJudge 构造 ReAct 评估者。
func NewRouterJudge(router *llm.Router, logger zerolog.Logger) *RouterJudge {
	return &RouterJudge{
		router: router,
		logger: logger.With().Str("component", "evaluator_judge").Logger(),
	}
}

// WithRepro 注入配方形状注册表（链式）；未注入时契约按内置 steps 渲染。
func (j *RouterJudge) WithRepro(r *repro.Registry) *RouterJudge {
	j.repro = r
	return j
}

// WithFunctionTools 注入 function_tools 白名单（链式）。白名单同时约束本包工具
// （repro_replay）与 extraTools——统一口径：不在名单上的工具不装配。
func (j *RouterJudge) WithFunctionTools(names []string) *RouterJudge {
	j.functionTools = names
	return j
}

// WithCLIManifest 注入 CLI 工具目录（cli_tools 白名单过滤后；nil 不渲染）。
func (j *RouterJudge) WithCLIManifest(m *manifest.ToolManifest) *RouterJudge {
	j.cliManifest = m
	return j
}

// WithSkills 注入 Tier 1 skill 索引（agent.skills 声明的 frontmatter）。评估者与
// executor 共用同一渲染（skill.RenderIndex）——两侧对"有哪些手册可读"认知一致。
func (j *RouterJudge) WithSkills(cards []*skill.Card) *RouterJudge {
	j.skills = cards
	return j
}

// WithCharter 注入角色章程（出厂值叠加用户自定义后的生效值）。
func (j *RouterJudge) WithCharter(charter string) *RouterJudge {
	j.charter = charter
	return j
}

// WithScenario 注入任务场景块（scenario.Render；空 = 无场景），拼在系统提示词末尾。
func (j *RouterJudge) WithScenario(block string) *RouterJudge {
	j.scenario = block
	return j
}

// WithConstraints 注入约束块的来源：每次判定开始时现取，拼在场景块之后。
func (j *RouterJudge) WithConstraints(src constraint.Source) *RouterJudge {
	j.constraints = src
	return j
}

// WithApprovalRules 注入适用于本任务的审批规则的来源：拼在约束块之后，约束配方之外的取证；
// 复现之前也据它核对配方（见 ScreenRecipe）——配方含规则所指的操作而没经人批准的不复现。
func (j *RouterJudge) WithApprovalRules(src approval.RuleSource) *RouterJudge {
	j.approvalRules = src
	return j
}

// WithThoughts 注入思考流出口（nil=不流式）。
func (j *RouterJudge) WithThoughts(tap reasoning.Tap) *RouterJudge {
	j.thoughts = tap
	return j
}

// WithMaxIterations 注入 ReAct 迭代上限（agent.max_iterations；0=不设限）。
func (j *RouterJudge) WithMaxIterations(n int) *RouterJudge {
	j.maxIt = n
	return j
}

// WithContextRatio 注入上下文历史预算占比（系统配置 compaction 组；0=压缩器内置兜底）。
func (j *RouterJudge) WithContextRatio(ratio float64) *RouterJudge {
	j.contextRatio = ratio
	return j
}

// WithDistiller 注入上下文压缩纪要蒸馏器（nil=压缩降级纯截断）。
func (j *RouterJudge) WithDistiller(d runtime.Distiller) *RouterJudge {
	j.distiller = d
	return j
}

// WithCompactionTimeouts 注入压缩链的时间预算（runtime.CompactionTimeoutsFor 由单步 LLM 上限推导）。
func (j *RouterJudge) WithCompactionTimeouts(t runtime.CompactionTimeouts) *RouterJudge {
	j.compactionTimeouts = t
	return j
}

// WithToolOutputWindowBytes 注入单条工具结果进上下文的窗口字节（0=不设窗口，仅测试）。
func (j *RouterJudge) WithToolOutputWindowBytes(n int) *RouterJudge {
	j.toolWindowBytes = n
	return j
}

// WithToolWrapper 注入共享拦截链包装器（遥测/时间线）——评估者对目标的
// 主动动作（repro_replay 重放）与 executor 同一执行面，审计无盲区。
// nil=不包装（独立部署/测试）。
func (j *RouterJudge) WithToolWrapper(fn func(registry.Tool) registry.Tool) *RouterJudge {
	j.toolWrap = fn
	return j
}

// WithComplexity 注入 LLM 档位（agent 生效配置的 complexity；
// 空回退 medium）。
func (j *RouterJudge) WithComplexity(complexity string) *RouterJudge {
	j.complexity = llm.ParseComplexity(complexity)
	return j
}

// contextBudget 解析历史 token 预算：比例 × 本角色路由 provider 的 context_window。
// 比例未配置/读取失败返回 0——压缩器内置兜底预算接管（配置问题绝不阻断判定）。
func (j *RouterJudge) contextBudget(ctx context.Context) int {
	if j.contextRatio <= 0 {
		return 0
	}
	cw, err := j.router.ContextWindow(ctx, j.complexity)
	if err != nil {
		j.logger.Warn().Err(err).Msg("读取 context_window 失败，压缩预算用内置兜底")
		return 0
	}
	return int(float64(cw) * j.contextRatio)
}

// WithExtraTools 注入跨包工具实例（装配层按白名单经 tools.BuildTools 构造）。
func (j *RouterJudge) WithExtraTools(ts []registry.Tool) *RouterJudge {
	j.extraTools = append(j.extraTools, ts...)
	return j
}

// Judge 实现 LLMJudge：ReAct 循环内 LLM 自主调重放工具采证，FinalAnswer 为判定 JSON。
func (j *RouterJudge) Judge(ctx context.Context, in JudgeInput) (Verdict, error) {
	// 一轮 = 一条假设的验证：本轮的工具过程事件与终稿带同一个轮次标识（评估者并行验证多条假设）
	ctx = reasoning.BeginRound(ctx)
	provider, err := j.router.For(ctx, j.complexity)
	if err != nil {
		return Verdict{}, fmt.Errorf("judge: 获取 provider: %w", err)
	}

	react := runtime.NewReActRuntime()
	if in.Replay != nil && allowlist.Allows(j.functionTools, "repro_replay") {
		reproReplayTool := registry.Tool(newReproReplayTool(in.Replay))
		if j.toolWrap != nil {
			reproReplayTool = j.toolWrap(reproReplayTool)
		}
		if err := react.RegisterTool(reproReplayTool); err != nil {
			return Verdict{}, fmt.Errorf("judge: 注册 repro_replay 失败: %w", err)
		}
	}
	for _, t := range j.extraTools {
		if allowlist.Allows(j.functionTools, t.Name()) {
			if err := react.RegisterTool(t); err != nil {
				return Verdict{}, fmt.Errorf("judge: 注册工具 %s 失败: %w", t.Name(), err)
			}
		}
	}

	// 审计标签（task/role/agent_run_id）由 evaluator agent 在 ctx 注入，此处继承不覆盖——
	// 覆盖会丢 TaskID（ judge 落库行 task_id 曾恒 NULL）。

	// 构建中间件链：按「工具+参数」指纹拦截原地打转；门槛放宽到 6 次，允许评估者多次调用无参
	// repro_replay 做间歇性采样验证（连续工具失败止损由 runtime 内置）。
	middlewareChain := runtime.NewMiddlewareChain(
		runtime.NewLoopDetectionMiddleware(6, 10), // 滑动窗口内同一「工具+参数」重复 6 次 / 10 次相似思考
	)

	var onThoughtDelta, onThinkingDelta func(string)
	if j.thoughts != nil {
		onThoughtDelta = j.thoughts.Delta
		onThinkingDelta = j.thoughts.ThinkingDelta
	}
	systemPrompt, err := j.systemPrompt(ctx)
	if err != nil {
		return Verdict{}, err
	}
	result, err := react.Run(ctx, &runtime.ReActConfig{
		Objective:                  j.buildObjective(in),
		SystemPrompt:               systemPrompt,
		LLMProvider:                provider,
		MaxIterations:              j.maxIt, // 迭代上限 = agent.max_iterations（配置即事实；0=不设限）
		MaxConsecutiveToolFailures: 12,      // 连续工具失败止损阈值（单机制：runtime 内置，评估链路容忍更高）
		OnThoughtDelta:             onThoughtDelta,
		OnThinkingDelta:            onThinkingDelta,
		MessageModifierChain:       runtime.NewCompactionChain(j.contextBudget(ctx), "evaluator", j.distiller, j.compactionTimeouts),
		ToolOutputWindowBytes:      j.toolWindowBytes,
		MiddlewareChain:            middlewareChain,
		// 判定终稿的结构化输出契约（与 executor/planner 同机制）：不设防时终稿
		// 是自由散文——验证结论写在散文里（"假设坐实 confirmed 0.99"）而
		// parseVerdict 只认 JSON，实测真实主张因输出格式漂移连败三次被误判
		// invalid_recipe 出圈。终稿按判定解析器验收，取不到判定 JSON 的散文终稿
		// 由运行时带着原因请模型重述。
		OutputFormatPrompt: "你是评估者，已完成取证，现在需要输出最终结论。",
		OutputFormatSchema: evaluatorcontract.Render(j.repro), // 收尾时重申输出契约（含已注册配方形状）
		OutputCheck:        verdictOutputCheck,
	})
	if err != nil {
		return Verdict{}, fmt.Errorf("judge: ReAct 失败: %w", err)
	}
	// 终态叙述在解析边界完成：判定协议转人读摘要作正文（谁解析谁叙述，
	// 前端不解释协议；协议原文由审计面保存）；解析失败时正文回退原文，终态帧照落。
	v, verr := parseVerdict(result.FinalAnswer)
	round := reasoning.RoundOf(result)
	if verr == nil {
		v = settleDuplicate(v, in.Confirmed, j.logger)
		round.Summary = verdictNarrative(v)
	}
	if j.thoughts != nil {
		j.thoughts.Done(ctx, round)
	}
	return v, verr
}

// verdictNarrative 把判定协议转成时间线人读叙述：结论 + 置信度 + 理由；再次确认写明它折叠成了
// 既有结果的佐证。
func verdictNarrative(v Verdict) string {
	ruling := v.Verdict
	switch v.Verdict {
	case "confirmed":
		ruling = "坐实"
	case "refuted":
		ruling = "证伪"
	}
	head := fmt.Sprintf("评估结论：%s（置信度 %.0f%%）", ruling, v.Confidence*100)
	if v.DuplicateOf != "" {
		head += "，既有结果的再次确认——折叠为那条结果的佐证"
	}
	if v.Reasoning == "" {
		return head
	}
	return head + "\n\n理由：" + v.Reasoning
}

// buildObjective 组装判定输入：只陈述被验证的事实——假设陈述、复现配方、机器预跑证据、人对
// 这份配方复现的批准，以及本任务已坐实的结果。怎样取证、证据怎样读、怎样判由章程与判定契约说明。
func (j *RouterJudge) buildObjective(in JudgeInput) string {
	var sb strings.Builder
	sb.WriteString("## 待验证的假设\n")
	if in.Hypothesis != "" {
		sb.WriteString(in.Hypothesis)
	} else {
		sb.WriteString("（陈述缺失，从配方与证据推断）")
	}
	sb.WriteString("\n\n## 复现配方\n")
	sb.WriteString(stringOrEmpty(in.Recipe))
	sb.WriteString("\n\n## 机器预跑证据\n")
	sb.WriteString(stringOrEmpty(in.Evidence))
	if in.Approval != nil {
		sb.WriteString("\n\n")
		sb.WriteString(renderApproval(*in.Approval))
	}
	if confirmed := renderConfirmedResults(in.Confirmed); confirmed != "" {
		sb.WriteString("\n\n")
		sb.WriteString(confirmed)
	}
	return sb.String()
}

// renderApproval 陈述人对这份配方复现的批准：依据哪条审批规则、批准的对象、人的附言。
func renderApproval(r approval.Request) string {
	var b strings.Builder
	fmt.Fprintf(&b, "## 人的批准\n依据审批规则 %s「%s」（%s），人批准了按上面的复现配方复现：批准的是这份配方。",
		r.RuleCode, r.RuleName, r.RuleCondition)
	if note := strings.TrimSpace(r.Note); note != "" {
		b.WriteString("\n附言：" + note)
	}
	return b.String()
}

// systemPrompt 组装评估者 system prompt：
//
//	章程（可自定义：评估准则、验证流程）
//	+ 契约（evaluator/contract，与 parseVerdict 同改同测，不可自定义：重放通道语义、判定 JSON）
//	+ skill 索引（有声明且 skill_read 在白名单时渲染）
//	+ CLI 目录（有 CLI 白名单时渲染，供独立复核经 command_run 调用）
//	+ 任务场景块（scenario.Render，任务建立时快照；无场景时没有）
//	+ 约束块与审批规则块（现取；没有时没有）
//
// 章程为空时返回空串让 ReAct.Run 报错——自定义层在写入时已拒绝空章程，此处只是兜底。读不到
// 约束或规则返回 ErrContextUnavailable：不在不知道约束的情况下取证，这次验证不计入失败。
func (j *RouterJudge) systemPrompt(ctx context.Context) (string, error) {
	charter := strings.TrimSpace(j.charter)
	if charter == "" {
		return "", nil
	}
	var sb strings.Builder
	sb.WriteString(charter)
	sb.WriteString("\n\n")
	sb.WriteString(evaluatorcontract.Render(j.repro))
	// Tier 1 与 executor 同口径：skill_read 在白名单里才宣传（宣传=事实）。
	if len(j.skills) > 0 && allowlist.Allows(j.functionTools, "skill_read") {
		if idx := skill.RenderIndex(j.skills); idx != "" {
			sb.WriteString("\n")
			sb.WriteString(idx)
		}
	}
	if j.cliManifest != nil && len(j.cliManifest.Tools) > 0 {
		sb.WriteString("\n**沙箱 CLI 工具**（经 command_run 调用，独立复核取证可用）:\n")
		for _, t := range j.cliManifest.Tools {
			sb.WriteString("- " + t.Name + ": " + t.Description + "\n")
		}
	}
	prompt, err := constraint.Append(ctx, scenario.Append(sb.String(), j.scenario), j.constraints)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrContextUnavailable, err)
	}
	if j.approvalRules != nil {
		rules, err := j.approvalRules(ctx)
		if err != nil {
			return "", fmt.Errorf("%w: 读取审批规则: %w", ErrContextUnavailable, err)
		}
		if block := approval.RenderRules(rules); block != "" {
			prompt += "\n\n" + block
		}
	}
	return prompt, nil
}

// ErrContextUnavailable 标记判定开始前读不到约束或审批规则：这次验证没有开始，不计入失败上限。
var ErrContextUnavailable = errors.New("读不到判定所需的约束与审批规则")

// verdictJSON 是判定契约的形状：verdict 的取值合法与否见 verdictOutputCheck；duplicate_of 是
// 评估者写的既有结果短号，落定成结果节点 ID 见 settleDuplicate。
type verdictJSON struct {
	Verdict      string          `json:"verdict"`
	Confidence   float64         `json:"confidence"`
	Reasoning    string          `json:"reasoning"`
	RefuteReason string          `json:"refute_reason"`
	Fingerprint  json.RawMessage `json:"fingerprint"`
	DuplicateOf  string          `json:"duplicate_of"`
}

// verdictOutputCheck 是判定终稿的验收：终稿里取得到的 JSON 必须带合法的 verdict（confirmed /
// refuted）。模型在 JSON 前后写的说明不影响验收；运行时据它决定终稿是原样交付，还是带着
// 原因请模型重述。它同时是解析的前置。
func verdictOutputCheck(content string) error {
	var v verdictJSON
	if err := llm.ParseJSON(content, &v); err != nil {
		return fmt.Errorf("取不出判定 JSON: %w", err)
	}
	switch v.Verdict {
	case VerdictConfirmed, VerdictRefuted:
		return nil
	}
	return fmt.Errorf("verdict %q 不是 %s / %s", v.Verdict, VerdictConfirmed, VerdictRefuted)
}

// parseVerdict 从终稿提取判定（含坐实发现的结构化指纹）；验收不过时带上原文片段报错。
func parseVerdict(content string) (Verdict, error) {
	if err := verdictOutputCheck(content); err != nil {
		return Verdict{}, fmt.Errorf("judge: %w (输出: %.200s)", err, content)
	}
	var v verdictJSON
	if err := llm.ParseJSON(content, &v); err != nil {
		return Verdict{}, fmt.Errorf("judge: %w (输出: %.200s)", err, content)
	}
	// 两个结构的字段一一对应：验收已经判过 verdict 的取值。
	return Verdict(v), nil
}

func stringOrEmpty(b json.RawMessage) string {
	if len(b) == 0 {
		return "（无）"
	}
	return string(b)
}

// ─── repro_replay 工具 ────────────────────────────────────────────

// reproReplayTool 把 ReplayFunc 包成 registry.Tool（绑定本 Claim 的配方，LLM 可多次调用取证）。
type reproReplayTool struct {
	registry.BaseTool
	replay ReplayFunc
}

func newReproReplayTool(replay ReplayFunc) *reproReplayTool {
	t := &reproReplayTool{replay: replay}
	t.WithTimeout(60 * time.Second)
	return t
}

func (t *reproReplayTool) Name() string      { return "repro_replay" }
func (t *reproReplayTool) ShortDesc() string { return "重放复现配方取得机器证据" }
func (t *reproReplayTool) Desc() string {
	return "按本假设的复现配方执行一次机器复现，返回采集到的证据与断言逐条判定。可多次调用。"
}
func (t *reproReplayTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{},"description":"无参数——重放本假设的既定配方"}`)
}

func (t *reproReplayTool) Execute(ctx context.Context, _ json.RawMessage) (registry.ToolResult, error) {
	res, err := t.replay(ctx)
	if err != nil {
		return registry.ToolResult{Error: "重放失败: " + err.Error()}, nil
	}
	ev := res.Evidence
	if len(ev) == 0 {
		ev = json.RawMessage("{}")
	}
	out, _ := json.Marshal(map[string]interface{}{
		"note":        "assert_passed / assert_reasons 是配方断言的机器判定（参考，非结论）；坐实与否由你判定",
		"evidence":    ev,
		"duration_ms": res.DurationMs,
	})
	return registry.ToolResult{Output: string(out)}, nil
}
