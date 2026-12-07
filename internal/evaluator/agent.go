// Package evaluator 提供验证层（Agent），负责验证 Observation 并决定是否晋升为 Result 节点
package evaluator

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"

	"github.com/V3teran/liusha/internal/approval"
	"github.com/V3teran/liusha/internal/bus"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/logx"
	"github.com/V3teran/liusha/internal/reasoning"
	"github.com/google/uuid"
)

// pollBatchSize 是单轮轮询最多圈定的待验证假设数。判定是重操作
// （机器复放 + judge ReAct），轮询按批推进即可。
const pollBatchSize = 32

// maxVerifyAttempts 是同一假设的验证失败上限：超过后标记为验证失败并出圈
// （复现配方反复执行失败意味着配方损坏，重试无意义——烧 LLM 不解决问题）。
const maxVerifyAttempts = 3

// maxVerifyTimeouts 是同一条假设连续超时的豁免次数：头几次超时不计入失败次数（可能是模型
// 一时慢），超过之后的每一次都计入。超时的那次验证整轮作废——实测一个任务里 39 次超时，
// 评估者约三分之二的调用花在这些被丢弃的重试上；一条假设反复跑到超时，多半是它要的取证
// 本来就超出一次验证的时限，无限重试只是每十分钟白烧一轮。
const maxVerifyTimeouts = 2

// defaultVerifyTimeout 是一次验证（复现 + 判定）的缺省时间上限（调用方未传 VerifyTimeout 时使用）。
// 成功验证的耗时中位约 78 秒、p90 约 360 秒；超过它的那次作废，假设保持待验证、下轮重试。
const defaultVerifyTimeout = 10 * time.Minute

// Agent 是持续运行的验证 Agent
//
// 职责：
// - 定时轮询图上待验证的假设（observation，verification_status=pending）
// - 经 PromotionGate 复现门验证后晋升为 result 节点
// - 发布 EventVerificationPassed/Refuted 事件
//
// 去重分两层：
//   - 持久层：假设节点的验证状态（pending → confirmed/refuted）是验证
//     进度的唯一事实源，进程重启后轮询按它圈定剩余工作，不重验已有结论的假设；
//   - 进程层：verifying 集合防止并发轮询重复派发同一假设；verdicts
//     表按验证键（假设+配方联合哈希）去重——LLM 重提同一假设的同一配方时
//     沿用既有判定，不再烧 judge。
type Agent struct {
	taskID        string
	agentRunID    string         // 本轮认知循环的 agent_run.id（模型调用归属）
	gate          *PromotionGate // 使用具体类型
	eventBus      bus.EventBus
	graph         *explorationgraph.Store // 探索图存储
	approvals     approval.Gate           // 审批的门：机器预跑之前对配方里的请求把关（零值 = 没有规则）
	onApproval    func(ctx context.Context, req approval.Request)
	thoughts      reasoning.Tap // 输出流出口：没有复现就落定的那一轮由这里收尾（nil = 不流式）
	logger        zerolog.Logger
	maxConcurrent int
	pollInterval  time.Duration // 轮询间隔
	verifyTimeout time.Duration // 单次验证（复现 + 判定）的时间上限，由 step_llm_timeout 推导

	// inFlight 收口在途验证 goroutine：Run 退出前等它们落定（ctx 已取消时
	// 会快速返回），避免停机后仍向 bus/图写事件的竞态。
	inFlight sync.WaitGroup
	// fatal 承接异步判定中的致命错误（模型配置错误），由 Run 返回终结任务（容量 1：只需首个）。
	fatal chan error

	// verifying 是在途假设集合（观察节点 ID → 这次验证开始执行的时刻），事件与轮询并发触发时
	// 先到先得。还在排队等并发名额时值为零值：排队多久都不算过期。
	verifyingMu sync.Mutex
	verifying   map[string]time.Time

	// lockTimeout 是验证锁的过期时间，必须长于它守护的那次验证（verifyTimeout）：锁先到期，
	// 轮询会把还在验证的假设当成无人处理、再派一个工人从头验一遍（实测 39 次强制释放、24 次
	// 重复验证）。它只为卡死的验证兜底——验证 goroutine 正常会在结束时释放锁。
	lockTimeout time.Duration

	// verifyAttempts 记录各假设的验证失败次数（达上限后标记验证失败出圈）；verifyTimeouts
	// 记录连续超时的次数（见 maxVerifyTimeouts）。
	verifyAttemptsMu sync.Mutex
	verifyTimeouts   map[string]int
	verifyAttempts   map[string]int

	// verdicts 是验证键（假设+配方联合哈希）→ 既有判定的进程内去重表。
	// 持久去重靠假设节点的验证状态流转；本表只省"同验证键重复进 judge"的钱。
	verdictsMu sync.Mutex
	verdicts   map[string]priorVerdict
}

// priorVerdict 是同验证键命中时沿用的既有结论：验证对象是"假设+配方"，
// 沿用时反驳原因、理由与验证档位一并流转，保持图上标记形状一致。
type priorVerdict struct {
	status       explorationgraph.VerificationStatus // confirmed / refuted
	refuteReason string
	refuteDetail string
	tier         string
	source       string // 得出这个结论的假设节点（沿用时记进审计，追溯得到依据）
	resultID     string // 坐实时的结果节点（沿用即折叠为它的佐证）
}

