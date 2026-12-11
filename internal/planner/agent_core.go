package planner

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/rs/zerolog"

	"github.com/V3teran/liusha/internal/bus"
	"github.com/V3teran/liusha/internal/constants"
	"github.com/V3teran/liusha/internal/explorationgraph"
)

// Agent 是异步规划 Agent
//
// 职责：
// - 监听 EventVerificationPassed/Refuted 事件
// - 根据探索图生成新的 Action
// - 发布 EventActionProposed 事件
type Agent struct {
	taskID        string
	agentRunID    string // 本轮认知循环的 agent_run.id（模型调用归属）
	graph         *explorationgraph.Store
	planner       GraphPlanner
	eventBus      bus.EventBus
	logger        zerolog.Logger
	functionTools []string      // function_tools 白名单
	pollInterval  time.Duration // 轮询间隔（作为兜底）

	// onConverged 把收敛直接通知完成检测器（控制信号，不走可丢的事件总线），带上
	// 收敛所依据的目标：任务落 completed 时以它为前置，期间目标被改写则不结束任务。
	onConverged func(reason string, basis explorationgraph.GoalBasis)

	// onParked 通知完成检测器：图上只剩等人批准的事，本轮运行停驻（任务保持进行中，人的决定
	// 再唤醒它）。nil = 不停驻（测试）。
	onParked func(reason string)

	// reviewer 复核收尾与关闭（见 closing_review.go）；nil = 不复核，直接落定。reviews 记着复核方
	// 对每一项的结论，仍不同意的随规划输入交给模型。wrapUpNote 是最近一次落定的收尾的说明，收敛时
	// 成为任务的结束说明；此后又排了动作或立了方向即作废。只在 Run 的事件循环内读写。
	reviewer   ClosingReviewer
	reviews    reviewLedger
	wrapUpNote string

	// conclusion 是上一次规划「本轮不再新增动作」的结论（收尾或等待），图面不变时
	// 复用（见 conclusion）。只在 Run 的事件循环内读写；进程内状态，新 run 从零开始，
	// 首轮规划重新求解一次。
	conclusion *conclusion

	// 重规划请求（经 RequestReplan 发出）：replanCh 容量 1，未消费前的多次请求合并为
	// 一次，请求逐条保留（按理由去重）。
	replanCh       chan struct{}
	replanMu       sync.Mutex
	replanRequests []replanRequest

	// roundCancel 取消在途的那一轮规划，roundAborted 记下它是被目标改写取代的（见
	// RequestReplan 与 planningRound）。规划只在 Run 的事件循环里一轮一轮地跑，这两个
	// 字段只在那一轮的开头与结尾改写；RequestReplan 从别的协程调用，用锁保护。
	roundMu      sync.Mutex
	roundCancel  context.CancelFunc
	roundAborted bool

	stopCh chan struct{}

	// activity 把冷却期登记到所属 run 的存活心跳（见 holdCooldown）；nil = 不登记。
	activity RunActivity
	// cooldownRelease 撤销当前冷却期的登记；没有登记或已撤销时为 nil。只在 Run 的事件循环内读写。
	cooldownRelease func()

	// 规划失败后的冷却：planFailures 是连续失败的次数（成功即清零），planRetryAt 是下一次
	// 可以再规划的最早时刻；planHardFailures 是其中连续非瞬时的次数（见 planFailure）。只在
	// Run 的事件循环内读写。
	planFailures     int
	planHardFailures int
	planRetryAt      time.Time

	// actionBudget 是动作预算（0 = 不限）：已执行动作达上限后不再启动新一轮规划，等在途动作与
	// 待验证假设落定，由完成检测器按预算收尾——避免预算已满还白烧规划调用。
	actionBudget int

	// planBackoffBase 是冷却时长的起点（缺省 5 秒，见 planBackoff）；测试把它调小。
	planBackoffBase time.Duration
}

// AgentConfig 配置
type AgentConfig struct {
	TaskID        string
	AgentRunID    string // 本轮认知循环的 agent_run.id（模型调用归属）
	Graph         *explorationgraph.Store
	Planner       GraphPlanner
	EventBus      bus.EventBus
	Logger        zerolog.Logger
	PollInterval  time.Duration                                         // 默认 10s
	FunctionTools []string                                              // function_tools 白名单（agent 配置；nil=拒绝，[]=空集，["*"]=全量）
	ActionBudget  int                                                   // 动作预算（0 = 不限；用尽后停止新规划，等待在途工作落定）
	OnConverged   func(reason string, basis explorationgraph.GoalBasis) // 收敛通知（必填：任务结束靠它）
	OnParked      func(reason string)                                   // 停驻通知：只剩等人批准的事时结束本轮运行
	Reviewer      ClosingReviewer                                       // 收尾与关闭的复核（nil = 不复核）
	// Activity 把规划失败后的冷却期登记到所属 run 的存活心跳（nil = 不登记）：冷却是有期限的
	// 等待，不是停摆，见 holdCooldown。
	Activity RunActivity
}

