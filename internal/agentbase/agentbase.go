// Package agentbase 是四个智能体共用的底座：系统提示词按同一顺序组装并守住总字节预算、上下文
// 预算的换算、各角色的运行调优参数。属于核心层：只陈述数据与机制，不含领域内容与行为指导。
package agentbase

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/rs/zerolog"

	"github.com/V3teran/liusha/internal/approval"
	"github.com/V3teran/liusha/internal/constants"
	"github.com/V3teran/liusha/internal/constraint"
	"github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/framework/runtime"
	"github.com/V3teran/liusha/internal/scenario"
)

// SystemPrompt 是一个智能体系统提示词的各个组成部分。Build 按固定顺序组装：章程 → 输出契约 →
// 场景 → 约束 → 群公告 → 审批规则 → 被驳回的操作 → 角色自有的资源目录。前面是稳定的（章程与契约
// 每次一样），越往后越随任务与运行变化；资源目录排在最后，是超出预算时唯一可以让的部分。
type SystemPrompt struct {
	// Charter 是角色章程（可自定义）。空 = 没有可用的章程，Build 返回空串，由运行时报错。
	Charter string
	// Contract 是输出契约（不可自定义）。空 = 这次运行没有输出契约（监察者的巡查经工具发出决策）。
	Contract string
	// Scenario 是场景块（scenario.Render 的结果；空 = 无场景）。
	Scenario string
	// Constraints 是约束块的来源，每次组装现取（nil = 无约束）。读失败时 Build 带着错误返回，
	// 不在不知道约束的情况下开始。
	Constraints constraint.Source
	// Announcement 是群公告块的来源（RenderAnnouncement 的结果；nil = 这个任务没有工作群）。
	// 公告是群主定下的协作约定，任务运行中随时可改，所以与约束一样每次组装现取；读失败同样带着错误返回。
	Announcement AnnouncementSource
	// Rules 是适用于本任务的审批规则（只给会作用到外部的角色；空 = 不拼）。
	Rules []approval.Rule
	// Rejected 是仍然作数的驳回（approval.RejectedInForce 的结果；空 = 不拼）。
	Rejected []approval.Request
	// Resources 是角色自有的资源目录：可用工具、命令行工具目录、技能索引（空 = 没有）。
	Resources string
}

// AnnouncementSource 是群公告块的来源：每次组装系统提示词时现取，空串 = 当前没有公告。
type AnnouncementSource func(ctx context.Context) (string, error)

// RenderAnnouncement 把工作群当前的公告渲染成拼在各智能体系统提示词里的块：边界标签包住正文，
// 不附任何指导语——公告是群主写给全体成员的协作约定，它说了什么由群主负责，这里只陈述数据。
// 公告不能覆盖系统约束，也不能代替授权：它排在约束之后、审批规则之前，各是各的块。
func RenderAnnouncement(content string) string {
	content = strings.TrimSpace(content)
	if content == "" {
		return ""
	}
	return "<announcement>\n" + content + "\n</announcement>"
}

// MaxSystemPromptBytes 是系统提示词的总字节预算：系统提示词作为一条消息，同样受单条消息的硬上限
// 约束（runtime.MaxMessageBytes），超出必然在第一次模型调用前被拒。在组装时就守住它，原因才说
// 得清是哪一段超了；章程没有长度上限，场景、约束、审批规则与驳回清单各有写入时的上限，最坏情况
// 合起来贴近硬上限。
const MaxSystemPromptBytes = runtime.MaxMessageBytes

// ErrSystemPromptTooLong 表示去掉可让的资源目录之后，系统提示词仍超出字节预算。同一份配置重试
// 多少次都一样，调用方以明确原因失败、不重试。
var ErrSystemPromptTooLong = errors.New("系统提示词超出字节预算")

// Build 组装系统提示词（顺序见 SystemPrompt）。章程为空返回空串、不报错——运行时会拒绝空的
// 系统提示词，自定义层在写入时已拒绝空章程，这里只是兜底。资源目录装不下时截短并注明省略了
// 多少；其余部分装不下返回 ErrSystemPromptTooLong。
func (p SystemPrompt) Build(ctx context.Context) (string, error) {
	charter := strings.TrimSpace(p.Charter)
	if charter == "" {
		return "", nil
	}
	prompt := charter
	if contract := strings.TrimSpace(p.Contract); contract != "" {
		prompt += "\n\n" + contract
	}
	prompt = scenario.Append(prompt, p.Scenario)
	prompt, err := constraint.Append(ctx, prompt, p.Constraints)
	if err != nil {
		return "", err
	}
	if p.Announcement != nil {
		announcement, err := p.Announcement(ctx)
		if err != nil {
			return "", fmt.Errorf("读群公告: %w", err)
		}
		if block := RenderAnnouncement(announcement); block != "" {
			prompt += "\n\n" + block
		}
	}
	if rules := approval.RenderRules(p.Rules); rules != "" {
		prompt += "\n\n" + rules
	}
	if block := approval.RejectedBlock(p.Rejected); block != "" {
		prompt += "\n\n<rejected_operations>\n" + block + "</rejected_operations>"
	}
	return fitResources(prompt, strings.TrimSpace(p.Resources))
}

