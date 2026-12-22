package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/rs/zerolog"

	"github.com/V3teran/liusha/internal/agentrun"
	"github.com/V3teran/liusha/internal/audit"
	"github.com/V3teran/liusha/internal/conversation"
	"github.com/V3teran/liusha/internal/coordinator"
	"github.com/V3teran/liusha/internal/credential"
	"github.com/V3teran/liusha/internal/task"

	"github.com/V3teran/liusha/internal/sandbox"
	"github.com/V3teran/liusha/internal/worker"
)

// ─────────────────────────────────────────────────────────────
//  任务执行生命周期（终态回写 / 时间线 / 身份回收）
// ─────────────────────────────────────────────────────────────

// openSandbox 打开这一轮 run 要用的沙盒：取任务钉的那一台、等它可达、核对协议版本。返回的 sb 为
// nil 表示本轮不必再往下跑（已经按各自的结局收尾：run 落 error 或 aborted、任务保持进行中，
// 待运行恢复器续跑），调用方直接返回 err（通常为 nil）。
//
// 每一步的收尾各不相同，理由见各分支：沙盒不可达会自愈（run 落 error、任务保持进行中，运行恢复器按
// 重投上限重试），配置错误不会自愈（任务以错误结束并说明原因），协议错位必须重建镜像（同样以错误
// 结束）。
func (h *Handler) openSandbox(ctx context.Context, taskLogger zerolog.Logger, p worker.Payload, tk task.Task) (sandbox.Client, sandbox.Inventory, error) {
	taskID, runID := p.TaskID, p.AgentRunID
	// 任务钉在它所属的那台沙盒上：进程、浏览器登录态、文件都在那里。那台不在配置里了不迁移，
	// 任务以这个明确原因结束。
	sb, err := h.Sandboxes(tk.Sandbox)
	if err != nil {
		return nil, sandbox.Inventory{}, h.failTask(ctx, taskLogger, runID, taskID, p.ConversationID,
			fmt.Errorf("%w（任务不迁移：它的进程、浏览器登录态与文件都在那台沙盒上，把它加回 sandboxes 配置后续接）", err))
	}
	// 沙盒实际安装了什么决定本轮可用的工具（可用 = agent 允许 ∩ 沙盒已安装）。
	installed, err := awaitInventory(ctx, sb, sandboxWait, time.Second)
	if err == nil {
		return h.checkProtocol(ctx, taskLogger, p, tk, sb, installed)
	}
	writeCtx, cancel := terminalCtx(ctx)
	defer cancel()
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		// 等沙盒期间 run 自身到期：与 run 超时同样收尾（run 与任务都落 aborted），不当成停机
		// 留给运行恢复器续跑——到期的 run 续跑多少次都会在同一处到期。
		if runErr := h.AgentRuns.SetAborted(writeCtx, runID); runErr != nil {
			if errors.Is(runErr, agentrun.ErrNotLive) {
				taskLogger.Info().Msg("本 run 已被回收：超时不写任务行")
				return nil, sandbox.Inventory{}, nil
			}
			taskLogger.Warn().Err(runErr).Msg("超时 run 终态回写失败（由僵尸 run 回收兜底）")
		}
		h.finishTimedOutTask(writeCtx, taskLogger, p, taskID)
		return nil, sandbox.Inventory{}, nil
	case ctx.Err() != nil:
		// 等沙盒期间停机：与停机中断同样收尾。
		if runErr := h.AgentRuns.SetAborted(writeCtx, runID); runErr != nil {
			taskLogger.Warn().Err(runErr).Msg("中断 run 终态回写失败（由僵尸 run 回收兜底）")
		}
		taskLogger.Info().Msg("等待沙盒期间停机：任务保持进行中，由运行恢复器续跑")
		return nil, sandbox.Inventory{}, nil
	case sandbox.Unavailable(err):
		// 等满上限仍不可达：run 落 error、任务保持 active。运行恢复器按出错续跑并计入重投
		// 上限——沙盒恢复则续跑，持续不可用则任务在上限后落 aborted，不会无限重投。
		if runErr := h.AgentRuns.SetError(writeCtx, runID); runErr != nil {
			taskLogger.Warn().Err(runErr).Msg("run 出错终态回写失败（由僵尸 run 回收兜底）")
		}
		taskLogger.Warn().Err(err).Dur("waited", sandboxWait).Msg("沙盒不可达：本次 run 出错，任务保持进行中，由运行恢复器重试")
		return nil, sandbox.Inventory{}, nil
	default:
		// 沙盒拒绝请求（令牌错误等）：配置问题不会自愈，任务以错误结束并说明原因。
		return nil, sandbox.Inventory{}, h.failTask(ctx, taskLogger, runID, taskID, p.ConversationID,
			fmt.Errorf("沙盒 %s 拒绝请求，请检查 sandboxes 里它的地址与 sandbox.token: %w", tk.Sandbox, err))
	}
}

