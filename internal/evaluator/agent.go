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
	"sync"
	"time"

	"github.com/rs/zerolog"

	"github.com/V3teran/liusha/internal/approval"
	"github.com/V3teran/liusha/internal/bus"
	"github.com/V3teran/liusha/internal/constants"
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

// Agent 是持续运行的验证 Agent
//
// 职责：
// - 定时轮询图上待验证的假设（observation，verification_status=pending）
// - 经 PromotionGate 复现门验证后晋升为 result 节点
// - 发布 EventVerificationPassed/Refuted 事件
//
// 去重都在图上：
//   - 假设节点的验证状态（pending → verifying → confirmed/refuted/inconclusive）是验证进度的
//     唯一事实源，进程重启后轮询按它圈定剩余工作，不重验已有结论的假设；
//   - 可沿用的结论随标记写下验证键（claim_hash，假设+配方联合哈希），LLM 重提同一假设的
//     同一配方时按键沿用既有判定，不再烧 judge——跨 run、跨重启都有效。
//
// 进程内只有 verifying 集合，防同一进程的轮询重复派发同一假设。
type Agent struct {
	taskID        string
	agentRunID    string         // 本轮认知循环的 agent_run.id（模型调用归属）
	gate          *PromotionGate // 使用具体类型
	eventBus      bus.EventBus
	graph         agentGraph    // 探索图
	approvals     approval.Gate // 审批的门：机器预跑之前对配方里的请求把关（零值 = 没有规则）
	onApproval    func(ctx context.Context, req approval.Request)
	narrator      reasoning.Tap // 讲述者：没有复现就落定的那一轮由这里收尾（nil = 不讲述）
	logger        zerolog.Logger
	maxConcurrent int
	pollInterval  time.Duration // 轮询间隔

	// inFlight 收口在途验证 goroutine：Run 退出前等它们落定（ctx 已取消时
	// 会快速返回），避免停机后仍向 bus/图写事件的竞态。
	inFlight sync.WaitGroup
	// fatal 承接异步判定中的致命错误（模型配置错误），由 Run 返回终结任务（容量 1：只需首个）。
	fatal chan error
	// wakeCh 是「现在就认领一次」的请求（容量 1，未消费前的多次请求合并）：接口层落定了审批，
	// 被拦下的假设回到待验证，不等下一个轮询周期。
	wakeCh chan struct{}

	// verifying 是进程内在途假设集合（排队等并发名额与正在验证的），防轮询重复派发同一假设。
	// 持久占用以 ClaimHypothesis（pending→verifying）为准，进程重启后轮询查图确定剩余工作。
	// 进程层和图层双重保护：进程内 map 防同一进程重复派发，图层 CAS 防多进程竞争。
	verifyingMu sync.Mutex
	verifying   map[string]struct{}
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
	return reusable(p.status, p.refuteReason)
}

// reusable 是 priorVerdict.settled 的判据本体：落定时据它决定要不要在假设上写验证键
// （claim_hash）——只有可沿用的结论才写，新 run 按键查到的就一定能沿用。
func reusable(status explorationgraph.VerificationStatus, refuteReason string) bool {
	if status == explorationgraph.VerificationConfirmed {
		return true
	}
	if status != explorationgraph.VerificationRefuted {
		return false
	}
	switch refuteReason {
	case explorationgraph.RefuteClaimInvalid, explorationgraph.RefuteAssertNotDiscriminative, explorationgraph.RefuteInvalidRecipe:
		return true
	}
	return false
}

// agentGraph 是评估者这一层用到的探索图子集：复现门的那一份（graphStore，见 verifier.go）加上
// 验证生命周期的几个入口。*explorationgraph.Store 满足它；测试可以拿真的内存图包一层，
// 只让其中一处出错。
type agentGraph interface {
	graphStore
	// ClaimedHypotheses 列出仍由 run 认领的验证中假设：评估者每轮轮询据此交还没交还成的。
	ClaimedHypotheses(ctx context.Context, taskID, runID string, limit int) ([]explorationgraph.Node, error)
	TakeDecision(ctx context.Context, taskID, nodeID, runID string) (*explorationgraph.Resumption, error)
	SuspendVerification(ctx context.Context, taskID, hypothesisID, runID string, d approval.Draft) (approval.Request, error)
	FindSettledByClaimHash(ctx context.Context, taskID, hash string) (*explorationgraph.Node, error)
	LatestVerificationOf(ctx context.Context, taskID, nodeID string, outcome explorationgraph.VerificationStatus) (explorationgraph.Verification, bool, error)
	GeneratedResultOf(ctx context.Context, taskID, hypothesisID string) (*explorationgraph.Node, error)
}

