package tools

import (
	"github.com/V3teran/liusha/internal/allowlist"
	"github.com/V3teran/liusha/internal/constants"
	"github.com/V3teran/liusha/internal/registry"
)

// RegisterAll 向 reg 注入全部域工具（按 deps 中可用的依赖按需注册）。
// 后端缺位的工具（sandbox、skill、知识库、网页检索……）跳过，不影响其余工具。
func RegisterAll(reg *registry.ToolRegistry, deps Deps) {
	for _, t := range BuildTools(deps, []string{allowlist.Wildcard}) {
		reg.Register(t)
	}
}

// BuildTools 按 deps 构造工具集，再按 names 白名单过滤（agent.function_tools 配置的
// 运行时执行点）。names 为 nil = 拒绝；空 slice = 空集；["*"] = 全量；[...] = 白名单（严格白名单，与 cli_tools 语义
// 一致，同 allowlist.Allows 的语义）；白名单里不存在的名字静默忽略（配置漂移
// 不致命）。control/观察类工具（decision_publish、graph_read 等）在各角色包内自建，
// 不在此注册。
func BuildTools(deps Deps, names []string) []registry.Tool {
	var all []registry.Tool
	add := func(t registry.Tool) { all = append(all, t) }

	// credentials（快速读写，并发安全）
	if deps.Creds != nil {
		add(newCredentialReadTool(deps, constants.ToolTimeoutQuick))
		add(newCredentialWriteTool(deps, constants.ToolTimeoutQuick))
	}

	// corpus（检索含向量化与重排，可能较慢）
	if deps.Corpus != nil {
		add(newCorpusSearchTool(deps, constants.ToolTimeoutLong))
	}

	// 公开检索与网页：检索的时限随接入的服务个数增长（前一个不行要换下一个）；读一页要等对方传完
	if deps.WebSearch != nil {
		add(newWebSearchTool(deps, deps.WebSearch.Budget()))
	}
	if deps.CodeSearch != nil {
		add(newCodeSearchTool(deps, deps.CodeSearch.Budget()))
	}
	if deps.WebFetch != nil {
		add(newWebFetchTool(deps, constants.ToolTimeoutLong))
	}
	// 工具调用记录：读别的动作、别的智能体做过的调用的完整输出——只读本任务的、读的一方自己也能用的
	// 工具的记录（names 就是它能用的工具）
	if deps.Invocations != nil {
		add(newInvocationReadTool(deps, names, constants.ToolTimeoutQuick))
	}

	// traffic（读取可能较慢，replay 更慢且不安全）
	if deps.ProxyStore != nil || deps.AgentStore != nil {
		add(newTrafficListTool(deps, constants.ToolTimeoutLong))
		add(newTrafficViewTool(deps, constants.ToolTimeoutMedium))
	}
	// http_request（带抓流的 typed HTTP——晋升链复现原语的采集前端，mitm 缺位时的对位物）
	if deps.AgentStore != nil {
		add(newHTTPRequestTool(deps)) // 外层时限由单次请求上限推导（timeout_seconds 至多 120 秒）
	}

	// sandbox（命令执行慢且不安全，浏览器更慢）
	if deps.Sandbox != nil {
		add(newCommandRunTool(deps, runCommandTimeout(deps))) // 注册表级超时 = runtime.step_tool_timeout_seconds（同源钳制）
		add(newBrowserDriveTool(deps, constants.ToolTimeoutBrowser))
	}

	// skill（读取技能文档，快速且安全）——Reader 是按 agent.skills 声明建的
	// 白名单视图（DB 事实源 + 多级缓存后端）；nil（未装配）不注册。
	// 声明为空的 agent 由装配层（cognition）直接不传 Reader，不会走到这里。
	if deps.Skills != nil {
		add(newSkillReadTool(deps.Skills, constants.ToolTimeoutQuick))
	}

	if names == nil {
		return []registry.Tool{} // nil = 默认拒绝（allowlist.Allows 同口径）
	}
	out := make([]registry.Tool, 0, len(names))
	for _, t := range all {
		if allowlist.Allows(names, t.Name()) {
			out = append(out, t)
		}
	}
	return out
}