// checkProtocol 核对沙盒程序与主程序的协议版本。两边必须一致（多镜像部署里沙盒镜像要单独重建，
// 常常落后于主程序）：不一致时命令与释放的语义对不上——旧沙盒不认 run 栅栏，被接手的 run 迟到的
// 释放会结束后继的进程。不悄悄降级：版本错位不会自愈，任务以错误结束并写明怎么处理。
// 旧沙盒的盘点响应里没有 protocol_version 字段（解码得零值）：写「未报告」而不是「沙盒 0」，
// 后者会被误读成真有一个 0 版协议。
func (h *Handler) checkProtocol(ctx context.Context, taskLogger zerolog.Logger, p worker.Payload, tk task.Task,
	sb sandbox.Client, installed sandbox.Inventory) (sandbox.Client, sandbox.Inventory, error) {
	if installed.ProtocolVersion == sandbox.ProtocolVersion {
		return sb, installed, nil
	}
	sandboxVer := fmt.Sprintf("沙盒 %s 是第 %d 版", tk.Sandbox, installed.ProtocolVersion)
	if installed.ProtocolVersion == 0 {
		sandboxVer = fmt.Sprintf("沙盒 %s 没有报告版本，是旧版", tk.Sandbox)
	}
	return nil, sandbox.Inventory{}, h.failTask(ctx, taskLogger, p.AgentRunID, p.TaskID, p.ConversationID,
		fmt.Errorf("沙盒程序与主程序的协议版本不一致（%s，主程序是第 %d 版），需重建沙盒镜像",
			sandboxVer, sandbox.ProtocolVersion))
}

