// Package core 定义探索图的通用模型（节点 / 边的类型与状态）与图存储接口 GraphStore。
// 存储后端在 framework/persistence，业务语义在 internal/explorationgraph。
package core

// ExplorationGraph 标准定义
//
// 设计原则：
// 1. 对齐 ReAct 模式（Thought → Action → Observation）
// 2. 对齐 PDDL 标准（Objective → Action → State）
// 3. 通用认知循环：Objective → Action → Observation → Result
//
// 这些类型不是业务特定的，而是所有 AI Agent 的通用认知模式

// NodeKind 是探索图节点的标准类型
type NodeKind string

const (
	// KindObjective 表示任务目标节点
	// 对应：用户输入、任务描述、期望结果
	// 来源：用户或上层系统
	KindObjective NodeKind = "objective"

	// KindAction 表示执行动作节点
	// 对应：计划的执行步骤、工具调用、操作指令
	// 来源：Planner Agent
	KindAction NodeKind = "action"

	// KindObservation 表示观察结果节点
	// 对应：执行输出、环境反馈、传感器数据
	// 来源：Executor Agent
	KindObservation NodeKind = "observation"

	// KindResult 表示最终结果节点
	// 对应：已确认的发现、完成的任务、产出物
	// 来源：Evaluation 提升或直接确认
	KindResult NodeKind = "result"
)

// 边关系枚举的权威定义在探索图包 internal/explorationgraph（Relation，与 DB
// 约束 ck_exploration_edge_rel 严格一致）；本层 GraphNode.Rel 以 string 承载，
// 不在本层重复定义枚举（两处定义有漂移风险）。

// NodeState 是节点状态（GraphNode.State）：只有 action 与 objective 有状态，
// observation / result 为空（DB 约束 ck_state_by_kind）。
type NodeState string

const (
	// NodeStateOpen 待执行
	NodeStateOpen NodeState = "open"

	// NodeStateRunning 执行中
	NodeStateRunning NodeState = "running"

	// NodeStateAwaitingApproval 待批准（action 专用）：执行者要执行的调用须人批准，运行挂起，
	// 不由任何 run 持有；人决定（批准或驳回）后回到待执行、从断点继续
	NodeStateAwaitingApproval NodeState = "awaiting_approval"

	// NodeStateCompleted 已完成
	NodeStateCompleted NodeState = "completed"

	// NodeStateFailed 执行失败
	NodeStateFailed NodeState = "failed"

	// NodeStateExhausted 已穷尽：action 是执行预算耗尽、经强制总结收尾；
	// 派生 objective（方向）是规划者以「走到头」关闭
	NodeStateExhausted NodeState = "exhausted"

	// NodeStateAborted 已中止：没有做完就被收回，不含对错判断——任务结束时仍未完成，
	// 或任务目标调整时撤回的未执行规划；方向是规划者以「放弃 / 已无必要」关闭
	NodeStateAborted NodeState = "aborted"

	// NodeStateRejected 已否决（action 专用）：监察者或用户判定这一步不该做，附原因；
	// 规划者不得再提出等效动作
	NodeStateRejected NodeState = "rejected"
)

// VerificationStatus 是假设观察的验证状态。探索图与业务领域无关：
// 这里只有「假设」与「事实」，业务语义由任务的场景与交付管道
// 承载，不进图本体。
//
// 只有假设（category=hypothesis）有验证状态：pending → verifying → confirmed / refuted /
// inconclusive（复现要先经人批准的，中途停在 awaiting_approval），流转由 evaluator 的复现门
// 独占（人驳回复现也落 inconclusive）；confirmed 的唯一产物是
// result 节点。refuted 与 inconclusive 都是出圈，区别在主张有没有被检验：refuted 是检验过、
// 没有成立，inconclusive 是没检验（人不允许复现、评估环节没跑通），既不是真也不是假。事实没有
// 验证状态（写入即终态，可信来自产出它的动作而非复现）；result 也没有（它就是坐实本身）。
// 审计链（exploration_verification）的每条记录以它记命题的结论（confirmed / refuted / inconclusive）。
type VerificationStatus string

const (
	// VerificationPending 待验证（假设写入时的状态）。
	VerificationPending VerificationStatus = "pending"
	// VerificationVerifying 验证中：评估者已抢占到本假设，正在进行判定。完成迁移到
	// confirmed/refuted/inconclusive；新 run 开始时把遗留的 verifying 交还 pending
	// （与动作的 running → open 同一模式）。
	VerificationVerifying VerificationStatus = "verifying"
	// VerificationAwaitingApproval 待批准：复现配方含有审批规则所指的操作，人批准后才进入
	// 待验证；评估者不领取。
	VerificationAwaitingApproval VerificationStatus = "awaiting_approval"
	// VerificationConfirmed 已坐实（晋升 result）。
	VerificationConfirmed VerificationStatus = "confirmed"
	// VerificationRefuted 已证伪：检验过、没有成立（原因见节点的 refute_reason）。
	VerificationRefuted VerificationStatus = "refuted"
	// VerificationInconclusive 无定论：主张没有被检验（原因见节点的 inconclusive_reason）。
	VerificationInconclusive VerificationStatus = "inconclusive"
)

// Settled 说明验证是否已落定：坐实、证伪、无定论是终态，待验证、验证中、待批准都还在复现门里，
// 是没做完的工作。判断「还剩哪些假设」一律按它，不在各处枚举状态——枚举漏掉新增的状态时，
// 正在验证的假设会被当成已有结论。
func (s VerificationStatus) Settled() bool {
	switch s {
	case VerificationConfirmed, VerificationRefuted, VerificationInconclusive:
		return true
	default:
		return false
	}
}

// Priority 是节点的优先级
type Priority string

const (
	// PriorityCritical 关键（P0）
	PriorityCritical Priority = "critical"

	// PriorityHigh 高（P1）
	PriorityHigh Priority = "high"

	// PriorityMedium 中（P2）
	PriorityMedium Priority = "medium"

	// PriorityLow 低（P3）
	PriorityLow Priority = "low"

	// PriorityInfo 信息（P4）：任务要的答案本身（一份清单、一个版本），不分轻重
	PriorityInfo Priority = "info"
)

// IsTerminal 判断动作状态是否为终态。非终态（待执行、执行中、待批准）都是还没做完的工作：
// 阻止收敛，计入方向与线索的「在办」。
func (s NodeState) IsTerminal() bool {
	return s == NodeStateCompleted ||
		s == NodeStateFailed ||
		s == NodeStateExhausted ||
		s == NodeStateAborted ||
		s == NodeStateRejected
}

// String 返回节点类型的字符串表示
func (k NodeKind) String() string {
	return string(k)
}

// String 返回动作状态的字符串表示
func (s NodeState) String() string {
	return string(s)
}
