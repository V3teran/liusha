package registry

// FunctionToolCategory 是内置函数工具的功能域分类（展示分组用）。
type FunctionToolCategory string

// 工具目录分类（智能体页工具装配、工具页分组展示用）。
const (
	CatCredentials FunctionToolCategory = "credentials"
	CatCorpus      FunctionToolCategory = "corpus"
	CatWeb         FunctionToolCategory = "web"
	CatTraffic     FunctionToolCategory = "traffic"
	CatInvocations FunctionToolCategory = "invocations"
	CatSandbox     FunctionToolCategory = "sandbox"
	CatSkill       FunctionToolCategory = "skill"
	CatExplore     FunctionToolCategory = "explore"
	CatControl     FunctionToolCategory = "control"
	CatWorkgroup   FunctionToolCategory = "workgroup"
)

// Name 返回分类的中文显示名（工具目录同步入库，工具页 / 智能体页据此展示）。
func (c FunctionToolCategory) Name() string {
	switch c {
	case CatCredentials:
		return "凭证共享"
	case CatCorpus:
		return "知识库"
	case CatWeb:
		return "公开资料"
	case CatTraffic:
		return "流量分析"
	case CatInvocations:
		return "调用记录"
	case CatSandbox:
		return "沙箱执行"
	case CatSkill:
		return "技能手册"
	case CatExplore:
		return "探索图"
	case CatControl:
		return "流程控制"
	case CatWorkgroup:
		return "工作群"
	}
	return string(c)
}

// FunctionToolMeta 是一个内置函数工具的展示元数据。
type FunctionToolMeta struct {
	Name        string
	Category    FunctionToolCategory
	Description string
}

// FunctionToolCatalog 是全部内置函数工具的声明式清单（供工具目录入库同步）。
// 名字集合须与 tools.BuildTools 实际注册集严格双向一致（catalog_test 防漂移）；
// evaluator 包内注册的 repro_replay、各角色包内自建的图工具与 coordinator 装配的工作群工具
// （group_say / group_ask）也在册。
var FunctionToolCatalog = []FunctionToolMeta{
	{"credential_read", CatCredentials, "读取本 host 预录入的真实身份（cookie/token/body 字段），可直接拼请求做重放/越权测试。"},
	{"credential_write", CatCredentials, "把刚拿到的活凭证录入本 host 凭证池，供同 task 下其他执行者共享复用。"},
	{"corpus_search", CatCorpus, "检索跨任务长期知识库：以往任务沉淀与人工编写的方法、经验与教训，按相关度过滤。"},
	{"web_search", CatWeb, "检索公开网页：返回与查询相关的网页（标题、地址、摘要），可翻页。经本页接入的搜索服务按顺序检索，前一个不可用时自动换下一个；没有接入搜索服务时不可用。"},
	{"code_search", CatWeb, "检索 GitHub 上的公开代码：按文件内容匹配，返回仓库、路径、命中的代码片段与原文地址，可翻页。需在本页接入 GitHub 并填写令牌。"},
	{"web_fetch", CatWeb, "取回公开网页的正文：网页转成 Markdown、长网页分段读或按词定位。只取公开网络，不取内网与本机地址，也不取任务的目标主机。"},
	{"traffic_list", CatTraffic, "列出本次任务范围内的历史 HTTP 流量摘要，可按 method/path/status 等过滤。"},
	{"traffic_view", CatTraffic, "取单条历史流量的完整 raw HTTP 请求+响应（headers/body 全量）。"},
	{"invocation_read", CatInvocations, "读本任务里别的动作、别的智能体做过的工具调用的完整输出：按图节点列出它背后的调用，按编号读、按词定位，不必重做。只读得到读的一方自己也能用的工具的调用。"},
	{"http_request", CatTraffic, "发完整 HTTP 请求（自动注入凭证库身份、保留会话 cookie、抓流落库），漏洞复现配方的采集前端。"},
	{"command_run", CatSandbox, "在沙箱内执行完整 shell 命令（管道/重定向/环境变量），跑外部 CLI 工具。"},
	{"browser_drive", CatSandbox, "用真实 chromium 浏览器操作目标页面（登录/点击/读 DOM/跑 JS），复用登录态。"},
	{"skill_read", CatSkill, "拉取一个 skill 的完整手册正文（可用名单见 system prompt 的技能索引段）。"},
	{"repro_replay", CatExplore, "重放复现配方取得机器证据（评估者专用，绑定当前假设）。"},
	{"graph_read", CatExplore, "深挖探索图当前状态（节点/边/依赖细节；规划者规划、监察者核对依据用）。"},
	{"progress_evaluate", CatExplore, "汇总任务进展：动作按状态计数、完成率与已坐实的结果数（planner 规划用）。"},
	{"task_survey", CatExplore, "获取任务全局状态快照（monitor 监察用）。"},
	{"decision_publish", CatExplore, "发布监察决策：否决动作 reject_action（带 action_id；用户指派的动作不可否决）或请求重规划 request_replan（monitor 专用）。"},
	{"group_say", CatWorkgroup, "在工作群里公开发言：说明一件群主或别的成员现在就该知道的事、提出不同意见、提醒需要人留意的情况。四个工作智能体都能用；点到的成员会看到，不触发他们行动。"},
	{"group_ask", CatWorkgroup, "在群里求答并等待回应：点到的成员会各自回应，群主也可以直接回复，回应交回后接着做（执行者专用）。"},
}
