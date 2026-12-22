package registry

import "context"

// actionCtxKey 是 action 作用域的 context 键（类型化键防字符串碰撞）。
type actionCtxKey struct{}

// WithActionID 把当前执行的 Action ID 挂进 ctx——executor 在把 ctx 交给 ReAct runtime 前调用。
// 遥测拦截器据此为当前动作打进展点（执行者看门狗的停摆判据），需要按动作隔离资源的工具据此
// 取得动作身份。放在 registry 包让核心层（executor / coordinator）无需依赖具体工具实现包。
func WithActionID(ctx context.Context, actionID string) context.Context {
	return context.WithValue(ctx, actionCtxKey{}, actionID)
}

// ActionIDFromContext 从 context 中获取当前 actionID。
func ActionIDFromContext(ctx context.Context) string {
	if actionID, ok := ctx.Value(actionCtxKey{}).(string); ok {
		return actionID
	}
	return ""
}
