package runner

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog"

	"github.com/V3teran/liusha/internal/agentrun"
	"github.com/V3teran/liusha/internal/conversation"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/task"
	"github.com/V3teran/liusha/internal/worker"
)

// run_recovery.go：僵尸 run、孤儿 pending run 回收与搁浅任务重投。
//
// 缺口：active 任务以 MaxRetry(0) 入队（防 4h × 25 retry = 4 天死循环），
// runner 被硬杀（pkill / 断电 / OOM）时 asynq 判任务失败直接进 archived
// 永不重投——agent_run 停在 running、task 停在 active 成僵尸。动作级停摆由
// 执行者看门狗处理，新 run 开始时回收上一 run 留下的在途动作；本监控管 run 与任务。
//
// 本监控补另一半，三条规则：
//
//  1. 僵尸 run：running run 的存活心跳超过 timeout 没有续约 → 旧 run 标记 error →
//     以全新 agent_run 重投 planner（认知循环从头跑，探索图历史保留）。暂停中或
//     已终态的任务例外：只回收僵尸 run 行（含进程死在终态落库之后的脏行），
//     不重投——恢复分别由继续操作 / 终态判定驱动。心跳由持有 run 的进程续约，
//     进程被硬杀、或活着但卡住了都会停止续约（见 heartbeat.go）。旧 run 若还活着，
//     从 run 行看到自己已被回收就自行退出（cognition 的任务行监视）：收尾不写 run 行与
//     任务行，沙盒任务资源跟随后继 run。这里只写 run 行、不另行通知——通知只在同一进程
//     内做得到，读 run 行对持有它的任何进程都成立。
//  2. 孤儿 pending run：pending 超过 timeout，队列里却已没有它（入队后 Redis 数据
//     丢失；领取后、开跑前进程被硬杀，租约过期后因不重试直接归档）→ 标 aborted（从未
//     执行，不计中断次数），由规则 3 在同一轮重投。按队列实况判定，队列积压不会误判；
//     队列查不了时不动。
//  3. 搁浅任务：active 且未暂停，却没有任何 pending/running run（暂停退出后
//     的继续竞态、enqueue 失败等泄漏）→ 重投 planner。活跃任务的不变式是
//     「必有 run 在跑或排队」，此规则让不变式自愈。
//
// 重投带尝试上限（按 error run 计数——只数中断，不数用户主动的暂停/完成）：
// 连续多次中断不再自动恢复（防崩溃循环烧 LLM 账单），超限时任务落 aborted
// 由用户手动重新触发。重投与其它 run 生产者（继续/续接）的毫秒级竞态由
// agent_run 的部分唯一索引判定（每任务至多一个存活 run），先建者赢。

// messagePublisher 把落库的时间线消息广播给对话的实时订阅者（*convstream.Publisher 满足）。
type messagePublisher interface {
	PublishMessage(ctx context.Context, conversationID string, msg any) error
}

// RunRecoveryMonitor 定期回收僵尸 run 并重投。
type RunRecoveryMonitor struct {
	pool          *pgxpool.Pool
	wc            *worker.Client
	agentRuns     *agentrun.Store
	tasks         *task.Store
	graph         *explorationgraph.Store // 判定停驻（只剩等人批准的事）的任务不重投；nil = 不判定（测试）
	conversations *conversation.Store
	publisher     messagePublisher
	logger        zerolog.Logger
	interval      time.Duration
	timeout       time.Duration
	maxAttempts   int
}

// StartRunRecoveryMonitor 启动僵尸 run 回收循环（非阻塞）。interval、timeout、maxAttempts
// 取自配置（runner.run_recovery_*），加载配置时已校验均 > 0。
func StartRunRecoveryMonitor(ctx context.Context, pool *pgxpool.Pool, wc *worker.Client,
	agentRuns *agentrun.Store, tasks *task.Store, graph *explorationgraph.Store, conversations *conversation.Store,
	publisher messagePublisher, logger zerolog.Logger, interval, timeout time.Duration, maxAttempts int) {
	m := &RunRecoveryMonitor{
		pool:          pool,
		wc:            wc,
		agentRuns:     agentRuns,
		tasks:         tasks,
		graph:         graph,
		conversations: conversations,
		publisher:     publisher,
		logger:        logger.With().Str("component", "run_recovery_monitor").Logger(),
		interval:      interval,
		timeout:       timeout,
		maxAttempts:   maxAttempts,
	}
	go func() {
		ticker := time.NewTicker(m.interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := m.recoverOnce(ctx); err != nil {
					m.logger.Error().Err(err).Msg("僵尸 run 回收失败")
				}
			}
		}
	}()
	m.logger.Info().
		Dur("interval", interval).
		Dur("timeout", timeout).
		Int("max_attempts", m.maxAttempts).
		Msg("僵尸 run 回收监控已启动")
}