// AgentConfig 配置
type AgentConfig struct {
	TaskID        string
	AgentRunID    string // 本轮认知循环的 agent_run.id（模型调用归属）
	Gate          *PromotionGate
	EventBus      bus.EventBus
	Graph         agentGraph // 探索图
	Logger        zerolog.Logger
	MaxConcurrent int
	PollInterval  time.Duration // 轮询间隔，默认 5 秒
	// Approvals 是本任务的审批门：机器预跑之前对配方里的请求把关（见 screenPrerun；零值 = 没有
	// 规则）。评估者自己发起的调用（含重放）在工具链上过同一道门。
	Approvals approval.Gate
	// OnApproval 在验证要做的一步被拦下、假设转给人之后通知人（对话时间线的审批卡片；nil = 不通知）。
	OnApproval func(ctx context.Context, req approval.Request)
	// Narrator 是评估者的讲述者：没有复现就落定的那一轮在这里收尾（nil = 不讲述）。
	Narrator reasoning.Tap
}

// NewAgent 创建 evaluator Agent。
func NewAgent(cfg AgentConfig) *Agent {
	if cfg.MaxConcurrent <= 0 {
		cfg.MaxConcurrent = 1
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = 5 * time.Second // 默认 5 秒轮询一次
	}
	return &Agent{
		fatal:         make(chan error, 1),
		wakeCh:        make(chan struct{}, 1),
		taskID:        cfg.TaskID,
		agentRunID:    cfg.AgentRunID,
		gate:          cfg.Gate,
		eventBus:      cfg.EventBus,
		graph:         cfg.Graph,
		approvals:     cfg.Approvals,
		onApproval:    cfg.OnApproval,
		narrator:      cfg.Narrator,
		logger:        cfg.Logger.With().Str("agent", constants.AgentCodeEvaluator).Logger(),
		maxConcurrent: cfg.MaxConcurrent,
		pollInterval:  cfg.PollInterval,

		verifying: map[string]struct{}{},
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
	ctx = llm.WithCallMeta(ctx, llm.CallMeta{TaskID: a.taskID, AgentRunID: a.agentRunID, Role: constants.AgentCodeEvaluator})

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

		case <-a.wakeCh:
			// 人落定了审批：被拦下的假设回到了待验证，现在就认领
			if err := a.pollAndVerify(ctx, sem); err != nil {
				logx.ErrorUnlessCanceled(a.logger, err).Err(err).Msg("唤醒后认领验证失败（下个轮询周期重试）")
			}
		}
	}
}

// Wake 请求现在就认领一次待验证的假设：接口层落定了审批之后调用，不等下一个轮询周期。未消费前的
// 多次请求合并为一次。
func (a *Agent) Wake() {
	select {
	case a.wakeCh <- struct{}{}:
	default:
	}
}

// isVerifying 报告假设是否在途（排队或验证中）。只读快照：真正的占用以图上的认领与 hold 的原子
// 判断为准，这里只用来让轮询跳过在途假设、省掉无谓的解析。
func (a *Agent) isVerifying(observationID string) bool {
	a.verifyingMu.Lock()
	defer a.verifyingMu.Unlock()
	_, exists := a.verifying[observationID]
	return exists
}

// hold 在进程内登记一条假设在验证中，防同一进程的下一轮轮询重复派发；已登记过返回 false。
// 图上的占用由认领（ClaimPendingHypotheses：pending→verifying，记下认领的 run）负责，跨进程
// 也成立；这里只是进程内的那一半。
func (a *Agent) hold(observationID string) bool {
	a.verifyingMu.Lock()
	defer a.verifyingMu.Unlock()
	if _, exists := a.verifying[observationID]; exists {
		return false
	}
	a.verifying[observationID] = struct{}{}
	return true
}

// release 解除进程内的在途登记，并把假设交还待验证，节点上累计的失败次数不动。验证没有得出结论、
// 又不是这条假设失败的时候走这一种：验证被取消、读不到约束与审批规则、复现通道暂不可用、模型服务
// 瞬时故障，以及读不到节点、数不了这次失败（见 recordVerifyFailure）。
func (a *Agent) release(ctx context.Context, observationID string) {
	a.releaseHypothesis(ctx, observationID, nil)
}

