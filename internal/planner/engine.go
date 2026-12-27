// Package planner 实现基于 LLM 的智能规划引擎
package planner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/V3teran/liusha/internal/agentbase"
	"github.com/V3teran/liusha/internal/allowlist"
	"github.com/V3teran/liusha/internal/constants"
	plannercontract "github.com/V3teran/liusha/internal/planner/contract"

	"github.com/google/uuid"
	"github.com/rs/zerolog"

	"github.com/V3teran/liusha/internal/approval"
	"github.com/V3teran/liusha/internal/constraint"
	"github.com/V3teran/liusha/internal/corpus"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/core"
	"github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/framework/runtime"
	"github.com/V3teran/liusha/internal/graphtools"
	"github.com/V3teran/liusha/internal/reasoning"
	"github.com/V3teran/liusha/internal/registry"
	"github.com/V3teran/liusha/internal/textx"
)

// ErrPlanOutputParse 表示规划输出经修复层后仍不可解析。它区别于网络类瞬时
// 错误：模型换一次生成极可能产出合法 JSON，因此规划 Agent 对它的重试策略是
// 「再问一次」而非放弃本批规划。
var ErrPlanOutputParse = errors.New("规划输出不可解析")

// Engine 是基于 LLM 的智能规划器
type Engine struct {
	router      *llm.Router
	logger      zerolog.Logger
	charter     string            // 角色章程（生效值：出厂叠加用户自定义）
	scenario    string            // 任务场景块（scenario.Render；空 = 无场景）
	constraints constraint.Source // 约束块（每轮现取；nil = 无约束）
	// announcement 是群公告的来源（每轮现取；nil = 没有工作群）：拼在约束块之后。
	announcement agentbase.AnnouncementSource
	role         llm.CallRole  // 本角色的模型池键（固定为 planner）
	narrator     reasoning.Tap // 讲述者（认知循环注入；nil = 不讲述）
	maxIt        int           // ReAct 迭代上限（agent.max_iterations；0=不设限）
	// contextRatio 是上下文历史预算占 provider.context_window 的比例（系统配置
	// compaction 组，任务开始时快照；0=压缩器内置兜底预算）。
	contextRatio          float64
	distiller             runtime.Distiller          // 上下文压缩纪要蒸馏器（nil=压缩降级纯截断）
	compactionTimeouts    runtime.CompactionTimeouts // 压缩链的时间预算
	toolOutputWindowBytes int                        // 单条工具结果进上下文的窗口字节（0=不设窗口，仅测试）
	roster                []AgentBrief               // 四 Agent 名册（name + 调度摘要；空=规划 prompt 不带该节）

	// extraTools 是白名单 function 工具（corpus_search 等，装配层按 agent 白名单从共享
	// 工厂构建并已包装进共享拦截链），Plan 时按白名单注册进 ReAct，不再经 toolWrap。
	extraTools []registry.Tool

	// 工具超时后仍可能迟到返回，访问本次运行的检索记录都持这把锁。
	knowledgeMu sync.Mutex
	// knowledgeQueries 是本次运行发出过的知识库查询（去重，按发出顺序）：每轮规划是一次新的推理，
	// 看不到前几轮检索过什么，由引擎记下写进状态摘要。
	knowledgeQueries []string

	// searchedKnowledge 是本次运行的知识库检索结果里出现过的知识编号（K…，见 queryRecorder）：动作上
	// 声明用到的知识只认它们——模型照抄检索结果里的编号才作数，凭记忆写的不算。
	searchedKnowledge map[string]bool
	// 引用原文只来自结构化命中，不参与是否记采用的判断。
	knowledgeSnapshots map[string]*corpus.CitationSnapshot

	// toolWrap 是共享拦截链包装器（coordinator 注入 reg.WrapTool；nil=不包装），只包装
	// 引擎自有的图读工具——它们与 executor 工具同一执行面，遥测/时间线无盲区。
	toolWrap func(registry.Tool) registry.Tool
}

// AgentBrief 是团队名册的一行：code 寻址键 + 展示名 + 调度摘要。
// 调度摘要是各角色配置里面向编排者的分工描述（agent.description，前端可编辑）——
// planner 规划/派发动作时据此理解团队分工，是 LLM 可读面。
type AgentBrief struct {
	Code        string
	Name        string
	Description string
}

// WithAgentRoster 注入四 Agent 名册（coordinator 装配时从 DB 配置取；空=不渲染该节）。
func (e *Engine) WithAgentRoster(roster []AgentBrief) *Engine {
	e.roster = roster
	return e
}

// NewEngine 创建智能规划器
func NewEngine(router *llm.Router, logger zerolog.Logger) *Engine {
	return &Engine{
		router: router,
		role:   llm.CallPlanner,
		logger: logger.With().Str("component", "planner_engine").Logger(),
	}
}

// WithCharter 注入角色章程（出厂值叠加用户自定义后的生效值）。
func (e *Engine) WithCharter(charter string) *Engine {
	e.charter = charter
	return e
}

// WithScenario 注入任务场景块（scenario.Render；空 = 无场景），拼在规划系统提示词末尾。
func (e *Engine) WithScenario(block string) *Engine {
	e.scenario = block
	return e
}

// WithConstraints 注入约束块的来源：每轮规划开始时现取，拼在系统提示词末尾（场景块之后）。
func (e *Engine) WithConstraints(src constraint.Source) *Engine {
	e.constraints = src
	return e
}

// WithAnnouncement 注入群公告的来源：每轮规划开始时现取，拼在系统提示词的约束块之后。
func (e *Engine) WithAnnouncement(src agentbase.AnnouncementSource) *Engine {
	e.announcement = src
	return e
}

// WithMaxIterations 注入 ReAct 迭代上限（agent.max_iterations；0=不设限）。
func (e *Engine) WithMaxIterations(n int) *Engine {
	e.maxIt = n
	return e
}

// WithContextRatio 注入上下文历史预算占比（系统配置 compaction 组；0=压缩器内置兜底）。
func (e *Engine) WithContextRatio(ratio float64) *Engine {
	e.contextRatio = ratio
	return e
}

// WithDistiller 注入上下文压缩纪要蒸馏器（nil=压缩降级纯截断）。
func (e *Engine) WithDistiller(d runtime.Distiller) *Engine {
	e.distiller = d
	return e
}

// WithCompactionTimeouts 注入压缩链的时间预算（runtime.CompactionTimeoutsFor 由单步 LLM 上限推导）。
func (e *Engine) WithCompactionTimeouts(t runtime.CompactionTimeouts) *Engine {
	e.compactionTimeouts = t
	return e
}

// WithToolOutputWindowBytes 注入单条工具结果进上下文的窗口字节（0=不设窗口，仅测试）。
func (e *Engine) WithToolOutputWindowBytes(n int) *Engine {
	e.toolOutputWindowBytes = n
	return e
}

// WithExtraTools 注入白名单 function 工具（装配层按 agent 白名单从共享工厂
// 构建；Plan 时经 allowlist.Allows 复核后注册进 ReAct）。
func (e *Engine) WithExtraTools(ts []registry.Tool) *Engine {
	e.extraTools = ts
	return e
}

// WithNarrator 注入讲述者（认知循环的会话流实现；nil = 不讲述）。
func (e *Engine) WithNarrator(tap reasoning.Tap) *Engine {
	e.narrator = tap
	return e
}

// WithToolWrapper 注入共享拦截链包装器（coordinator 传 reg.WrapTool；nil=不包装）。
func (e *Engine) WithToolWrapper(fn func(registry.Tool) registry.Tool) *Engine {
	e.toolWrap = fn
	return e
}

// RefutedHypothesis 是被复现门证伪的假设：反驳原因区分"证据没拿到或构不成证据"
// （not_reproducible/invalid_recipe/assert_not_discriminative——换配方或判据重试）与
// "证据到了但主张不成立"（claim_invalid——方向作废），处置写在规划者章程里。
type RefutedHypothesis struct {
	Statement string
	Reason    string
	Detail    string // 评估者证伪时的理由（缺了什么证据、哪部分已被证明）；机器判出的证伪为空
}