// executeTask 是单个任务的执行全生命周期：沙箱获取 → 驱动认知循环 → 会话身份
// 回收 → agent_run/task 终态回写。tk 是开跑时读到的任务行（目标主机在本 run 内取定）；
// runSeq 是本 run 的序号（agent_run.seq），随沙盒命令与释放发出，沙盒的 run 栅栏据此认出
// 已被后继 run 接手的旧 run。
// 所有任务都走同一条链；taskLogger 是 Handle() 在任务作用域派生的 logger
// （task_id/assignment_id/conv 自动附加），本函数与下游（runCognition →
// coordinator.Deps）全部经它出日志。
func (h *Handler) executeTask(
	ctx context.Context,
	p worker.Payload,
	tk task.Task,
	runSeq int64,
	taskLogger zerolog.Logger,
) error {
	taskID := p.TaskID

	virtualHost := credentialHost(tk)

	sb, installed, err := h.openSandbox(ctx, taskLogger, p, tk)
	if err != nil || sb == nil {
		return err
	}

	// 执行四Agent认知循环（测试以 runLoop 替身指定循环的结局）
	loop := h.runLoop
	if loop == nil {
		loop = h.runCognition
	}
	report, err := loop(ctx, taskLogger, tk, p.AgentRunID, runSeq, virtualHost, p.ConversationID, sb, installed)

	exit := classifyRunExit(ctx.Err(), err, report.RulingKind)
	if exit == runExitFailed && err == nil {
		err = fmt.Errorf("认知循环以未登记的停止原因 %q 结束", report.RulingKind)
	}

	// run 无论以何种原因结束（收敛、终止、暂停、停机中断、出错），都结束本任务在沙盒里遗留
	// 的进程与浏览器会话：续跑的 run 从探索图恢复，不依赖上一 run 的进程。先释放、再落 run
	// 终态：run 行一落终态存活名额就空出来，暂停后立刻继续、续接都能马上建出后继 run，排在
	// 后面的释放会结束后继已经起来的进程。唯一的例外是任务已有后继 run（本 run 已被回收）：
	// 沙盒归它。这里先按数据库判定（见 sandboxHandedOver）；查完到释放之间后继 run 才开始执行
	// 命令的窗口由沙盒的 run 栅栏兜住——释放以本 run 的名义发出，本 run 在沙盒里已被接手就不
	// 结束任何东西（见 releaseSandbox）。
	handedOver := h.sandboxHandedOver(taskLogger, taskID, p.AgentRunID)
	if !handedOver {
		releaseSandbox(sb, taskLogger, taskID, sandbox.ReleaseRequest{AssignmentID: tk.AssignmentID, AgentRunID: p.AgentRunID, RunSeq: runSeq})
	}

	// 终态回写的独立短超时 ctx——任务 ctx 可能已被上游超时收紧；在释放之后起算。
	doneCtx, doneCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer doneCancel()

	// 采用回执：本轮 run 结束，把本任务里已了结的动作对知识的采用落定结局（任务怎样结束都经过
	// 这里；还在进行的，在途的动作留给以后的 run）。记不上只告警：回执是尽力而为的记录。
	if h.Lessons != nil {
		settleCtx, settleCancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := h.Lessons.SettleAdoptions(settleCtx, taskID); err != nil {
			taskLogger.Warn().Err(err).Msg("采用回执的结局没有落定")
		}
		settleCancel()
	}

	// 被回收：运行恢复器判本 run 停摆（或任务暂停、终态）时已把 run 行落定，任务归后继 run。
	// 本 run 只退出——不写 run 行与任务行；沙盒任务资源只在任务没有存活的后继 run 时才释放。
	// 曾有一轮 run 被判停摆并重投之后继续在进程里跑了四十分钟，与四轮后继 run 同时在同一个
	// 任务上规划。
	if exit == runExitReclaimed {
		taskLogger.Info().Bool("sandbox_handed_over", handedOver).
			Msg("本 run 已被回收：任务由后继 run 接手，收尾不写 run 行与任务行")
		// 任务已被运行恢复器终止时（中断达上限），会话身份照常回收；任务还在进行就不动。
		h.reclaimIfEnded(taskLogger, taskID, virtualHost)
		return nil
	}

	// 中断（进程停机 / asynq 租约丢失）：任务没有结束，只是本进程不再跑它。run 落
	// aborted（不计入运行恢复器的中断上限——那只数 error run），task 保持 active、
	// 探索图目标保持 open、会话身份不回收；运行恢复器的「搁浅任务」规则发现活跃任务
	// 无存活 run 即以新 run 续跑。返回 nil：消息就此了结，不由 asynq 重投。
	if exit == runExitInterrupted {
		writeCtx, cancel := terminalCtx(ctx)
		defer cancel()
		if runErr := h.AgentRuns.SetAborted(writeCtx, p.AgentRunID); runErr != nil {
			taskLogger.Warn().Err(runErr).Str("agent_run_id", p.AgentRunID).Msg("中断 run 终态回写失败（由僵尸 run 回收兜底）")
		}
		taskLogger.Info().Str("agent_run_id", p.AgentRunID).Msg("runner 停机中断：任务保持进行中，由运行恢复器续跑")
		return nil
	}

	// 停驻：图上只剩等人批准的事，本轮运行结束，任务保持进行中（不暂停）。运行恢复器按同一判定
	// 不重投（见 recoverStranded），人的决定（批准、驳回、调整目标……）再投递新 run 唤醒它。
	// 会话身份不回收：续跑的 run 复用同一登录态。
	if exit == runExitParked {
		if runErr := h.AgentRuns.SetAborted(doneCtx, p.AgentRunID); runErr != nil {
			taskLogger.Warn().Err(runErr).Str("agent_run_id", p.AgentRunID).Msg("停驻 run 终态回写失败（由僵尸 run 回收兜底）")
		}
		taskLogger.Info().Str("reason", string(report.RulingKind)).Msg("只剩等人批准的事：本轮运行停驻，任务保持进行中")
		return nil
	}

	if exit != runExitPaused {
		// 会话身份回收在收尾落定任务状态之后：任务确实已结束才回收（见 reclaimIfEnded）。
		defer h.reclaimIfEnded(taskLogger, taskID, virtualHost)
	}

	if exit == runExitFailed {
		return h.failTask(ctx, taskLogger, p.AgentRunID, taskID, p.ConversationID, err)
	}

	// agent_run 终态回写：审计面不残留 running 脏态。
	if exit == runExitPaused {
		// 暂停的 run 未抵达目标终点：落 aborted（区别于自然收敛的 done）；
		// task 不迁移、时间线不落节点（「已暂停」节点由 api 的暂停操作落）。
		if runErr := h.AgentRuns.SetAborted(doneCtx, p.AgentRunID); runErr != nil {
			taskLogger.Warn().Err(runErr).Str("agent_run_id", p.AgentRunID).Msg("agent_run 暂停终态回写失败（审计面残留 running）")
		}
		return nil
	}

	// run 终态按停止原因分流：被停止（task_terminated）与超时落 aborted——被杀的 run 标
	// completed 会让审计面误读为自然收敛。
	terminated := exit == runExitTerminated || exit == runExitTimedOut
	var runErr error
	if terminated {
		runErr = h.AgentRuns.SetAborted(doneCtx, p.AgentRunID)
	} else {
		runErr = h.AgentRuns.SetCompleted(doneCtx, p.AgentRunID)
	}
	if errors.Is(runErr, agentrun.ErrNotLive) {
		// 与回收赛跑输了：运行恢复器在任务状态监视器察觉之前已落定 run 行、任务归后继 run。
		// 迟到的结论不写任务行（收敛会把后继正在推进的任务落成完成，超时会终止它）。
		taskLogger.Info().Bool("sandbox_handed_over", handedOver).
			Msg("本 run 已被回收：迟到的结论不写任务行")
		return nil
	}
	if runErr != nil {
		taskLogger.Warn().Err(runErr).Str("agent_run_id", p.AgentRunID).Msg("agent_run 终态回写失败（审计面残留 running）")
	}

	// task 终态回写：被停止时任务行已由停止方写成终态（及其时间线节点），这里不再碰；
	// 超时由 runner 终止任务；自然收敛才落 completed。
	switch exit {
	case runExitTerminated:
		taskLogger.Info().Msg("任务已被停止：run 收尾不写任务行")
	case runExitTimedOut:
		h.finishTimedOutTask(doneCtx, taskLogger, p, taskID)
	default:
		h.finishConvergedTask(doneCtx, taskLogger, p, taskID, report)
	}
	return nil
}