// releaseAfterFailure 同 release，另把这次失败后的累计次数记在节点上（跨 run 有效）。
func (a *Agent) releaseAfterFailure(ctx context.Context, observationID string, attempts int) {
	a.releaseHypothesis(ctx, observationID, &attempts)
}

func (a *Agent) releaseHypothesis(ctx context.Context, observationID string, attempts *int) {
	// 先写图、后解除进程内的登记：写在途的时候它仍在集合里，releaseOrphans 不会把它当成没人验的
	// 而抢着不计次数地交还（那会把这次要记的失败次数冲掉）。
	if a.graph != nil {
		var (
			released bool
			err      error
		)
		if attempts == nil {
			released, err = a.graph.ReleaseHypothesis(ctx, a.taskID, observationID, a.agentRunID)
		} else {
			released, err = a.graph.ReleaseHypothesisAfterFailure(ctx, a.taskID, observationID, a.agentRunID, *attempts)
		}
		switch {
		case err != nil:
			// 假设还停在验证中：留给自己愈（releaseOrphans，每轮轮询扫一遍）
			a.logger.Warn().Err(err).Str("obs_id", observationID).Msg("交还假设写图失败")
		case !released:
			// 另一轮先落定了它，或它已被交还、由后继 run 重新认领：这一轮不再动它
			a.logger.Info().Str("observation_id", observationID).Msg("假设已不在本轮验证的名下，不交还")
		}
	}
	a.verifyingMu.Lock()
	delete(a.verifying, observationID)
	a.verifyingMu.Unlock()
}

// orphanScanLimit 是每轮轮询自愈时至多检查的本轮认领的验证中假设数。
const orphanScanLimit = 500

// releaseOrphans 交还本 run 认领、却不在进程内在途集合里的验证中假设。正常情况下没有这种假设
// ——认领的都在途集合里，验证结束就落定或交还；交还写图失败（库故障）时它会留下来：认领只取
// 待验证，没有人会再验它，任务却等它落定。每轮轮询扫一遍，库恢复之后下一轮就好，不必等运行超时。
func (a *Agent) releaseOrphans(ctx context.Context) {
	if a.graph == nil {
		return
	}
	claimed, err := a.graph.ClaimedHypotheses(ctx, a.taskID, a.agentRunID, orphanScanLimit)
	if err != nil {
		a.logger.Warn().Err(err).Msg("读取本轮认领的验证中假设失败")
		return
	}
	for _, h := range claimed {
		if a.isVerifying(h.ID) {
			continue
		}
		a.logger.Warn().Str("observation_id", h.ID).Msg("验证中却没有人在验的假设，交还待验证")
		a.release(context.WithoutCancel(ctx), h.ID)
	}
}