// recoverOnce 扫描并回收僵尸 run、重投搁浅任务。
//
// 僵尸判定只看 run 的存活心跳：在跑（running）且超过 timeout 没有续约。心跳由持有这轮 run
// 的进程在「有新的操作开始、或有未到期的在途操作」时续约，所以进程被硬杀、或活着但卡住了
// 都会落入这里，而在等一个有超时的长操作时不会。时间一律取库端 now()，续约与判定同一口钟。
// 不限任务状态：进程死在任务终态之后（停止已落库、handler 没跑到回写）同样留下 running
// 脏行——终态任务只收行，不重投。
func (m *RunRecoveryMonitor) recoverOnce(ctx context.Context) error {
	rows, err := m.pool.Query(ctx, `
		SELECT ar.id::text, ar.task_id::text, t.paused, t.status::text,
		       COALESCE((SELECT c.id::text FROM conversation c WHERE c.task_id = t.id LIMIT 1), ''),
		       (SELECT count(*) FROM agent_run a2
		         WHERE a2.task_id = ar.task_id AND a2.status = 'error' AND a2.seq > t.retry_floor_seq)
		FROM agent_run ar
		JOIN task t ON t.id = ar.task_id
		WHERE ar.status = 'running'
		  AND ar.heartbeat_at < NOW() - $1 * INTERVAL '1 second'
	`, int(m.timeout.Seconds()))
	if err != nil {
		return err
	}
	defer rows.Close()

	type zombie struct {
		runID, taskID, conversationID string
		paused                        bool
		terminal                      bool
		attempts                      int
	}
	var zombies []zombie
	for rows.Next() {
		var z zombie
		var status string
		if err := rows.Scan(&z.runID, &z.taskID, &z.paused, &status, &z.conversationID, &z.attempts); err != nil {
			return err
		}
		z.terminal = status != "active"
		zombies = append(zombies, z)
	}
	if err := rows.Err(); err != nil {
		return err
	}

	for _, z := range zombies {
		// 暂停中/已终态的任务：只回收僵尸 run 行（审计面不留 running 脏态），
		// 不重投、不计中断次数——恢复分别由继续操作 / 任务终态判定驱动。
		if z.paused || z.terminal {
			m.logger.Info().
				Str("agent_run_id", z.runID).
				Str("task_id", z.taskID).
				Bool("paused", z.paused).
				Bool("terminal", z.terminal).
				Msg("暂停/终态任务存在僵尸 run，仅回收 run 行（不重投）")
			if _, err := m.agentRuns.ReclaimStale(ctx, z.runID, agentrun.StatusAborted, m.timeout); err != nil {
				m.logger.Error().Err(err).Str("agent_run_id", z.runID).Msg("僵尸 run 行回收失败")
			}
			continue
		}

		m.logger.Warn().
			Str("agent_run_id", z.runID).
			Str("task_id", z.taskID).
			Int("attempts", z.attempts).
			Dur("timeout", m.timeout).
			Msg("检测到僵尸 run（存活心跳停止续约），回收并重投")

		// 旧 run 标记失败（UI 与审计如实反映中断）。回收以心跳仍过期为前置：扫描之后刚续约的
		// run 还活着，回收落空即不处置；回收失败也不处置——任务仍归旧 run，重投会让两轮同时跑。
		reclaimed, err := m.agentRuns.ReclaimStale(ctx, z.runID, agentrun.StatusError, m.timeout)
		if err != nil {
			m.logger.Error().Err(err).Str("agent_run_id", z.runID).Msg("旧 run 标记失败，本轮不处置")
			continue
		}
		if !reclaimed {
			m.logger.Info().Str("agent_run_id", z.runID).Msg("run 在扫描之后已续约或已落定，不回收")
			continue
		}

		// 尝试上限：反复中断防崩溃循环（每次重投都从 planner 重新规划）。次数从任务最近一次续接
		// 数起（task.retry_floor_seq）。
		if z.attempts >= m.maxAttempts {
			m.abortAfterRetries(ctx, z.taskID, z.conversationID, z.attempts)
			continue
		}

		m.redispatchPlanner(ctx, z.taskID, z.conversationID)
	}
	if err := m.recoverOrphanPending(ctx); err != nil {
		m.logger.Error().Err(err).Msg("孤儿 pending run 回收失败")
	}
	return m.recoverStranded(ctx)
}

