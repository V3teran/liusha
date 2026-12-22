// Package task 实现任务（task 表）的 model + store。
//
// 业务定位：任务是一个目标的测试，探索图、漏洞、运行、LLM / 工具调用都按 task_id 挂在它名下；
// 对话是人与任务交互的通道，一个任务至多一个对话（对话删除后任务仍在）。
//   - 任务目标（goal）是智能体看到的目标全文，与探索图根目标的描述同事务写入；
//     target_host 是目标的派生列（目标里第一个 http(s) 目标的主机），随目标一同写入。
//
// 粒度与归属：
//   - 每批流量/每次下发产一个独立 task，同 host 可多个。「是否在监控」从 proxy_traffic 派生。
//   - 附属表（agent_run/finding/...）直接以 task_id 外键挂 task.id。
//
// 状态机：active → completed（自然跑完）| aborted（用户停/取消/错误/恢复重投达上限）。
// FollowUp 可 Reopen 终态 task 续跑（累计停顿进 paused_ms）。
package task

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// Status 表示 task 的生命周期状态。
type Status string

// Task 状态机：active（进行中）→ completed（planner run 自然跑完）
// 或 aborted（用户停止 / run 超时 / 执行出错 / 运行恢复器重投达上限 / 代理任务无流量可领）。
// runner 停机中断不是终态：任务保持 active，由运行恢复器以新 run 续跑。暂停是 active 的
// 子状态（paused 标记），不改 status。
const (
	StatusActive    Status = "active"
	StatusCompleted Status = "completed" // planner run 自然跑完的终态
	StatusAborted   Status = "aborted"   // 外部终止或无法继续的终态（见上）
)

// Ending 是任务因何结束：状态驱动流程，结束原因说明结局——同是 completed，规划收敛与动作预算
// 用尽是两种结局，前者是规划者交代完了，后者是被迫停下、账上可能还剩东西（见
// explorationgraph.Settlement）。进行中为空。
type Ending string

// 结束原因。前两种落 completed，其余落 aborted（库约束 ck_task_ending）。
const (
	EndingConverged Ending = "converged" // 规划收敛：规划者收尾（经复核）、余下的工作落定；结束说明是收尾的理由
	EndingBudget    Ending = "budget"    // 动作预算用尽
	EndingTimeout   Ending = "timeout"   // 运行超时
	EndingStopped   Ending = "stopped"   // 人停止
	EndingFailed    Ending = "failed"    // 执行出错，或无法开始
	EndingRetries   Ending = "retries"   // 中断次数达上限，不再自动恢复
)

// Status 是这一类结局落的任务状态。
func (e Ending) Status() Status {
	switch e {
	case EndingConverged, EndingBudget:
		return StatusCompleted
	case EndingTimeout, EndingStopped, EndingFailed, EndingRetries:
		return StatusAborted
	}
	return ""
}

// Task 是 task 表行的 Go 表示。
//
// Goal：任务目标（见包注释），可在运行中调整。
// TargetHost：目标的派生列，可空。
// PausedMs：续接前的历次停顿累计 ms（结束到再次续接之间的等待），Elapsed 扣除它。
type Task struct {
	Paused       bool
	ID           string
	AssignmentID string // 所属 assignment（NOT NULL 强外键，一切 task 皆属某 assignment）
	Goal         string
	TargetHost   string
	Status       Status
	PausedMs     int64
	CreatedAt    time.Time
	EndedAt      *time.Time
	Ending       Ending    // 结束原因（见 Ending）；进行中为空
	EndingNote   string    // 结束原因的说明（给人看的细节）；进行中为空
	Scenario     *Scenario // 建任务时的场景快照（nil = 无场景）；建后不改
	// Sandbox 是任务所属的沙盒（配置 sandboxes 里的名字）：建立时挑定，此后不变——命令、浏览器、
	// 发往目标的流量与任务文件都只在这一台上；那台不在了不迁移。
	Sandbox string
}

// Scenario 是建任务时冻结到任务行的场景（code + 当时的名称与正文）：每个 run 都读它，
// 场景之后被改、停用、删除都不影响本任务。
type Scenario struct {
	Code string
	Name string
	Body string
}

