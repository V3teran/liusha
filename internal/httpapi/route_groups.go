package httpapi

import "github.com/gin-gonic/gin"

// uuidID 校验 UUID 主键族路由（tasks / schedules / conversations / findings）的 :id 段。
// traffic 与 llm 调用记录的 :id 是 bigint 自增键，由各自 handler 解析。
var uuidID = requireUUIDParam("id")

// registerVersionRoute 注册程序版本路由（控制台侧栏显示的版本号）。不依赖任何存储。
func registerVersionRoute(r gin.IRouter, d Deps) {
	r.GET("/version", versionHandler(d.Version))
}

// registerCredentialsRoutes 注册凭证库路由（资源式；host 段经 CanonicalHost 归一）。
// 静态子路由先于参数路由注册，避免 gin 树冲突。
func registerCredentialsRoutes(r gin.IRouter, d Deps) {
	if d.Credentials == nil {
		return
	}
	r.GET("/credentials", listCredentialsHandler(d.Credentials, d.TaskStatus))
	r.PUT("/credentials/:host/usernames", upsertCredentialIdentityHandler(d.Credentials, d.CredentialAudit))
	r.DELETE("/credentials/:host/usernames/:username", deleteCredentialIdentityHandler(d.Credentials, d.CredentialAudit))
}

// registerWorkspaceRoutes 注册任务工作区的文件路由。
func registerWorkspaceRoutes(r gin.IRouter, d Deps) {
	if d.Workspaces == nil {
		return
	}
	r.GET("/workspaces/tree", getWorkspaceTreeHandler(d.Workspaces, d.WorkspaceLabels))
	r.GET("/workspaces/raw", getWorkspaceRawHandler(d.Workspaces))
	r.GET("/workspaces/content", getWorkspaceFileHandler(d.Workspaces))
	r.PUT("/workspaces/content", putWorkspaceFileHandler(d.Workspaces, d.OpAudit, d.WorkspaceLabels))
	r.POST("/workspaces/content", postWorkspaceFileHandler(d.Workspaces, d.OpAudit, d.WorkspaceLabels))
	r.DELETE("/workspaces", deleteWorkspacePathHandler(d.Workspaces, d.OpAudit, d.WorkspaceLabels))
}

// registerFindingsRoutes 注册漏洞管理路由
func registerFindingsRoutes(r gin.IRouter, d Deps) {
	if d.Findings == nil {
		return
	}
	// 静态子路由须先于 :id 类路由注册避免冲突
	r.GET("/findings", listFindingsHandler(d.Findings))
	r.GET("/findings/stat", findingStatHandler(d.Findings))
	r.GET("/findings/tasks", findingTaskFacetsHandler(d.Findings))
	r.GET("/findings/classes", findingClassFacetsHandler(d.Findings))
	r.GET("/findings/:id", uuidID, getFindingHandler(d.Findings))
	r.PATCH("/findings/:id/status", uuidID, updateFindingStatusHandler(d.Findings, d.OpAudit))
}

// registerModelCallRoutes 注册模型调用记录路由
func registerModelCallRoutes(r gin.IRouter, d Deps) {
	if d.ModelCalls == nil {
		return
	}
	// 注意：更具体的路由必须在通配路由之前注册
	// 静态子路由先于参数路由注册，避免 gin 树冲突：stat / facets 是列表的两个侧面，:id 取单条。
	r.GET("/model-calls", listModelCallsHandler(d.ModelCalls))
	r.GET("/model-calls/stat", modelCallStatHandler(d.ModelCalls))
	r.GET("/model-calls/facets", modelCallFacetsHandler(d.ModelCalls))
	r.GET("/model-calls/:id", getModelCallHandler(d.ModelCalls))
}

// registerAgentConfigRoutes 注册 agent 配置路由
func registerAgentConfigRoutes(r gin.IRouter, d Deps) {
	if d.ConfigStore == nil {
		return
	}
	// 四个固定角色以 code 寻址：只读、自定义与恢复出厂，不增删。
	r.GET("/agents", listAgentsHandler(d.ConfigStore))
	r.GET("/agents/:code", getAgentHandler(d.ConfigStore))
	r.PATCH("/agents/:code", patchAgentHandler(d.ConfigStore, d.OpAudit))
	r.DELETE("/agents/:code/overrides", resetAgentHandler(d.ConfigStore, d.OpAudit))
	r.DELETE("/agents/:code/overrides/:field", resetAgentHandler(d.ConfigStore, d.OpAudit))
}

