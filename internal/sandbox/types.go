// Package sandbox 是 runner / api 与沙盒服务（liusha sandbox）之间的协议：请求响应类型与 HTTP 客户端。
//
// 沙盒服务端实现见 internal/sandbox/server。除 GET /healthz 外，全部接口要求
// Authorization: Bearer <sandbox.token>。
package sandbox

// ProtocolVersion 是 runner 与沙盒之间的协议版本，沙盒经盘点接口（GET /tools）报告它。沙盒镜像
// 由部署方本地构建、常常落后于主程序（见 AGENTS.md「仓库地图」），协议有不兼容的改动时这里
// 递增：runner 在任务开始时比对，不一致就以明确原因收尾，不悄悄降级。
//
//	1：引入版本号之前（沙盒不报告本字段，读到 0 同样视为不一致）
//	2：/exec 与释放都必须带 run 的 ID 与序号（run_seq），沙盒按序号给每个任务立栅栏
//	3：发往目标的流量从沙盒出去：CONNECT 以 run 的名义打通到目标的隧道（过 run 栅栏），任务释放时
//	   一并断开；任务文件经沙盒的文件接口读写（/files/*，api 不再直接碰工作区的盘）；盘点接口报告
//	   这台沙盒的工作区根、对外监听段与回连地址
const ProtocolVersion = 3

// Run 是以 run 的名义访问沙盒时带的身份（与 ExecRequest、ReleaseRequest 里的同名字段同一含义）：
// AssignmentID 与 TaskID 定位任务目录（run 栅栏落在那里），RunSeq 供栅栏判定先后。
type Run struct {
	AssignmentID string
	TaskID       string
	AgentRunID   string
	RunSeq       int64
}

// 隧道请求（CONNECT <目标 host:port>）以这几个请求头带 run 的身份，全部必填；令牌照常放在
// Authorization。沙盒在自己的网络里连目标：连上回 200、之后的字节双向原样转发；连不上回 502；
// run 比任务的栅栏旧回 409。
const (
	HeaderAssignmentID = "Liusha-Assignment-Id"
	HeaderTaskID       = "Liusha-Task-Id"
	HeaderAgentRunID   = "Liusha-Agent-Run-Id"
	HeaderRunSeq       = "Liusha-Run-Seq"
)

// TrafficIngestPath 是 runner 接收沙盒浏览器回灌流量的路由（反方向的协议：沙盒带令牌调用
// runner）。runner 注册它，沙盒以 runner.url 加它拼出回灌地址。
const TrafficIngestPath = "/internal/v1/traffic/ingest"

// 两端各有的请求体上限，写在协议里让两端用同一个数。沙盒端口与令牌靠部署不对外暴露，这里是
// 第二道防线：令牌一旦泄露，没有上限的入口会让进程把任意大的请求体缓冲进内存。合法请求远小于
// 它们，所以不改变协议对合法请求的语义，不算需要递增 ProtocolVersion 的不兼容改动。
const (
	// MaxIngestBody 是一条回灌流量的请求体上限（含 base64 的请求 / 响应体）：沙盒的本机接口在
	// 转发前拦，runner 的回灌入口在接收时也拦——接收端是独立入口，不靠转发端替它守。
	MaxIngestBody = 32 << 20
	// MaxExecBody 是一次命令请求的请求体上限。命令文本出自模型的一条消息，受消息的硬上限
	// 约束（十万字节），这里留出一个数量级的余量。
	MaxExecBody = 1 << 20
)

// ExecRequest 是 POST /exec 的请求体。
//
// 字段语义：
//   - AssignmentID：批次 ID，工作区一级目录（<workspace>/<AssignmentID>/<TaskID>/）；必填
//   - TaskID：任务 ID，工作区二级目录，也是进程归属与按任务释放的单位；必填
//   - AgentRunID：本次 run 的 ID，注入命令环境（LIUSHA_AGENT_RUN_ID）：命令产生的回灌流量据此
//     归属到 run；不参与目录分层；必填
//   - RunSeq：本次 run 的序号，任务的 run 栅栏据此判定先后（见字段说明）；必填（>0）
//   - Command：sh -c 解析的完整命令（支持管道 / 重定向 / $env）
//   - TimeoutSeconds：本次命令硬超时（秒），超时连同进程组一起被杀
//   - Tag：运维标签（如 "sqlmap-l5"），仅用于日志 / 诊断，不影响执行
//   - SaveOutputOverBytes：落盘阈值，见字段说明
type ExecRequest struct {
	AssignmentID string `json:"assignment_id"`
	TaskID       string `json:"task_id"`
	AgentRunID   string `json:"agent_run_id"`
	// RunSeq 是 run 的序号（agent_run.seq，数据库序列给出，严格递增）：同一任务的后继 run 一定比
	// 前一个大。沙盒在任务目录里记着见过的最大序号（run 栅栏）：比它小的 run 已被更新的 run 接手，
	// 命令以 409 拒绝、不启动；比它大的先推进栅栏再执行。
	RunSeq         int64  `json:"run_seq"`
	Command        string `json:"command"`
	TimeoutSeconds int    `json:"timeout_seconds"`
	Tag            string `json:"tag,omitempty"`
	// SaveOutputOverBytes 是落盘阈值：stdout 与 stderr 合计超过这个字节数时，两个流的完整内容落盘到
	// 任务工作区的 console/ 目录，路径随响应给出——调用方只把输出的一段交给模型，被省掉的部分
	// 由此留档，命令可以分段读它。输出本身照常返回，沙盒不按它裁剪；它应当远小于沙盒的响应上限
	// （否则超过上限的那部分开头不在文件里）。0 = 从不落盘。
	SaveOutputOverBytes int `json:"save_output_over_bytes,omitempty"`
}

