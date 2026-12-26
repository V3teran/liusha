// scheduler.go 实现定时下发：轮询 cron_schedule.next_run_at 到点的模板 → 克隆一个新
// assignment（source=direct，schedule_id 指回模板）→ 每个 brief 条目展开一个 task（建会话 +
// enqueue，brief 即任务目标）→ 回写 last_run_at/next_run_at。
// 模板条目恒为用户编写的 brief（唯一写入方 CreateSchedule）。单副本够用；api 多副本时
// 需另抽 leader 选举。

package dispatch

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/rs/zerolog"

	"github.com/V3teran/liusha/internal/agentrun"
	"github.com/V3teran/liusha/internal/assignment"
	"github.com/V3teran/liusha/internal/conversation"
	"github.com/V3teran/liusha/internal/cronschedule"
	"github.com/V3teran/liusha/internal/task"
	"github.com/V3teran/liusha/internal/worker"
)

// cronPollInterval 是 Scheduler 轮询 cron_schedule 到点模板的周期。
const cronPollInterval = 30 * time.Second

// Scheduler 持有定时下发轮询所需的全部依赖。
type Scheduler struct {
	Schedules     *cronschedule.Store
	Assignments   *assignment.Store
	Tasks         *task.Store
	AgentRuns     *agentrun.Store
	Enq           *worker.Client
	Dispatcher    *Service            // 复用 expandItem（与单发/StartConversation 同展开逻辑）
	Conversations *conversation.Store // 代理捕获会话流（nil 时 cron 展开 task 不绑会话）
	Logger        zerolog.Logger
}

// Run 阻塞轮询直到 ctx 取消；ctx 取消前再兜最后一轮，避免关停瞬间刚好错过一次到点模板。
func (s *Scheduler) Run(ctx context.Context) {
	s.Logger.Info().Dur("interval", cronPollInterval).Msg("cron scheduler started")
	ticker := time.NewTicker(cronPollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			// 关停前兜最后一轮（不随被取消的 ctx 走）：关停瞬间到点而未被轮询赶上的模板
			// 不因关停错过——认领（MarkFired）保证多副本与重试下至多一次。
			s.fireDue(context.Background())
			return
		case <-ticker.C:
			s.fireDue(ctx)
		}
	}
}

// fireDue 找出全部到点模板并逐个触发；单个模板失败不影响其余模板（记 Warn 继续）。
func (s *Scheduler) fireDue(ctx context.Context) {
	due, err := s.Schedules.ListDue(ctx, time.Now())
	if err != nil {
		s.Logger.Warn().Err(err).Msg("cron ListDue 失败（下轮重试）")
		return
	}
	for _, sched := range due {
		if err = s.fireOne(ctx, sched); err != nil {
			s.Logger.Warn().Err(err).Str("schedule_id", sched.ID).Msg("cron 触发失败（模板保留待下轮重试）")
			continue
		}
	}
}

// fireOne 触发单个到点模板：认领本次触发（回写 last/next_run_at）→ 克隆 assignment → 展开每个
// item 成 task。
//
// 先认领、再产生副作用：认领是带「仍是这次到点、仍启用」前置的单条 UPDATE，多副本同时到点、
// 或读出之后被停用，都只有认领成功的一方往下走——认领排在克隆之后时，没认领到的副本已经建好
// 批次、入了队。代价是至多一次：认领之后、展开之前进程退出，这次触发就此错过（与停用期间
// 错过的不补跑同一口径），不会重复克隆一个批次。认领之前的失败（LLM 未就绪、场景不可用）
// 不推进 next_run_at，下轮重试。
//
// 展开失败的单个 item 不回滚已建的 assignment/其余 item（与 API 单发路径"前面失败直接返错，
// 不留中间状态"不同——这里是批量+定时场景，部分失败不该拖累整批，失败的 item 记 Warn 跳过）。
func (s *Scheduler) fireOne(ctx context.Context, sched cronschedule.Schedule) error {
	// 到点触发前校验 LLM 就绪：未就绪返回错误走「模板保留待下轮重试」的现成路径——
	// 配置恢复后定时任务自动续上；不得在未就绪时先克隆出 assignment（部分状态）。
	if err := s.Dispatcher.requireLLMReady(ctx); err != nil {
		return err
	}
	var items []cronschedule.Item
	var err error
	if err = json.Unmarshal(sched.Payload, &items); err != nil {
		return fmt.Errorf("unmarshal schedule %s payload: %w", sched.ID, err)
	}
	// 模板只引用存在且启用的场景（场景被引用时不可删除、停用）；仍按当前内容快照进任务。
	sc, err := s.Dispatcher.resolveScenario(ctx, &sched.Scenario)
	if err != nil {
		return fmt.Errorf("schedule %s 的场景 %s: %w", sched.ID, sched.Scenario, err)
	}

	ok, err := s.Schedules.MarkFired(ctx, sched.ID, time.Now(), *sched.NextRunAt)
	if err != nil {
		return fmt.Errorf("mark schedule %s fired: %w", sched.ID, err)
	}
	if !ok {
		// next_run_at 已被其他副本改写，或模板已被停用：本副本放弃
		s.Logger.Info().Str("schedule_id", sched.ID).Msg("定时模板已被其他副本触发或已停用，跳过")
		return nil
	}

	scheduleID := sched.ID
	// 模板条目是用户编写的目标描述（CreateSchedule 是模板的唯一写入方），
	// 克隆批次的来源即人工下发。
	asg, err := s.Assignments.Create(ctx, assignment.NewParams{
		Source:      assignment.SourceDirect,
		Title:       sched.Title,
		Constraints: sched.Constraints,
		ScheduleID:  &scheduleID,
	})
	if err != nil {
		return fmt.Errorf("clone assignment from schedule %s: %w", sched.ID, err)
	}

	for _, item := range items {
		// 与批量下发同一会话语义：每任务建独立会话并落用户 brief 消息（定时任务的执行
		// 现场是可观测资产，哑巴任务只能看结果不能看过程）。expandItem 链会话，展开成功后
		// 落 dispatched 节点（与立即下发同一口径：时间线的任务边界、推理轮数都按它取）。
		var expandErr error
		created, cerr := s.Conversations.CreateConversation(ctx, BriefTitle(item.Brief), "")
		if cerr != nil {
			expandErr = fmt.Errorf("create conversation: %w", cerr)
		} else if _, aerr := s.Conversations.AppendMessage(ctx, created.ID, conversation.RoleUser, conversation.KindMessage, item.Brief, nil); aerr != nil {
			expandErr = fmt.Errorf("append user message: %w", aerr)
		} else {
			if _, _, expandErr = s.Dispatcher.expandItem(ctx, asg.ID, item.Brief, created.ID, nil, 0, sc); expandErr == nil {
				s.Dispatcher.appendTaskStatus(ctx, created.ID, conversation.TaskStatusDispatched, conversation.TaskDispatchedSummary, nil)
			}
		}
		if expandErr != nil {
			s.Logger.Warn().Err(expandErr).Str("schedule_id", sched.ID).Str("assignment_id", asg.ID).
				Msg("cron 展开单个 item 失败（跳过，不影响本批其余 item）")
		}
	}

	s.Logger.Info().Str("schedule_id", sched.ID).Str("assignment_id", asg.ID).Int("items", len(items)).
		Msg("cron 定时模板已触发")
	return nil
}