// InconclusiveHypothesis 是没被检验就出圈的假设：评估环节没跑通（judge_unavailable——原方向
// 重新报告）、验证要做的一步被人驳回（not_approved——不得原方向重提），处置写在规划者章程里。
type InconclusiveHypothesis struct {
	Statement string
	Reason    string
	Detail    string // 人驳回时写的理由；评估环节没跑通的为空
}

// CorrectedFact 是一条已被更正的事实：旧陈述不再成立，By 是更正它的事实或结果的陈述，Reason
// 是更正的理由。规划者据此不再依据旧陈述——取而代之的那条仍在「已确认的事实」里。
type CorrectedFact struct {
	Statement string
	By        string
	Reason    string
}

// OpenLead 是一条待深挖的线索，连同它由图上推导出的处境：执行者已探通、尚未推进到结论，
// 当前没有在办的动作在跟进。规划时逐条列出，本轮必须交代。
type OpenLead struct {
	ID        string
	Statement string

	// 线索的写法（执行者写下，见 explorationgraph.LeadSpec）：沿它再走一步具体做什么、走完要
	// 弄清的结论、走通了能换来什么。线索成为结构化字段之前落图的线索没有这三样，都是空串。
	Next      string
	Question  string
	Potential string

	ProducerID string    // 产出它的动作（没有为空）
	CreatedAt  time.Time // 线索出现的时刻

	Truncated        int    // 跟进而没做完（迭代预算耗尽）的次数
	TruncationStreak int    // 其中连续的次数
	Faults           int    // 跟进它的动作执行出错的次数
	Progressed       int    // 跟进过、推进了但没到结论的次数
	Vetoes           int    // 跟进它的动作被否决（只否决这一步）的次数
	LastVetoReason   string // 最近一次否决的理由
}

// ClosedLead 是一条已关闭的线索，带着关闭原因：规划者据此不再推进它，除非出现了新线索。
type ClosedLead struct {
	Statement string
	Kind      explorationgraph.LeadClosureKind
	Reason    string
}

// PlanningContext 规划上下文
type PlanningContext struct {
	Objective string // 根目标描述（任务目标）
	// RootID 是根目标的 ID：没声明所属方向的动作挂在它下面，它自己算一条路线。
	RootID            string
	Directions        []explorationgraph.Direction // 进行中的方向，创建序；第 i 个的短号是 D{i+1}，每轮逐条交代
	ClosedDirections  []explorationgraph.Direction // 已关闭的方向（带着类别与理由），创建序
	CompletedActions  []explorationgraph.Node      // 已完成的 Action
	ExhaustedActions  []explorationgraph.Node      // 没做完的 Action（迭代预算耗尽：有产出但没收敛）
	PendingActions    []explorationgraph.Node      // 在办（待执行、执行中或待批准）的 Action，创建序
	Results           []explorationgraph.Node      // 已确认的结果（经判定坐实的主张）
	FailedActions     []explorationgraph.Node      // 失败的 Action
	AbortedActions    []explorationgraph.Node      // 已中止的 Action（任务收口或目标调整时未执行完；无对错判断，相关的可重提）
	RejectedActions   []explorationgraph.Node      // 已否决的 Action（监察者或用户判定不该做；含原因与否决方，禁止等效重提）
	RejectedCalls     []approval.Request           // 人驳回的调用（比中审批规则、被驳回且仍然作数的，只带仍被驳回的操作）
	RefutedHypotheses []RefutedHypothesis          // 已被复现门证伪的假设（含反驳原因，防止复读）
	// InconclusiveHypotheses 是没被检验就出圈的假设（含原因，人不允许复现的不得原方向重提）
	InconclusiveHypotheses []InconclusiveHypothesis
	PendingHypotheses      []string   // 待验证的假设陈述（复现门验证中，不必为它们安排动作）
	OpenLeads              []OpenLead // 待深挖的线索，创建序；第 i 个的短号是 L{i+1}
	// lateLeads 是规划开始之后才补进 OpenLeads 的线索（见 refreshRound）：模型这一轮的输入里没有
	// 它们，交代不要求它们——没提到就是留待下一轮。
	lateLeads   map[string]bool
	ClosedLeads []ClosedLead // 已关闭的线索（带原因）
	// Facts 是摘要里逐条列出的已确认事实（规划基底，直接消费）：按陈述去重、对象清单类合计
	// 只留最新的若干条之后的那一些，按类别分组、组内近者在前；第 i 个的短号是 F{i+1}，更正
	// 事实时按短号引用（见 indexFacts）。已被更正的不在其中（见 CorrectedFacts）。
	Facts       []explorationgraph.Node
	FactsFolded int // 因对象清单类的名额折叠、没有逐条列出的事实条数
	// CorrectedFacts 是已被更正的事实（带着更正者与理由），创建序：旧陈述不再是规划的基底。
	CorrectedFacts   []CorrectedFact
	ReplanReasons    []string  // 强制重规划的理由（常规规划为空）
	KnowledgeQueries []string  // 本次运行已发出的知识库查询
	Now              time.Time // 读取图面的时刻（线索与方向挂了多久从它算）；零值取当前时间

	// Objections 是复核方仍不同意关闭的线索与方向：标在条目的处境里，每轮都看得见，直到规划者
	// 推进它或关闭它（见 closing_review.go）。
	Objections map[string]Objection

	// Stats 是开轮时的图统计：有没有别的角色在推进的工作，决定这一轮不排动作时能不能只是
	// 等待（见 accountRound）。
	Stats explorationgraph.TaskStats

	// ActionBudget 是任务的动作预算（0 = 不限）：摘要的统计与进展评估里写出已用与上限
	// （已用的口径同 actionBudgetReached，是 Stats.ExecutedActions）。
	ActionBudget int

	// Instructions 是图上既有动作的指令（已中止的除外：它们没做完，按当前目标重提是正当的）；
	// Duplicates 是本轮与它们字面相同、因而不落图的提案指令（见 Engine.admitActions）。
	Instructions map[string]bool
	Duplicates   []string

	// corrections 是本轮输出里成立的事实更正（见 resolveCorrections）：它将关闭的线索不必再交代。
	// 每一份输出（追问之后的也一样）重新解析。
	corrections factCorrections

	// claiming 是认领了线索的动作（pursues 边），owner 是动作所属的目标（根目标或方向）——
	// 深挖与铺开各用了多少动作、在办的动作分属几条路线，都由图上的边推导。
	claiming map[string]bool
	owner    map[string]string
}

// ActionProposal LLM 返回的 Action 提案
type ActionProposal struct {
	Instruction string   `json:"instruction"`  // 执行指令
	Complexity  string   `json:"complexity"`   // 复杂度: simple/moderate/complex
	Urgent      bool     `json:"urgent"`       // 加急：执行者的空位不够时先派。一轮至多一个，多标的只有第一个算（见 capUrgent）
	Reasoning   string   `json:"reasoning"`    // 规划理由
	TriggeredBy []string `json:"triggered_by"` // 滋生本动作的 Result ID（发现→动作因果溯源；可选，仅在真实成立时声明）
	Pursues     []string `json:"pursues"`      // 本动作跟进的线索编号（L…）；不跟进线索就不填
	Direction   string   `json:"direction"`    // 本动作所属的方向编号（D…，进行中的或本次新提出的）；直接为任务目标排出的不填
	Knowledge   []string `json:"knowledge"`    // 这个做法出自哪几条知识（本次运行 corpus_search 结果里的编号 K…）；没用到就不填
}

// LeadDecisionProposal LLM 对一条待深挖线索本轮的处置（没被本轮动作认领的那些）。
type LeadDecisionProposal struct {
	ID       string `json:"id"`       // 线索编号
	Decision string `json:"decision"` // close / leave
	Kind     string `json:"kind"`     // close：关闭类别
	Reason   string `json:"reason"`   // close：关闭的理由
}

// DirectionProposal 是 LLM 提出的新方向：一条此前没走过的路线。
type DirectionProposal struct {
	Description string   `json:"description"`  // 方向：要回答什么问题、打开哪个探索面
	Reasoning   string   `json:"reasoning"`    // 为什么现在需要这条路线
	TriggeredBy []string `json:"triggered_by"` // 催生它的 Result ID（可选）
}