// ExecResult 是 POST /exec 的响应体。
//
// stdout / stderr 原样返回，沙盒不按调用方的需要裁剪（上下文的管理贴近调用方）；只有输出大到
// 异常、超过沙盒的响应上限时才只带末尾。完整字节数随响应给出；StdoutFile / StderrFile 是完整
// 输出的落盘路径（交给 agent 的形式），只在请求带了落盘阈值、输出合计确实超过它、且这个流有
// 内容时才有。
type ExecResult struct {
	ExitCode int    `json:"exit_code"`
	Stdout   string `json:"stdout"`
	Stderr   string `json:"stderr"`
	// StdoutBytes / StderrBytes 是两个流的完整字节数。
	StdoutBytes int64 `json:"stdout_bytes"`
	StderrBytes int64 `json:"stderr_bytes"`
	// StdoutFile / StderrFile 是完整输出的落盘路径；没有落盘时为空。
	StdoutFile string       `json:"stdout_file,omitempty"`
	StderrFile string       `json:"stderr_file,omitempty"`
	TimedOut   bool         `json:"timed_out"`
	Files      []Attachment `json:"files,omitempty"`
	Warnings   []string     `json:"warnings,omitempty"`
}

// Attachment 是命令产物（写到 $OUTPUT_DIR 的文件）的 base64 编码。
// 只含文件名不含沙盒内路径——沙盒内路径对调用方和 LLM 无意义。
type Attachment struct {
	Name string `json:"name"`
	B64  string `json:"b64"`
}

// Inventory 是 GET /tools 的响应：沙盒实际具备的执行能力。
type Inventory struct {
	// ProtocolVersion 是沙盒实现的协议版本（见 ProtocolVersion 常量）；旧版沙盒不报告，读到 0。
	ProtocolVersion int `json:"protocol_version"`
	// Tools 是工具清单中每个 CLI 工具是否已安装（在沙盒的 PATH 中可执行）。
	Tools map[string]bool `json:"tools"`
	// Browser 是浏览器能力（browser_drive 依赖）。
	Browser BrowserStatus `json:"browser"`
	// WorkspaceDir 是这台沙盒的工作区根（交给 agent 的形式，见 AgentPath）：任务文件在命令里的绝对
	// 路径 = 它 + 相对路径（附件清单据此写出 agent 可读的路径）。
	WorkspaceDir string `json:"workspace_dir"`
	// Listener 是这台沙盒的对外可达性：反弹 shell、代理、payload 托管绑哪段端口，目标回连哪个地址。
	Listener Listener `json:"listener"`
}

// Listener 是一台沙盒的对外可达性契约（配置 sandbox.listener_ports 与 sandbox.callback_host）。
type Listener struct {
	// Ports 是对外监听段（"起-止"，含两端）；空 = 不提供对外监听。
	Ports string `json:"ports,omitempty"`
	// CallbackHost 是目标回连这台沙盒的地址（配置的，或沙盒探测到的本机默认路由源地址）。
	CallbackHost string `json:"callback_host,omitempty"`
}

// BrowserStatus 是浏览器能力的探测结果。
type BrowserStatus struct {
	Installed bool `json:"installed"`
	// Detail 在未安装时说明缺什么。
	Detail string `json:"detail,omitempty"`
}

// ReleaseRequest 是 POST /tasks/{id}/release 的请求体，三个字段都必填。释放结束任务的进程、浏览器
// 会话与隧道。
//
// 释放以 run 的名义发出：RunSeq 比任务的 run 栅栏小（任务已被更新的 run 接手）时不结束任何
// 东西，响应的 HandedOverTo 写明接手的 run；否则照常释放，比栅栏大时先把栅栏推到它（它没执行
// 过命令就收尾，此后更早的 run 的命令照样被拒绝）。AssignmentID 定位任务目录——栅栏落在那里。
type ReleaseRequest struct {
	AssignmentID string `json:"assignment_id"`
	AgentRunID   string `json:"agent_run_id"`
	RunSeq       int64  `json:"run_seq"`
}

// ReleaseResult 是 POST /tasks/{id}/release 的响应：本次释放清理掉的资源数。
type ReleaseResult struct {
	Processes int `json:"processes"` // 结束的进程数
	Browsers  int `json:"browsers"`  // 关闭的浏览器会话数
	Tunnels   int `json:"tunnels"`   // 断开的隧道数
	// HandedOverTo 非空表示释放没有执行：任务已由这个 run 接手，资源归它。
	HandedOverTo string `json:"handed_over_to,omitempty"`
}
