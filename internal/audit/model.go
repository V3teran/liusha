// Package audit 实现 audit_log 表的 model + store。
//
// 业务定位：系统级敏感操作的审计日志——谁在何时建/中止 task、写删凭证、登录。
// 通用 actor / action / target 三元结构覆盖：
//   - 安全合规需求（审计追踪）
//   - 误操作复盘根因（凭证被删 / task 被意外 abort）
//
// 写入策略：业务侧明确感知"这是审计事件"才显式调 Append——
// 不靠 trigger 全自动，避免隐式行为难维护。
package audit

import (
	"encoding/json"
	"time"
)

// Event 是 audit_log 表行的 Go 表示。
//
// Actor 示例: 'system' / 'user:admin' / 'runner' / 'anonymous'（HTTP 操作者经 audit.WithActor 传播）
// Action 示例: 'task.abort' / 'task.create' / 'credential.set' / 'credential.delete' / 'auth.login'
// TargetKind 示例: 'task' / 'credential'
// TargetID 是 target 主键（uuid 字符串 / host key 等）
type Event struct {
	ID         int64
	Actor      string
	Action     string
	TargetKind string
	TargetID   string
	Metadata   json.RawMessage // 任意上下文 jsonb；为空时存 '{}'
	CreatedAt  time.Time
}

// 常量化常用 actor / action 字符串，避免散落字面量拼写错。
// 动作词表是审计页筛选下拉的数据源（httpapi 经 FacetActions 取全集），新增动作在这里登记。
const (
	ActorSystem = "system"
	ActorRunner = "runner"

	ActionTaskAbort        = "task.abort"
	ActionTaskPause        = "task.pause"
	ActionTaskResume       = "task.resume"
	ActionTaskCreate       = "task.create"
	ActionCredentialSet    = "credential.set"    // #nosec G101 // 枚举字面量，非凭证
	ActionCredentialDelete = "credential.delete" // #nosec G101 // 枚举字面量，非凭证
	ActionAuthLogin        = "auth.login"
	ActionAuthLoginFailed  = "auth.login_failed"
	ActionAuthLogout       = "auth.logout"
	ActionAuthPassword     = "auth.password_change"

	ActionApprovalApprove    = "approval.approve"     // 批准一次审批
	ActionApprovalReject     = "approval.reject"      // 驳回一次审批
	ActionApprovalRuleSet    = "approval_rule.set"    // 新建或修改审批规则
	ActionApprovalRuleDelete = "approval_rule.delete" // 删除审批规则
	ActionConstraintSet      = "constraint.set"       // 新建或修改通用约束
	ActionConstraintDelete   = "constraint.delete"    // 删除通用约束
	ActionBatchConstraintSet = "batch_constraint.set" // 改写批次约束
)

// FacetActions 是动作词表全集（筛选下拉的固定选项，与 DB 实际出现过的动作可能不完全一致：
// 库里只存已发生过的事件，词表是「可能发生的动作」）。
var FacetActions = []string{
	ActionAuthLogin, ActionAuthLoginFailed, ActionAuthLogout, ActionAuthPassword,
	ActionTaskCreate, ActionTaskPause, ActionTaskResume, ActionTaskAbort,
	ActionCredentialSet, ActionCredentialDelete,
	ActionApprovalApprove, ActionApprovalReject, ActionApprovalRuleSet, ActionApprovalRuleDelete,
	ActionConstraintSet, ActionConstraintDelete, ActionBatchConstraintSet,
}