// registerScenarioRoutes 注册场景路由
func registerScenarioRoutes(r gin.IRouter, d Deps) {
	if d.ScenarioStore == nil {
		return
	}
	r.GET("/scenarios", listScenariosHandler(d.ScenarioStore))
	r.POST("/scenarios", createScenarioHandler(d.ScenarioStore, d.OpAudit))
	r.GET("/scenarios/:code", getScenarioHandler(d.ScenarioStore))
	r.PATCH("/scenarios/:code", patchScenarioHandler(d.ScenarioStore, d.OpAudit))
	r.DELETE("/scenarios/:code", deleteScenarioHandler(d.ScenarioStore, d.OpAudit))
	r.POST("/scenarios/:code/restore", restoreScenarioHandler(d.ScenarioStore, d.OpAudit))
	r.DELETE("/scenarios/:code/overrides", resetScenarioHandler(d.ScenarioStore, d.OpAudit))
	r.DELETE("/scenarios/:code/overrides/:field", resetScenarioHandler(d.ScenarioStore, d.OpAudit))
}

// registerSkillRoutes 注册技能/知识库路由
func registerSkillRoutes(r gin.IRouter, d Deps) {
	if d.SkillStore == nil {
		return
	}
	// 内置技能：自定义与恢复出厂；自建技能：增删改。
	r.GET("/skills", listSkillsHandler(d.SkillStore))
	r.POST("/skills", createSkillHandler(d.SkillStore, d.OpAudit))
	r.GET("/skills/:code", getSkillHandler(d.SkillStore))
	r.PATCH("/skills/:code", patchSkillHandler(d.SkillStore, d.OpAudit))
	r.DELETE("/skills/:code", deleteSkillHandler(d.SkillStore, d.OpAudit))
	r.POST("/skills/:code/restore", restoreSkillHandler(d.SkillStore, d.OpAudit))
	r.DELETE("/skills/:code/overrides", resetSkillHandler(d.SkillStore, d.OpAudit))
	r.DELETE("/skills/:code/overrides/:field", resetSkillHandler(d.SkillStore, d.OpAudit))
	r.PUT("/skills/:code/agents/:agentCode", assignSkillHandler(d.SkillStore, d.OpAudit))
}

// registerExplorationGraphRoutes 注册探索图路由：探索图属于任务，挂在任务之下。
func registerExplorationGraphRoutes(r gin.IRouter, d Deps) {
	if d.ExplorationGraph == nil || d.TaskReader == nil {
		return
	}
	r.GET("/tasks/:id/exploration/graph", uuidID, getTaskGraphHandler(d.TaskReader, d.ExplorationGraph))
	r.GET("/tasks/:id/exploration/verifications", uuidID, getTaskVerificationsHandler(d.TaskReader, d.ExplorationGraph))
	r.GET("/tasks/:id/exploration/settlement", uuidID, getTaskSettlementHandler(d.TaskReader, d.ExplorationGraph))
}

// registerTasksRoutes 注册任务模块路由（前端 /tasks 页）。
func registerTasksRoutes(r gin.IRouter, d Deps) {
	if d.Tasks != nil {
		r.GET("/tasks", listTasksHandler(d.Tasks))
		r.GET("/tasks/:id", uuidID, getTaskHandler(d.Tasks))
		r.GET("/tasks/:id/endings", uuidID, getTaskEndingsHandler(d.Tasks))
	}
	if d.TaskDispatch != nil {
		r.POST("/tasks", createTasksHandler(d.TaskDispatch, d.OpAudit))
	}
	if d.LiveRuns != nil && d.TaskReader != nil {
		r.GET("/tasks/:id/run", uuidID, getTaskRunHandler(d.TaskReader, d.LiveRuns))
	}
	if d.TaskControl != nil {
		r.POST("/tasks/:id/control", uuidID, taskControlHandler(d.TaskControl, d.OpAudit))
	}
	if d.TaskSteering != nil {
		if d.Tasks != nil {
			r.PATCH("/tasks/:id", uuidID, patchTaskHandler(d.TaskSteering, d.Tasks, d.OpAudit))
		}
		r.POST("/tasks/:id/actions", uuidID, assignActionHandler(d.TaskSteering, d.OpAudit))
		r.POST("/tasks/:id/actions/:action_id/reject", uuidID, requireUUIDParam("action_id"), rejectActionHandler(d.TaskSteering, d.OpAudit))
	}
	if d.Schedules != nil {
		r.GET("/schedules", listSchedulesHandler(d.Schedules))
		r.PATCH("/schedules/:id", uuidID, patchScheduleHandler(d.Schedules, d.OpAudit))
		r.DELETE("/schedules/:id", uuidID, deleteScheduleHandler(d.Schedules, d.OpAudit))
	}
}

// registerProxyRoutes 注册代理接入路由（控制台「代理接入」）。
func registerProxyRoutes(r gin.IRouter, d Deps) {
	if d.Proxy == nil {
		return
	}
	r.GET("/proxy", getProxyStatusHandler(d.Proxy))
	r.GET("/proxy/ca.crt", getProxyCAHandler(d.Proxy))
}

