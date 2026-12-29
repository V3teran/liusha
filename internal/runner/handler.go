package runner

import (
	"context"
	"errors"
	"time"

	"github.com/V3teran/liusha/internal/coordinator"

	"github.com/hibiken/asynq"
	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog"

	"github.com/V3teran/liusha/internal/agentrun"
	"github.com/V3teran/liusha/internal/assignment"
	"github.com/V3teran/liusha/internal/audit"
	"github.com/V3teran/liusha/internal/bus"
	"github.com/V3teran/liusha/internal/config"
	configstore "github.com/V3teran/liusha/internal/configstore"
	"github.com/V3teran/liusha/internal/conversation"
	"github.com/V3teran/liusha/internal/convstream"
	"github.com/V3teran/liusha/internal/corpus"
	"github.com/V3teran/liusha/internal/credential"
	"github.com/V3teran/liusha/internal/discussion"
	"github.com/V3teran/liusha/internal/distill"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/finding"
	"github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/llminvocation"
	"github.com/V3teran/liusha/internal/logx"
	"github.com/V3teran/liusha/internal/sandbox"
	"github.com/V3teran/liusha/internal/search"
	"github.com/V3teran/liusha/internal/settingstore"
	"github.com/V3teran/liusha/internal/skill"
	"github.com/V3teran/liusha/internal/task"
	"github.com/V3teran/liusha/internal/toolinvocation"
	"github.com/V3teran/liusha/internal/tools"
	"github.com/V3teran/liusha/internal/tools/manifest"
	"github.com/V3teran/liusha/internal/traffic"
	"github.com/V3teran/liusha/internal/worker"
)

// AgentRunStore 是处理器对 agent_run 的读写面（*agentrun.Store 满足）。收成接口只为故障注入：
// 「开跑前读 run 失败」这条路径只有让读取出错才走得到，具体类型只能靠真实的数据库故障。
// 起下一轮 run 的入口（startNextRun）收的也是它，运行恢复器把自己的 *agentrun.Store 传进去。
type AgentRunStore interface {
	Create(ctx context.Context, p agentrun.NewParams) (string, error)
	GetByID(ctx context.Context, id string) (agentrun.Run, error)
	LiveByTask(ctx context.Context, taskID string) (*agentrun.Run, error)
	SetRunning(ctx context.Context, id, process string) error
	SetCompleted(ctx context.Context, id string) error
	SetError(ctx context.Context, id string) error
	SetAborted(ctx context.Context, id string) error
	Heartbeat(ctx context.Context, id string) error
}

// Handler 持有所有跨任务共享依赖。
type Handler struct {
	AgentRuns AgentRunStore
	Tasks     *task.Store
	// Assignments 读任务所属批次的约束（智能体每次推理现取）。
	Assignments *assignment.Store
	Findings    *finding.Store
	Corpus      *corpus.Service
	// Search 按「工具」页当下的接入配置装配网页与代码的检索链（每轮运行开始时取）；nil 或没有启用
	// 检索某种对象的服务时，对应的工具（web_search / code_search）不注册。
	Search *search.Source
	// WebFetch 取回公开网页的正文；nil 时 web_fetch 不注册。
	WebFetch   tools.WebFetcher
	ProxyStore *traffic.ProxyStore
	AgentStore *traffic.AgentStore
	Calls      *llminvocation.Store
	Settings   *settingstore.Store
	RunnerCfg  config.RunnerConfig
	// Heartbeats 是各 run 的存活心跳：run 执行期间续约，运行恢复器据此判定它是否还在被推进。
	Heartbeats *Heartbeats
	// runLoop 驱动一轮认知循环；nil 取 runCognition。测试以替身指定循环的结局，收尾分流才测得到。
	runLoop func(ctx context.Context, taskLogger zerolog.Logger, tk task.Task, agentRunID string, runSeq int64, host, conversationID string, sb sandbox.Client, installed sandbox.Inventory) (coordinator.Ruling, error)
	// Sandboxes 按名字取沙盒池里的沙盒：任务钉在其中一台（task.Task.Sandbox），开跑时查它的安装
	// 状态与对外可达性，工具经它执行命令、发往目标的流量经它出去，run 结束时在它上面释放任务资源。
	Sandboxes SandboxResolver
	Logger    zerolog.Logger

	// LLM 路由（按调用者角色从模型池选成员）
	Router *llm.Router

	// 工具装配依赖（与 prompt 拼装共用）
	Creds         credential.Provider
	Audit         *audit.Store // 凭证库等敏感操作的 runner 侧审计（会话身份回收）
	ToolCalls     *toolinvocation.Store
	Skills        *skill.StoreReader // skill 渐进式加载后端（DB 事实源 + cfgstore 三级缓存）；coordinator 按 agent.skills 声明建白名单视图
	ToolsManifest *manifest.ToolManifest

	CfgStore *configstore.Store

	Conversations  *conversation.Store
	EventPublisher *convstream.Publisher

	Graph    *explorationgraph.Store
	EventBus bus.EventBus // 统一事件总线

	// RunQueue 投递下一轮 run：收敛之后任务又有了要做的事时，收尾当场交接下一轮（nil = 不交接，
	// 由运行恢复器的搁浅任务规则兜底重投）。
	RunQueue RunQueue

	// Lessons 是任务自然收敛后的经验沉淀；nil = 不沉淀。
	Lessons *distill.Service
	// DistillQueue 投递经验沉淀（持久化队列任务，由 HandleDistill 消费）；与 Lessons 同时装配。
	DistillQueue DistillQueue

	// RespondQueue 投递一次回应（持久化队列任务，由 HandleRespond 消费）：群主在群里点名工作成员
	// 时由接口层投递，执行者在群里求答时由这一轮运行投递；nil = 执行者不装求答工具。
	RespondQueue discussion.RespondQueue
	// Wakes 是任务唤醒事件的来源（接口层改了任务，在跑的这一轮立刻知道）；nil = 只靠轮询。
	Wakes coordinator.TaskWakeSource
}

