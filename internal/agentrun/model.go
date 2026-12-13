// Package agentrun 实现 agent_run 表持久化层：每次 Agent 运行实例对应一行。
// 状态机 pending → running → completed | error | aborted。
//
// 命名层级：
//   - task = 业务上的「任务」（用户视角的 task；来源 direct/proxy 记在所属 assignment 上）
//   - agent_run 表 = 一次执行的记录，挂 task_id：一次 run 是整个四 agent 认知循环，
//     四个 agent 共享该行（LLM / 工具调用、流量、坐实漏洞都按它归属）
package agentrun

import "time"

// Status 是 agent.status 的取值。
type Status string

// agent_run 状态机：pending → running → completed/aborted/error。
const (
	StatusPending   Status = "pending"
	StatusRunning   Status = "running"
	StatusCompleted Status = "completed"
	StatusAborted   Status = "aborted"
	StatusError     Status = "error"
)

// Run 是 agent_run 表行的 Go 表示——一次执行的状态快照。结局的原因不在这里：任务的结束原因
// 记在任务行（task.ending / ending_note），时间线终态节点按它写，出错细节记日志。
type Run struct {
	ID     string
	TaskID string // 所属 task.id
	// Seq 是 run 的序号（数据库 identity，只增不减）：同一任务里后建的 run 更大。随沙盒命令与释放
	// 发出，沙盒据此认出已被后继 run 接手的旧 run（见 sandbox.ExecRequest.RunSeq）。
	Seq    int64
	Status Status
	// Process 是跑这一轮的进程的日志名（logx.LogName()：只有一份时是 runner，同一个日志目录里有几份
	// 时依次是 runner、runner-2……）。它同时是日志文件名（logs/<Process>.log），所以从一轮 run 能找到
	// 它写在哪份日志里；pending 的 run 还没有人跑，为空。
	Process   string
	CreatedAt time.Time
	UpdatedAt time.Time
	// HeartbeatAt 是最近一次存活心跳（见 heartbeat.go 的说明：runner/heartbeat.go）。pending 的
	// run 没有人续约，取建行时刻；running 的由持有它的进程续约。
	HeartbeatAt time.Time
}

// NewParams 是 Store.Create 的入参。
// TaskID 必填（NOT NULL 外键）。
type NewParams struct {
	TaskID string
}