// settled 报告这个结论能否沿用给同一「假设+配方」的再次验证：坐实，或证伪原因是对假设
// 与配方本身的判断（主张不成立、断言无鉴别力、配方缺陷）。证据没拿到（not_reproducible）
// 与读不到原因的证伪都不算定论——主张未被否定，规划者会安排重新取得后以
// 同一配方重报，届时必须重新复现，沿用会让一次限流或宕机永久判死真实的主张。
func (p priorVerdict) settled() bool {
	if p.status == explorationgraph.VerificationConfirmed {
		return true
	}
	switch p.refuteReason {
	case RefuteClaimInvalid, RefuteAssertNotDiscriminative, RefuteInvalidRecipe:
		return true
	}
	return false
}

// AgentConfig 配置
type AgentConfig struct {
	TaskID        string
	AgentRunID    string // 本轮认知循环的 agent_run.id（模型调用归属）
	Gate          *PromotionGate
	EventBus      bus.EventBus
	Graph         *explorationgraph.Store // 探索图存储
	Logger        zerolog.Logger
	MaxConcurrent int
	PollInterval  time.Duration // 轮询间隔，默认 5 秒
	// VerifyTimeout 是单次验证的时间上限（<=0 取 defaultVerifyTimeout）；装配层按
	// 2 × step_llm_timeout 推导，与规划者轮次预算、执行者看门狗同源。
	VerifyTimeout time.Duration
	// Approvals 是本任务的审批门：机器预跑之前对配方里的请求把关（见 screenPrerun；零值 = 没有
	// 规则）。评估者自己发起的调用（含重放）在工具链上过同一道门。
	Approvals approval.Gate
	// OnApproval 在验证要做的一步被拦下、假设转给人之后通知人（对话时间线的审批卡片；nil = 不通知）。
	OnApproval func(ctx context.Context, req approval.Request)
	// Thoughts 是评估者的输出流出口：没有复现就落定的那一轮在这里收尾（nil = 不流式）。
	Thoughts reasoning.Tap
}

// NewAgent 创建 evaluator Agent。
func NewAgent(cfg AgentConfig) *Agent {
	if cfg.MaxConcurrent <= 0 {
		cfg.MaxConcurrent = 1
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = 5 * time.Second // 默认 5 秒轮询一次
	}
	vt := cfg.VerifyTimeout
	if vt <= 0 {
		vt = defaultVerifyTimeout
	}

	return &Agent{
		fatal:         make(chan error, 1),
		taskID:        cfg.TaskID,
		agentRunID:    cfg.AgentRunID,
		gate:          cfg.Gate,
		eventBus:      cfg.EventBus,
		graph:         cfg.Graph,
		approvals:     cfg.Approvals,
		onApproval:    cfg.OnApproval,
		thoughts:      cfg.Thoughts,
		logger:        cfg.Logger.With().Str("agent", "evaluator").Logger(),
		maxConcurrent: cfg.MaxConcurrent,
		pollInterval:  cfg.PollInterval,
		verifyTimeout: vt,

		verifying:      map[string]time.Time{},
		verifyAttempts: map[string]int{},
		verifyTimeouts: map[string]int{},
		verdicts:       map[string]priorVerdict{},
		lockTimeout:    2 * vt,
	}
}

// Run 启动轮询循环（ctx 取消即停止）。
func (a *Agent) Run(ctx context.Context) error {
	if a.gate == nil {
		return fmt.Errorf("evaluator: PromotionGate is required")
	}
	if a.graph == nil {
		return fmt.Errorf("evaluator: Graph is required")
	}

	// 模型调用维度：判定调用归 task/本轮 run、角色 evaluator。
	ctx = llm.WithCallMeta(ctx, llm.CallMeta{TaskID: a.taskID, AgentRunID: a.agentRunID, Role: "evaluator"})

	// 在途验证跑在派生 ctx 上：任一退出路径（ctx 取消 / 致命错误）都先取消、再等它们
	// 落定后返回——生命周期只等待 Run，提前返回会让任务收尾与仍在跑的判定交错。
	ctx, cancel := context.WithCancel(ctx)
	defer func() {
		cancel()
		a.inFlight.Wait()
	}()

	// 唯一入口是从图上轮询待验证假设：执行者落图即待验证，不另发验证载荷——
	// 一次判定要数分钟，轮询间隔带来的几秒延迟可忽略，换来单一事实源。
	a.logger.Info().Dur("poll_interval", a.pollInterval).Msg("Evaluator Agent 启动")

	// 并发控制（信号量）
	sem := make(chan struct{}, a.maxConcurrent)

	ticker := time.NewTicker(a.pollInterval)
	defer ticker.Stop()

	// 首次立即执行一轮
	if err := a.pollAndVerify(ctx, sem); err != nil {
		a.logger.Error().Err(err).Msg("首次轮询失败")
	}

	for {
		select {
		case <-ctx.Done():
			a.logger.Info().Msg("Agent 停止（context done），等待在途验证落定")
			return ctx.Err()

		case err := <-a.fatal:
			a.logger.Error().Err(err).Msg("模型配置错误，判定无法继续；取消在途验证")
			return err

		case <-ticker.C:
			if err := a.pollAndVerify(ctx, sem); err != nil {
				logx.ErrorUnlessCanceled(a.logger, err).Err(err).Msg("轮询验证失败")
			}
		}
	}
}