// DirectionDecisionProposal 是 LLM 对一个进行中的方向本轮的处置（没被本轮动作推进的那些）。
type DirectionDecisionProposal struct {
	ID       string   `json:"id"`       // 方向编号
	Decision string   `json:"decision"` // close / leave
	Kind     string   `json:"kind"`     // close：关闭类别
	Reason   string   `json:"reason"`   // close：关闭的理由
	Results  []string `json:"results"`  // close reached：支撑它的已坐实结果
}

// FactCorrectionProposal 是 LLM 对一条事实的更正：Fact 指的事实不再成立，By 是表明这一点的
// 更晚的事实或已坐实的结果，Reason 是理由。事实的旧值不删不改，落图是一次批注（见
// explorationgraph.FactCorrection）；依据它开着的线索随之关闭。
type FactCorrectionProposal struct {
	Fact   string `json:"fact"`   // 被更正的事实：事实清单里的短号（F…）或节点编号
	By     string `json:"by"`     // 更正者：事实短号（F…），或已坐实结果的节点编号
	Reason string `json:"reason"` // 更正的理由
}

// PlanningResponse LLM 响应
type PlanningResponse struct {
	ShouldContinue   bool                        `json:"should_continue"`    // 继续探索；false 是收尾
	Reasoning        string                      `json:"reasoning"`          // 推理过程
	NewDirections    []DirectionProposal         `json:"new_directions"`     // 本次新提出的方向；编号接着进行中的方向往下编
	Actions          []ActionProposal            `json:"actions"`            // 新提议的 Action；认领线索的经 pursues 说明
	Leads            []LeadDecisionProposal      `json:"leads"`              // 其余待深挖线索本轮的处置（close / leave）
	Directions       []DirectionDecisionProposal `json:"directions"`         // 其余进行中的方向本轮的处置（close / leave）
	Corrections      []FactCorrectionProposal    `json:"corrections"`        // 更正的事实（没有就不填）
	SingleLineReason string                      `json:"single_line_reason"` // 在办与新排的动作都在同一条路线上时：为什么不留另一条路
}

// PlanOutcome 是一次常规规划的结论。
type PlanOutcome struct {
	// WrapUp 为真表示规划者提议收尾（契约的 should_continue=false）：这是对任务的结论，不是
	// 「本轮没有新动作」——开轮时待深挖的线索与进行中的方向逐条关闭（ClosedLeads、ClosedDirections），
	// 经监察者复核后与收回规划者尚未做完的动作同一次修订落图，等其余工作落定后收敛。WrapUp 时
	// 没有新方向与新动作。Reasoning 是规划者写的收尾理由。
	WrapUp    bool
	Reasoning string
	// AddedObjectives 是新立的方向，ClosedDirections 是规划层关闭的方向。
	AddedObjectives  []explorationgraph.ObjectiveDraft
	ClosedDirections []explorationgraph.DirectionClosing
	// Actions 是新提议的动作，带着各自认领的线索与所属的方向；ClosedLeads 是规划层关闭的线索；
	// Corrections 是成立的事实更正（引用已解析到图上，收尾时一样落图）。
	Actions     []explorationgraph.ActionDraft
	ClosedLeads []explorationgraph.LeadClosing
	Corrections []explorationgraph.FactCorrectionDraft
	// Adoptions 是新排的动作对知识的采用（做法出自哪几条知识，只认本次运行检索到的编号）。
	Adoptions []Adoption
	// SingleLine 为真表示本轮在办与新排的动作都在同一条路线上；SingleLineReason 是规划者
	// 给的说明（追问之后仍没有时为空）。
	SingleLine       bool
	SingleLineReason string
}

// Adoption 是一个动作对一条知识的采用：这个动作的做法出自它。规划者在提案上声明、引擎按本次
// 运行检索到的编号核对，动作落图后由装配处注入的记录器记进知识库（见 AgentConfig.RecordAdoption）。
type Adoption struct {
	ActionID  string                   // 动作节点的编号
	EntryCode string                   // 知识的永久编号（K…）
	Snapshot  *corpus.CitationSnapshot // 仅用于引用留档，不进入动作草稿
}

// planTools 按 function_tools 白名单列出本次规划要注册的工具。共享拦截链只包装
// 引擎自有的图读工具：额外工具由装配层包装后注入，再包一层会让每次调用在审计链
// 里落两条记录、在时间线上推两次。知识库检索例外地再套一层 queryRecorder：它不在
// 拦截链上（只看查询与结果、原样转交），为的是记下本次运行检索到过哪些知识。
func (e *Engine) planTools(graph *explorationgraph.Store, functionTools []string, actionBudget int) []registry.Tool {
	var out []registry.Tool
	for _, tool := range []registry.Tool{graphtools.NewGraphReadTool(graph), NewProgressEvaluateTool(graph, actionBudget)} {
		if !allowlist.Allows(functionTools, tool.Name()) {
			continue
		}
		if e.toolWrap != nil {
			tool = e.toolWrap(tool)
		}
		out = append(out, tool)
	}
	for _, tool := range e.extraTools {
		if !allowlist.Allows(functionTools, tool.Name()) {
			continue
		}
		if tool.Name() == knowledgeSearchTool {
			tool = &queryRecorder{Tool: tool, record: e.recordKnowledgeQuery, saw: e.recordSearchedKnowledge}
		}
		out = append(out, tool)
	}
	return out
}

// knowledgeSearchTool 是知识库检索工具的名字（tools 包的 corpus_search）。
const knowledgeSearchTool = "corpus_search"

// knowledgeRef 是模型写下的知识编号的规范写法（K 加数字）。
var knowledgeRef = regexp.MustCompile(`^K[1-9][0-9]*$`)

func (e *Engine) recordKnowledgeQuery(q string) {
	e.knowledgeMu.Lock()
	defer e.knowledgeMu.Unlock()
	q = strings.TrimSpace(q)
	if q == "" || slices.Contains(e.knowledgeQueries, q) {
		return
	}
	e.knowledgeQueries = append(e.knowledgeQueries, q)
}

// queryRecorder 在执行检索前记下查询文本、执行后记下结果里出现过的知识编号，执行本身原样转交。
type queryRecorder struct {
	registry.Tool
	record func(query string)
	saw    func(string, []corpus.Hit)
}

func (r *queryRecorder) Execute(ctx context.Context, args json.RawMessage) (registry.ToolResult, error) {
	var a struct {
		Query string `json:"query"`
	}
	if json.Unmarshal(args, &a) == nil {
		r.record(a.Query)
	}
	var hits []corpus.Hit
	ctx = corpus.WithSearchHits(ctx, func(result []corpus.Hit) { hits = result })
	out, err := r.Tool.Execute(ctx, args)
	if err != nil || out.Error != "" || out.Output == "" || len(out.Suspend) != 0 || ctx.Err() != nil {
		hits = nil
	}
	r.saw(out.Output, hits)
	return out, err
}

var knowledgeCode = regexp.MustCompile(`\[K([1-9][0-9]*)\]`)

func (e *Engine) recordSearchedKnowledge(output string, hits []corpus.Hit) {
	e.knowledgeMu.Lock()
	defer e.knowledgeMu.Unlock()
	// 采用统计沿用原有编号识别，不依赖工具是否提供快照。
	for _, m := range knowledgeCode.FindAllStringSubmatch(output, -1) {
		if e.searchedKnowledge == nil {
			e.searchedKnowledge = make(map[string]bool)
		}
		e.searchedKnowledge["K"+m[1]] = true
	}
	// 原文只取结构化命中。提案只给编号，同一编号见过不同版本时不能猜是哪一份。
	for _, hit := range hits {
		entry := hit.Entry
		if entry.Seq <= 0 {
			continue
		}
		if e.knowledgeSnapshots == nil {
			e.knowledgeSnapshots = make(map[string]*corpus.CitationSnapshot)
		}
		code := entry.Code()
		snapshot := corpus.CitationSnapshot{Title: entry.Title, Content: entry.Content, Source: entry.Source, UpdatedAt: entry.UpdatedAt}
		if prev, seen := e.knowledgeSnapshots[code]; !seen {
			e.knowledgeSnapshots[code] = &snapshot
		} else if prev != nil && *prev != snapshot {
			e.knowledgeSnapshots[code] = nil
		}
	}
}

