package httpapi

// MissingRequired 报告生产装配必须给出、缺了却不会有任何动静的依赖，返回缺失的字段名（空即齐全）。
//
// Deps 里大多数依赖为 nil 时是响亮的：整组路由不注册（请求 404，用户会报障）、认证 fail-closed
// （全部 401）。审计出口不是——nil 只是不落，系统照常运行，从那天起所有写操作没有审计，直到
// 事后追责才暴露。同一个 nil 在单测里是「刻意不装配」，在生产里是装配漂移；运行期分不出这两者，
// 所以由装配处在启动前问这一句，缺即拒绝启动。单测不经装配，照常可以不配。
func (d Deps) MissingRequired() []string {
	var missing []string
	if d.Auth == nil {
		missing = append(missing, "Auth")
	}
	if d.AuthAudit == nil {
		missing = append(missing, "AuthAudit")
	}
	if d.OpAudit == nil {
		missing = append(missing, "OpAudit")
	}
	if d.CredentialAudit == nil {
		missing = append(missing, "CredentialAudit")
	}
	return missing
}