// isVerifying 报告假设是否正在验证（锁存在且未过期）。只读快照：真正的占用仍以
// tryAcquire 的原子判断为准，这里只用来让轮询跳过在途假设、省掉无谓的解析。
func (a *Agent) isVerifying(observationID string) bool {
	a.verifyingMu.Lock()
	defer a.verifyingMu.Unlock()
	_, exists := a.verifying[observationID]
	return exists && !a.lockExpired(observationID)
}

// lockExpired 报告一次验证是否卡死：开始执行已经超过 lockTimeout。调用方持有 verifyingMu。
// 排队中的验证（时刻为零值）不过期。
func (a *Agent) lockExpired(observationID string) bool {
	started := a.verifying[observationID]
	return !started.IsZero() && time.Since(started) >= a.lockTimeout
}

// tryAcquire 尝试把假设标记为"验证中"。返回 false 表示已在途，跳过。
// 锁过期（验证 goroutine 疑似卡死）则强制释放并重新获取。此刻只是排上队：验证什么时候
// 真正开始由 markRunning 记下。
func (a *Agent) tryAcquire(observationID string) bool {
	a.verifyingMu.Lock()
	defer a.verifyingMu.Unlock()

	if _, exists := a.verifying[observationID]; exists {
		if !a.lockExpired(observationID) {
			return false // 还在途（排队或验证中），拒绝重复获取
		}

		// 锁已过期，强制释放
		a.logger.Warn().
			Str("observation_id", observationID).
			Dur("timeout", a.lockTimeout).
			Msg("验证锁过期（验证疑似卡死），强制释放并重新获取")
	}

	a.verifying[observationID] = time.Time{}
	return true
}

// markRunning 记下验证真正开始的时刻：锁的年龄从这里算，排队等并发名额的时间不算——积压
// 时排队可以远比一次验证久，把排队算进去会让还在排队的假设被判成卡死而重复派发。
func (a *Agent) markRunning(observationID string) {
	a.verifyingMu.Lock()
	defer a.verifyingMu.Unlock()
	if _, queued := a.verifying[observationID]; queued {
		a.verifying[observationID] = time.Now()
	}
}

// release 解除"验证中"标记（判定落定或出错重试前调用）。
func (a *Agent) release(observationID string) {
	a.verifyingMu.Lock()
	defer a.verifyingMu.Unlock()
	delete(a.verifying, observationID)
}

// pollAndVerify 圈定待验证假设（verification_status=pending）并逐个过复现门。
//
// evaluator 的管辖范围只有假设：事实是 executor 写入即终态的观察，出处即信任，
// 无流转、无晋升、不消耗验证预算——planner 直接从图读取。result 节点因此只承载
// 经判定坐实的主张，不承载事实。
func (a *Agent) pollAndVerify(ctx context.Context, sem chan struct{}) error {
	observations, err := a.graph.ListHypotheses(
		ctx, a.taskID, explorationgraph.VerificationPending, pollBatchSize)
	if err != nil {
		return fmt.Errorf("查询待验证 observation 失败: %w", err)
	}

	if len(observations) == 0 {
		return nil
	}

	a.logger.Debug().Int("count", len(observations)).Msg("发现待验证 observation")

	dispatched := 0
	for _, obs := range observations {
		// 在途假设先跳过：验证进行中时每轮重新解析只会重复告警（归一化失败的配方
		// 曾每 5s 告警一次）。
		if a.isVerifying(obs.ID) {
			continue
		}
		// 损坏的假设（content 非法、没有配方）永远无法验证：按配方缺陷一次出圈，
		// 不能只告警跳过——待验证的假设阻止任务收敛。
		claim, err := a.claimFromHypothesis(obs)
		if err != nil {
			a.logger.Warn().Err(err).Str("obs_id", obs.ID).Msg("假设无法解析出复现配方，按配方缺陷出圈")
			a.recordVerifyFailure(ctx, obs.ID, Claim{TaskID: a.taskID, NodeID: obs.ID}, err)
			continue
		}
		if a.dispatchVerification(ctx, obs.ID, claim, sem) {
			dispatched++
		}
	}

	if dispatched > 0 {
		a.logger.Info().Int("count", dispatched).Msg("启动验证任务")
	}

	return nil
}

