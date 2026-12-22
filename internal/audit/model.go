// Package audit 实现 audit_log 表的 model + store。
//
// 业务定位：系统级敏感操作的审计日志——谁在何时下发、控制、引导任务，管理定时模板、对话与
// 凭证，登录，以及审批、规则与约束、模型与密钥、智能体与场景等出厂内容、知识库、工作空间
// 文件的变更。
// 通用 actor / action / target 三元结构覆盖：
//   - 安全合规需求（审计追踪）
//   - 误操作复盘根因（凭证被删 / task 被意外 abort）
//
// 写入策略：业务侧明确感知"这是审计事件"才显式调 Append——
// 不靠 trigger 全自动，避免隐式行为难维护。
package audit

import (
	"encoding/json"
	"net/url"
	"strings"
	"time"

	"github.com/V3teran/liusha/internal/textx"
)

// Event 是 audit_log 表行的 Go 表示。
//
// Actor 示例: 'system' / 'user:admin' / 'runner' / 'anonymous'（HTTP 操作者经 audit.WithActor 传播）
// Action 示例: 'task.stop' / 'task.create' / 'credential.set' / 'credential.delete' / 'auth.login'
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

	ActionTaskStop   = "task.stop"
	ActionTaskPause  = "task.pause"
	ActionTaskResume = "task.resume"
	ActionTaskCreate = "task.create"
	// 对任务方向的引导写成「对象_动词」，与 auth.password_change、内置工具名同一语序：动词在前的
	// 写法是已删除的那套控制事件留下的旧名（术语门禁拦着），reject_action 则是监察者决策的现用名。
	ActionTaskGoalChange     = "task.goal_change"                 // 调整进行中任务的目标
	ActionTaskGoalAppend     = "task.goal_append"                 // 对话里要执行的消息追加到任务目标；任务已结束则随之重开
	ActionTaskAssignAction   = "task.action_assign"               // 给进行中的任务指派一个动作
	ActionTaskRejectAction   = "task.action_reject"               // 否决规划者排出的一个动作
	ActionScheduleSet        = "schedule.set"                     // 新建定时模板，或启用 / 停用它
	ActionScheduleDelete     = "schedule.delete"                  // 删除定时模板（已触发的任务保留）
	ActionConversationDelete = "conversation.delete"              // 删除对话及其消息
	ActionAnnouncementSet    = "conversation.announcement_set"    // 发布或修改群公告
	ActionAnnouncementDelete = "conversation.announcement_delete" // 删除群公告

	// 给一份会话里的助手另选模型与思考深度（改了什么记在 changes 里；没变不落）
	ActionConversationAssistantModelSet = "conversation.assistant_model_set"

	ActionCredentialSet    = "credential.set"    // #nosec G101 // 枚举字面量，非凭证
	ActionCredentialDelete = "credential.delete" // #nosec G101 // 枚举字面量，非凭证
	ActionAuthLogin        = "auth.login"
	ActionAuthLoginFailed  = "auth.login_failed"
	ActionAuthLogout       = "auth.logout"
	ActionAuthPassword     = "auth.password_change"

	ActionApprovalApprove     = "approval.approve"      // 批准一次审批
	ActionApprovalReject      = "approval.reject"       // 驳回一次审批
	ActionApprovalRuleSet     = "approval_rule.set"     // 新建或修改审批规则
	ActionApprovalRuleDelete  = "approval_rule.delete"  // 删除审批规则（内置规则记删除标记，可恢复）
	ActionApprovalRuleRestore = "approval_rule.restore" // 恢复被删除的出厂审批规则
	ActionConstraintSet       = "constraint.set"        // 新建或修改通用约束
	ActionConstraintDelete    = "constraint.delete"     // 删除通用约束
	ActionBatchConstraintSet  = "batch_constraint.set"  // 改写批次约束

	// 模型与密钥：对话模型（provider）、角色用哪个模型池、检索模型与它的密钥、搜索服务。换了密钥、
	// 把带密钥的请求指到别的地址，都从这里查。
	ActionProviderSet            = "provider.set"              // 新建或修改一个对话模型（provider）
	ActionProviderDelete         = "provider.delete"           // 删除一个对话模型（provider）
	ActionModelPoolSet           = "model_pool.set"            // 整份替换一个角色的模型池
	ActionModelPoolClear         = "model_pool.clear"          // 清空一个角色的模型池（此后落在缺省池上）
	ActionRetrievalModelSet      = "retrieval_model.set"       // 保存检索模型配置（地址、模型名、密钥）
	ActionRetrievalModelKeyClear = "retrieval_model.key_clear" // 清除检索模型的密钥，地址与模型名保留
	ActionSearchServiceSet       = "search_service.set"        // 新建或修改一个搜索服务
	ActionSearchServiceDelete    = "search_service.delete"     // 删除一个搜索服务
	ActionSearchServiceReorder   = "search_service.reorder"    // 调整搜索服务的先后顺序

	// 出厂可自定义的内容：智能体、场景、技能、工具装配与系统设置。生效值 = 出厂 + 自定义，一次
	// 写入真正改了哪些字段记在详情的 changes 里（各字段写入前后的值）。
	ActionAgentSet        = "agent.set"        // 修改一个智能体的配置（章程、迭代上限、工具与技能名单）
	ActionAgentReset      = "agent.reset"      // 一个智能体的自定义恢复出厂（全部或指定字段）
	ActionScenarioSet     = "scenario.set"     // 新建或修改场景
	ActionScenarioDelete  = "scenario.delete"  // 删除场景（内置场景记删除标记，可恢复）
	ActionScenarioReset   = "scenario.reset"   // 内置场景的自定义恢复出厂（全部或指定字段）
	ActionScenarioRestore = "scenario.restore" // 恢复被删除的内置场景
	ActionSkillSet        = "skill.set"        // 新建或修改技能
	ActionSkillDelete     = "skill.delete"     // 删除技能（内置技能记删除标记，可恢复）
	ActionSkillReset      = "skill.reset"      // 内置技能的自定义恢复出厂（全部或指定字段）
	ActionSkillRestore    = "skill.restore"    // 恢复被删除的内置技能
	ActionSkillAssign     = "skill.assign"     // 把一个技能装配给某智能体，或从它卸载
	ActionToolAssign      = "tool.assign"      // 把一个工具装配给某智能体，或从它卸载
	ActionSettingsSet     = "settings.set"     // 修改一组系统设置
	ActionSettingsReset   = "settings.reset"   // 一组系统设置的自定义恢复出厂（全部或指定字段）

	ActionFindingSet = "finding.set" // 人工处置一条发现（状态、严重级别、备注）

	ActionCorpusSet    = "corpus.set"    // 新建或修改一条知识
	ActionCorpusDelete = "corpus.delete" // 删除一条知识
	ActionCorpusImport = "corpus.import" // 导入 Markdown 成为知识条目

	ActionWorkspaceFileCreate = "workspace_file.create" // 在工作空间里新建文件
	ActionWorkspaceFileSet    = "workspace_file.set"    // 保存工作空间里的文件（已有则覆盖，没有则新建）
	ActionWorkspaceFileDelete = "workspace_file.delete" // 删除工作空间里的文件或目录
	ActionWorkspaceDirCreate  = "workspace_dir.create"  // 在工作空间里新建目录
)