// finishConvergedTask 处理自然收敛（或动作预算用尽）的任务终态、时间线与经验沉淀的投递。
func (h *Handler) finishConvergedTask(doneCtx context.Context, taskLogger zerolog.Logger, p worker.Payload, taskID string, report coordinator.Ruling) {
	ending, err := h.completeTask(doneCtx, taskID, report)
	switch {
	case errors.Is(err, task.ErrStaleConvergence):
		// 收敛之后任务被暂停、目标被调整或又有了待执行动作：本 run 按它的依据收敛了，任务
		// 却还有事要做——保持 active，当场交接下一轮（暂停中的等用户继续）。
		taskLogger.Info().Msg("收敛之后任务被暂停、目标已调整或有了新的待执行动作：任务保持进行中")
		h.handOver(doneCtx, taskLogger, taskID, p.ConversationID)
	case err != nil:
		taskLogger.Warn().Err(err).Msg("task 完成迁移被拒（保持既有终态）")
	default:
		h.appendTaskStatus(doneCtx, taskLogger, p.ConversationID,
			conversation.TaskStatusCompleted, "任务完成", h.completionFields(doneCtx, taskLogger, p.ConversationID, taskID, ending))

		// 经验沉淀（仅自然收敛触发；被终止任务的过程性结论可能误导后续任务）：投递为持久化的队列
		// 任务，停机或失败都会重试；投递失败只告警，不影响任务交付。
		if h.Lessons != nil && h.DistillQueue != nil {
			if err := h.DistillQueue.EnqueueDistill(doneCtx, taskID, distillTimeout); err != nil {
				taskLogger.Warn().Err(err).Msg("投递经验沉淀失败（本任务不沉淀经验）")
			}
		}
	}
}