// dispatchVerification 异步验证单个假设（信号量控制并发，先到先得防重入）。
// 返回是否启动了验证（false = 已在途，本次跳过）。
func (a *Agent) dispatchVerification(ctx context.Context, observationID string, claim Claim, sem chan struct{}) bool {
	if !a.tryAcquire(observationID) {
		a.logger.Debug().
			Str("observation_id", observationID).
			Msg("observation 验证中，跳过并发触发")
		return false
	}

	// 启动 goroutine，在其中获取信号量
	a.inFlight.Add(1)
	go func() {
		defer a.inFlight.Done()

		// 添加panic recovery，确保defer a.release()一定执行
		defer func() {
			if r := recover(); r != nil {
				a.logger.Error().
					Interface("panic", r).
					Str("observation_id", observationID).
					Msg("验证goroutine panic，已捕获并释放锁")
			}
		}()

		defer a.release(observationID) // 确保释放 verifying 锁

		// 获取信号量（可能阻塞，但不影响其他 observation 的调度）
		select {
		case sem <- struct{}{}:
			defer func() { <-sem }()
		case <-ctx.Done():
			a.logger.Debug().
				Str("observation_id", observationID).
				Msg("等待信号量期间 ctx 取消，跳过验证")
			return
		}

		a.markRunning(observationID)
		a.logger.Info().
			Str("observation_id", observationID).
			Msg("开始验证 observation")

		if err := a.verifyObservation(ctx, observationID, claim); err != nil {
			logx.ErrorUnlessCanceled(a.logger, err).
				Err(err).
				Str("observation_id", observationID).
				Msg("验证失败（保持待验证，下轮轮询重试）")
			a.recordVerifyFailure(ctx, observationID, claim, err)
		} else {
			a.clearTimeouts(observationID)
		}
	}()
	return true
}

// recordVerifyFailure 记一次验证失败；达上限后把假设出圈（证伪：verification_status=refuted、
// refute_reason 记原因；评估环节没跑通的落无定论：inconclusive、inconclusive_reason），轮询不再
// 圈定，审计链留档失败原因。
//
// 分流规则：
//   - LLM 侧瞬时故障（provider 网络/限流/超时）不计入重试阶梯——与具体假设无关，重试有意义；
//   - 目标侧不可达（复现通道包装为 ErrTargetUnreachable）计入阶梯，耗尽按复放失败
//     （not_reproducible）出圈：目标可能长期宕机，无限重试会让任务永不收敛并持续打目标；
//   - 确定性配方缺陷（复现通道包装为 ErrInvalidRecipe）——重放同样配方必然同样失败，
//     立即终局出圈，不烧重试阶梯（通用原则：确定性错误 fail-fast）。
func (a *Agent) recordVerifyFailure(ctx context.Context, observationID string, claim Claim, cause error) {
	// 模型配置错误与具体假设无关：不进单条重试阶梯（否则每条假设都被误标验证失败
	// 出圈），上报为 evaluator 致命错误。
	if llm.IsConfigError(cause) {
		select {
		case a.fatal <- cause:
		default:
		}
		return
	}
	// 读不到约束与审批规则：验证没有开始，与具体假设无关，不计入失败上限
	if errors.Is(cause, ErrContextUnavailable) {
		a.logger.Warn().Str("observation_id", observationID).Err(cause).Msg("读不到约束与审批规则，验证将重试（不计入失败上限）")
		return
	}
	// 目标侧判定必须先于下面两项豁免：它们按文本识别网络 / 超时，会把目标宕机、挂起
	// 误当作 LLM provider 抖动无限豁免。任务停止导致的在途重放取消不算目标故障。
	targetUnreachable := errors.Is(cause, ErrTargetUnreachable)
	if targetUnreachable && errors.Is(cause, context.Canceled) {
		return
	}
	// timedOutPastStreak：这次是超时、且连续超时已过豁免次数——它要计入失败次数，不再走
	// 下面「模型服务瞬时故障」的豁免（超时错误按文本也会被那一道认成瞬时故障）。
	timedOutPastStreak := false
	if !targetUnreachable && isContextTimeoutError(cause) {
		timeouts := a.noteTimeout(observationID)
		if timeouts <= maxVerifyTimeouts {
			a.logger.Info().
				Str("observation_id", observationID).
				Int("consecutive_timeouts", timeouts).
				Msg("验证因超时失败（不计入失败上限，将重试）")
			return
		}
		a.logger.Warn().
			Str("observation_id", observationID).
			Int("consecutive_timeouts", timeouts).
			Msg("验证连续超时达上限，这次计入失败次数")
		timedOutPastStreak = true
	} else {
		a.clearTimeouts(observationID)
	}

	if !timedOutPastStreak && !targetUnreachable && isTransientProviderError(cause) {
		a.logger.Info().
			Str("observation_id", observationID).
			Msg("验证因 provider 瞬时故障失败（不计入失败上限）")
		return
	}

	a.verifyAttemptsMu.Lock()
	if errors.Is(cause, ErrInvalidRecipe) {
		// 确定性缺陷：重试无意义，直接视为耗尽（-1 为随后的 ++ 预留，
		// 审计计数与真实尝试次数一致）
		a.verifyAttempts[observationID] = maxVerifyAttempts - 1
	}
	a.verifyAttempts[observationID]++
	attempts := a.verifyAttempts[observationID]
	a.verifyAttemptsMu.Unlock()

	if attempts < maxVerifyAttempts {
		return
	}

	// 耗尽出圈分流：评估者侧基础设施失败（LLM 调用/输出解析反复失败）→ 无定论
	// （judge_unavailable）——机器重放可能全过、主张可能为真，只是评估环节没跑通，
	// 主张没有被检验，planner 可原方向重试；混标证伪会把真实主张当成走错的路（实测真漏洞
	// 因此出圈）。其余是证伪：复现通道认定的配方缺陷 → invalid_recipe（planner 视为换配方
	// 才有意义的方向）；目标反复不可达、复放反复失败 → not_reproducible（可换配方 / 换时机重试）。
	mark := hypothesisMark{status: explorationgraph.VerificationRefuted, reason: RefuteNotReproducible}
	switch {
	case errors.Is(cause, ErrJudgeUnavailable):
		mark = hypothesisMark{status: explorationgraph.VerificationInconclusive, reason: InconclusiveJudgeUnavailable}
	case errors.Is(cause, ErrInvalidRecipe):
		mark.reason = RefuteInvalidRecipe
	}

	a.logger.Warn().
		Str("observation_id", observationID).
		Str("status", string(mark.status)).
		Str("reason", mark.reason).
		Int("attempts", attempts).
		Msg("验证反复失败达上限，出圈")

	// 审计与出圈标记一同落定：invalid_recipe / judge_unavailable 都是验证结论（前者是配方
	// 无法被本门执行，后者是评估环节不可用），全链路可回放；只在落定之后才发布出圈事件。
	audit := map[string]interface{}{
		"reason":          cause.Error(),
		"verify_attempts": attempts,
	}
	if mark.status == explorationgraph.VerificationInconclusive {
		audit["inconclusive_reason"] = mark.reason
	} else {
		audit["refute_reason"] = mark.reason
	}
	if mark.reason == RefuteInvalidRecipe {
		audit["invalid_recipe"] = true
	}
	err := a.graph.SettleHypothesis(ctx, explorationgraph.HypothesisSettlement{
		Verification: explorationgraph.Verification{
			ID:        uuid.New().String(),
			TaskID:    a.taskID,
			NodeID:    observationID,
			Repro:     coalesceRepro(claim.Repro),
			Outcome:   mark.status,
			Evidence:  mustJSON(audit),
			CreatedAt: time.Now(),
		},
		Mark: mark.metadata(),
	})
	switch {
	case errors.Is(err, explorationgraph.ErrHypothesisSettled):
		a.logger.Info().Str("observation_id", observationID).Msg("假设已由另一轮验证落定，出圈作废")
		return
	case err != nil:
		// 没落定：假设仍待验证，下轮轮询会重新派发
		a.logger.Error().Err(err).Str("observation_id", observationID).Msg("出圈结论落定失败")
		return
	}
	if mark.status == explorationgraph.VerificationInconclusive {
		a.eventBus.PublishVerificationInconclusive(a.taskID, observationID)
		return
	}
	a.eventBus.PublishVerificationRefuted(a.taskID, observationID)
}

