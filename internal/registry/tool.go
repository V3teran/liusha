// Package registry 定义工具接口与执行结果类型，并实现带 Interceptor 链的 ToolRegistry。
//
// 依赖方向：registry ← executor ← dispatch
package registry

import (
	"context"
	"encoding/json"
	"time"
)

// ─────────────────────────────────────────────
//  ToolResult / Tool
// ─────────────────────────────────────────────

// ToolResult 是工具执行的返回值。Error 非空时 Output 通常为空。
type ToolResult struct {
	// Output 是交给模型的文本：模型只看得到它。
	Output string
	Error  string // 工具错误的人类可读文本（非 Go error，不中断 ReAct 循环）
	// Full 是这次调用不分段、不截短时会交给模型的完整输出：工具只把其中一段交给模型时填（长网页
	// 只交一段：Full 是带说明行的整页）。它不进模型的上下文，只进工具调用记录——智能体按那次调用的
	// 编号读它（invocation_read），别人已经取回的内容不必重新去取。没填时记录里存的就是 Output。
	Full string
	// Suspend 非空表示工具要求挂起本次运行、等外部输入后再接着跑：运行时执行完同一步的其余
	// 调用后结束循环（不请模型收尾），这个调用的结果不写进历史。内容原样交给调用方
	// （ReActResult.Suspension.Payload），说明它在等什么；Output 只是给审计与时间线看的说明。
	Suspend json.RawMessage
}

// Tool 是工具的统一接口。实现者提供名称、描述、Schema 和执行逻辑。
type Tool interface {
	// Name 是工具的唯一标识符，用于 LLM tool_call.name 字段。
	Name() string
	// ShortDesc 是一行简短说明（用于 ToolRegistry 日志和 SSE 显示）。
	ShortDesc() string
	// Desc 是完整说明，注入 ToolSchema.Description。
	Desc() string
	// Schema 返回工具的 JSON Schema（parameters 部分）。
	Schema() json.RawMessage
	// Execute 执行工具。args 是 LLM 传入的 JSON 参数对象。
	// 工具内部错误应以 ToolResult.Error 字符串返回，不返回 Go error，
	// 除非是 context.Canceled / context.DeadlineExceeded（这两种中断 ReAct 循环）。
	Execute(ctx context.Context, args json.RawMessage) (ToolResult, error)
	// Timeout 返回工具的执行超时时间（0 表示使用全局默认值）。
	Timeout() time.Duration
}

// Quiet 是时间线上不另记过程事件的工具：它的效果本身就是一条时间线消息（成员在群里的发言与
// 求答），再记一对调用与结果事件只是重复。实现者返回 true。调用记录照常落审计。
type Quiet interface {
	Quiet() bool
}

// IsQuiet 报告工具在时间线上是否只以它自己的效果出现。
func IsQuiet(t Tool) bool {
	q, ok := t.(Quiet)
	return ok && q.Quiet()
}

// ─────────────────────────────────────────────
//  BaseTool（提供默认实现）
// ─────────────────────────────────────────────

// BaseTool 为 Tool 接口提供默认实现，工具可嵌入此类型减少样板代码。
type BaseTool struct {
	timeout time.Duration
}

// Timeout 返回工具超时时间（0 = 使用全局默认 120 秒）。
func (b BaseTool) Timeout() time.Duration {
	return b.timeout
}

// WithTimeout 设置超时时间（构造器辅助方法）。
func (b *BaseTool) WithTimeout(d time.Duration) *BaseTool {
	b.timeout = d
	return b
}

// SetTimeout 设置超时时间（setter 方法）。
func (b *BaseTool) SetTimeout(d time.Duration) {
	b.timeout = d
}