// handOver 在收敛作废之后当场起下一轮 run，不等运行恢复器的巡检（至多晚一个巡检周期，还要绕一圈
// 「搁浅任务」的判定）。暂停中的任务不起，等用户继续。交接是加速，不是唯一出路：读不到任务、
// 投递失败、进程在这之前退出，运行恢复器的搁浅任务规则照样会重投，所以失败只记日志。
func (h *Handler) handOver(ctx context.Context, taskLogger zerolog.Logger, taskID, conversationID string) {
	if h.RunQueue == nil {
		return
	}
	tk, err := h.Tasks.GetByID(ctx, taskID)
	if err != nil {
		taskLogger.Warn().Err(err).Msg("读取任务失败，下一轮交给运行恢复器重投")
		return
	}
	if tk.Paused || tk.Status != task.StatusActive {
		return
	}
	newID, err := startNextRun(ctx, h.AgentRuns, h.RunQueue, taskID, conversationID)
	switch {
	case errors.Is(err, agentrun.ErrLiveRunExists):
		taskLogger.Info().Msg("任务已有存活 run（继续或续接先起了），不再交接")
	case err != nil:
		taskLogger.Warn().Err(err).Msg("交接下一轮失败，交给运行恢复器重投")
	default:
		taskLogger.Info().Str("new_agent_run_id", newID).Msg("收敛作废，已交接下一轮")
	}
}

// completeTask 按停止原因落 completed（只有收敛与动作预算用尽走到这里，见 classifyRunExit），
// 返回记下的结束原因：规划收敛以收敛依据为前置（依据失效返回 task.ErrStaleConvergence），规划者的
// 说明记为结束说明；动作预算用尽则无条件完成——预算是硬上限，结束原因记为 budget，账上剩下的
// 如实留在结算里。
func (h *Handler) completeTask(ctx context.Context, taskID string, report coordinator.Ruling) (task.Ending, error) {
	if report.RulingKind == coordinator.RulingConverged {
		return task.EndingConverged, h.Tasks.CompleteConverged(ctx, taskID, report.GoalBasis, report.Note)
	}
	return task.EndingBudget, h.Tasks.CompleteOnBudget(ctx, taskID)
}

// sandboxHandedOver 报告 run 退出时，任务在沙盒里的进程与浏览器会话是否已归后继 run：任务
// 另有存活的 run（本 run 已被回收、运行恢复器重投了新的）就是。本 run 仍持有任务，或被回收却
// 没有后继（任务已暂停或被终止，只回收了 run 行）时由本 run 释放。读不到时按已移交处理：两种
// 错的代价不对称——多留的进程下次释放同一任务时一并清理，错释放会打断后继 run 正在跑的工具、
// 在探索图上留下假失败。查询与释放之间后继 run 才建出并开始执行命令的窗口这里看不到，由沙盒
// 的 run 栅栏兜住（见 releaseSandbox）；这道查询仍要留着：栅栏只认已经到达沙盒的 run，后继 run
// 建出之后、它的第一条命令到达沙盒之前，只有数据库知道它在。
func (h *Handler) sandboxHandedOver(taskLogger zerolog.Logger, taskID, runID string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	live, err := h.AgentRuns.LiveByTask(ctx, taskID)
	if err != nil {
		taskLogger.Warn().Err(err).Msg("读取任务的存活 run 失败：沙盒任务资源按已移交处理，本 run 不释放")
		return true
	}
	return live != nil && live.ID != runID
}