// NewAgent 创建 planner Agent。
func NewAgent(cfg AgentConfig) *Agent {
	if cfg.PollInterval == 0 {
		cfg.PollInterval = 10 * time.Second
	}

	return &Agent{
		taskID:        cfg.TaskID,
		agentRunID:    cfg.AgentRunID,
		graph:         cfg.Graph,
		planner:       cfg.Planner,
		eventBus:      cfg.EventBus,
		logger:        cfg.Logger.With().Str("agent", constants.AgentCodePlanner).Logger(),
		functionTools: cfg.FunctionTools,
		actionBudget:  cfg.ActionBudget,
		activity:      cfg.Activity,
		pollInterval:  cfg.PollInterval,
		onConverged:   cfg.OnConverged,
		onParked:      cfg.OnParked,
		reviewer:      cfg.Reviewer,
		replanCh:      make(chan struct{}, 1),
		stopCh:        make(chan struct{}),
	}
}

// replanRequest 是一次待处理的重规划请求。seen 是发起方作出判断时所见的图面：请求只在
// 这个前提仍成立时有效（见 liveReplanReasons）；为空的请求无条件有效——目标调整发起的
// 请求，前提就是目标变了。
type replanRequest struct {
	reason string
	seen   *explorationgraph.Surface
}

// RequestReplan 请求一次强制重规划：不看是否还有待执行动作，带着理由再规划一轮。seen 是
// 发起方作出判断时所见的图面，处理时图面已有实质进展的请求作废；nil 表示无条件有效
// （目标被调整）。未消费前的多次请求合并为一次，各来源的请求逐条保留（相同理由只留一条）。
//
// 目标被调整时，在途的那一轮规划当场作废：它的结论以旧目标为依据，落图时注定被拒
// （ErrGoalChanged），等它跑完只是白等——模型慢时一轮要几分钟，用户的调整迟迟不生效。
// 监察者的请求带着它所见的图面，不打断在途的这一轮：那不是注定作废的。
func (a *Agent) RequestReplan(reason string, seen *explorationgraph.Surface) {
	a.replanMu.Lock()
	if !slices.ContainsFunc(a.replanRequests, func(r replanRequest) bool { return r.reason == reason }) {
		a.replanRequests = append(a.replanRequests, replanRequest{reason: reason, seen: seen})
	}
	a.replanMu.Unlock()
	select {
	case a.replanCh <- struct{}{}:
	default:
	}
	if seen == nil {
		a.roundMu.Lock()
		a.roundAborted = true
		cancel := a.roundCancel
		a.roundMu.Unlock()
		if cancel != nil {
			cancel()
		}
	}
}

// planningRound 跑一轮规划，期间登记它的取消函数。被目标改写取代的那一轮不算失败：
// 带着新目标的下一轮（重规划请求已在队列里）紧接着开始。只认取代带来的那两种结局——被取消，
// 或落图时发现目标已改写；同一轮里别的失败（输入超长、模型配置错误……）照常交给 planFailure，
// 不因恰好撞上目标改写就被吞掉。
func (a *Agent) planningRound(ctx context.Context, round func(context.Context) error) error {
	roundCtx, cancel := context.WithCancel(ctx)
	a.roundMu.Lock()
	a.roundCancel, a.roundAborted = cancel, false
	a.roundMu.Unlock()
	defer func() {
		cancel()
		a.roundMu.Lock()
		a.roundCancel = nil
		a.roundMu.Unlock()
	}()

	err := round(roundCtx)
	a.roundMu.Lock()
	aborted := a.roundAborted
	a.roundMu.Unlock()
	if aborted && ctx.Err() == nil &&
		(errors.Is(err, context.Canceled) || errors.Is(err, explorationgraph.ErrGoalChanged)) {
		a.logger.Info().Err(err).Msg("任务目标已被调整，在途的这一轮规划作废")
		return nil
	}
	return err
}

// takeReplanRequests 取走全部待处理的重规划请求。
func (a *Agent) takeReplanRequests() []replanRequest {
	a.replanMu.Lock()
	defer a.replanMu.Unlock()
	requests := a.replanRequests
	a.replanRequests = nil
	return requests
}