// recoverOrphanPending 回收队列里已不存在的 pending run。只看 pending 超过 timeout 的行：
// 生产者先建 run 行再入队，刚建的行可能尚未入队。回收只认 pending（AbortPending），与 handler
// 领取互斥；任务随后由搁浅规则重投（暂停中、已终态的任务只收行，与僵尸 run 同口径）。
// 排队中的 run 没有存活心跳，年龄按建行时刻算。
func (m *RunRecoveryMonitor) recoverOrphanPending(ctx context.Context) error {
	rows, err := m.pool.Query(ctx, `
		SELECT id::text, task_id::text FROM agent_run
		WHERE status = 'pending' AND created_at < NOW() - $1 * INTERVAL '1 second'
	`, int(m.timeout.Seconds()))
	if err != nil {
		return err
	}
	type pendingRun struct{ runID, taskID string }
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (pendingRun, error) {
		var p pendingRun
		return p, r.Scan(&p.runID, &p.taskID)
	})
	if err != nil {
		return err
	}
	for _, p := range list {
		queued, err := m.wc.RunQueued(p.runID)
		if err != nil {
			m.logger.Warn().Err(err).Str("agent_run_id", p.runID).Msg("查询 run 的队列状态失败，本轮不回收")
			continue
		}
		if queued {
			continue // 仍在排队（积压）或正在被领取，交给 handler
		}
		aborted, err := m.agentRuns.AbortPending(ctx, p.runID)
		if err != nil {
			m.logger.Error().Err(err).Str("agent_run_id", p.runID).Msg("孤儿 pending run 回收失败")
			continue
		}
		if aborted {
			m.logger.Warn().Str("agent_run_id", p.runID).Str("task_id", p.taskID).
				Msg("pending run 已不在队列中（从未执行），回收后由搁浅规则重投")
		}
	}
	return nil
}

// recoverStranded 重投搁浅任务：active 且未暂停，却没有任何 pending/running
// run。暂停退出 → 继续的竞态窗口、enqueue 失败等泄漏都收口在此——「active
// 任务必有 run 在跑或排队」的不变式由此自愈。刚建 task 与 run 行之间的毫秒级
// 空窗由 30s 巡检间隔天然错过，不计入。
func (m *RunRecoveryMonitor) recoverStranded(ctx context.Context) error {
	rows, err := m.pool.Query(ctx, `
		SELECT t.id::text,
		       COALESCE((SELECT c.id::text FROM conversation c WHERE c.task_id = t.id LIMIT 1), ''),
		       (SELECT count(*) FROM agent_run a2
		         WHERE a2.task_id = t.id AND a2.status = 'error' AND a2.seq > t.retry_floor_seq)
		FROM task t
		WHERE t.status = 'active'
		  AND NOT t.paused
		  AND NOT EXISTS (
			SELECT 1 FROM agent_run r
			WHERE r.task_id = t.id AND r.status IN ('pending','running'))
	`)
	if err != nil {
		return err
	}
	defer rows.Close()

	type stranded struct {
		taskID, conversationID string
		attempts               int
	}
	var list []stranded
	for rows.Next() {
		var s stranded
		if err := rows.Scan(&s.taskID, &s.conversationID, &s.attempts); err != nil {
			return err
		}
		list = append(list, s)
	}
	if err := rows.Err(); err != nil {
		return err
	}

	for _, s := range list {
		if m.parked(ctx, s.taskID) {
			continue
		}
		m.logger.Warn().
			Str("task_id", s.taskID).
			Int("attempts", s.attempts).
			Msg("检测到搁浅任务（active 但无存活 run），重投 planner")

		if s.attempts >= m.maxAttempts {
			m.abortAfterRetries(ctx, s.taskID, s.conversationID, s.attempts)
			continue
		}

		m.redispatchPlanner(ctx, s.taskID, s.conversationID)
	}
	return nil
}

