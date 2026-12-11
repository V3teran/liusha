// Package conversation 实现会话式平台的 conversation + message model + store。
//
// 业务定位：用户在前端与 liusha 会话发起任务，agent 过程事件流式展示并落库可回看
// 。
//
//   - Conversation：一次会话。TaskID 关联本会话所属的 task（纯聊天时空）。
//   - Message：会话内的消息。Kind 区分普通会话消息与 agent 过程事件（UI 渲染不同）。
//
// 事件流式传输（runner→Redis→api）在 B2/B3 实现；本包只管会话/消息的持久化。
package conversation

import (
	"encoding/json"
	"time"
)

// Role 是消息的发言角色（对齐 LLM 消息角色）。
type Role string

// 会话消息角色：人说的与系统（智能体、任务生命周期）产出的。agent 过程事件的细分在 Kind
// 与 metadata.kind 上，不在角色上。
const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
)

// Kind 区分普通会话消息与 agent 过程事件。
type Kind string

const (
	// KindMessage 是普通会话消息（user 提问 / assistant 回复）。
	KindMessage Kind = "message"
	// KindEvent 是 agent 跑扫描时的过程事件（tool 调用 / 阶段切换 / finding 产出…），
	// 结构化细节进 Metadata。
	KindEvent Kind = "event"
)