// pollAndVerify 批量认领待验证假设（pending→verifying，原子）并逐个过复现门。
//
// evaluator 的管辖范围只有假设：事实是 executor 写入即终态的观察，出处即信任，
// 无流转、无晋升、不消耗验证预算——planner 直接从图读取。result 节点因此只承载
// 经判定坐实的主张，不承载事实。
func (a *Agent) pollAndVerify(ctx context.Context, sem chan struct{}) error {
	// 先交还上一轮没交还成的（见 releaseOrphans），再认领新的：留在验证中的假设认领不到
	a.releaseOrphans(ctx)

	// ClaimPendingHypotheses 一次 UPDATE … FOR UPDATE SKIP LOCKED 把 pending→verifying，
	// 避免多进程重复领取同一假设。
	batchSize := a.maxConcurrent * 2
	if batchSize < pollBatchSize {
		batchSize = pollBatchSize
	}
	observations, err := a.graph.ClaimPendingHypotheses(ctx, a.taskID, a.agentRunID, batchSize)
	if err != nil {
		return fmt.Errorf("批量认领待验证假设失败: %w", err)
	}

	if len(observations) == 0 {
		return nil
	}

	a.logger.Debug().Int("count", len(observations)).Msg("认领待验证 observation")

	dispatched := 0
	for _, obs := range observations {
		// 节点已由 ClaimPendingHypotheses 原子认领（verifying），进程内也登记一笔，防同一进程的
		// 下一轮轮询重复派发。已在进程内进行中的不会被认领（节点已是 verifying），不应到这里
		if !a.hold(obs.ID) {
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
		if a.dispatchVerificationClaimed(ctx, obs.ID, claim, sem) {
			dispatched++
		}
	}

	if dispatched > 0 {
		a.logger.Info().Int("count", dispatched).Msg("启动验证任务")
	}

	return nil
}

// dispatchVerificationClaimed 异步验证单个已抢占的假设（进程内 map 已登记，图层已 verifying）。
// 返回是否启动了验证。
func (a *Agent) dispatchVerificationClaimed(ctx context.Context, observationID string, claim Claim, sem chan struct{}) bool {
	a.inFlight.Add(1)
	go func() {
		defer a.inFlight.Done()
		defer func() {
			if r := recover(); r != nil {
				a.logger.Error().Interface("panic", r).Str("observation_id", observationID).Msg("验证goroutine panic，已捕获并释放锁")
				a.release(context.WithoutCancel(ctx), observationID)
			}
		}()
		select {
		case sem <- struct{}{}:
			defer func() { <-sem }()
		case <-ctx.Done():
			a.logger.Debug().Str("observation_id", observationID).Msg("等待信号量期间 ctx 取消，跳过验证")
			a.release(context.WithoutCancel(ctx), observationID)
			return
		}
		a.logger.Info().Str("observation_id", observationID).Msg("开始验证 observation")
		if err := a.verifyObservation(ctx, observationID, claim); err != nil {
			logx.ErrorUnlessCanceled(a.logger, err).Err(err).Str("observation_id", observationID).Msg("验证失败（保持待验证，下轮轮询重试）")
			a.recordVerifyFailure(ctx, observationID, claim, err)
		} else {
			a.verifyingMu.Lock()
			delete(a.verifying, observationID)
			a.verifyingMu.Unlock()
		}
	}()
	return true
}

// recordVerifyFailure 记一次验证失败；达上限后把假设出圈（见 exhaustHypothesis），轮询不再圈定，
// 审计链留档失败原因。
//
// 分流规则——不计入上限的失败只交还待验证，节点上已累计的次数不动（它们不是这条假设的失败，
// 不得让假设更接近出圈，也不得把已累计的次数冲掉）：
//   - LLM 侧瞬时故障（provider 网络/限流/超时）不计入重试阶梯——与具体假设无关，重试有意义；
//   - 验证被取消（任务停止、暂停、停机、致命错误终结本轮）不计入，哪一环被取消都一样：调用方
//     放弃了，不说明假设的任何事；
//   - 目标侧不可达（复现通道包装为 ErrTargetUnreachable）计入阶梯，耗尽按复放失败
//     （not_reproducible）出圈：目标可能长期宕机，无限重试会让任务永不收敛并持续打目标；
//   - 确定性配方缺陷（复现通道包装为 ErrInvalidRecipe）——重放同样配方必然同样失败，
//     立即终局出圈，不烧重试阶梯（通用原则：确定性错误 fail-fast）。
//
// 目标侧不可达的判定先于瞬时故障的豁免：后者按文本识别网络 / 超时，会把目标宕机、挂起误当作
// LLM provider 抖动无限豁免。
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
	// 两个判据任一成立即是被取消：错误链里有取消，或者验证所在的上下文已经结束——流被掐断之后
	// 错误未必带着取消（可能表现为判定输出解析失败），只认错误链会漏
	if errors.Is(cause, context.Canceled) || ctx.Err() != nil {
		a.logger.Info().Str("observation_id", observationID).Msg("验证被取消，交还待验证（不计入失败上限）")
		a.release(context.WithoutCancel(ctx), observationID)
		return
	}
	// 读不到约束与审批规则：验证没有开始，与具体假设无关，不计入失败上限
	if errors.Is(cause, ErrContextUnavailable) {
		a.logger.Warn().Str("observation_id", observationID).Err(cause).Msg("读不到约束与审批规则，验证将重试（不计入失败上限）")
		a.release(context.WithoutCancel(ctx), observationID)
		return
	}
	// 复现通道自身暂不可用：请求没有发到目标，与具体假设无关，不计入失败上限
	if errors.Is(cause, ErrReplayUnavailable) {
		a.logger.Warn().Str("observation_id", observationID).Err(cause).Msg("复现通道暂不可用，验证将重试（不计入失败上限）")
		a.release(context.WithoutCancel(ctx), observationID)
		return
	}
	if !errors.Is(cause, ErrTargetUnreachable) && isTransientProviderError(cause) {
		a.logger.Info().
			Str("observation_id", observationID).
			Msg("验证因 provider 瞬时故障失败（不计入失败上限）")
		a.release(context.WithoutCancel(ctx), observationID)
		return
	}

	if errors.Is(cause, ErrInvalidRecipe) {
		// 确定性缺陷：重试无意义，直接视为耗尽——不必读已有的次数
		a.exhaustHypothesis(ctx, observationID, claim, cause, maxVerifyAttempts)
		return
	}

	// 从节点读当前累计失败次数（跨 run 共享），本次失败后 +1。
	// ctx 在验证被取消时已经关闭；用去掉取消的副本读节点。
	node, nodeErr := a.graph.GetNode(context.WithoutCancel(ctx), observationID)
	if nodeErr != nil || node == nil {
		// 读不到已有的次数就不记这次失败：按 0 起算会把已累计的次数冲掉（凭空多出重试），
		// 按耗尽处理会把没数满的假设出圈。次数原样留着，假设照常交还——少记一次只是多一次重试。
		a.logger.Warn().Str("observation_id", observationID).Err(nodeErr).
			Msg("读不到假设的累计失败次数，这次失败不入账，假设交还待验证")
		a.release(context.WithoutCancel(ctx), observationID)
		return
	}
	attempts := node.VerifyAttempts + 1
	if attempts < maxVerifyAttempts {
		// 交还 pending 并记下累计次数，下轮轮询重试
		a.releaseAfterFailure(context.WithoutCancel(ctx), observationID, attempts)
		return
	}
	a.exhaustHypothesis(ctx, observationID, claim, cause, attempts)
}