// adoptionsOf 解析提案上声明的知识：编号写成规范的 K…，且只认本次运行检索结果里出现过的——与
// 落图的动作一一对应（提案与草稿同序）。对不上的记日志后丢弃：采用回执是尽力而为的记录，
// 不影响动作，也不为此追问。
func (e *Engine) adoptionsOf(proposals []ActionProposal, drafts []explorationgraph.ActionDraft) []Adoption {
	e.knowledgeMu.Lock()
	defer e.knowledgeMu.Unlock()
	var out []Adoption
	seen := make(map[[2]string]bool)
	for i, draft := range drafts {
		if i >= len(proposals) {
			break
		}
		actionID := draft.Node.ID
		for _, ref := range proposals[i].Knowledge {
			code := strings.ToUpper(strings.TrimSpace(ref))
			if !knowledgeRef.MatchString(code) {
				e.logger.Warn().Str("ref", ref).Msg("动作声明的知识不是知识的编号（K…），不记采用")
				continue
			}
			if !e.searchedKnowledge[code] {
				e.logger.Warn().Str("ref", code).Msg("动作声明的知识不在本次运行的检索结果里，不记采用")
				continue
			}
			key := [2]string{actionID, code}
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, Adoption{ActionID: actionID, EntryCode: code, Snapshot: e.knowledgeSnapshots[code]})
		}
	}
	return out
}

// PlanRequest 是一次规划的入参。
type PlanRequest struct {
	FunctionTools []string             // function_tools 白名单（nil=拒绝，[]=空集，["*"]=全量）
	ReplanReasons []string             // 强制重规划的理由（常规规划为空）
	Objections    map[string]Objection // 复核方仍不同意关闭的线索与方向
	ActionBudget  int                  // 任务的动作预算（0 = 不限）：交给规划者看得见，快用尽时开始收口
}

// Plan 基于当前探索图状态生成新的 Action——ReAct 形态：
// LLM 经 graph_read/progress_evaluate 工具自主观察探索图，思考后输出规划 JSON。
// 落图仍由 agent.go 单点执行（转换 + 依赖过滤 + 事件发布），ReAct 只负责决策。
func (e *Engine) Plan(ctx context.Context, graph *explorationgraph.Store, taskID string, req PlanRequest) (PlanOutcome, error) {
	functionTools := req.FunctionTools
	e.logger.Info().Msg("开始智能规划")

	// 一轮规划没有墙钟上限：一轮的长短由步数封顶（agent.max_iterations），每一步的模型调用各受
	// 单步看门狗约束；整轮再设时限只会掐断慢而正当的规划、整轮白做。

	// 1. 收集规划上下文（作为首条输入的紧凑摘要；细节靠工具按需深挖）
	planCtx, err := e.gatherContext(ctx, graph, taskID)
	if err != nil {
		return PlanOutcome{}, fmt.Errorf("收集规划上下文失败: %w", err)
	}
	planCtx.ReplanReasons = req.ReplanReasons
	planCtx.Objections = req.Objections
	planCtx.ActionBudget = req.ActionBudget
	e.knowledgeMu.Lock()
	planCtx.KnowledgeQueries = slices.Clone(e.knowledgeQueries)
	e.knowledgeMu.Unlock()
	prompt := e.buildPlanningPrompt(planCtx)

	// 2. 组装 ReAct 规划器：graph_read / progress_evaluate 只读图工具
	provider, err := e.router.For(ctx, e.role)
	if err != nil {
		return PlanOutcome{}, fmt.Errorf("获取 LLM provider 失败: %w", err)
	}

	// function_tools 白名单过滤（nil=拒绝，[]=空集，["*"]=全量——严格白名单，与 cli_tools 语义一致）
	react := runtime.NewReActRuntime()
	for _, tool := range e.planTools(graph, functionTools, req.ActionBudget) {
		if err := react.RegisterTool(tool); err != nil {
			return PlanOutcome{}, fmt.Errorf("注册 %s 失败: %w", tool.Name(), err)
		}
	}

	// 图工具经 ctx 取 task_id：与监察者同一个注入点，graph_read 是规划者与监察者共用的那一份
	ctx = graphtools.WithTaskID(ctx, taskID)

	// 本角色的调优参数（打转检测阈值、连续失败止损、温度）只从底座的表里取。
	tuning := agentbase.TuningOf(constants.AgentCodePlanner)

	// 3. 跑 ReAct：SystemPrompt 定角色与输出契约，Objective 带状态摘要。
	// 本轮的工具过程事件与终稿带同一个轮次标识（追问也算这一轮）
	ctx = reasoning.BeginRound(ctx)
	systemPrompt, err := e.buildPlannerSystemPrompt(ctx, planCtx.RejectedCalls)
	if err != nil {
		return PlanOutcome{}, err
	}
	result, err := react.Run(ctx, &runtime.ReActConfig{
		Objective:                  prompt,
		SystemPrompt:               systemPrompt,
		LLMProvider:                provider,
		MaxIterations:              e.maxIt, // 迭代上限 = agent.max_iterations（配置即事实；0=不设限）
		MaxConsecutiveToolFailures: tuning.MaxToolFailures,
		Temperature:                tuning.Temperature,
		Narrator:                   e.narrator, // 讲述过程（nil = 不讲述）
		MessageModifierChain:       runtime.NewCompactionChain(agentbase.ContextBudget(provider, e.contextRatio, e.logger), constants.AgentCodePlanner, e.distiller, e.compactionTimeouts),
		ToolOutputWindowBytes:      e.toolOutputWindowBytes,
		MiddlewareChain:            tuning.LoopDetection(),
		// Planner 的结构化输出格式
		OutputFormatPrompt: "你是规划者（Planner），需要输出下一批要执行的Action。",
		OutputFormatSchema: plannercontract.Text, // 收尾时重申输出契约（唯一一份）
		OutputCheck:        planningOutputCheck,  // 终稿按规划解析器验收：说明文字 + JSON 照常交付
	})
	if err != nil {
		return PlanOutcome{}, fmt.Errorf("ReAct 规划失败: %w", err)
	}

	// 4. 解析最终答案为 PlanningResponse。终态叙述在解析边界完成：协议转人读
	//    摘要作正文（谁解析谁叙述，前端不解释协议；协议原文由审计面保存）；
	//    解析失败时正文回退原文——终态帧始终落库，清空气泡语义不受解析成败影响。
	response, perr := e.parsePlanningResponse(result.FinalAnswer)
	if perr != nil {
		e.finishRound(ctx, result, "")
		return PlanOutcome{}, fmt.Errorf("解析规划输出失败: %w", perr)
	}

	// 5. 两本账逐条交代（收尾也一样：每一条都要关闭）。与已有动作指令相同的提案先剔除——它们
	//    不落图，对线索的认领不能算交代。规划进行期间图面可能已经变了，先把新出现的线索补进
	//    清单（它们不要求交代），再核对交代；开轮时就在清单里、却没交代或不成立的，就着这份
	//    对话追问一次
	e.admitActions(response, planCtx)
	added := e.refreshRound(ctx, graph, taskID, planCtx)
	if len(added) > 0 {
		e.logger.Info().Int("count", len(added)).Msg("规划期间出现了新的待深挖线索，留待下一轮交代")
	}
	// 事实的更正先于交代核对：依据的事实本轮被更正的线索随更正关闭，不必再交代
	planCtx.corrections = e.resolveCorrections(ctx, graph, taskID, planCtx, response)
	leads, directions, problems := accountRound(taskID, planCtx, response)
	if len(problems) > 0 {
		var err error
		response, result, leads, directions, problems, err = e.completeAccounting(ctx, provider, systemPrompt, taskID, graph, result, response, leads, directions, problems, planCtx)
		if err != nil {
			e.finishRound(ctx, result, planningNarrative(*response, directions, planCtx.corrections))
			return PlanOutcome{}, err
		}
	}
	e.finishRound(ctx, result, planningNarrative(*response, directions, planCtx.corrections))
	if len(problems) > 0 {
		// 追问之后仍没交代清楚：图上有别的角色在推进时，成立的部分照常落图，没交代的线索本轮
		// 留待、方向照常开着——下一轮图面变了再交代；没有时（只能由规划者交代）、或者这是收尾，
		// 这一轮没有可落的结论——收尾不能带着没关闭的事项落定，空转的留待又会让任务静止。
		if response.ShouldContinue && planCtx.Stats.Advancing() {
			e.logger.Warn().Strs("problems", describeProblems(problems)).Msg("追问之后仍有没有成立的交代，这些线索本轮留待、方向照常开着")
		} else {
			return PlanOutcome{}, fmt.Errorf("%w：%s", ErrUnaccounted, strings.Join(describeProblems(problems), "；"))
		}
	}

	drafts := e.convertProposals(ctx, graph, taskID, response.Actions, directions.owners)
	claims := 0
	for i := range drafts {
		drafts[i].Pursues = leads.claims[i]
		claims += len(leads.claims[i])
	}
	if directions.singleLine {
		e.logger.Info().Str("reason", directions.reason).Msg("本轮在办与新排的动作都在同一条路线上")
	}
	adoptions := e.adoptionsOf(response.Actions, drafts)
	e.logger.Info().Bool("wrap_up", !response.ShouldContinue).Int("action_count", len(drafts)).Int("claims", claims).
		Int("closings", len(leads.closings)).Int("leads_left", leads.left).
		Int("new_directions", len(directions.objectives)).Int("directions_closed", len(directions.closings)).
		Int("directions_left", directions.left).
		Int("corrections", len(planCtx.corrections.drafts)).Int("adoptions", len(adoptions)).
		Msg("智能规划完成")
	return PlanOutcome{
		WrapUp: !response.ShouldContinue, Reasoning: strings.TrimSpace(response.Reasoning),
		AddedObjectives: directions.objectives, ClosedDirections: directions.closings,
		Actions: drafts, ClosedLeads: leads.closings, Corrections: planCtx.corrections.drafts,
		Adoptions:  adoptions,
		SingleLine: directions.singleLine, SingleLineReason: directions.reason,
	}, nil
}

