// Package httpapi: 工具目录 handler（前端工具模块 + 智能体配置页选工具）。
//
// 数据源是 tool 表（启动期由代码事实源 reconcile 同步），非直读工具清单/注册表。
// 列表支持 kind/q 过滤 + page/size 分页；详情附全部 agent 及各自是否已装配该工具（involved）。
// 装配态的读与写都在后端（单一权威）：读按 agent 生效名单计算，写记为名单的单项勾选或取消。
// 每个工具附可用性 availability（available / not_installed / not_connected；判定所依赖的沙盒或
// 搜索服务配置读不到时为 null）：工具实际可用 = 已装配 ∩ 可用。
// 装配与卸载成功后落操作审计（Deps.OpAudit）；装配态没变的不落。
package httpapi

import (
	"context"
	"net/http"

	"github.com/gin-gonic/gin"

	agent "github.com/V3teran/liusha/internal/agent"
	"github.com/V3teran/liusha/internal/allowlist"
	"github.com/V3teran/liusha/internal/audit"
	"github.com/V3teran/liusha/internal/sandbox"
	"github.com/V3teran/liusha/internal/search"
	"github.com/V3teran/liusha/internal/tools"
	"github.com/V3teran/liusha/internal/toolstore"
)

// SandboxInventoryAPI 查询沙盒实际安装的工具与浏览器能力；*sandbox.HTTPClient 满足。
type SandboxInventoryAPI interface {
	Inventory(ctx context.Context) (sandbox.Inventory, error)
}

// availabilityFunc 返回按工具判定可用性的函数。判定依赖读不到时给 nil（未知）而不是误报不可用：
// 沙盒不可达（或未注入）时 CLI 工具与依赖沙盒的函数工具未知；搜索服务配置读不到（或未注入）时
// 检索工具（web_search / code_search）未知；其余函数工具在 runner 进程内执行，恒可用。
func availabilityFunc(ctx context.Context, inv SandboxInventoryAPI, ss SearchServicesAPI) func(toolstore.Definition) *tools.Availability {
	var (
		got      sandbox.Inventory
		invKnown bool
	)
	if inv != nil {
		var err error
		if got, err = inv.Inventory(ctx); err != nil {
			apiLog.Warn().Err(err).Msg("查询沙盒安装状态失败，依赖沙盒的工具可用性未知")
		} else {
			invKnown = true
		}
	}
	// 各检索对象有没有接入（读不到的不在表里：可用性未知）
	connected := map[search.Target]bool{}
	if ss != nil {
		for _, t := range []search.Target{search.TargetWeb, search.TargetCode} {
			ok, err := ss.AnyEnabled(ctx, t)
			if err != nil {
				apiLog.Warn().Err(err).Str("target", string(t)).Msg("读取搜索服务配置失败，检索工具的可用性未知")
				continue
			}
			connected[t] = ok
		}
	}
	return func(def toolstore.Definition) *tools.Availability {
		var a tools.Availability
		target, isSearch := tools.SearchTarget(def.Name)
		_, connKnown := connected[target]
		switch {
		case def.Kind == toolstore.KindCLI:
			if !invKnown {
				return nil
			}
			a = tools.CLIAvailability(got, def.Name)
		case tools.DependsOnSandbox(def.Name) && !invKnown, isSearch && !connKnown:
			return nil
		default:
			a = tools.FunctionAvailability(got, func(t search.Target) bool { return connected[t] }, def.Name)
		}
		return &a
	}
}

// ToolCatalogAPI 是工具目录 handler 依赖的窄接口；*toolstore.Store 自动满足。
type ToolCatalogAPI interface {
	List(ctx context.Context, p toolstore.ListParams) ([]toolstore.Definition, error)
	Count(ctx context.Context, p toolstore.ListParams) (int, error)
	Get(ctx context.Context, name string) (toolstore.Definition, error)
}

// defaultToolPageSize / maxToolPageSize 约束分页 size，防超大扫描。
const (
	defaultToolPageSize = 12
	maxToolPageSize     = 100
)