// coalesceRepro 把空配方归一为空对象：repro 落库列 NOT NULL，
// 审计记录绝不能因载荷形状静默丢失（曾致 7 条 invalid_recipe 判定零审计可查）。
func coalesceRepro(p json.RawMessage) json.RawMessage {
	if len(p) == 0 {
		return json.RawMessage(`{}`)
	}
	return p
}

var mustJSON = explorationgraph.MustJSON

// claimFromHypothesis 从 observation 节点解析出 Claim
func (a *Agent) claimFromHypothesis(obs explorationgraph.Node) (Claim, error) {
	var content struct {
		Statement  string          `json:"statement"`
		Impact     string          `json:"impact"`
		Suggestion string          `json:"suggestion"`
		Repro      json.RawMessage `json:"repro"`
	}

	if err := json.Unmarshal(obs.Content, &content); err != nil {
		return Claim{}, fmt.Errorf("%w: 解析 observation content 失败: %w", ErrInvalidRecipe, err)
	}

	if len(content.Repro) == 0 {
		return Claim{}, fmt.Errorf("%w: observation 缺少 repro 字段", ErrInvalidRecipe)
	}

	// 配方在执行者落图时已归一化（唯一一处）；归一化失败的原始配方原样派发，由复现门
	// 以确定性配方缺陷终局出圈——不在此丢弃，否则该假设永远待验证、任务无法收敛。
	// 构造 Content（用于晋升后的节点）：中立层词汇（impact/suggestion），安全域
	// 交付时由 deliverClaim 翻译成 remediation。impact/suggestion 按场景选填，空值不落空键。
	// 优先级取观察节点的（只在节点层一份）。
	payload := map[string]string{
		"statement": content.Statement,
	}
	if content.Impact != "" {
		payload["impact"] = content.Impact
	}
	if content.Suggestion != "" {
		payload["suggestion"] = content.Suggestion
	}
	attContent, err := json.Marshal(payload)
	if err != nil {
		return Claim{}, fmt.Errorf("构造 content 失败: %w", err)
	}

	return Claim{
		TaskID:   a.taskID,
		NodeID:   obs.ID,
		Repro:    content.Repro,
		Content:  attContent,
		Priority: string(obs.Priority),
		// 待验证的假设带着审批 ID，只能是人批准了它的复现配方（驳回的落无定论，不会回到待验证）
		ApprovalID: obs.ApprovalID(),
	}, nil
}

// noteTimeout 记一次连续超时，返回连续超时的次数。
func (a *Agent) noteTimeout(observationID string) int {
	a.verifyAttemptsMu.Lock()
	defer a.verifyAttemptsMu.Unlock()
	a.verifyTimeouts[observationID]++
	return a.verifyTimeouts[observationID]
}