// exhaustHypothesis 把失败达上限的假设出圈：评估者侧反复失败落无定论，其余证伪，审计与出圈标记
// 一同落定。
func (a *Agent) exhaustHypothesis(ctx context.Context, observationID string, claim Claim, cause error, attempts int) {
	// 耗尽出圈分流：评估者侧基础设施失败（LLM 调用/输出解析反复失败）→ 无定论
	// （judge_unavailable）——机器重放可能全过、主张可能为真，只是评估环节没跑通，
	// 主张没有被检验，planner 可原方向重试；混标证伪会把真实主张当成走错的路（实测真漏洞
	// 因此出圈）。其余是证伪：复现通道认定的配方缺陷 → invalid_recipe（planner 视为换配方
	// 才有意义的方向）；目标反复不可达、复放反复失败 → not_reproducible（可换配方 / 换时机重试）。
	mark := hypothesisMark{status: explorationgraph.VerificationRefuted, reason: explorationgraph.RefuteNotReproducible}
	switch {
	case errors.Is(cause, ErrJudgeUnavailable):
		mark = hypothesisMark{status: explorationgraph.VerificationInconclusive, reason: explorationgraph.InconclusiveJudgeUnavailable}
	case errors.Is(cause, ErrInvalidRecipe):
		mark.reason = explorationgraph.RefuteInvalidRecipe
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
	if mark.reason == explorationgraph.RefuteInvalidRecipe {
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
		Mark:      mark.metadata(),
		ClaimedBy: a.agentRunID,
	})
	switch {
	case errors.Is(err, explorationgraph.ErrHypothesisSettled):
		a.logger.Info().Str("observation_id", observationID).Msg("假设已不在本轮验证的名下，出圈作废")
		return
	case err != nil:
		// 没落定（库故障，或验证所在的上下文已取消）：交还待验证，次数不动，下轮轮询重新派发。
		// 留在验证中就没有人再领它——认领只取待验证——任务等它落定，等到的是运行超时。
		a.logger.Error().Err(err).Str("observation_id", observationID).Msg("出圈结论落定失败，交还待验证")
		a.release(context.WithoutCancel(ctx), observationID)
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

// verifyObservation 验证单个 observation：机器预跑之前先过审批的门（见 screenPrerun），放行才过
// 复现门；判定途中被拦下的一步让假设转给人（见 suspend），人批准后从断点继续。判定落定（坐实/证伪/
// 无定论）后假设节点的验证状态随之流转，轮询不再圈定；门本身出错则保持待验证，下轮轮询自然重试。
//
// 调用前假设已由本轮认领（pollAndVerify 经 ClaimPendingHypotheses）：落定、挂起、交还都以「仍由
// 本轮认领」为前置，不在这里补认领——没认领过的假设落不上任何结论。
func (a *Agent) verifyObservation(ctx context.Context, observationID string, claim Claim) error {
	startTime := time.Now()

	// 一轮 = 一条假设的验证：没有复现就落定的那一轮，终稿由 closeRound 写
	ctx = reasoning.BeginRound(ctx)

	// 去重：同一验证键（假设+配方）已有可沿用的结论则沿用——不再烧 judge、不再重复写 finding。
	// 沿用只是把既有结论落到这条假设上，不重放配方、不对目标做任何操作，所以排在复现前的
	// 核对之前：没有要执行的操作，也就没有要人批准的。查不到（含读失败）照常验证。
	if prev, ok := a.priorVerdictOf(ctx, observationID, claimHash(claim)); ok {
		a.logger.Info().
			Str("observation_id", observationID).
			Str("source", prev.source).
			Str("previous_status", string(prev.status)).
			Msg("同验证键已验证，沿用既有结论")
		return a.adoptPriorVerdict(ctx, observationID, claim, prev)
	}

	// 上一次验证被拦下、人批准之后回到待验证的：判定在一切就绪之后取走决定（每个决定至多续跑一次）。
	// 判定被拦下的带着断点，从断点继续；机器预跑之前就被拦下的没有断点，从头验证——人批准过的请求
	// 门放行。取早了，这之后的核对、读约束与规则一失败，决定已经取走、断点已经清掉，人批准之前那次
	// 判定做到一半的工作就作废了
	if claim.ApprovalID != "" && a.graph != nil {
		claim.TakeResume = func(ctx context.Context) (*explorationgraph.Resumption, error) {
			return a.graph.TakeDecision(ctx, a.taskID, observationID, a.agentRunID)
		}
	}
	proceed, err := a.screenPrerun(ctx, observationID, claim)
	if err != nil || !proceed {
		return err
	}

	// 落定时以前置核对：这条假设须仍由本轮认领（见 Claim.ClaimedBy）
	claim.ClaimedBy = a.agentRunID
	// 调用 PromotionGate 验证
	node, err := a.gate.Promote(ctx, claim)
	var suspended *SuspendedError
	if errors.As(err, &suspended) {
		// 判定要做的一步比中审批规则：这次验证停在那里，假设转给人
		return a.suspend(ctx, observationID, approval.Draft{Suspension: suspended.Suspension, Checkpoint: suspended.Checkpoint})
	}
	if errors.Is(err, explorationgraph.ErrHypothesisSettled) {
		// 另一轮验证（新旧 run 重叠）先落定了它，或它已被交还、由后继 run 重新认领：本轮作废，
		// 不发事件、不计失败
		a.logger.Info().Str("observation_id", observationID).Msg("假设已不在本轮验证的名下，本轮结论作废")
		return nil
	}
	if err != nil {
		return fmt.Errorf("promote: %w", err)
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
		Mark:      hypothesisMark{status: explorationgraph.VerificationInconclusive, reason: explorationgraph.InconclusiveNotApproved, detail: detail}.metadata(),
		ClaimedBy: a.agentRunID,
	})
	switch {
	case errors.Is(err, explorationgraph.ErrHypothesisSettled):
		a.logger.Info().Str("observation_id", observationID).Msg("假设已不在本轮验证的名下，不再落无定论")
		return nil
	case err != nil:
		return fmt.Errorf("落定无定论失败: %w", err)
	}
	a.logger.Info().Str("observation_id", observationID).Msg("验证要做的一步人驳回过，没有复现，假设落为无定论")
	a.eventBus.PublishVerificationInconclusive(a.taskID, observationID)
	a.closeRound(ctx, observationID, "没有复现，假设落为无定论：验证要做的一步人驳回过。")
	return nil
}

// closeRound 给没有复现就落定的那一轮写终稿：时间线上评估者这一轮做了什么、结论是什么。
// 这一轮没有读假设的正文，归属只记节点编号（结论卡据它连到图上）。
func (a *Agent) closeRound(ctx context.Context, observationID, summary string) {
	if a.narrator == nil {
		return
	}
	a.narrator.Done(ctx, reasoning.Round{Summary: summary, Subject: &reasoning.Subject{Kind: explorationgraph.KindHypothesis, ID: observationID}})
}

// suspend 把验证要做的一步被拦下的假设转给人：假设转为待批准、建审批（申请方记为评估者，带着被
// 拦下的调用、比中规则的操作与断点），并通知人。人批准后假设回到待验证，评估者领取后从断点继续；
// 驳回则落为无定论。另一轮验证先落定了它时什么都不做。
func (a *Agent) suspend(ctx context.Context, observationID string, draft approval.Draft) error {
	req, err := a.graph.SuspendVerification(ctx, a.taskID, observationID, a.agentRunID, draft)
	if errors.Is(err, explorationgraph.ErrHypothesisSettled) {
		a.logger.Info().Str("observation_id", observationID).Msg("假设已不在本轮验证的名下，不再转给人")
		return nil
	}
	if err != nil {
		return fmt.Errorf("转给人决定: %w", err)
	}
	a.logger.Info().Str("observation_id", observationID).Str("approval_id", req.ID).Str("rule", req.RuleCode).
		Str("tool", req.Call.Tool).Msg("验证要做的一步要先经人批准：转给人决定")
	if len(draft.Checkpoint) == 0 {
		a.closeRound(ctx, observationID, "机器预跑要发的请求要先经人批准，验证还没开始，转给人决定。")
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
		Mark:      hypothesisMark{status: prev.status, reason: prev.refuteReason, detail: prev.refuteDetail}.metadata(),
		ClaimedBy: a.agentRunID,
	})
	if errors.Is(err, explorationgraph.ErrHypothesisSettled) {
		a.logger.Info().Str("observation_id", observationID).Msg("假设已不在本轮验证的名下，不再沿用")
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

// priorVerdictOf 查本任务里同一验证键的既有结论（落定时只给可沿用的结论写键，见 reusable）：
// 结论与原因取自那条假设的标记，验证档位与坐实时的结果取自它那次验证的审计——折叠为既有结果
// 佐证的，结果是审计里的 duplicate_of；自己建出结果的，沿 generates 边找。查不到或读失败返回
// false，照常验证：去重只省钱，不能因读失败拦下验证。
func (a *Agent) priorVerdictOf(ctx context.Context, observationID, hash string) (priorVerdict, bool) {
	if a.graph == nil { // 测试替身可无图运行
		return priorVerdict{}, false
	}
	src, err := a.graph.FindSettledByClaimHash(ctx, a.taskID, hash)
	if err != nil {
		a.logger.Warn().Err(err).Str("observation_id", observationID).Msg("查同验证键的既有结论失败，照常验证")
		return priorVerdict{}, false
	}
	if src == nil || src.ID == observationID || src.VerificationStatus == nil {
		return priorVerdict{}, false
	}
	pv := priorVerdict{
		status:       *src.VerificationStatus,
		refuteReason: src.RefuteReason(),
		refuteDetail: src.RefuteDetail(),
		source:       src.ID,
	}
	if !pv.settled() {
		return priorVerdict{}, false
	}
	if v, ok, err := a.graph.LatestVerificationOf(ctx, a.taskID, src.ID, pv.status); err == nil && ok {
		var audit struct {
			Tier        string `json:"verification_tier"`
			DuplicateOf string `json:"duplicate_of"`
		}
		if json.Unmarshal(v.Evidence, &audit) == nil {
			pv.tier, pv.resultID = audit.Tier, audit.DuplicateOf
		}
	}
	if pv.status == explorationgraph.VerificationConfirmed && pv.resultID == "" {
		result, err := a.graph.GeneratedResultOf(ctx, a.taskID, src.ID)
		if err != nil || result == nil {
			// 坐实却找不到它的结果：沿用会发出不指向任何结果的坐实事件，宁可重验
			return priorVerdict{}, false
		}
		pv.resultID = result.ID
	}
	return pv, true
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

// isTransientProviderError 判断是否 provider 侧瞬时故障（网络抖动/DNS/限流/
// 服务端过载/超时）：重试有意义，不该计入配方损坏的止损上限。
// 委托框架层 llm.IsTransient——全系统唯一的瞬时错误分类事实源。
func isTransientProviderError(err error) bool {
	return llm.IsTransient(err)
}