// reclaimIfEnded 在 run 收尾落定任务状态之后回收会话身份：只回收确已结束的任务——收敛
// 依据失效（任务保持进行中待续跑）、停止后紧接着在对话里续接（任务已重开）时，续跑的
// run 要复用同一登录态。读不到任务状态时保留（终态清扫器按同一规则兜底）。独立短超时
// ctx（task ctx 可能已取消）。
func (h *Handler) reclaimIfEnded(taskLogger zerolog.Logger, taskID, host string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tk, err := h.Tasks.GetByID(ctx, taskID)
	if err != nil {
		taskLogger.Warn().Err(err).Msg("读取任务状态失败，会话身份暂不回收（终态清扫器兜底）")
		return
	}
	if tk.Status == task.StatusActive {
		return
	}
	h.reclaimSessionIdentity(ctx, taskLogger, taskID, host)
}

// distillTimeout 是单次经验沉淀的时限：提炼与整合两次 LLM 调用，加上检索近似条目与写入。
const distillTimeout = 5 * time.Minute

// finishTimedOutTask 处理 run 超时的任务终态与时间线：task 落 aborted。停止方或运行恢复器可能
// 已先行写了终态（CAS 先到者赢），Abort 随之幂等或被拒，此时不重复落节点。结束说明是给人看的：
// 写明到了哪个上限、改哪个配置，不写认知循环内部的停止原因（超时时它只看到 ctx 被取消）。
func (h *Handler) finishTimedOutTask(ctx context.Context, taskLogger zerolog.Logger, p worker.Payload, taskID string) {
	note := fmt.Sprintf("运行时长达到上限（%d 秒，配置项 runner.agent_run_timeout_seconds）", h.RunnerCfg.AgentRunTimeoutSeconds)
	applied, err := h.Tasks.Abort(ctx, taskID, task.EndingTimeout, note)
	if err != nil {
		taskLogger.Warn().Err(err).Msg("task 终止迁移被拒（保持既有终态）")
		return
	}
	if !applied {
		return // 停止方或运行恢复器已先行写了终态及其时间线节点
	}
	h.appendTaskStatus(ctx, taskLogger, p.ConversationID,
		conversation.TaskStatusAborted, "任务已中止",
		h.completionFields(ctx, taskLogger, p.ConversationID, taskID, task.EndingTimeout))
}

// completionFields 汇总终态时间线节点的报告字段（completed/aborted 共用口径）。结束原因是任务行
// 记下的那一个（task.ending），不是认知循环的停止原因：超时终止时循环看到的只是 ctx 被取消。
func (h *Handler) completionFields(ctx context.Context, taskLogger zerolog.Logger, conversationID, taskID string, ending task.Ending) map[string]any {
	// 轮数 = 一个智能体的一次运行一轮（dispatched 后的 reasoning 终态数），与时间线卡片同口径。
	rounds := 0
	if conversationID != "" {
		if n, cErr := h.Conversations.CountRoundsSinceDispatched(ctx, conversationID); cErr != nil {
			taskLogger.Warn().Err(cErr).Str("conv", conversationID).Msg("推理轮数统计失败（rounds 记 0）")
		} else {
			rounds = n
		}
	}
	fields := map[string]any{
		"rounds":   rounds,
		"ending":   string(ending),
		"findings": h.findingsCount(ctx, taskID),
	}
	// 结束时账上还剩几件没交代的事（完整清单见任务的结算）：停下来不等于做完了，时间线上要看得见。
	if h.Graph != nil {
		if st, err := h.Graph.Settlement(ctx, taskID); err != nil {
			taskLogger.Warn().Err(err).Msg("结算失败（终态节点不带遗留数）")
		} else {
			fields["outstanding"] = st.Outstanding.Count()
		}
	}
	return fields
}

// appendTaskStatus 落任务生命周期节点并广播 SSE（会话任务专用；无会话纯后台
// 扫描跳过）。best-effort——失败仅告警，不影响状态迁移本体。
func (h *Handler) appendTaskStatus(ctx context.Context, taskLogger zerolog.Logger, conversationID, status, summary string, fields map[string]any) {
	appendTaskStatus(ctx, h.Conversations, h.eventPublisher(), taskLogger, conversationID, status, summary, fields)
}

