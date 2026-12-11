// Package traffic 实现两张流量表的持久化层，按「流量的产生者」拆分：
//
//   - proxy_traffic（ProxyStore）：代理捕获的真实用户流量，被分析的输入，属于 host，
//     先于任何 task 存在。ingestor external 链路写入；代理捕获任务的认知循环经 list/traffic_view 读它。
//   - agent_traffic（AgentStore）：agent 在 sandbox 自产的流量，干活副产物/弹药，属于 task。
//     ingestor internal 链路写入（不触发分析，防自激震荡）；active 的 replay/list/traffic_view 工具读它。
//
// 两表唯一共同点是「长得像 HTTP 请求」——共享的持久化机制（body 截断、header 归一、
// URL 抽取）在 httputil.go，领域差异（归属、消费标记、身份戳）在各自 store。
//
// agent_traffic 的 body 大字段在 AgentStore.Append 内截断（32 KiB）；proxy_traffic 存
// raw 报文，截断发生在 proxy 捕获层。
package traffic

import (
	"encoding/json"
	"time"
)

// RetentionBatch 是留存清理的单批行数（两个流量表的 DeleteOlderThan 每次至多删这么多）。
const RetentionBatch = 5000

// ProxyTraffic 是 proxy_traffic 表行——代理捕获流量，按 host 归属。
//
// 报文以 raw 为单一 canonical 源：RequestRaw/ResponseRaw 存完整报文文本
// （request-line/status-line + 头 + body），展示直接吐、replay 从 raw 反解（http.ReadRequest）。
// 消费关系为多对多（traffic_task 关联表），
// 单条被哪些 task 消费见 ConsumedBy（GetByID 时 JOIN 装填；列表/弹药读不填）。
type ProxyTraffic struct {
	ID          int64
	Host        string // 归属轴（先于 task）
	Method      string
	URL         string // 完整 URL（scheme://host[:port]/path?query），协议在其中
	Path        string
	StatusCode  int
	RequestRaw  []byte // 完整请求报文文本（request-line + 头 + body）
	ResponseRaw []byte // 完整响应报文文本（status-line + 头 + body，body 已解压/截断）
	ContentType string // 响应 Content-Type 主类型（前端 Pretty 判定）
	RespLen     int64  // 响应体字节数（已解压/截断后），前端「长度」列
	// RequestBodyTruncatedAt / ResponseBodyTruncatedAt 是消息体被采集上限截断处：报文里的消息体只是
	// 前这么多字节；0 = 采全了。
	RequestBodyTruncatedAt  int
	ResponseBodyTruncatedAt int
	CapturedAt              time.Time
	// ConsumedBy 是消费本条流量的代理捕获 task 列表（M:N）；仅 GetByID JOIN 装填，其余读为空。
	ConsumedBy []ConsumerTask
}

// ConsumerTask 是消费某条代理流量的代理捕获 task 摘要：详情里每个消费任务一行，带这个任务
// 的跳转（任务、对话、漏洞、探索图）。ConversationID 没有对话时为空；FindingCount 决定是否
// 放「漏洞」；Source 决定对话落在哪个标签页。
type ConsumerTask struct {
	TaskID         string
	Host           string
	Status         string
	Source         string
	ConversationID string
	FindingCount   int
}

// AgentTraffic 是 agent_traffic 表行——agent 自产流量，按 task 归属。
type AgentTraffic struct {
	ID              int64
	TaskID          string
	AgentRunID      string // 产生该流量的认知轮次 agent_run.id（可空；列名 agent_run_id）
	Identity        string // 身份戳（browser_drive identity / 登录账号；CLI 为空）
	Tool            string // 工具戳（browser / curl / sqlmap…；external 为空）
	Host            string
	Method          string
	URL             string
	Path            string
	StatusCode      int
	RequestHeaders  json.RawMessage
	RequestBody     []byte
	ResponseHeaders json.RawMessage
	ResponseBody    []byte
	// RequestBodyTruncatedAt / ResponseBodyTruncatedAt 是消息体被截断处（存储上限，见 AgentStore）：
	// 存下的只是前这么多字节；0 = 存全了。由 Append 判定，调用方不填。
	RequestBodyTruncatedAt  int
	ResponseBodyTruncatedAt int
	DurationMs              int
	CreatedAt               time.Time
}

// AgentSummary 是 agent_traffic 的瘦行（traffic_list 用）：不含 body / headers，避免大 payload。
type AgentSummary struct {
	ID         int64
	TaskID     string
	AgentRunID string
	Identity   string
	Tool       string
	Host       string
	Method     string
	URL        string
	Path       string
	StatusCode int
	DurationMs int
	CreatedAt  time.Time
}

// AgentListFilter 是 AgentStore.ListByTaskFiltered 的可选过滤条件；零值不过滤。
// Path 支持 glob（'*'→SQL '%'）。时间倒序（最新优先）。
type AgentListFilter struct {
	Host      string    // 等值
	Method    string    // 等值，自动 upper-case
	Path      string    // glob，支持 '*'
	Identity  string    // 身份名等值
	Tool      string    // 发起工具等值
	StatusMin int       // 状态码下界
	StatusMax int       // 状态码上界
	Since     time.Time // 仅看此后
	Limit     int       // 调用方控制 ≤ 200
	Offset    int       // 分页
}

// ProxyListFilter 是 ProxyStore.ListByTaskFiltered 的可选过滤条件；零值不过滤。
// proxy_traffic 无 identity/tool 戳（代理捕获无身份维度），故比 AgentListFilter 少那两字段。
//
// 前端全局浏览新增维度（task 内检索不用，保持零值）：
//   - ContentType：响应 Content-Type 主类型等值（下拉 facet）
//   - Search     ：host OR url 子串通配（'*'→'%'，大小写不敏感），一个搜索框跨两列
//   - Since/Until：captured_at 闭区间（任一为零值则该端不限），驱动时间范围搜索
type ProxyListFilter struct {
	Host        string
	Method      string
	Path        string
	ContentType string
	Search      string
	StatusMin   int
	StatusMax   int
	Since       time.Time
	Until       time.Time
	Limit       int
	Offset      int
}