// fitResources 把资源目录接在系统提示词末尾，守住总字节预算：装不下时在字符边界上截短、注明
// 余下多少字节没列出（目录只是索引，工具与技能本身照常可用）；连目录之外的部分都装不下时报错。
func fitResources(prompt, resources string) (string, error) {
	if len(prompt) > MaxSystemPromptBytes {
		return "", fmt.Errorf("%w：不含资源目录已有 %d 字节，预算 %d 字节（章程、场景、约束、群公告、审批规则与驳回清单合计）",
			ErrSystemPromptTooLong, len(prompt), MaxSystemPromptBytes)
	}
	if resources == "" {
		return prompt, nil
	}
	const sep = "\n\n"
	if len(prompt)+len(sep)+len(resources) <= MaxSystemPromptBytes {
		return prompt + sep + resources, nil
	}
	room := MaxSystemPromptBytes - len(prompt) - len(sep) - truncationNoteBudget
	if room <= 0 {
		return prompt, nil
	}
	cut := resources[:room]
	for !utf8.ValidString(cut) {
		cut = cut[:len(cut)-1]
	}
	return prompt + sep + cut + fmt.Sprintf("\n（目录超出系统提示词的字节预算，余下 %d 字节未列出）", len(resources)-len(cut)), nil
}

// truncationNoteBudget 是截短说明行预留的字节数（说明行本身约 80 字节，留足余量）。
const truncationNoteBudget = 128

// ContextBudget 把角色的上下文比例换算成压缩的 token 预算：按这次运行实际选中的那个模型的上下文
// 窗口算。比例未配置或窗口未知返回 0——压缩器的内置兜底预算接管（配置问题不阻断运行）。
func ContextBudget(p llm.Provider, ratio float64, logger zerolog.Logger) int {
	if ratio <= 0 {
		return 0
	}
	cw := llm.ContextWindowOf(p)
	if cw <= 0 {
		logger.Warn().Msg("模型未配置上下文窗口，压缩预算用内置兜底")
		return 0
	}
	return int(float64(cw) * ratio)
}

// Tuning 是一个角色一轮 ReAct 的运行调优参数。一轮的步数上限不在这里：它是 agent 配置
// （max_iterations，出厂值在 internal/builtin/agents，可在「智能体」页改）。
type Tuning struct {
	// RepeatedCalls 与 SimilarThoughts 是原地打转检测的两个阈值：滑动窗口内同一「工具 + 参数」
	// 重复的次数、相似思考的次数（runtime.NewLoopDetectionMiddleware）。
	RepeatedCalls   int
	SimilarThoughts int
	// MaxToolFailures 是连续工具失败的止损次数。
	MaxToolFailures int
	// Temperature 是采样温度；0 = 不传，用模型的缺省值。
	Temperature float64
}

// tunings 是四个角色的调优参数，各角色只从这里取。执行者与评估者逐步取证，容许的连续失败与
// 重复多一些；评估者反复复放同一配方是正当的，打转阈值最宽；监察者只读图面、出建议，温度最低。
var tunings = map[string]Tuning{
	constants.AgentCodePlanner:   {RepeatedCalls: 4, SimilarThoughts: 6, MaxToolFailures: 8},
	constants.AgentCodeExecutor:  {RepeatedCalls: 4, SimilarThoughts: 8, MaxToolFailures: 10, Temperature: 0.7},
	constants.AgentCodeEvaluator: {RepeatedCalls: 6, SimilarThoughts: 10, MaxToolFailures: 12},
	constants.AgentCodeMonitor:   {RepeatedCalls: 4, SimilarThoughts: 5, MaxToolFailures: 8, Temperature: 0.3},
}

// TuningOf 返回角色的调优参数。未登记的角色是编程错误，直接 panic（四个角色由测试守住）。
func TuningOf(role string) Tuning {
	t, ok := tunings[role]
	if !ok {
		panic("agentbase: 未登记调优参数的角色 " + role)
	}
	return t
}

// LoopDetection 返回按本角色阈值检测原地打转的中间件链。
func (t Tuning) LoopDetection() *runtime.MiddlewareChain {
	return runtime.NewMiddlewareChain(runtime.NewLoopDetectionMiddleware(t.RepeatedCalls, t.SimilarThoughts))
}