// FacetActions 是动作词表全集（筛选下拉的固定选项，与 DB 实际出现过的动作可能不完全一致：
// 库里只存已发生过的事件，词表是「可能发生的动作」）。
var FacetActions = []string{
	ActionAuthLogin, ActionAuthLoginFailed, ActionAuthLogout, ActionAuthPassword,
	ActionTaskCreate, ActionTaskPause, ActionTaskResume, ActionTaskStop,
	ActionTaskGoalChange, ActionTaskGoalAppend, ActionTaskAssignAction, ActionTaskRejectAction,
	ActionScheduleSet, ActionScheduleDelete, ActionConversationDelete,
	ActionAnnouncementSet, ActionAnnouncementDelete, ActionConversationAssistantModelSet,
	ActionCredentialSet, ActionCredentialDelete,
	ActionApprovalApprove, ActionApprovalReject, ActionApprovalRuleSet, ActionApprovalRuleDelete, ActionApprovalRuleRestore,
	ActionConstraintSet, ActionConstraintDelete, ActionBatchConstraintSet,
	ActionProviderSet, ActionProviderDelete, ActionModelPoolSet, ActionModelPoolClear,
	ActionRetrievalModelSet, ActionRetrievalModelKeyClear,
	ActionSearchServiceSet, ActionSearchServiceDelete, ActionSearchServiceReorder,
	ActionAgentSet, ActionAgentReset,
	ActionScenarioSet, ActionScenarioDelete, ActionScenarioReset, ActionScenarioRestore,
	ActionSkillSet, ActionSkillDelete, ActionSkillReset, ActionSkillRestore, ActionSkillAssign,
	ActionToolAssign, ActionSettingsSet, ActionSettingsReset,
	ActionFindingSet, ActionCorpusSet, ActionCorpusDelete, ActionCorpusImport,
	ActionWorkspaceFileCreate, ActionWorkspaceFileSet, ActionWorkspaceFileDelete, ActionWorkspaceDirCreate,
}

// 审计详情里长文本预览的键名：任务目标（创建、调整目标）与对话里追加的要求。
const (
	GoalPreviewKey        = "goal_preview"
	RequirementPreviewKey = "requirement_preview"
)

// PreviewRunes 是审计详情里长文本预览的长度。
const PreviewRunes = 200

// Preview 截出审计详情里的预览：任务目标、追加的要求这类长文本只留前 PreviewRunes 字便于事后
// 辨认——全文在任务行与时间线的引导回执里，不在审计里再存一份（目标最长两万字，每改一次都
// 整份存进来，审计里重复的是没变的部分）。
func Preview(text string) string {
	return textx.TruncateRunes(text, PreviewRunes, "…")
}

// URL 是审计详情里一个地址的写法：只留协议、主机与路径。地址在库里与页面上是明文，但账号密码
// 可以写在地址里（https://user:pass@host/v1 的 userinfo），查询串里也常放密钥（?key=…、
// ?api_key=…）——原样记下来等于把密钥写进审计。解析不出地址的不记：宁可缺这一项，也不把
// 看不懂的东西原样留进来。
func URL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return ""
	}
	u.User, u.RawQuery, u.Fragment = nil, "", ""
	return u.String()
}