// ErrUnaccounted 表示追问之后规划者仍没有把清单交代清楚，而这一轮的结论又离不开它：收尾，或
// 图上没有别的角色在推进的工作。它是一次规划失败（计入连续失败的止损），不是可以落图的结论。
var ErrUnaccounted = errors.New("规划没有把待深挖的线索与进行中的方向交代清楚")

// admitActions 剔除与图上既有动作（已中止的除外）或本批更早提案指令字面相同、以及指令为空的
// 提案：它们不落图（语义去重靠规划者看得到的已做、在途动作）。剔除先于交代核对——被剔除的
// 动作对线索的认领与所属方向随之落空，规划者要就此另作交代（追问里点名）。
func (e *Engine) admitActions(resp *PlanningResponse, planCtx *PlanningContext) {
	if len(resp.Actions) == 0 {
		return
	}
	seen := maps.Clone(planCtx.Instructions)
	if seen == nil {
		seen = map[string]bool{}
	}
	kept := resp.Actions[:0]
	for _, action := range resp.Actions {
		instruction, ok := admit(seen, action.Instruction)
		if !ok {
			event := e.logger.Info()
			if len(action.Pursues) > 0 {
				event = e.logger.Warn().Strs("pursues", action.Pursues)
			}
			event.Str("instruction", instruction).Msg("提案为空或与既有动作指令重复，不落图")
			planCtx.Duplicates = append(planCtx.Duplicates, instruction)
			continue
		}
		kept = append(kept, action)
	}
	resp.Actions = kept
}

// finishRound 结束时间线上的这一轮：summary 是终稿能解析时的规划叙述，为空时正文回退原文。
func (e *Engine) finishRound(ctx context.Context, result *runtime.ReActResult, summary string) {
	if e.narrator == nil {
		return
	}
	round := reasoning.RoundOf(result)
	round.Summary = summary
	e.narrator.Done(ctx, round)
}

// gatherContext 收集规划所需的上下文信息：目标与方向、动作、证据（结果、事实、假设）、线索。
func (e *Engine) gatherContext(ctx context.Context, graph *explorationgraph.Store, taskID string) (*PlanningContext, error) {
	planCtx := &PlanningContext{Now: time.Now()}
	if err := planCtx.gatherObjectives(ctx, graph, taskID); err != nil {
		return nil, err
	}
	if err := planCtx.gatherActions(ctx, graph, taskID); err != nil {
		return nil, err
	}
	if err := planCtx.gatherEvidence(ctx, graph, taskID); err != nil {
		return nil, err
	}
	if err := planCtx.gatherLeads(ctx, graph, taskID); err != nil {
		return nil, err
	}
	st, err := graph.Stats(ctx, taskID)
	if err != nil {
		return nil, fmt.Errorf("统计任务图失败: %w", err)
	}
	planCtx.Stats = st
	return planCtx, nil
}

// gatherObjectives 读入根目标与全部方向：进行中的带处境逐条列出、每轮逐条交代，已关闭的带
// 类别与理由（见 explorationgraph 的 direction.go）——已收口的无需再投入。
func (planCtx *PlanningContext) gatherObjectives(ctx context.Context, graph *explorationgraph.Store, taskID string) error {
	root, ok, err := graph.RootObjectiveOf(ctx, taskID)
	if err != nil {
		return fmt.Errorf("获取 Objective 失败: %w", err)
	}
	if ok {
		planCtx.Objective, planCtx.RootID = root.Goal(), root.ID
	}
	directions, err := graph.Directions(ctx, taskID)
	if err != nil {
		return fmt.Errorf("获取方向失败: %w", err)
	}
	for _, d := range directions {
		if d.Open() {
			planCtx.Directions = append(planCtx.Directions, d)
		} else {
			planCtx.ClosedDirections = append(planCtx.ClosedDirections, d)
		}
	}
	return nil
}

// gatherActions 读入全部动作并按状态分类，再记下哪些动作在跟进线索。
func (planCtx *PlanningContext) gatherActions(ctx context.Context, graph *explorationgraph.Store, taskID string) error {
	allActions, err := graph.ListNodesByKind(ctx, taskID, core.KindAction)
	if err != nil {
		return fmt.Errorf("获取 Action 失败: %w", err)
	}
	planCtx.Instructions = make(map[string]bool, len(allActions))
	for _, action := range allActions {
		if action.State == nil {
			continue
		}
		if *action.State != explorationgraph.StateAborted {
			if instruction := strings.TrimSpace(action.Instruction()); instruction != "" {
				planCtx.Instructions[instruction] = true
			}
		}
		switch *action.State {
		case explorationgraph.StateCompleted:
			planCtx.CompletedActions = append(planCtx.CompletedActions, action)
		case explorationgraph.StateExhausted:
			planCtx.ExhaustedActions = append(planCtx.ExhaustedActions, action)
		case explorationgraph.StateOpen, explorationgraph.StateRunning, explorationgraph.StateAwaitingApproval:
			planCtx.PendingActions = append(planCtx.PendingActions, action)
		case explorationgraph.StateFailed:
			planCtx.FailedActions = append(planCtx.FailedActions, action)
		case explorationgraph.StateAborted:
			planCtx.AbortedActions = append(planCtx.AbortedActions, action)
		case explorationgraph.StateRejected:
			// 否决必须进规划视野：携带原因与否决方呈现「这一步不该做及为什么」，否则
			// 规划者失明、重规划会原样再派等效动作。
			planCtx.RejectedActions = append(planCtx.RejectedActions, action)
		}
	}
	// 人驳回的操作同样必须进规划视野：动作照常做完、不留否决痕迹，不列出来规划者会再排出需要
	// 同一操作的动作。人的最新决定作数：同一个操作后来又被批准的，先前的驳回不再列。
	approvals, err := graph.TaskApprovals(ctx, taskID)
	if err != nil {
		return fmt.Errorf("获取人驳回的操作失败: %w", err)
	}
	planCtx.RejectedCalls = approval.RejectedInForce(approvals)
	return planCtx.indexEdges(ctx, graph, taskID, allActions)
}