// Conversation 是 conversation 表行的 Go 表示。json tag 是 API 契约：
// 列表端点直出本结构，键统一小写蛇形。
type Conversation struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`   // 可空——首条消息摘要，UI 列表用
	TaskID    string    `json:"task_id"` // 可空——关联本会话所属的 task
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	// RunStatus 是关联任务的状态（active/completed/aborted；纯聊天为空），会话自身没有状态。
	// 仅 ListConversations 填充（侧栏状态点）；会话页的状态与控制直接取任务。
	RunStatus string `json:"run_status,omitempty"`
	// RunPaused 是 active 的暂停子态（关联 task.paused）。仅 ListConversations 填充——
	// 侧栏呼吸点是「正在烧 token」的活性信号，暂停中的会话显示静态点。
	RunPaused bool `json:"run_paused,omitempty"`
	// FindingCount 是本会话关联 task 已挖到的漏洞数（派生自 finding 表）。仅 ListConversations 填充，
	// 供前端列表/流量分析 feed 卡展示「host · N findings」摘要。纯聊天/无 task = 0。
	FindingCount int `json:"finding_count,omitempty"`
	// Source 是派生的下发来源（关联 assignment 的 source：direct 人工下发 / proxy 代理捕获；
	// 纯聊天/无 task 为空串，列表归人工下发 tab）。仅 ListConversations 填充，供前端「人工下发 / 代理捕获」双 tab 分流。
	Source string `json:"source,omitempty"`
	// PendingApprovals 是关联任务等人处理的审批数（任务进行中才有）。仅 ListConversations 填充，
	// 列表行据此显示「待批准 N」。
	PendingApprovals int `json:"pending_approvals,omitempty"`
}

// Message 是 message 表行的 Go 表示。json tag 是 API 契约：messages 端点、SSE 补历史
// 与 redis 实时帧都序列化本结构，键统一小写蛇形（前端 store 直接消费）。
type Message struct {
	Seq            int64           `json:"seq"` // 主键：全局自增，会话内稳定顺序键（SSE 高频事件不依赖时间戳精度）
	ConversationID string          `json:"conversation_id"`
	Role           Role            `json:"role"`
	Kind           Kind            `json:"kind"`
	Content        string          `json:"content"`
	Metadata       json.RawMessage `json:"metadata"` // 可空——event 的结构化详情（tool name/args、finding id…）
	CreatedAt      time.Time       `json:"created_at"`
}

// TaskStatus 是任务生命周期节点在时间线上的状态值（metadata.status）。
// 生命周期事实源是 task.status（active/completed/aborted）；时间线节点是
// 各迁移写者随迁移落的可见事件（dispatched 是下发时刻的记录，paused/resumed
// 是暂停/继续的操作回执，均无对应终态列）。
const (
	TaskStatusDispatched = "dispatched" // 任务已下发（api 入队成功后）
	TaskStatusCompleted  = "completed"  // 认知循环自然收敛（runner）
	TaskStatusAborted    = "aborted"    // 用户停止 / 运行超时 / 重投超限（api / runner / 恢复监控）
	TaskStatusFailed     = "failed"     // 执行失败（runner failTask）
	TaskStatusPaused     = "paused"     // 用户暂停（api，任务保持 active）
	TaskStatusResumed    = "resumed"    // 用户继续（api，重投/原地续跑）
)

// TaskDispatchedSummary 是「任务已下发」节点的说明：人工、定时、代理捕获三种下发同一个说法——
// 时间线上一个任务从哪里开始，不因下发来源而缺这一个节点。
const TaskDispatchedSummary = "任务已下发，智能体启动中…"

// 运行中引导的回执（metadata.kind = steering，op 区分操作）：人在任务运行中修正方向的
// 记录。消息正文是实际写入的内容（新目标全文 / 指派的指令 / 否决原因）。
const (
	SteeringGoalAdjusted   = "goal_adjusted"   // 调整目标（正文是新目标全文）
	SteeringGoalAppended   = "goal_appended"   // 对话里追加要求（正文是追加的内容）
	SteeringActionAssigned = "action_assigned" // 指派动作
	SteeringActionRejected = "action_rejected" // 否决动作
)

// SteeringMeta 构造运行中引导回执的 metadata：{kind:"steering", op:..., 其余字段按操作
// 可选（withdrawn 撤回的规划动作数、action_id、priority）}，零值省略。
func SteeringMeta(op string, fields map[string]any) json.RawMessage {
	m := map[string]any{"kind": "steering", "op": op}
	for k, v := range fields {
		switch t := v.(type) {
		case string:
			if t != "" {
				m[k] = t
			}
		case int64:
			if t > 0 {
				m[k] = t
			}
		default:
			m[k] = v
		}
	}
	b, _ := json.Marshal(m)
	return b
}

// 审批的决定回执（metadata.kind = steering）：人批准或驳回了一次审批。正文是批注或驳回理由。
const (
	SteeringApprovalApproved = "approval_approved" // 批准审批（approval_id）
	SteeringApprovalRejected = "approval_rejected" // 驳回审批（approval_id）

	// SteeringConstraintsUpdated 是批次约束被改写的回执（正文是新的批次约束）。
	SteeringConstraintsUpdated = "constraints_updated"
)

// ApprovalMeta 构造审批卡片的 metadata：{kind:"approval", approval_id, requested_by, node_id,
// rule_code, rule_name}。卡片只引用审批，状态（待批准 / 已批准 / 已驳回 / 已收回）由前端按审批 ID
// 现取——时间线消息写入后不改，决定另以回执记下。
func ApprovalMeta(approvalID, requestedBy, nodeID, ruleCode, ruleName string) json.RawMessage {
	b, _ := json.Marshal(ApprovalMetaFields(approvalID, requestedBy, nodeID, ruleCode, ruleName))
	return b
}

// ApprovalMetaFields 是 ApprovalMeta 的字段（时间线事件出口直接收 map，不必序列化再解回来）。
func ApprovalMetaFields(approvalID, requestedBy, nodeID, ruleCode, ruleName string) map[string]any {
	return map[string]any{
		"kind": "approval", "approval_id": approvalID, "requested_by": requestedBy, "node_id": nodeID,
		"rule_code": ruleCode, "rule_name": ruleName,
	}
}

// TaskStatusMeta 构造时间线任务状态节点的 metadata（单一契约源，五处迁移写者共用）：
//
//	{kind:"task_status", status:..., 其余字段按迁移可选（ending/rounds/findings/outstanding/
//	 reason——completed 与 aborted 携任务的结束原因 ending 与报告、failed 携出错原因）}
//
// 负值哨兵（调用方读依赖失败时的 -1 缺省）与零值一并省略——wire 上不出现
// "无意义字段"。前端按 kind=task_status 渲染系统状态卡。
func TaskStatusMeta(status string, fields map[string]any) json.RawMessage {
	m := map[string]any{"kind": "task_status", "status": status}
	for k, v := range fields {
		switch t := v.(type) {
		case string:
			if t != "" {
				m[k] = t
			}
		case int:
			if t > 0 {
				m[k] = t
			}
		case int64:
			if t > 0 {
				m[k] = t
			}
		default:
			if v != nil {
				m[k] = v
			}
		}
	}
	b, err := json.Marshal(m)
	if err != nil {
		return json.RawMessage(`{"kind":"task_status","status":"` + status + `"}`)
	}
	return b
}