// SandboxResolver 按名字取沙盒池里的沙盒（*sandbox.Pool 经 PoolResolver 适配）；名字不在池里返回
// 包裹 sandbox.ErrNotInPool 的错误。
type SandboxResolver func(name string) (sandbox.Client, error)

// PoolResolver 把沙盒池适配成 SandboxResolver。
func PoolResolver(p *sandbox.Pool) SandboxResolver {
	return func(name string) (sandbox.Client, error) {
		c, err := p.Client(name)
		if err != nil {
			return nil, err
		}
		return c, nil
	}
}

// DistillQueue 是投递经验沉淀的窄接口（*worker.Client 满足）。
type DistillQueue interface {
	EnqueueDistill(ctx context.Context, taskID string, timeout time.Duration) error
}

// HandleDistill 消费一个任务的经验沉淀。返回错误即由队列重试（停机中断同样如此）：整合对同一
// 任务幂等，重试不会写出重复知识。
func (h *Handler) HandleDistill(ctx context.Context, taskID string) error {
	out, err := h.Lessons.DistillTask(ctx, taskID)
	if err != nil {
		h.Logger.Warn().Err(err).Str("task_id", taskID).Msg("任务经验沉淀失败（队列稍后重试）")
		return err
	}
	if out.Total() > 0 {
		h.Logger.Info().Str("task_id", taskID).Int("added", out.Added).Int("confirmed", out.Confirmed).
			Int("revised", out.Revised).Msg("任务经验已沉淀到知识库")
	}
	return nil
}

// credentialHost 是本 run 的凭据分区键：任务的目标主机（目标的派生列，见 task.Task），
// 目标里没有 http(s) 目标时按任务分区。开跑时取定——运行中调整目标，下一个 run 起才按新主机。
func credentialHost(tk task.Task) string {
	if tk.TargetHost != "" {
		return tk.TargetHost
	}
	return tk.ID
}

const terminalWriteTimeout = 10 * time.Second

func terminalCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), terminalWriteTimeout)
}

func (h *Handler) failTask(ctx context.Context, taskLogger zerolog.Logger, agentRunID, taskID, conversationID string, err error) error {
	writeCtx, cancel := terminalCtx(ctx)
	defer cancel()
	if setErr := h.AgentRuns.SetError(writeCtx, agentRunID); setErr != nil {
		if errors.Is(setErr, agentrun.ErrNotLive) {
			// run 行已由别处落定（运行恢复器回收、任务终止级联）：任务不归本 run，不替它写结局——
			// 后继 run 正在推进的任务会被这个迟到的失败终止掉。
			taskLogger.Warn().Err(err).Str("agent_run_id", agentRunID).
				Msg("本 run 已被回收：执行失败不写任务行")
			return err
		}
		taskLogger.Warn().Err(setErr).Str("agent_run_id", agentRunID).
			Msg("SetError 失败（task 留在 running，原始错误已透传给 caller）")
	}
	// task 终态：失败即 aborted。守卫幂等：已终态（如用户抢先停止）不覆盖，也不重复落节点。
	if taskID != "" {
		if record, abortErr := h.Tasks.Finish(writeCtx, taskID, task.FinishParams{Ending: task.EndingFailed, Note: err.Error()}); abortErr != nil {
			taskLogger.Warn().Err(abortErr).Msg("task 失败终态迁移被拒（保持既有终态）")
		} else if record != nil {
			h.appendTaskStatus(writeCtx, taskLogger, conversationID,
				conversation.TaskStatusFailed, "任务执行失败",
				record.StatusFields())
		}
	}
	return err
}

