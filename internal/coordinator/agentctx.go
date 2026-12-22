// agentctx.go 把 agent 身份放进调用链 ctx：工具拦截器据此给时间线事件
// 与遥测归属调用方（四 agent 共用一条拦截器链，归属只能来自 ctx）。

package coordinator

import "context"

type agentCtxKey struct{}

// WithAgent 返回携带 agent 码（constants.AgentCode*）的 ctx（agent 生命周期启动时注入，随 Run 全链透传）。
func WithAgent(ctx context.Context, code string) context.Context {
	return context.WithValue(ctx, agentCtxKey{}, code)
}

// AgentFromContext 取 agent 码（未注入返回空串，事件按 assistant 归档兜底）。
func AgentFromContext(ctx context.Context) string {
	if v, ok := ctx.Value(agentCtxKey{}).(string); ok {
		return v
	}
	return ""
}

type approvalNoWaitKey struct{}

// WithApprovalNoWait 标记这一轮运行不停下来等审批：比中规则、人还没决定的调用不做，把规则交还
// 模型。who 是这一轮在提示里的叫法（「规划」「回应」）：它们停着等，整个任务就排不出新的动作 /
// 一条点名得不到回应。
func WithApprovalNoWait(ctx context.Context, who string) context.Context {
	return context.WithValue(ctx, approvalNoWaitKey{}, who)
}

// approvalNoWait 报告这一轮运行是不是不停下来等审批，与它在提示里的叫法（见 WithApprovalNoWait）。
func approvalNoWait(ctx context.Context) (noWait bool, who string) {
	who, noWait = ctx.Value(approvalNoWaitKey{}).(string)
	return noWait, who
}