// gatherEvidence 读入已坐实的结果，以及全部观察——事实（世界状态）与待验证、已证伪的假设
// 共用一次查询，避免同表连查多次。
func (planCtx *PlanningContext) gatherEvidence(ctx context.Context, graph *explorationgraph.Store, taskID string) error {
	results, err := graph.ListNodesByKind(ctx, taskID, core.KindResult)
	if err != nil {
		return fmt.Errorf("获取 Result 失败: %w", err)
	}
	planCtx.Results = results

	observations, err := graph.ListNodesByKind(ctx, taskID, core.KindObservation)
	if err != nil {
		return fmt.Errorf("获取 Observation 失败: %w", err)
	}
	// 更正者可以是事实观察，也可以是已坐实的结果：按编号记下陈述（它可能比被更正的事实更晚，
	// 所以先全部记下），已被更正的事实列出时带上它。
	stated := make(map[string]string, len(observations)+len(results))
	for _, result := range results {
		stated[result.ID] = statedOf(result)
	}
	for _, obs := range observations {
		if obs.IsFact() {
			stated[obs.ID] = obs.Statement()
		}
	}
	var facts []explorationgraph.Node
	for _, obs := range observations {
		var c struct {
			Category  explorationgraph.ObservationCategory `json:"category"`
			Statement string                               `json:"statement"`
		}
		if json.Unmarshal(obs.Content, &c) != nil || c.Statement == "" {
			continue
		}
		switch {
		case obs.IsCorrected():
			// 被规划层更正的事实：旧陈述不再是规划的基底，带着更正者与理由另列。
			planCtx.CorrectedFacts = append(planCtx.CorrectedFacts, CorrectedFact{
				Statement: c.Statement, By: stated[obs.FactCorrected.ByObservationID], Reason: obs.FactCorrected.Reason,
			})
		case obs.IsFact():
			// 已确认的世界状态（写入即成立）——规划的基底：已建立的会话、
			// 已探明的机制、已确认的资源，直接拿来用。
			facts = append(facts, obs)
		case obs.HasVerificationStatus(explorationgraph.VerificationRefuted):
			// 已证伪的假设——规划器对"哪条路已试死"的权威事实源，防同方向反复
			// 重提（复读机）。原因一并带出：复现失败类可换配方重试，语义证伪类
			// 才是方向作废，评估未完成可原方向重提。
			planCtx.RefutedHypotheses = append(planCtx.RefutedHypotheses, RefutedHypothesis{
				Statement: c.Statement,
				Reason:    obs.RefuteReason(),
				Detail:    obs.RefuteDetail(),
			})
		case obs.HasVerificationStatus(explorationgraph.VerificationInconclusive):
			// 没被检验就出圈的假设：不是被证伪，但同样已经报过——看不见它们时规划者会原样重报，
			// 人不允许复现的就又一次去问人。
			planCtx.InconclusiveHypotheses = append(planCtx.InconclusiveHypotheses, InconclusiveHypothesis{
				Statement: c.Statement,
				Reason:    obs.InconclusiveReason(),
				Detail:    obs.InconclusiveDetail(),
			})
		case obs.IsHypothesis() && !obs.VerificationStatus.Settled():
			// 已上报、正在复现门里的主张（待验证、验证中、等人批准）：规划者看不见它们时会
			// 排动作重新取得，造成重复执行与重复上报。
			planCtx.PendingHypotheses = append(planCtx.PendingHypotheses, hypothesisProgressNote(*obs.VerificationStatus)+c.Statement)
		}
	}
	planCtx.Facts, planCtx.FactsFolded = indexFacts(facts)
	return nil
}

// hypothesisProgressNote 是还没落定的假设在待验证清单里带的前缀：待验证的不加，
// 验证中的、等人批准的标明走在哪一步。
func hypothesisProgressNote(status explorationgraph.VerificationStatus) string {
	switch status {
	case explorationgraph.VerificationVerifying:
		return "（验证中）"
	case explorationgraph.VerificationAwaitingApproval:
		return "（等人批准后验证）"
	default:
		return ""
	}
}

// gatherLeads 读入线索：待深挖的带短号与处境排在事实之前，已关闭的带着原因紧随其后——
// 不埋在事实堆里让规划者每轮自己认。处境由图结构推导（见 explorationgraph 的 lead.go）。
func (planCtx *PlanningContext) gatherLeads(ctx context.Context, graph *explorationgraph.Store, taskID string) error {
	pending, err := graph.OpenLeads(ctx, taskID)
	if err != nil {
		return fmt.Errorf("获取待深挖线索失败: %w", err)
	}
	for _, lead := range pending {
		if open, ok := newOpenLead(lead); ok {
			planCtx.OpenLeads = append(planCtx.OpenLeads, open)
		}
	}
	closed, err := graph.ClosedLeads(ctx, taskID)
	if err != nil {
		return fmt.Errorf("获取已关闭线索失败: %w", err)
	}
	for _, lead := range closed {
		if statement := lead.Statement(); statement != "" && lead.Closure != nil {
			planCtx.ClosedLeads = append(planCtx.ClosedLeads, ClosedLead{Statement: statement, Kind: lead.Closure.Kind, Reason: lead.Closure.Reason})
		}
	}
	return nil
}

// newOpenLead 把图上推导出的线索处境转成规划输入里的一条；陈述缺失的线索列不出来。
func newOpenLead(lead explorationgraph.Lead) (OpenLead, bool) {
	statement := lead.Statement()
	if statement == "" {
		return OpenLead{}, false
	}
	open := OpenLead{
		ID: lead.ID, Statement: statement,
		ProducerID: lead.ProducerID, CreatedAt: lead.CreatedAt,
		Truncated: lead.Truncated, TruncationStreak: lead.TruncationStreak, Faults: lead.Faults,
		Progressed: lead.Progressed, Vetoes: lead.Vetoes, LastVetoReason: lead.LastVetoReason,
	}
	if lead.Lead != nil {
		open.Next, open.Question, open.Potential = lead.Lead.Next, lead.Lead.Question, lead.Lead.Potential
	}
	return open, true
}

// refreshRound 把规划进行期间图上新出现的待深挖线索补进本轮的清单。
//
// 规划是一段几分钟的推理：模型读图、思考的这会儿，执行者的新线索照样落图。模型经
// graph_read 看得到它们，清单里却没有它们的短号——想认领也引用不上。所以首轮对话一结束
// 就重读一遍：新出现的接在清单末尾（原有短号不变，模型上一版输出里的引用照旧成立），并记
// 为「规划开始之后才出现」——模型这一轮的输入里没有它们，交代不要求它们，没提到就是留待
// 下一轮。曾为它们追问：实测 25 次追问里 19 次只是因为规划期间冒出了新线索，而追问是把
// 整份规划重新生成一遍，已经排好的动作因此晚落图几十秒；落图之后只要没有待执行的动作，
// 10 秒内就有下一轮，这些线索在那一轮的输入里。返回新补进来的线索。读失败不影响这一轮，
// 只是按开轮时的清单核对交代。
func (e *Engine) refreshRound(ctx context.Context, graph *explorationgraph.Store, taskID string, planCtx *PlanningContext) []OpenLead {
	pending, err := graph.OpenLeads(ctx, taskID)
	if err != nil {
		e.logger.Warn().Err(err).Msg("重读待深挖线索失败，按开轮时的清单核对交代")
		return nil
	}
	known := make(map[string]bool, len(planCtx.OpenLeads))
	for _, lead := range planCtx.OpenLeads {
		known[lead.ID] = true
	}
	var added []OpenLead
	for _, lead := range pending {
		if known[lead.ID] {
			continue
		}
		if open, ok := newOpenLead(lead); ok {
			planCtx.OpenLeads = append(planCtx.OpenLeads, open)
			if planCtx.lateLeads == nil {
				planCtx.lateLeads = make(map[string]bool)
			}
			planCtx.lateLeads[open.ID] = true
			added = append(added, open)
		}
	}
	return added
}