// Handle 是单个 agent 运行的处理入口。
func (h *Handler) Handle(ctx context.Context, p worker.Payload) (retErr error) {
	taskStart := time.Now()
	h.Logger.Info().
		Str("agent_run_id", p.AgentRunID).
		Str("task_id", p.TaskID).
		Str("role", string(p.TaskRole)).
		Msg("asynq task ▶ enter")
	defer func() {
		ev := h.Logger.Info()
		if retErr != nil {
			ev = h.Logger.Warn().Err(retErr)
		}
		ev.Str("agent_run_id", p.AgentRunID).
			Str("task_id", p.TaskID).
			Dur("duration", time.Since(taskStart)).
			Msg("asynq task ◀ exit")
	}()

	run, getErr := h.AgentRuns.GetByID(ctx, p.AgentRunID)
	if getErr != nil {
		if errors.Is(getErr, pgx.ErrNoRows) {
			// run 行已经不在（任务被删、级联删掉了它）：没有可执行的，也没有可收尾的。
			h.Logger.Info().Str("agent_run_id", p.AgentRunID).Msg("agent_run 已不存在，跳过执行")
			return asynq.SkipRetry
		}
		// run 行是这次执行的输入：序号随沙盒命令与释放发出，沙盒的 run 栅栏据此判定后继。读不到就
		// 无从开跑——带零序号开跑的话，整轮 run 的每条命令、每次出网隧道、收尾的释放都会被沙盒
		// 拒绝，拉起的进程与浏览器会话留在沙盒上没人清理。run 落 error、任务保持 active，由运行
		// 恢复器按出错续跑（计入重投上限）——与下面读取任务失败同一口径。
		writeCtx, cancel := terminalCtx(ctx)
		defer cancel()
		if err := h.AgentRuns.SetError(writeCtx, p.AgentRunID); err != nil {
			h.Logger.Warn().Err(err).Str("agent_run_id", p.AgentRunID).
				Msg("run 出错终态回写失败（由僵尸 run 回收兜底）")
		}
		h.Logger.Warn().Err(getErr).Str("agent_run_id", p.AgentRunID).
			Msg("读取 run 失败：本次 run 出错，任务保持进行中，由运行恢复器重试")
		return nil
	}
	if run.Status != agentrun.StatusPending {
		h.Logger.Warn().
			Str("agent_run_id", p.AgentRunID).
			Str("status", string(run.Status)).
			Msg("asynq task 已被处理过，跳过重试（防 PG 僵尸 + 矛盾态）")
		return asynq.SkipRetry
	}

	// task 作用域派生：此后整条执行链（含 coordinator 内部全部组件）经 taskLogger
	// 出日志，task_id/assignment_id/conv 自动附加，调用点不再手写。
	tk, tErr := h.Tasks.GetByID(ctx, p.TaskID)
	taskLogger := h.Logger.With().
		Str("task_id", p.TaskID).
		Str("assignment_id", tk.AssignmentID).
		Str("conv", p.ConversationID).
		Logger()

	// 任务行是 run 的输入（目标主机、所属批次）：读不到就无从开跑。run 落 error、任务保持
	// active，由运行恢复器按出错续跑（计入重投上限）——与开跑时沙盒不可达同一口径。
	if tErr != nil {
		writeCtx, cancel := terminalCtx(ctx)
		defer cancel()
		if err := h.AgentRuns.SetError(writeCtx, p.AgentRunID); err != nil {
			taskLogger.Warn().Err(err).Msg("run 出错终态回写失败（由僵尸 run 回收兜底）")
		}
		taskLogger.Warn().Err(tErr).Msg("读取任务失败：本次 run 出错，任务保持进行中，由运行恢复器重试")
		return nil
	}

	// task 终态/暂停守卫：排队期间被用户停止/判死/暂停的任务不得开跑——terminate
	// 只对运行中的循环生效，队列里的迟到领取靠此闸拦下；暂停中的任务开跑也没有
	// 意义（循环首个控制周期就会因暂停标记退出），同样拦下。run 直落 aborted，
	// 暂停的由继续操作重投。
	if tk.Status != task.StatusActive || tk.Paused {
		taskLogger.Info().
			Str("status", string(tk.Status)).
			Bool("paused", tk.Paused).
			Msg("task 已终态或暂停中（排队期间被停止/判死/暂停），跳过执行")
		writeCtx, cancel := terminalCtx(ctx)
		defer cancel()
		if err := h.AgentRuns.SetAborted(writeCtx, p.AgentRunID); err != nil {
			taskLogger.Warn().Err(err).Str("agent_run_id", p.AgentRunID).Msg("agent_run 置 aborted 失败")
		}
		return asynq.SkipRetry
	}

	if err := h.AgentRuns.SetRunning(ctx, p.AgentRunID, logx.LogName()); err != nil {
		return err
	}
	// 真正开始执行了才落「已开始」——下发只说明入了队。一个任务只落一次：之后的续跑与重投
	// 不另起一个任务，由「任务已继续」这类操作回执交代。
	startCtx, cancel := terminalCtx(ctx)
	h.appendTaskStarted(startCtx, taskLogger, p.ConversationID)
	cancel()

	// 存活心跳与这次执行同生命周期：执行结束（无论何种收尾）即停止续约。
	defer h.Heartbeats.Attach(ctx, h.AgentRuns, p.AgentRunID, taskLogger)()

	// 设置超时
	timeout := h.RunnerCfg.AgentRunTimeoutSeconds
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(timeout)*time.Second)
		defer cancel()
	}

	// 四Agent认知架构
	// run 的序号随沙盒命令与释放发出（沙盒的 run 栅栏据此认出已被后继接手的旧 run）。
	return h.executeTask(ctx, p, tk, run.Seq, taskLogger)
}
