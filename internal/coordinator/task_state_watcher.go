// task_state_watcher.go 任务状态监视器：认知循环观察任务生命周期的唯一接入点。
//
// 暂停 / 继续 / 停止只写任务行（与 API 响应同事务生效，没有投递失败一说）；循环按固定
// 节奏读任务行，把终态与暂停转成进程内的停止信号。同一节奏也读自己这一轮 run 的行：恢复
// 监控回收一轮 run 只写 run 行（标 error / aborted）并重投后继 run，旧 run 要从这里知道
// 自己已被接手。

package coordinator

import (
	"context"
	"time"

	"github.com/rs/zerolog"

	"github.com/V3teran/liusha/internal/agentrun"
	"github.com/V3teran/liusha/internal/logx"
	"github.com/V3teran/liusha/internal/task"
)

// taskStateWatchInterval 是任务行的轮询周期。与运行协调器的裁定节奏（5s）对齐：人工操作的
// 生效延迟上限约为一个周期。
const taskStateWatchInterval = 5 * time.Second

// TaskStateReader 是监视需要的任务面（最小接口，*task.Store 天然满足）。
type TaskStateReader interface {
	GetByID(ctx context.Context, id string) (task.Task, error)
}

// RunStateReader 是监视需要的 run 行面（最小接口，*agentrun.Store 天然满足）。
type RunStateReader interface {
	GetByID(ctx context.Context, id string) (agentrun.Run, error)
}

// RulingPaused 是暂停退出的停止原因（导出供 runner 收尾分流）：
// executeTask 据此识别——run 落 aborted、task 保持 active、目标保持 open、
// 会话身份不回收（继续时复用）。
const RulingPaused RulingKind = "user_paused"

// RulingTerminated 是任务终态退出的停止原因：任务行已被停止侧置为终态
// （用户停止 / 判死），本 run 携此原因落 aborted，收尾不再写任务行。
const RulingTerminated RulingKind = "task_terminated"

// RulingReclaimed 是本 run 被回收的停止原因：run 行已不是 running——运行恢复器判它停摆
// （存活心跳停止续约）并重投了后继 run，或任务暂停、终态时只回收了 run 行。本 run 携此原因
// 退出，收尾不写 run 行与任务行，沙盒任务资源跟随后继 run（见 runner 的 executeTask）。
const RulingReclaimed RulingKind = "run_reclaimed"

// TaskStateWatcher 轮询任务行与本 run 的行：终态、暂停或本 run 被回收即停 agents、携停止原因结束
// 本 run；目标被调整即通知（规划者立即按新目标重规划、监察者立即复核在途动作）。通知只让
// 变化更快生效，正确性不依赖它：规划结论以目标依据为前置落图（见 explorationgraph.GoalBasis）。
type TaskStateWatcher struct {
	taskID        string
	runID         string // 本轮认知循环的 agent_run.id
	tasks         TaskStateReader
	runs          RunStateReader
	goal          string                  // 上次看到的目标（run 开始时的根目标）
	stopRun       func(reason RulingKind) // 停 agents 并以 reason 结束本 run
	onGoalChanged func()                  // 目标被调整
	logger        zerolog.Logger
	// interval 是轮询周期；零值取 taskStateWatchInterval（测试调小）。
	interval time.Duration
	// wakeCh 是「现在就看一眼」的请求（容量 1，未消费前的多次请求合并），由 start 建。
	wakeCh chan struct{}
}

// start 启动轮询，返回停止函数。只等 ctx 退出是不够的：run 被中止后 ctx 依然存活（它
// 归 asynq 任务，不随运行协调器的中止取消），停止函数须能主动叫停轮询，否则收尾的
// defer 链会卡在这里、任务终态落不了库。
func (w *TaskStateWatcher) start(ctx context.Context) (stop func()) {
	done := make(chan struct{})
	stopCh := make(chan struct{})
	w.wakeCh = make(chan struct{}, 1)
	logx.Go(w.logger, "task-state-watcher", func() {
		defer close(done)
		interval := w.interval
		if interval <= 0 {
			interval = taskStateWatchInterval
		}
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-stopCh:
				return
			case <-ticker.C:
			case <-w.wakeCh:
			}
			if w.observe(ctx) {
				return
			}
		}
	})
	return func() {
		close(stopCh)
		<-done
	}
}

// Wake 请求现在就看一眼任务行：接口层改了这个任务（指派、追加要求、暂停、停止……）之后调用，
// 不等下一个周期。正确性不依赖它——周期观察照旧。
func (w *TaskStateWatcher) Wake() {
	if w.wakeCh == nil {
		return
	}
	select {
	case w.wakeCh <- struct{}{}:
	default:
	}
}

// observe 读一次 run 行与任务行并据此处置，返回本 run 是否已被结束。读失败记录后等下一轮。
//
// run 行先于任务行：回收一旦落定，再按任务状态收尾就多此一举（去写已被别人写过的 run 行、
// 释放已归后继 run 的沙盒资源）。
func (w *TaskStateWatcher) observe(ctx context.Context) bool {
	if w.runs != nil {
		run, err := w.runs.GetByID(ctx, w.runID)
		switch {
		case err != nil:
			w.logger.Warn().Err(err).Msg("读取 run 行失败（下轮重试）")
		case run.Status != agentrun.StatusRunning:
			w.logger.Info().Str("status", string(run.Status)).Msg("观察到本 run 已被回收，停止 agents 并结束本 run")
			w.stopRun(RulingReclaimed)
			return true
		}
	}
	tk, err := w.tasks.GetByID(ctx, w.taskID)
	if err != nil {
		w.logger.Warn().Err(err).Msg("读取任务行失败（下轮重试）")
		return false
	}
	switch {
	case tk.Status != task.StatusActive:
		w.logger.Info().Str("status", string(tk.Status)).Msg("观察到任务终态，停止 agents 并结束本 run")
		w.stopRun(RulingTerminated)
		return true
	case tk.Paused:
		// 任务行保持 active+paused，探索图与工作区原样保留，继续时全新 run 从图续跑。
		w.logger.Info().Msg("观察到任务暂停，停止 agents 并结束本 run")
		w.stopRun(RulingPaused)
		return true
	}
	if tk.Goal != w.goal {
		w.goal = tk.Goal
		w.logger.Info().Msg("观察到任务目标被调整，通知规划者重规划、监察者复核")
		w.onGoalChanged()
	}
	return false
}