// clearTimeouts 清掉连续超时的计数：这次验证不是因为超时结束的。
func (a *Agent) clearTimeouts(observationID string) {
	a.verifyAttemptsMu.Lock()
	defer a.verifyAttemptsMu.Unlock()
	delete(a.verifyTimeouts, observationID)
}

// verifyObservation 验证单个 observation：机器预跑之前先过审批的门（见 screenPrerun），放行才过
// 复现门；判定途中被拦下的一步让假设转给人（见 suspend），人批准后从断点继续。判定落定（坐实/证伪/
// 无定论）后假设节点的验证状态随之流转，轮询不再圈定；门本身出错则保持待验证，下轮轮询自然重试。
func (a *Agent) verifyObservation(ctx context.Context, observationID string, claim Claim) error {
	startTime := time.Now()
	// 一轮 = 一条假设的验证：没有复现就落定的那一轮，终稿由 closeRound 写
	ctx = reasoning.BeginRound(ctx)

	// 去重：同一验证键（假设+配方）已验证过则沿用结论——不再烧 judge、不再重复写 finding。
	// 沿用只是把既有结论落到这条假设上，不重放配方、不对目标做任何操作，所以排在复现前的
	// 核对之前：没有要执行的操作，也就没有要人批准的。
	hash := claimHash(claim)
	if prev, seen := a.verdictLookup(hash); seen {
		a.logger.Info().
			Str("observation_id", observationID).
			Str("previous_status", string(prev.status)).
			Msg("同验证键已验证，沿用既有结论")
		return a.adoptPriorVerdict(ctx, observationID, claim, prev)
	}

	verifyCtx, cancel := context.WithTimeout(ctx, a.verifyTimeout)
	defer cancel()

	// 上一次验证被拦下、人批准之后回到待验证的：取走决定（每个决定至多续跑一次）。判定被拦下的
	// 带着断点，从断点继续；机器预跑之前就被拦下的没有断点，从头验证——人批准过的请求门放行
	if claim.ApprovalID != "" && a.graph != nil {
		res, err := a.graph.TakeDecision(verifyCtx, a.taskID, observationID, a.agentRunID)
		if err != nil {
			return fmt.Errorf("%w: 取走人对审批的决定: %w", ErrContextUnavailable, err)
		}
		if res != nil && len(res.Checkpoint) > 0 {
			claim.Resume = res
		}
	}
	proceed, err := a.screenPrerun(verifyCtx, observationID, claim)
	if err != nil || !proceed {
		return err
	}

	// 调用 PromotionGate 验证
	node, err := a.gate.Promote(verifyCtx, claim)
	var suspended *SuspendedError
	if errors.As(err, &suspended) {
		// 判定要做的一步比中审批规则：这次验证停在那里，假设转给人
		return a.suspend(ctx, observationID, approval.Draft{Suspension: suspended.Suspension, Checkpoint: suspended.Checkpoint})
	}
	if errors.Is(err, explorationgraph.ErrHypothesisSettled) {
		// 另一轮验证（新旧 run 重叠、验证锁被强制释放后的重复派发）先落定了它：本轮作废，
		// 不发事件、不计失败
		a.logger.Info().Str("observation_id", observationID).Msg("假设已由另一轮验证落定，本轮结论作废")
		return nil
	}
	if err != nil {
		// 区分超时错误和其他错误
		if isContextTimeoutError(err) {
			a.logger.Warn().
				Err(err).
				Str("observation_id", observationID).
				Int64("duration_ms", time.Since(startTime).Milliseconds()).
				Msg("验证超时（LLM响应慢或复现耗时长），将重试")
			// 超时不计入失败次数，直接返回允许重试
			return fmt.Errorf("verification timeout (will retry): %w", err)
		}
		return fmt.Errorf("promote: %w", err)
	}

	// 判定完成（坐实或证伪）才入去重表；门出错允许重试。只缓存重验也会得出同样结论的
	// 判定（见 priorVerdict.settled）。
	if pv := a.priorVerdictFrom(ctx, observationID, node); pv.settled() {
		a.verdictStore(hash, pv)
	}

	// node == nil 表示验证证伪
	if node == nil {
		a.logger.Info().
			Str("observation_id", observationID).
			Int64("duration_ms", time.Since(startTime).Milliseconds()).
			Msg("验证证伪（未晋升）")

		a.eventBus.PublishVerificationRefuted(a.taskID, observationID)
		return nil
	}

	// 验证通过，已晋升
	a.logger.Info().
		Str("observation_id", observationID).
		Str("node_id", node.ID).
		Str("node_kind", string(node.Kind)).
		Int64("duration_ms", time.Since(startTime).Milliseconds()).
		Msg("验证通过，已晋升")

	// 发布验证通过事件
	a.eventBus.PublishVerificationPassed(a.taskID, node.ID)

	return nil
}

// replayTool 是评估者重放复现配方的工具名：机器预跑被拦下时，审批上记的就是这次重放。
const replayTool = "repro_replay"