// Elapsed 返回任务的耗时：发起到结束（进行中算到 now）的墙钟，扣除续接前的停顿。
func (t Task) Elapsed(now time.Time) time.Duration {
	end := now
	if t.EndedAt != nil {
		end = *t.EndedAt
	}
	d := end.Sub(t.CreatedAt) - time.Duration(t.PausedMs)*time.Millisecond
	if d < 0 {
		return 0
	}
	return d
}

// NewParams 是 Store.Create 的入参：AssignmentID 必填（一切 task 皆属某 assignment），
// Goal 必填；Scenario 可空（无场景）。
type NewParams struct {
	// ID 是预先分配的任务 ID（可空，空则由库生成）：要在任务入库之前把东西落在任务名下
	// （附件搬进任务的 inbox）的调用方先定 ID，任务一建出来目标就是完整的。
	ID           string
	AssignmentID string
	Goal         string
	Scenario     *Scenario
	// Sandbox 是任务所属的沙盒，必填（下发方经 Store.PickSandbox 挑定）：附件要在任务建立之前落到
	// 它的盘上。
	Sandbox string
}

// MaxGoalRunes 是任务目标的长度契约。目标逐字进 executor 与 planner 的提示词，压缩机制
// 不裁它——超大目标绕过全部预算防线，只能在执行期被长度哨兵拦下。契约在入口拒绝而非
// 截断：任务指令被静默截断会腐蚀意图（agent 照半截指令干活）。
const MaxGoalRunes = 20000

// ErrGoalTooLong 表示任务目标超过长度契约（MaxGoalRunes），是调用方可修复的输入错误。
var ErrGoalTooLong = errors.New("任务目标过长")

// ValidateGoal 校验任务目标的长度契约（按字符计）。所有下发入口在创建任何东西之前调用。
func ValidateGoal(goal string) error {
	if n := len([]rune(goal)); n > MaxGoalRunes {
		return fmt.Errorf("%w（%d 字 > 上限 %d），请精简后重发", ErrGoalTooLong, n, MaxGoalRunes)
	}
	return nil
}

var (
	// hostChars 是 URL 主机部分的合法字符：reg-name（字母、数字、-._~、百分号编码、
	// sub-delims）加 IPv6 字面量与端口用的方括号、冒号。按肯定集合匹配而不是「非斜杠非空白」：
	// 后者会把紧跟地址的说明文字（中文逗号、句号都不是斜杠或空白）并进主机。
	hostChars = `[A-Za-z0-9._~%!$&'()*+,;=\[\]:]`
	// schemeHostRe 匹配目标里带 scheme 的 URL 主机（含端口）——首选派生源。
	schemeHostRe = regexp.MustCompile(`https?://(` + hostChars + `+)`)
	// bareIPv4Re 匹配裸 IPv4（端口可选）：自由文本里的 IPv4 几乎只指目标主机。
	bareIPv4Re = regexp.MustCompile(`\b((?:\d{1,3}\.){3}\d{1,3})(:\d{1,5})?`)
	// bareHostRe 匹配裸主机名（必须含点且带端口）：不带端口或不含点的主机名与散文
	// （「时长 1:30」「v2:8080」这类）歧义过高，不入派生。
	bareHostRe = regexp.MustCompile(`\b([A-Za-z0-9][A-Za-z0-9.-]*\.[A-Za-z0-9-]+:\d{1,5})`)
	// hostTrailingCut 是主机不得以其结尾的字符：sub-delims 在语法上属于 reg-name，但现实中的
	// 主机名不以它们收尾；地址后紧跟英文逗号、分号或右括号（「http://a.test:8080, http://b.test」
	// 「(http://a.test:8080)」）时，贪婪匹配会把它们黏在主机末尾。
	hostTrailingCut = "!$&'()*+,;="
)

// targetHostOf 取目标里第一个目标地址的主机（含端口）：URL 优先，其次裸地址
// （裸 IPv4 可不带端口，裸主机名须含点带端口）；没有则为空。裸地址是下发 brief 的
// 常见写法（跑分适配器只拿得到 host:port），不认会令 target_host 全空——它是坐实
// 交付时主机线索落空的最终兜底。
func targetHostOf(goal string) string {
	if m := schemeHostRe.FindStringSubmatch(goal); m != nil {
		return strings.TrimRight(m[1], hostTrailingCut)
	}
	if m := bareIPv4Re.FindStringSubmatch(goal); m != nil {
		return m[1] + m[2]
	}
	if m := bareHostRe.FindStringSubmatch(goal); m != nil {
		return m[1]
	}
	return ""
}
