// Package toolinvocation 实现 tool_invocation 表的 model + store。
//
// 业务定位：记录每次 ReAct 工具调用的 telemetry——哪个 tool 跑了 / 参数 / 耗时 /
// 输出大小 / 错误。从 llm_invocation.result jsonb 里分离独立成表，让"sqlmap 跑了几次 /
// 平均耗时 / 成功率"这类聚合查询直接 SQL 可达，不必扫 jsonb。
//
// 写路径：认知循环的工具调用拦截器（cognition/telemetry.go 的 toolRecordInterceptor）在每次工具调用后 Append。
// 读路径：api 组件按 task_id 拉本次扫描的所有 tool 调用，供前端展示。
package toolinvocation

import (
	"encoding/json"
	"time"
)

// Invocation 是 tool_invocation 表行的 Go 表示。
//
// OutputSize 是字节数；Output 是完整输出，落库时只存预览（output_preview 列，见 previewMax）。
// 完整 output 仍在 LLM message history（llm_invocation.messages jsonb）里。
type Invocation struct {
	ID           int64
	AgentRunID   string          // FK→agent_run.id（本轮认知循环的 run 行）
	TaskID       string          // 所属 task.id
	Role         string          // 调用方 agent（planner/executor/evaluator/monitor）——跨 agent 行为审计
	ToolName     string          // 'sqlmap' / 'curl' / 'http_request' / ...
	Args         json.RawMessage // 工具调用参数 jsonb
	OutputSize   int             // 字节数
	Output       string          // 完整输出；落库时截为预览
	DurationMs   int             // Execute 耗时
	ErrorMessage string          // Execute 错误时填；成功为空
	CreatedAt    time.Time
}