// screenPrerun 在机器预跑之前对配方里要发的请求过审批的门（与工具链上同一道门），返回能不能接着
// 验证。机器预跑是系统替评估者先重放一遍配方，比中规则、人还没决定过的，假设转给人（这时判定
// 还没开始，没有断点，批准后从头验证）；人驳回过同样操作的，验证要的正是这一步，假设落为无定论。
// 没有机器复现通道的配方不经机器预跑，评估者逐步取证时每一步在工具链上过门。读不到规则或人的
// 决定时这一轮不开始，不计入失败。
func (a *Agent) screenPrerun(ctx context.Context, observationID string, claim Claim) (bool, error) {
	ops, err := a.gate.ReplayOperations(claim.Repro)
	if err != nil || len(ops) == 0 {
		return true, nil //nolint:nilerr // 配方取不出来的交给复现门按配方缺陷处理；没有机器复现通道的不经预跑
	}
	as, err := a.approvals.Assess(ctx, ops)
	if err != nil {
		return false, fmt.Errorf("%w: %w", ErrContextUnavailable, err)
	}
	switch as.Outcome {
	case approval.Clear:
		return true, nil
	case approval.Denied:
		return false, a.settleNotApproved(ctx, observationID, claim, approval.DeniedNote(as))
	}
	return false, a.suspend(ctx, observationID, approval.Draft{Suspension: approval.Suspension{
		Rule: as.Rule, Reason: as.Reason, Call: approval.Call{Tool: replayTool, Arguments: json.RawMessage(`{}`)}, Operations: as.Operations,
	}})
}

// settleNotApproved 把验证要做的一步被人驳回过的假设落为无定论（not_approved）：主张没有被检验，
// 既不是真也不是假。另一轮验证先落定了它时什么都不做。
func (a *Agent) settleNotApproved(ctx context.Context, observationID string, claim Claim, detail string) error {
	audit := map[string]interface{}{"inconclusive_reason": explorationgraph.InconclusiveNotApproved, "phase": "prerun"}
	err := a.graph.SettleHypothesis(ctx, explorationgraph.HypothesisSettlement{
		Verification: explorationgraph.Verification{
			ID:        uuid.New().String(),
			TaskID:    a.taskID,
			NodeID:    observationID,
			Repro:     coalesceRepro(claim.Repro),
			Outcome:   explorationgraph.VerificationInconclusive,
			Evidence:  mustJSON(audit),
			CreatedAt: time.Now(),
		},
		Mark: hypothesisMark{status: explorationgraph.VerificationInconclusive, reason: explorationgraph.InconclusiveNotApproved, detail: detail}.metadata(),
	})
	switch {
	case errors.Is(err, explorationgraph.ErrHypothesisSettled):
		a.logger.Info().Str("observation_id", observationID).Msg("假设已由另一轮验证落定，不再落无定论")
		return nil
	case err != nil:
		return fmt.Errorf("落定无定论失败: %w", err)
	}
	a.logger.Info().Str("observation_id", observationID).Msg("验证要做的一步人驳回过，没有复现，假设落为无定论")
	a.eventBus.PublishVerificationInconclusive(a.taskID, observationID)
	a.closeRound(ctx, "没有复现，假设落为无定论：验证要做的一步人驳回过。")
	return nil
}

// closeRound 给没有复现就落定的那一轮写终稿：时间线上评估者这一轮做了什么、结论是什么。
func (a *Agent) closeRound(ctx context.Context, summary string) {
	if a.thoughts == nil {
		return
	}
	a.thoughts.Done(ctx, reasoning.Round{Summary: summary})
}

// suspend 把验证要做的一步被拦下的假设转给人：假设转为待批准、建审批（申请方记为评估者，带着被
// 拦下的调用、比中规则的操作与断点），并通知人。人批准后假设回到待验证，评估者领取后从断点继续；
// 驳回则落为无定论。另一轮验证先落定了它时什么都不做。
func (a *Agent) suspend(ctx context.Context, observationID string, draft approval.Draft) error {
	req, err := a.graph.SuspendVerification(ctx, a.taskID, observationID, draft)
	if errors.Is(err, explorationgraph.ErrHypothesisSettled) {
		a.logger.Info().Str("observation_id", observationID).Msg("假设已由另一轮验证落定，不再转给人")
		return nil
	}
	if err != nil {
		return fmt.Errorf("转给人决定: %w", err)
	}
	a.logger.Info().Str("observation_id", observationID).Str("approval_id", req.ID).Str("rule", req.RuleCode).
		Str("tool", req.Call.Tool).Msg("验证要做的一步要先经人批准：转给人决定")
	if len(draft.Checkpoint) == 0 {
		a.closeRound(ctx, "机器预跑要发的请求要先经人批准，验证还没开始，转给人决定。")
	}
	if a.onApproval != nil {
		a.onApproval(context.WithoutCancel(ctx), req)
	}
	return nil
}