// appendTaskStarted 落「任务已开始」节点并广播。时间线上已经有它的不再落（见 conversation.Store.AppendTaskStarted）。
func (h *Handler) appendTaskStarted(ctx context.Context, taskLogger zerolog.Logger, conversationID string) {
	if conversationID == "" || h.Conversations == nil {
		return
	}
	msg, appended, err := h.Conversations.AppendTaskStarted(ctx, conversationID)
	if err != nil {
		taskLogger.Warn().Err(err).Str("conv", conversationID).Msg("「任务已开始」节点落库失败")
		return
	}
	if !appended {
		return
	}
	if pub := h.eventPublisher(); pub != nil {
		if err := pub.PublishMessage(ctx, conversationID, msg); err != nil {
			taskLogger.Warn().Err(err).Str("conv", conversationID).Msg("「任务已开始」节点广播失败（已落库，重连补历史可见）")
		}
	}
}

// eventPublisher 把可能缺位的发布器交给接口参数：nil 指针装进接口并不是 nil，下游「没装配就不
// 发」的判断会失效（装配齐全的部署里它总在，测试与缺位装配靠这一层）。
func (h *Handler) eventPublisher() messagePublisher {
	if h.EventPublisher == nil {
		return nil
	}
	return h.EventPublisher
}

// appendTaskStatus 是 runner 内落任务状态节点的唯一实现（run 收尾与运行恢复器共用）。
func appendTaskStatus(ctx context.Context, convs *conversation.Store, pub messagePublisher, logger zerolog.Logger,
	conversationID, status, summary string, fields map[string]any) {
	if conversationID == "" || convs == nil {
		return
	}
	msg, err := convs.AppendMessage(ctx, conversationID,
		conversation.RoleAssistant, conversation.KindEvent,
		summary, conversation.TaskStatusMeta(status, fields))
	if err != nil {
		logger.Warn().Err(err).Str("conv", conversationID).Str("status", status).Msg("任务状态节点落库失败")
		return
	}
	if pub != nil {
		if err := pub.PublishMessage(ctx, conversationID, msg); err != nil {
			logger.Warn().Err(err).Str("conv", conversationID).Msg("任务状态节点广播失败（已落库，重连补历史可见）")
		}
	}
}

// findingsCount 数 task 的 finding（completed 节点报告字段；读失败返回 -1 缺省隐藏）。
func (h *Handler) findingsCount(ctx context.Context, taskID string) int {
	if h.Findings == nil {
		return -1
	}
	fs, err := h.Findings.ListByTask(ctx, taskID)
	if err != nil {
		return -1
	}
	return len(fs)
}

// reclaimSessionIdentity 删除本任务的自动会话身份（task:{taskID}:session）。
// best-effort：失败仅告警（终态清扫器会按任务状态兜底回收）；真的删掉了才落审计——
// 多数任务没有会话身份，不能每次收尾都记一条没发生过的删除。
func (h *Handler) reclaimSessionIdentity(ctx context.Context, taskLogger zerolog.Logger, taskID, host string) {
	if h.Creds == nil || host == "" || taskID == "" {
		return
	}
	name := credential.SessionIdentityName(taskID)
	deleted, err := h.Creds.DeleteIdentity(ctx, host, name)
	if err != nil {
		taskLogger.Warn().Err(err).Str("host", host).
			Msg("会话身份回收失败（终态清扫器将按任务状态兜底）")
		return
	}
	if deleted && h.Audit != nil {
		if _, aErr := h.Audit.Append(ctx, audit.Event{
			Actor:      audit.ActorRunner,
			Action:     audit.ActionCredentialDelete,
			TargetKind: "credential",
			TargetID:   credential.CanonicalHost(host),
			Metadata:   json.RawMessage(`{"identity":"` + name + `","scope":"task-terminal"}`),
		}); aErr != nil {
			taskLogger.Warn().Err(aErr).Msg("会话身份回收审计写入失败")
		}
	}
}

// runExit 是一次 run 结束后的收尾分类，决定 agent_run 与 task 各落什么状态。
type runExit int