// listToolsHandler 处理 GET /tools?kind=&search=&page=&size= → {tools, total}。
// kind 空 = 两套体系都要；page 缺省 = 不分页返回过滤后全量（智能体选工具器依赖此契约，
// 绝不能被默认 size 截断）；page 存在才分页，从 1 起，非法回退默认页。
func listToolsHandler(api ToolCatalogAPI, inv SandboxInventoryAPI, ws SearchServicesAPI) gin.HandlerFunc {
	return func(c *gin.Context) {
		kind := toolstore.Kind(c.Query("kind"))
		if kind != "" && kind != toolstore.KindFunction && kind != toolstore.KindCLI {
			c.JSON(http.StatusBadRequest, gin.H{"error": "非法 kind（应为 function|cli 或留空）"})
			return
		}
		params := toolstore.ListParams{Search: c.Query("search"), Kind: kind}
		// page 显式传入才分页；缺省时 Limit 留 0 → store 返回全量（供选择器）。
		if raw := c.Query("page"); raw != "" {
			page, size := parsePagination(raw, c.Query("size"), defaultToolPageSize, maxToolPageSize)
			params.Limit = size
			params.Offset = (page - 1) * size
		}
		ctx := c.Request.Context()
		total, err := api.Count(ctx, params)
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		rows, err := api.List(ctx, params)
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		availability := availabilityFunc(ctx, inv, ws)
		out := make([]gin.H, 0, len(rows))
		for _, t := range rows {
			out = append(out, toolJSON(t, availability(t)))
		}
		c.JSON(http.StatusOK, gin.H{"tools": out, "total": total})
	}
}

// agentToolList 取 agent 生效配置里与工具种类对应的名单。
func agentToolList(p agent.Agent, kind toolstore.Kind) []string {
	if kind == toolstore.KindCLI {
		return p.CliTools
	}
	return p.FunctionTools
}

// agentToolField 是工具种类对应的 agent 名单字段名。
func agentToolField(kind toolstore.Kind) string {
	if kind == toolstore.KindCLI {
		return agent.FieldCliTools
	}
	return agent.FieldFunctionTools
}

// getToolHandler 处理 GET /tools/:name → {tool, agents:[{code,name,involved}]}。
// involved 按 agent 生效名单判断（"*" = 全部），由后端权威计算。
func getToolHandler(catalog ToolCatalogAPI, cfg ConfigAPI, inv SandboxInventoryAPI, ws SearchServicesAPI) gin.HandlerFunc {
	return func(c *gin.Context) {
		name := c.Param("name")
		ctx := c.Request.Context()
		t, err := catalog.Get(ctx, name)
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err) // 无行 → 404，其余为存储故障
			return
		}
		agents, err := cfg.Agents(ctx)
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		views := make([]gin.H, 0, len(agents))
		for _, a := range agents {
			views = append(views, gin.H{
				"code": a.Code, "name": a.Name,
				"involved": allowlist.Allows(agentToolList(a, t.Kind), t.Name),
			})
		}
		c.JSON(http.StatusOK, gin.H{"tool": toolJSON(t, availabilityFunc(ctx, inv, ws)(t)), "agents": views})
	}
}

// assignToolHandler 处理 PUT /tools/:name/agents/:code {involved}：把工具装配到某 agent
// 或从其卸载，记录为该 agent 对应名单的单项勾选或取消（「全部」状态下卸载即「全部减此项」，
// 以后新增的工具仍自动装配）。工具不存在 → 404。
func assignToolHandler(catalog ToolCatalogAPI, cfg ConfigAPI, aud OpAudit) gin.HandlerFunc {
	return func(c *gin.Context) {
		involved, ok := bindInvolved(c)
		if !ok {
			return
		}
		name, code := c.Param("name"), c.Param("code")
		ctx := c.Request.Context()
		t, err := catalog.Get(ctx, name)
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err) // 无行 → 404，其余为存储故障
			return
		}
		before, err := agentOf(ctx, cfg.Agents, code)
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		after, err := cfg.SetAgentMembership(ctx, code, agentToolField(t.Kind), t.Name, involved)
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		auditAssignment(c, aud, audit.ActionToolAssign, "tool", t.Name, code, before, after, involved)
		c.JSON(http.StatusOK, gin.H{"code": code, "involved": involved})
	}
}

// toolJSON 是 tool 响应的单一序列化点（防字段漂移）。availability 为 nil 表示可用性未知。
func toolJSON(t toolstore.Definition, availability *tools.Availability) gin.H {
	return gin.H{
		"name": t.Name, "kind": string(t.Kind), "category": t.Category, "category_name": t.CategoryName,
		"description": t.Description,
		"sort_order":  t.SortOrder, "synced_at": t.SyncedAt,
		"availability": availability,
	}
}