// adoptPriorVerdict 把既有验证结论落到当前假设节点上（验证键命中的同假设同配方假设）：
// 标记与原结论同形，审计记下沿用了哪条假设的结论（坐实的还记下折叠到的结果），与标记一同
// 落定——不重跑判定，但事后追溯得到依据。坐实事件指向那条结果。
func (a *Agent) adoptPriorVerdict(ctx context.Context, observationID string, claim Claim, prev priorVerdict) error {
	audit := map[string]interface{}{
		"verdict":      verdictOf(prev.status),
		"adopted_from": prev.source,
	}
	if prev.tier != "" {
		audit["verification_tier"] = prev.tier
	}
	if prev.refuteReason != "" {
		audit["refute_reason"] = prev.refuteReason
	}
	if prev.resultID != "" {
		audit["duplicate_of"] = prev.resultID
		audit["duplicate_basis"] = duplicateBasisAdopted
	}
	err := a.graph.SettleHypothesis(ctx, explorationgraph.HypothesisSettlement{
		Verification: explorationgraph.Verification{
			ID:        uuid.New().String(),
			TaskID:    a.taskID,
			NodeID:    observationID,
			Repro:     coalesceRepro(claim.Repro),
			Outcome:   prev.status,
			Evidence:  mustJSON(audit),
			CreatedAt: time.Now(),
		},
		Mark: hypothesisMark{status: prev.status, reason: prev.refuteReason, detail: prev.refuteDetail}.metadata(),
	})
	if errors.Is(err, explorationgraph.ErrHypothesisSettled) {
		a.logger.Info().Str("observation_id", observationID).Msg("假设已由另一轮验证落定，不再沿用")
		return nil
	}
	if err != nil {
		return fmt.Errorf("沿用既有判定落定失败: %w", err)
	}
	if prev.status == explorationgraph.VerificationConfirmed {
		a.eventBus.PublishVerificationPassed(a.taskID, prev.resultID)
	} else {
		a.eventBus.PublishVerificationRefuted(a.taskID, observationID)
	}
	return nil
}

// verdictOf 把验证状态译成判定契约的取值（审计的 verdict 键与判定同一口径）。
func verdictOf(status explorationgraph.VerificationStatus) string {
	if status == explorationgraph.VerificationConfirmed {
		return VerdictConfirmed
	}
	return VerdictRefuted
}

// priorVerdictFrom 从假设节点刚落定的验证结论导出去重条目（验证状态 +
// refute_reason / refute_detail + verification_tier）：同验证键沿用时标记形状保持一致。
// 读不到标记时退化为仅验证状态——去重不因读取失败失效。
func (a *Agent) priorVerdictFrom(ctx context.Context, observationID string, node *explorationgraph.Node) priorVerdict {
	pv := priorVerdict{status: promoteOutcome(node), source: observationID}
	if node != nil {
		pv.resultID = node.ID
	}
	if a.graph == nil { // 测试替身可无图运行——去重退化为仅验证状态
		return pv
	}
	obs, err := a.graph.GetNode(ctx, observationID)
	if err != nil || obs.Metadata == nil {
		return pv
	}
	var m struct {
		VerificationTier string `json:"verification_tier"`
	}
	if json.Unmarshal(obs.Metadata, &m) == nil {
		pv.tier = m.VerificationTier
	}
	pv.refuteReason = obs.RefuteReason()
	pv.refuteDetail = obs.RefuteDetail()
	return pv
}

func (a *Agent) verdictLookup(key string) (priorVerdict, bool) {
	a.verdictsMu.Lock()
	defer a.verdictsMu.Unlock()
	out, ok := a.verdicts[key]
	return out, ok
}

func (a *Agent) verdictStore(key string, v priorVerdict) {
	a.verdictsMu.Lock()
	defer a.verdictsMu.Unlock()
	a.verdicts[key] = v
}

// claimHash 对验证对象（假设陈述 + 配方）联合哈希：判定针对的是"假设是否
// 坐实"，裸配方相同而陈述不同（同一请求既被当 XSS 也被当 SQLi 提交）是两次
// 独立判定，不得沿用结论。陈述取 Claim.Content.statement。
func claimHash(a Claim) string {
	h := sha256.New()
	h.Write([]byte(claimStatement(a)))
	h.Write([]byte{0}) // 定界符：防"陈述A+配方B"与"陈述AB+配方"拼接碰撞
	h.Write(bytes.TrimSpace(a.Repro))
	return hex.EncodeToString(h.Sum(nil))
}

// claimStatement 从 Claim.Content 提取假设陈述（缺失返回空串——
// 此时验证键退化为纯配方哈希）。
func claimStatement(a Claim) string {
	var c struct {
		Statement string `json:"statement"`
	}
	if json.Unmarshal(a.Content, &c) == nil {
		return c.Statement
	}
	return ""
}

// promoteOutcome 从晋升结果导出验证结论（nil = refuted）。
func promoteOutcome(node *explorationgraph.Node) explorationgraph.VerificationStatus {
	if node == nil {
		return explorationgraph.VerificationRefuted
	}
	return explorationgraph.VerificationConfirmed
}

// isTransientProviderError 判断是否 provider 侧瞬时故障（网络抖动/DNS/限流/
// 服务端过载/超时）：重试有意义，不该计入配方损坏的止损上限。
// 委托框架层 llm.IsTransient——全系统唯一的瞬时错误分类事实源。
func isTransientProviderError(err error) bool {
	return llm.IsTransient(err)
}

// isContextTimeoutError 判断错误是否为context超时错误
// 用于区分超时错误和其他错误，超时错误不计入失败次数
func isContextTimeoutError(err error) bool {
	if err == nil {
		return false
	}
	// 检查是否是context.DeadlineExceeded
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	// 检查错误消息中是否包含超时关键字
	msg := strings.ToLower(err.Error())
	for _, token := range []string{"deadline exceeded", "context deadline", "timeout", "超时"} {
		if strings.Contains(msg, token) {
			return true
		}
	}
	return false
}