const (
	runExitCompleted   runExit = iota // 自然收敛：run completed，task completed
	runExitTerminated                 // 任务行已被停止方写成终态（用户停止 / 判死）：run aborted，任务行不动
	runExitTimedOut                   // run 超时：run aborted，task 由 runner 终止
	runExitReclaimed                  // 被回收：run 行已被运行恢复器落定、后继 run 接手——run 行与任务行都不写
	runExitPaused                     // 用户暂停：run aborted，task 保持 active+paused
	runExitInterrupted                // 进程停机 / 租约丢失：run aborted，task 保持 active，由运行恢复器续跑
	runExitParked                     // 只剩等人批准的事：run aborted，task 保持 active，人的决定再唤醒
	runExitFailed                     // 执行出错：failTask（run error，task aborted）
)

// classifyRunExit 按 handler ctx 的结束原因、认知循环错误与停止原因分类。
//
// handler ctx 被取消（context.Canceled）只有两个来源：runner 停机中断在途 run、asynq 租约
// 丢失——两者都是「本进程不再跑它」，不是任务结束。run 超时是 DeadlineExceeded，由 runner 终止
// 任务。用户停止时任务行早已是终态（停止方写入，循环据此退出），收尾不再碰任务行：停止后
// 紧接着续接会重开任务，旧 run 迟到的收尾若再写任务行，会把刚续接的任务又终止一次。
// 被回收优先于一切：run 行已由运行恢复器落定，再写只会被拒；恰逢停机也一样，没有可写的。
// 暂停优先于中断：两者都不动任务，暂停还要保留 paused 标记交给继续操作。
// 落 completed 的停止原因逐个列出（收敛、动作预算用尽），没列到的按出错收尾：新增停止原因
// 而忘了在这里给出去向时，任务不会被悄悄当成「预算用尽」完成。
func classifyRunExit(ctxErr, err error, stopReason coordinator.RulingKind) runExit {
	if err == nil && stopReason == coordinator.RulingReclaimed {
		return runExitReclaimed
	}
	if err == nil && stopReason == coordinator.RulingPaused {
		return runExitPaused
	}
	if err == nil && stopReason == coordinator.RulingAwaitingApproval && ctxErr == nil {
		return runExitParked
	}
	if errors.Is(ctxErr, context.Canceled) {
		return runExitInterrupted
	}
	if err == nil && stopReason == coordinator.RulingTerminated {
		return runExitTerminated
	}
	// run 自身到期先于执行出错判定：截止时间到了，循环带着截止错误返回（初始化期间到期）
	// 同样是超时——按出错收尾会把超时记成故障。
	if errors.Is(ctxErr, context.DeadlineExceeded) {
		return runExitTimedOut
	}
	if err != nil {
		return runExitFailed
	}
	switch stopReason {
	case coordinator.RulingCancelled:
		return runExitTimedOut
	case coordinator.RulingConverged, coordinator.RulingActionBudget:
		return runExitCompleted
	default:
		return runExitFailed
	}
}

// releaseSandbox 以 run 的名义（ID 与序号 run_seq）结束任务在它所属沙盒里遗留的进程、浏览器会话
// 与隧道（best-effort，失败只告警：遗留进程不影响任务结局，下次释放同一任务时一并清理）。沙盒
// 的 run 栅栏比本 run 新（序号更大的 run 已经接手）时不结束任何东西：资源归接手的 run，由它
// 收尾时释放。
func releaseSandbox(sb sandbox.Client, taskLogger zerolog.Logger, taskID string, run sandbox.ReleaseRequest) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	res, err := sb.Release(ctx, taskID, run)
	if err != nil {
		taskLogger.Warn().Err(err).Msg("释放沙盒任务资源失败")
		return
	}
	if res.HandedOverTo != "" {
		taskLogger.Info().Str("handed_over_to", res.HandedOverTo).
			Msg("沙盒里的任务已由后继 run 接手：本 run 不释放，资源归后继 run")
		return
	}
	taskLogger.Info().Int("processes", res.Processes).Int("browsers", res.Browsers).Int("tunnels", res.Tunnels).Msg("沙盒任务资源已释放")
}