// indexEdges 由图上的边记下哪些动作认领了线索（pursues 边）、每个动作属于哪个目标（目标 →
// 动作的 generates 边；没有的是根目标下的）。
func (planCtx *PlanningContext) indexEdges(ctx context.Context, graph *explorationgraph.Store, taskID string, actions []explorationgraph.Node) error {
	planCtx.claiming = make(map[string]bool)
	planCtx.owner = make(map[string]string)
	if len(actions) == 0 {
		return nil
	}
	edges, err := graph.ListEdgesByTask(ctx, taskID)
	if err != nil {
		return fmt.Errorf("获取边失败: %w", err)
	}
	derived := make(map[string]bool)
	for _, d := range planCtx.Directions {
		derived[d.ID] = true
	}
	for _, edge := range edges {
		switch {
		case edge.Rel == explorationgraph.RelPursues:
			planCtx.claiming[edge.SrcID] = true
		case edge.Rel == explorationgraph.RelGenerates && derived[edge.SrcID]:
			planCtx.owner[edge.DstID] = edge.SrcID
		}
	}
	return nil
}

// lineOf 是一个动作所在的路线：它所属的方向，没声明方向的是根目标。在走的路线有几条，按
// 此刻在办与新排的动作所属的目标数——立了方向却不在它下面排动作，换不来一条路线。
func (planCtx *PlanningContext) lineOf(actionID, declared string) string {
	if declared != "" {
		return declared
	}
	if id, ok := planCtx.owner[actionID]; ok {
		return id
	}
	return planCtx.RootID
}

// buildPlanningPrompt 构建规划 prompt
// buildPlanningPrompt 拼装本轮规划的输入。每一段标明可不可以折叠：历史与背景（做过的
// 动作、事实、已关闭的线索与方向、已坐实的结果……）在摘要超出预算时留最新的、折叠更早的；
// 这一轮要处理的事——待深挖的线索、进行中的方向、在办与待验证的工作——以及目标、统计，
// 不参与折叠（见 fitPrompt）。
func (e *Engine) buildPlanningPrompt(ctx *PlanningContext) string {
	sections := []promptSection{
		// 1. 多智能体分工名册（各角色调度摘要，agent.description 前端可编辑）
		{text: buildTeamRosterSection(e.roster)},
		// 2. 任务目标与进行中的方向（每轮逐条交代）
		{text: buildObjectiveSection(ctx)},
		// 2.1 重规划理由（常规规划不渲染）
		{text: buildReplanSection(ctx.ReplanReasons)},
		// 3. 统计信息
		{text: buildStatisticsSection(ctx)},
		// 4. 已完成的工作
		{name: "已完成动作", text: buildCompletedActionsSection(ctx.CompletedActions)},
		// 5. 进行中的工作（规划的直接输入）
		{text: buildPendingActionsSection(ctx)},
		// 6. 没做完的与失败的尝试
		{name: "没做完的动作", text: buildExhaustedActionsSection(ctx.ExhaustedActions)},
		{name: "失败动作", text: buildFailedActionsSection(ctx.FailedActions)},
		// 6.1 已否决的动作与已中止的动作
		{name: "已否决动作", text: buildRejectedActionsSection(ctx.RejectedActions)},
		// 人驳回的操作进系统提示词（buildPlannerSystemPrompt），不在规划摘要里
		{name: "已中止动作", text: buildAbortedActionsSection(ctx.AbortedActions)},
		// 7. 已坐实的结果
		{name: "已坐实的结果", text: buildResultsSection(ctx.Results)},
		// 8. 线索：待深挖的排在事实之前——它是要处理的事，不是背景，每一条都必须看得见；
		//    已关闭的紧随其后，带着原因，规划者据此不再推进它们
		{text: buildOpenLeadsSection(ctx)},
		{name: "已关闭的线索", text: buildClosedLeadsSection(ctx.ClosedLeads)},
		// 8.1 已关闭的方向：带着类别与原因，规划者据此不再重提同一条路线
		{name: "已关闭的方向", text: buildClosedDirectionsSection(ctx.ClosedDirections)},
		// 9. 已确认的事实（规划基底；桶内近者在前），与已被更正的事实——后者只作记录，不再作依据
		{name: "事实", newestFirst: true, text: buildFactsSection(ctx)},
		{name: "已被更正的事实", text: buildCorrectedFactsSection(ctx.CorrectedFacts)},
		// 10. 待验证与已被证伪的假设
		{text: buildPendingHypothesesSection(ctx.PendingHypotheses)},
		{name: "已证伪的假设", text: buildRefutedHypothesesSection(ctx.RefutedHypotheses)},
		{name: "无定论的假设", text: buildInconclusiveHypothesesSection(ctx.InconclusiveHypotheses)},
		// 11. 本次运行已检索过的知识库查询
		{name: "知识库查询", text: buildKnowledgeQueriesSection(ctx.KnowledgeQueries)},
		// 12. 输出提醒（格式以 system prompt 的输出契约为唯一来源）
		{text: "按系统提示中的「输出契约」只输出一个 JSON 对象。\n"},
	}
	return fitPrompt(sections, planningPromptBudget)
}

// buildPlannerSystemPrompt 组装规划的系统提示词（统一顺序与字节预算见 agentbase.SystemPrompt）：
// 章程（可自定义）+ 输出契约（planner/contract，与 parsePlanningResponse 同改同测，不可自定义）+
// 场景 + 约束（现取）+ 人驳回的操作。规划者不发会作用到外部的调用，不拼审批规则；可用工具经
// 工具定义交给模型，不另列目录。
func (e *Engine) buildPlannerSystemPrompt(ctx context.Context, rejected []approval.Request) (string, error) {
	return agentbase.SystemPrompt{
		Charter:      e.charter,
		Contract:     plannercontract.Text,
		Scenario:     e.scenario,
		Constraints:  e.constraints,
		Announcement: e.announcement,
		Rejected:     rejected,
	}.Build(ctx)
}

// planningOutputCheck 是规划终稿的验收：终稿里取得到规划对象（见 parsePlanningOutput）。模型在
// JSON 前后写的说明、说明里夹着的别的 JSON 都不妨碍验收。它由运行时调用（ReActConfig.
// OutputCheck：不通过就带着原因请模型重述）。
func planningOutputCheck(answer string) error {
	_, err := parsePlanningOutput(answer)
	return err
}

// parsePlanningResponse 从 ReAct 最终答案解析规划 JSON。
func (e *Engine) parsePlanningResponse(content string) (*PlanningResponse, error) {
	response, err := parsePlanningOutput(content)
	if err != nil {
		e.logger.Error().
			Err(err).
			Str("llm_response", content).
			Msg("解析规划输出失败")
		return nil, fmt.Errorf("%w: %w", ErrPlanOutputParse, err)
	}
	if ignored := capUrgent(response.Actions); ignored > 0 {
		e.logger.Warn().Int("ignored", ignored).Msg("加急一轮至多一个，多出的按普通动作排出")
	}
	return response, nil
}

// capUrgent 把一轮里多标的加急撤成普通动作，只留第一个；返回撤掉的个数。
//
// 加急是规划者唯一的插队权，靠稀缺才不被通胀：让模型给每个动作打分时，七成以上都落在
// 最高两档（等于没标）；一轮只许一个，标了就真的是「这一步不做，其余都白做」。
func capUrgent(actions []ActionProposal) int {
	seen, ignored := false, 0
	for i := range actions {
		if !actions[i].Urgent {
			continue
		}
		if seen {
			actions[i].Urgent = false
			ignored++
			continue
		}
		seen = true
	}
	return ignored
}