// parked 报告任务是否停驻：图上只剩等人批准的事（与规划者结束本轮运行同一判定，见
// TaskStats.OnlyAwaitingApproval）。停驻的任务没有可做的事，重投只会让新 run 立刻再停驻；
// 人的决定会投递新 run。判定失败按未停驻处理（照常重投，宁可多跑一轮）。
func (m *RunRecoveryMonitor) parked(ctx context.Context, taskID string) bool {
	if m.graph == nil {
		return false
	}
	st, err := m.graph.Stats(ctx, taskID)
	if err != nil {
		m.logger.Warn().Err(err).Str("task_id", taskID).Msg("统计任务图失败，按未停驻处理")
		return false
	}
	return st.OnlyAwaitingApproval()
}

// abortAfterRetries 中断次数达上限：任务落 aborted，并往对话时间线落终止节点（与用户停止、
// 运行出错同一口径——否则对话停在「工作中」的最后一条消息，看不出任务已被终止
// 及原因）。节点只由真正完成迁移的一方落，任务已被别处终止时不重复。
func (m *RunRecoveryMonitor) abortAfterRetries(ctx context.Context, taskID, conversationID string, attempts int) {
	reason := "运行中断 " + strconv.Itoa(attempts) + " 次，已停止自动恢复；排除原因后可在对话里续接任务"
	m.logger.Warn().Str("task_id", taskID).Int("attempts", attempts).Int("limit", m.maxAttempts).
		Msg("中断次数达上限，任务落 aborted（请手动重新触发）")
	applied, err := m.tasks.Abort(ctx, taskID, task.EndingRetries, reason)
	if err != nil {
		m.logger.Error().Err(err).Str("task_id", taskID).Msg("任务落 aborted 失败")
		return
	}
	if applied {
		appendTaskStatus(ctx, m.conversations, m.publisher, m.logger, conversationID,
			conversation.TaskStatusAborted, "任务已中止", map[string]any{"ending": string(task.EndingRetries), "reason": reason})
	}
}

// redispatchPlanner 以全新 agent_run 重投 planner（探索图历史保留，认知循环
// 从头规划）；失败仅告警，下一轮巡检重试。该 task 已有存活 run 时（与继续/
// 续接的毫秒级竞态，部分唯一索引判定）跳过——先建者赢。
func (m *RunRecoveryMonitor) redispatchPlanner(ctx context.Context, taskID, conversationID string) {
	newID, err := m.agentRuns.Create(ctx, agentrun.NewParams{
		TaskID: taskID,
	})
	if err != nil {
		if errors.Is(err, agentrun.ErrLiveRunExists) {
			m.logger.Info().Str("task_id", taskID).
				Msg("已有存活 run，跳过重投（并发生产者先建）")
			return
		}
		m.logger.Error().Err(err).Str("task_id", taskID).Msg("创建恢复 run 失败")
		return
	}
	if _, _, err := m.wc.Enqueue(ctx, worker.RoleAgent, worker.Payload{
		AgentRunID:     newID,
		TaskID:         taskID,
		ConversationID: conversationID,
		TaskRole:       worker.RoleAgent,
	}); err != nil {
		m.logger.Error().Err(err).Str("task_id", taskID).Str("new_agent_run_id", newID).
			Msg("恢复 run 入队失败")
		// 未入队的 pending 行永远不会被消费，却会让本巡检把任务视为「有存活 run」而
		// 不再重投。标 aborted（从未执行，不计入中断次数），下一轮巡检自然重试。
		if aerr := m.agentRuns.SetAborted(context.WithoutCancel(ctx), newID); aerr != nil {
			m.logger.Error().Err(aerr).Str("new_agent_run_id", newID).Msg("撤销未入队的恢复 run 失败")
		}
		return
	}
	m.logger.Info().
		Str("task_id", taskID).
		Str("new_agent_run_id", newID).
		Msg("planner 重投完成")
}