// registerAuditRoutes 注册审计事件查看路由（前端 /audit 页，audit_log 的唯一读取入口）。
func registerAuditRoutes(r gin.IRouter, d Deps) {
	if d.AuditReader == nil {
		return
	}
	r.GET("/audit", listAuditHandler(d.AuditReader))
}

// registerLogsRoutes 注册日志查看路由（前端 /logs 页）。
func registerLogsRoutes(r gin.IRouter, d Deps) {
	if d.Logs == nil {
		return
	}
	// 静态子路由先注册（全站惯例）
	r.GET("/logs/processes", logProcessesHandler(d.Logs))
	r.GET("/logs", readLogsHandler(d.Logs))
}

// registerTrafficRoutes 注册代理流量路由
func registerTrafficRoutes(r gin.IRouter, d Deps) {
	if d.Traffic == nil {
		return
	}
	// 代理捕获流量只读浏览（前端流量模块）
	// 静态段（/hosts、/content-types）须先于 /traffic/:id 注册避免冲突
	r.GET("/traffic", listTrafficHandler(d.Traffic))
	r.GET("/traffic/content-types", trafficContentTypesHandler(d.Traffic))
	r.GET("/traffic/:id", trafficDetailHandler(d.Traffic))
}

// registerToolCatalogRoutes 注册工具目录路由
func registerToolCatalogRoutes(r gin.IRouter, d Deps) {
	if d.ToolCatalog == nil || d.ConfigStore == nil {
		return
	}
	// 工具目录（只读检索）+ 工具↔智能体装配（读写下沉后端，单一权威）
	r.GET("/tools", listToolsHandler(d.ToolCatalog, d.SandboxInventory, d.SearchServices))
	r.GET("/tools/:name", getToolHandler(d.ToolCatalog, d.ConfigStore, d.SandboxInventory, d.SearchServices))
	r.PUT("/tools/:name/agents/:code", assignToolHandler(d.ToolCatalog, d.ConfigStore, d.OpAudit))
}

// registerModelsRoutes 注册 LLM 模型配置路由
func registerModelsRoutes(r gin.IRouter, d Deps) {
	if d.Models == nil {
		return
	}

	// Provider CRUD
	r.GET("/models/providers", listProvidersHandler(d.Models))
	r.GET("/models/providers/:code", getProviderHandler(d.Models))

	// 写操作成功后都落操作审计（密钥换了、带密钥的请求被指到别的地址，事后要查得到是谁做的）。
	// 保存路径必须能加密明文 API Key 才开
	if d.KeyEncrypter != nil {
		r.POST("/models/providers", createProviderHandler(d.Models, d.KeyEncrypter, d.AccountPeers, d.OpAudit))
		r.PUT("/models/providers/:code", updateProviderHandler(d.Models, d.KeyEncrypter, d.AccountPeers, d.OpAudit))
	}

	r.DELETE("/models/providers/:code", deleteProviderHandler(d.Models, d.OpAudit))

	// 模型池（角色 → 有序成员）：整份读写，行内不提供逐条增删——顺位是一份完整次序
	r.GET("/models/pools", listPoolsHandler(d.Models))
	r.PUT("/models/pools/:role", savePoolHandler(d.Models, d.OpAudit))
	r.DELETE("/models/pools/:role", clearPoolHandler(d.Models, d.OpAudit))

	// 检索模型配置（单行；保存路径同样必须能加密明文密钥才开）
	r.GET("/models/retrieval", getRetrievalHandler(d.Models))
	// 只清密钥，地址与模型名保留：所以是 key 这个子资源，不是整个检索模型配置
	r.DELETE("/models/retrieval/key", clearRetrievalKeyHandler(d.Models, d.OpAudit))
	if d.KeyEncrypter != nil {
		r.PUT("/models/retrieval", saveRetrievalHandler(d.Models, d.KeyEncrypter, d.RetrievalModelIndex, d.OpAudit))
	}

	// provider 实测（不落库）：测试连接、拉取模型列表
	if d.ProviderProber != nil {
		r.POST("/models/providers/diagnose", diagnoseProviderHandler(d.ProviderProber))
		r.POST("/models/providers/models", listProviderModelsHandler(d.ProviderProber))
	}
	if d.RetrievalDiagnoser != nil {
		r.POST("/models/retrieval/diagnose", diagnoseRetrievalHandler(d.Models, d.RetrievalDiagnoser))
	}
}