// parsePlanningOutput 从终稿取出规划对象：恰好一个带 should_continue、且它写明了 true 或 false
// 的 JSON 对象。它同时是解析的前置：少了 should_continue 的对象不再被读成「收尾」。
func parsePlanningOutput(content string) (*PlanningResponse, error) {
	// 以原文为值：should_continue 是不是写明了要看原文——null 解进 bool 不报错、读成 false，
	// 没有结论的输出会被当成「收尾」把任务收掉。
	var object json.RawMessage
	if err := llm.FindOutput(content, &object, planningDecided, "should_continue"); err != nil {
		return nil, err
	}
	var response PlanningResponse
	if err := json.Unmarshal(object, &response); err != nil {
		return nil, err
	}
	return &response, nil
}

// planningDecided 判定规划对象写明了结论：should_continue 是 true 或 false。
func planningDecided(object *json.RawMessage) error {
	var shape struct {
		ShouldContinue json.RawMessage `json:"should_continue"`
	}
	if err := json.Unmarshal(*object, &shape); err != nil {
		return err
	}
	var decided *bool
	if err := json.Unmarshal(shape.ShouldContinue, &decided); err != nil || decided == nil {
		return fmt.Errorf("should_continue 必须是 true 或 false，得 %s", shape.ShouldContinue)
	}
	return nil
}

// filterKnownIDs 过滤 LLM 引用的节点 ID：非 UUID（如 "0"）与图中不存在的 ID（多为
// 照抄 prompt 示例）都剔除——指向不存在节点的溯源边是假溯源。known 为 nil 时只做
// 格式校验。
func filterKnownIDs(ids []string, known map[string]bool) []string {
	valid := make([]string, 0, len(ids))
	for _, id := range ids {
		if _, err := uuid.Parse(id); err != nil {
			continue
		}
		if known != nil && !known[id] {
			continue
		}
		valid = append(valid, id)
	}
	return valid
}

// convertProposals 把 LLM 提案转成动作草稿：加急与复杂度进节点层，所属方向（owners 与提案
// 一一对应，解析见 accountDirections）、因果引用随草稿交给落图（分别落成 generates 边与
// triggers 边），内容只留动作本身——类型、指令与规划理由。
func (e *Engine) convertProposals(ctx context.Context, graph *explorationgraph.Store, taskID string, proposals []ActionProposal, owners []string) []explorationgraph.ActionDraft {
	// 滋生本动作的 result 存在集（triggered_by 同样要做幻影过滤——因果边指向
	// 不存在的节点是假溯源，比缺边更糟）。查失败退回纯格式校验。
	resultIDs := map[string]bool(nil)
	if results, rErr := graph.ListNodesByKind(ctx, taskID, core.KindResult); rErr == nil {
		resultIDs = make(map[string]bool, len(results))
		for _, r := range results {
			resultIDs[r.ID] = true
		}
	} else {
		e.logger.Warn().Err(rErr).
			Msg("查询 Result 失败，本轮跳过 triggered_by 存在性过滤（仅格式校验）")
	}

	var drafts []explorationgraph.ActionDraft
	for i, proposal := range proposals {
		// 生成节点 ID
		actionID := uuid.New().String()

		complexity := explorationgraph.NormalizeComplexity(proposal.Complexity)

		validTriggeredBy := filterKnownIDs(proposal.TriggeredBy, resultIDs)
		if len(validTriggeredBy) < len(proposal.TriggeredBy) {
			e.logger.Warn().Int("dropped", len(proposal.TriggeredBy)-len(validTriggeredBy)).
				Str("action_id", actionID).
				Msg("过滤掉无效/幻影的 triggered_by（图中不存在该 result——因果溯源只认真实节点）")
		}

		contentBytes, _ := json.Marshal(map[string]string{
			"instruction": proposal.Instruction,
			"reasoning":   proposal.Reasoning,
		})

		openState := explorationgraph.StateOpen
		node := explorationgraph.Node{
			ID:         actionID,
			TaskID:     taskID,
			Kind:       core.KindAction,
			Content:    contentBytes,
			State:      &openState,
			Complexity: &complexity,
			Urgent:     proposal.Urgent,
			SourceType: explorationgraph.SourcePlanner,
			CreatedAt:  time.Now(),
		}

		// 所属方向：引用不成立（不是进行中的方向、也不在本次新提出的里）的按任务目标排出，
		// 交代时已经就此追问过。
		objectiveID := ""
		if i < len(owners) {
			objectiveID = owners[i]
		}

		drafts = append(drafts, explorationgraph.ActionDraft{Node: node, ObjectiveID: objectiveID, TriggeredBy: validTriggeredBy})

		e.logger.Debug().
			Str("action_id", actionID).
			Msg("生成 Action 节点")
	}

	return drafts
}

// planningNarrative 把规划协议转成时间线人读叙述：结论 + 新立与关闭的方向 + 动作清单 +
// 线索的处置 + 事实的更正 + 单线路线的说明 + 理由。新立的方向取交代核对后成立的那几条（被当作
// 重复拦下的不写），更正只写成立的那些（引用不成立的不写）。协议原文随 Round.Raw 折叠可查——
// 叙述只在此处发生一次，前端不做协议解释。
func planningNarrative(r PlanningResponse, directions directionPlan, corrections factCorrections) string {
	var lines []string
	var closedDirections, closedLeads, correctedFacts []string
	for _, d := range r.Directions {
		if d.Decision == "close" {
			closedDirections = append(closedDirections, "关闭的方向（"+directionClosureLabel(explorationgraph.DirectionClosureKind(d.Kind))+"）："+d.Reason)
		}
	}
	for _, d := range r.Leads {
		if d.Decision == "close" {
			closedLeads = append(closedLeads, "关闭的线索（"+closureLabel(explorationgraph.LeadClosureKind(d.Kind))+"）："+d.Reason)
		}
	}
	for _, c := range corrections.resolved {
		correctedFacts = append(correctedFacts, fmt.Sprintf("更正的事实「%s」不再成立（依据：%s）",
			textx.TruncateRunes(c.Facts[0].Statement(), factClampRunes, "…（截断）"),
			textx.TruncateRunes(statedOf(c.By), factClampRunes, "…（截断）")))
	}
	if !r.ShouldContinue {
		// 收尾是规划者的提议，不是任务的终态：经监察者复核后落定，在途的动作与待验证的假设
		// 落定之后任务才收敛（时间线另有「任务完成」）。写成「任务收敛」，等复核与验证的几分钟
		// 里会读成任务已经结束，真正收敛时又说一遍。
		lines = append(lines, "提议收尾：不再派发新动作，开着的线索与方向逐条关闭；经复核后落定，在途工作落定后任务收敛。")
		lines = append(lines, closedDirections...)
		lines = append(lines, closedLeads...)
		lines = append(lines, correctedFacts...)
	} else {
		var founded []string
		for _, d := range directions.objectives {
			founded = append(founded, d.Node.Goal())
		}
		// 留待的线索与方向图上没有变化，不写；只留待与没有处置是同一种局面。没有新动作、也没有
		// 方向与线索的处置和事实的更正，就是等待（等在途的动作、待验证的假设或人的批准）。
		switch {
		case len(r.Actions) > 0:
			line := fmt.Sprintf("继续执行，本轮派发 %d 个动作：", len(r.Actions))
			for i, a := range r.Actions {
				line += fmt.Sprintf("\n%d. %s", i+1, a.Instruction)
				if a.Urgent {
					line += "（加急）"
				}
			}
			lines = append(lines, line)
		case len(founded) == 0 && len(closedDirections) == 0 && len(closedLeads) == 0 && len(correctedFacts) == 0:
			lines = append(lines, "等待在途工作落定，本轮不派发新动作。")
		}
		if len(founded) > 0 {
			lines = append(lines, "新立的方向："+strings.Join(founded, "；"))
		}
		lines = append(lines, closedDirections...)
		lines = append(lines, closedLeads...)
		lines = append(lines, correctedFacts...)
		if directions.singleLine {
			if reason := strings.TrimSpace(r.SingleLineReason); reason != "" {
				lines = append(lines, "本轮只有一条路线在走："+reason)
			} else {
				lines = append(lines, "本轮只有一条路线在走，规划者没有说明为什么不留另一条路。")
			}
		}
	}
	text := strings.Join(lines, "\n")
	if r.Reasoning != "" {
		text += "\n\n理由：" + r.Reasoning
	}
	return text
}