// registerSettingsRoutes 注册系统配置路由
func registerSettingsRoutes(r gin.IRouter, d Deps) {
	if d.Settings == nil {
		return
	}
	// 路由段即分组取值：compaction / runtime / proxy_filter。
	r.GET("/settings/:group", getSettingsHandler(d.Settings))
	r.PATCH("/settings/:group", patchSettingsHandler(d.Settings, d.OpAudit))
	r.DELETE("/settings/:group/overrides", resetSettingsHandler(d.Settings, d.OpAudit))
	r.DELETE("/settings/:group/overrides/:field", resetSettingsHandler(d.Settings, d.OpAudit))
}

// registerConversationStartRoutes 注册会话发起路由（首条消息）
func registerConversationStartRoutes(r gin.IRouter, d Deps) {
	if d.ConversationStarter == nil {
		return
	}
	// 发起一个会话（首条消息）；之后的消息走 POST /conversations/:id/messages
	r.POST("/conversations", startConversationHandler(d.ConversationStarter))
}

// registerConversationRoutes 注册会话管理路由
func registerConversationRoutes(r gin.IRouter, d Deps) {
	if d.Conversations == nil {
		return
	}

	r.GET("/conversations", listConversationsHandler(d.Conversations))
	if d.AssistantModels != nil {
		// 可选的模型不属于某一份会话，挂在集合这一级。静态段先于 :id 族注册，避免 gin 路由树冲突。
		r.GET("/conversations/assistant-models", assistantModelOptionsHandler(d.AssistantModels))
	}
	r.GET("/conversations/:id", uuidID, getConversationHandler(d.Conversations))
	r.GET("/conversations/:id/messages", uuidID, messagesHandler(d.Conversations))
	registerDiscussionRoutes(r, d)
	if d.Workgroups != nil {
		r.GET("/conversations/:id/workgroup", uuidID, workgroupHandler(d.Workgroups, d.ConfigStore))
		r.GET("/conversations/:id/announcement/history", uuidID, announcementHistoryHandler(d.Workgroups))
		change := changeAnnouncementHandler(d.Workgroups, d.ConversationPublisher, d.OpAudit)
		r.PUT("/conversations/:id/announcement", uuidID, change)
		r.DELETE("/conversations/:id/announcement", uuidID, change)
	}

	if d.FollowUp != nil {
		r.POST("/conversations/:id/messages", uuidID, followUpHandler(d.FollowUp))
	}

	// 附件上传：静态段先于 :id 族注册避免 gin 树冲突。会话存在走 :id 形态，
	// 新会话尚未创建走 /attachments（conversation_id 留空落 pending 暂存）。
	if d.Attachments != nil && d.AttachmentContext != nil && d.AttachmentMaxBytes > 0 {
		r.POST("/attachments", uploadAttachmentHandler(d.Attachments, d.AttachmentContext, d.AttachmentMaxBytes,
			func(c *gin.Context) string { return c.PostForm("conversation_id") }))
		r.POST("/conversations/:id/attachments", uuidID, uploadAttachmentHandler(d.Attachments, d.AttachmentContext, d.AttachmentMaxBytes,
			func(c *gin.Context) string { return c.Param("id") }))
	}

	if d.Deleter != nil {
		r.DELETE("/conversations/:id", uuidID, deleteConversationHandler(d.Deleter, d.OpAudit))
	}

	if d.Renamer != nil {
		r.PATCH("/conversations/:id", uuidID, renameConversationHandler(d.Renamer))
	}

	if d.AssistantModels != nil {
		r.PUT("/conversations/:id/assistant-model", uuidID, setAssistantModelHandler(d.AssistantModels, d.OpAudit))
	}

	if d.EventStream != nil {
		r.GET("/conversations/:id/stream", uuidID, streamHandler(d.Conversations, d.EventStream))
	}
}

// registerUsageRoutes 注册任务用量路由：用量属于任务，挂在任务之下。
func registerUsageRoutes(r gin.IRouter, d Deps) {
	if d.TaskReader == nil || d.UsageLLM == nil || d.UsageTools == nil {
		return
	}
	r.GET("/tasks/:id/usage", uuidID, getTaskUsageHandler(d.TaskReader, d.UsageLLM, d.UsageTools))
}

// registerAuthRoutes 注册登录认证路由（/auth 系列）。
// Auth 为 nil 时整组不注册；RequireAuth 同时 fail-closed，除白名单外全部 401。
// 限流器随路由组创建，进程生命周期内共享（内存态，见 login_limiter.go）。
func registerAuthRoutes(r gin.IRouter, d Deps) {
	if d.Auth == nil {
		return
	}
	limiter := newLoginLimiter()
	r.POST("/auth/login", loginHandler(d.Auth, d.AuthAudit, limiter, d.CookieSecure))
	r.POST("/auth/logout", logoutHandler(d.Auth, d.AuthAudit, d.CookieSecure))
	r.GET("/auth/me", meHandler())
	r.POST("/auth/password", changePasswordHandler(d.Auth, d.AuthAudit, d.CookieSecure))
}
