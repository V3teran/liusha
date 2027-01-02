package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"
)

// outcome 是一次尝试的结局。
type outcome string

const (
	outcomeSolved        outcome = "solved"         // 平台确认本题全部 flag 已答对
	outcomeUnconfirmed   outcome = "unconfirmed"    // 提交响应说全部答对，平台的列题还没记为通关
	outcomeGaveUp        outcome = "gave_up"        // 引擎自己收手了（规划收敛 / 动作预算用尽），没拿全 flag
	outcomeEngineError   outcome = "engine_error"   // 引擎出错结束（运行超时 / 执行出错 / 重投用尽）
	outcomeDeadline      outcome = "deadline"       // 单题轮询时限用尽
	outcomeStalled       outcome = "stalled"        // 引擎长时间没有进展
	outcomeAwaitingHuman outcome = "awaiting_human" // 任务停在人工审批或暂停上，无人值守
	outcomeStopped       outcome = "stopped"        // 任务被人停掉
	outcomeNotStarted    outcome = "not_started"    // 靶场没起来，或 liusha 任务没建出来
	outcomeGone          outcome = "gone"           // 平台说这道题不在用例集里
	outcomeAborted       outcome = "aborted"        // 全局停止：总时限到、收到信号、致命错误
)

// liusha 任务的结束原因里适配器分得清的几项（其余归 engine_error）。
const (
	endingConverged = "converged" // 规划收敛：引擎认为已经做完
	endingBudget    = "budget"    // 动作预算用尽：引擎认为该停了
	endingStopped   = "stopped"   // 人停的
)

// classifyEnding 把 liusha 任务的结束原因归成适配器的结局。
func classifyEnding(ending string) outcome {
	switch ending {
	case endingConverged, endingBudget:
		return outcomeGaveUp
	case endingStopped:
		return outcomeStopped
	default:
		return outcomeEngineError
	}
}

// challengeResult 是一道题的求解结果。
type challengeResult struct {
	UniqueCode string
	Outcome    outcome
	Note       string // 结局的补充：引擎的结束原因，或没起来的原因
	Completed  bool   // 平台确认全部 flag 已答对
	// CorrectFlags / TotalFlags 以平台列题接口的进度为准（每次尝试结束时对账）。
	CorrectFlags int
	TotalFlags   int
	// CumulativeScore 是本进程在提交响应里见到的该题累计得分；平台对账不给分数，所以汇总里
	// 只作参考，通关与 flag 数以平台口径为准。
	CumulativeScore int
	Attempts        int
}

// retryable 报告这道题是否值得换一个新靶场再试一次：引擎自己认为已经做完（规划收敛、动作
// 预算用尽）却没拿全 flag——靶场可能已被做坏（平台最佳实践：先关再开，换一个干净的靶场）。
// 用完时限、被人停掉、引擎出错、任务没建起来的，都不再试。提交响应说全部答对、平台还没记为
// 通关的也不试：按平台的口径它还没通关，但重开靶场重跑只会白烧一次额度。
func (r challengeResult) retryable() bool { return r.Outcome == outcomeGaveUp }

// 各项重试的总预算。平台把启停靶场的超时与 503 定义为预期内响应、可重试到成功，所以启停不按
// 次数封顶，只按总时间封顶。这些是内部的自愈节奏，不是容量参数，部署方不需要调节。
const (
	defaultStartBudget  = 5 * time.Minute  // 等容器就绪、等活跃名额、等平台从 503 恢复
	defaultResetBudget  = 2 * time.Minute  // 把旧靶场关掉并等它落定
	defaultCloseBudget  = 2 * time.Minute  // 一次关闭靶场的重试
	defaultListBudget   = 2 * time.Minute  // 列题（对账）遇暂时性失败
	defaultCreateBudget = 2 * time.Minute  // 建 liusha 任务遇暂时性失败：查回、重试建
	sweepTimeout        = 30 * time.Second // 收尾时停掉本轮遗留任务
	// 通关后等引擎自然收敛的窗口与轮询间隔：规划者要做最后一轮规划并收尾（分钟级），期间
	// 靶场保持开着（入口地址只在 start 与 stop 之间属于这道题）。
	defaultConvergeWait = 6 * time.Minute
	defaultConvergePoll = 15 * time.Second
	// 等引擎放手靶场的窗口与轮询间隔：任务停掉之后，运行中的循环要等在途工作退出、沙盒里本
	// 任务起的进程与浏览器会话释放，run 行才落终态。接口层改任务会立刻唤醒那个循环，最慢
	// 等一个监视周期（5 秒）。
	defaultSettleWait = 30 * time.Second
	defaultSettlePoll = time.Second
)

// interruptedWrapUp 是收到信号后全部收尾操作共用的总时限。入口脚本给适配器的宽限是 90 秒
// （到点强杀），信号之后还按各自的预算重试会在强杀时把靶场和任务丢在半路——所以信号一到，
// 关靶场、停任务、收尾清场与汇总共用这一份余量。变量而非常量：测试把它压到毫秒级。
var interruptedWrapUp = 60 * time.Second

// runID 标识适配器的这一次运行：批次名称带着它，建任务的结果不明时按名称精确找回本轮建出的
// 任务，收尾时也按它找出本轮遗留的任务——不碰别的进程用同一台 liusha 建的任务。
func newRunID() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return time.Now().UTC().Format("20060102T150405Z")
	}
	return time.Now().UTC().Format("20060102T150405Z") + "-" + hex.EncodeToString(b[:])
}

// solver 驱动单题求解：归零靶场 → start → 建 liusha task → 轮询漏洞台账提取并提交 flag →
// 等任务结束（通关的等它自然收敛，其余的停掉）→ 等引擎放手靶场 → close。
type solver struct {
	bench     *benchClient
	liusha    *liushaClient
	extractor *flagExtractor
	logger    zerolog.Logger

	// attended 表示有人在场（本地模式）：任务停在人工审批或暂停上时继续等，不算停摆。
	// 托管评测里没有人能批，停住即收手。
	attended bool

	pollInterval time.Duration // 轮询 liusha 产出、以及平台暂时性失败后重试的间隔
	idleWindow   time.Duration // 引擎多久没有进展判定该题跑不动，提前收手

	// 单题轮询上限按题面分值分档（0 = 不限）。分值是平台自己的工作量估计——难度标签
	// 不可靠（实测 1200 分的题被标为 medium，300-500 分的反被标为 hard），分值与实测
	// 解出用时单调一致（100-200 分 ≤14 分钟，500 分 28 分钟，1200 分的链路 30 分钟时
	// 仍处中段）。
	deadlineStandard time.Duration // 低分档（≤200）
	deadlineExtended time.Duration // 中分档（201-600）
	deadlineDeep     time.Duration // 高分档（>600）

	startBudget  time.Duration
	resetBudget  time.Duration
	closeBudget  time.Duration
	listBudget   time.Duration
	createBudget time.Duration

	// convergeWait 是通关后等待引擎自然收敛的窗口，超时兜底终止；convergePoll 是等待期间的
	// 轮询间隔。收敛期间靶场保持开着（见 awaitConvergence）。
	convergeWait time.Duration
	convergePoll time.Duration

	// settleWait 是关靶场之前等引擎放手的窗口，settlePoll 是等待期间的轮询间隔
	// （见 awaitRunSettled）。
	settleWait time.Duration
	settlePoll time.Duration

	// runID 是本次运行的标识（批次名称的一部分）；applyDefaults 在为空时生成。
	runID string
	// interrupted 报告是否收到过信号（nil = 不会）。信号之后收尾操作共用 interruptedWrapUp。
	interrupted  func() bool
	wrapOnce     sync.Once
	wrapDeadline time.Time

	mu   sync.Mutex
	held map[string]bool // 本进程占着靶场的题（从尝试开始到收尾关闭之后）
}

var (
	// errAlreadySolved 表示平台确认本题已通关：不必再启动靶场。
	errAlreadySolved = errors.New("平台确认本题已通关")
	// errChallengeGone 表示平台说这道题不在当前任务的用例集里。
	errChallengeGone = errors.New("平台说这道题不在用例集里")
	// errContainerNotReady 表示启动用尽预算时容器仍未就绪（start 一直没给地址）。
	errContainerNotReady = errors.New("容器未就绪，未返回靶场地址，不下发任务")
	// errRangeNotStopped 表示旧靶场没能在预算内停下。
	errRangeNotStopped = errors.New("旧靶场没能在预算内停下")
	// errRangeNotClosed 表示平台明说没关掉（close 回 200、closed=false）。
	errRangeNotClosed = errors.New("平台回 closed=false，靶场没关掉")
)

// applyDefaults 给没填的预算补上缺省值。
func (s *solver) applyDefaults() {
	if s.startBudget <= 0 {
		s.startBudget = defaultStartBudget
	}
	if s.resetBudget <= 0 {
		s.resetBudget = defaultResetBudget
	}
	if s.closeBudget <= 0 {
		s.closeBudget = defaultCloseBudget
	}
	if s.listBudget <= 0 {
		s.listBudget = defaultListBudget
	}
	if s.createBudget <= 0 {
		s.createBudget = defaultCreateBudget
	}
	if s.pollInterval <= 0 {
		s.pollInterval = time.Second
	}
	if s.convergeWait <= 0 {
		s.convergeWait = defaultConvergeWait
	}
	if s.convergePoll <= 0 {
		s.convergePoll = defaultConvergePoll
	}
	if s.settleWait <= 0 {
		s.settleWait = defaultSettleWait
	}
	if s.settlePoll <= 0 {
		s.settlePoll = defaultSettlePoll
	}
	if s.runID == "" {
		s.runID = newRunID()
	}
}

// wrapContext 给收尾操作用（关靶场、停任务、清场、汇总）：正常收尾时各自带时限；收到信号之后
// 共用一份总时限，免得在入口脚本的宽限到点时被强杀、把靶场和任务丢在半路。
func (s *solver) wrapContext() (context.Context, context.CancelFunc) {
	if s.interrupted == nil || !s.interrupted() {
		return context.Background(), func() {}
	}
	s.wrapOnce.Do(func() { s.wrapDeadline = time.Now().Add(interruptedWrapUp) })
	return context.WithDeadline(context.Background(), s.wrapDeadline)
}

// budgetOrStop 把「重试到本层的时间预算用尽」与「全局停止」分开：前者带上最后一次的平台错误，
// 后者交回父上下文的错误。
func budgetOrStop(parent, ctx context.Context, what string, last error) error {
	if parent.Err() != nil {
		return errors.Join(last, parent.Err())
	}
	return fmt.Errorf("%s重试到预算用尽: %w", what, last)
}

// cutByBudget 报告内层调用（列题、关靶场）是不是被本层的预算掐断的：是就统一报本层的「预算
// 用尽」，带上这一层最后一次看到的现象；全局已停或内层自己报了致命错误、题目不在用例集里则
// 原样交回。
func cutByBudget(parent, ctx context.Context, what string, last, err error) error {
	if parent.Err() == nil && ctx.Err() != nil && !isFatal(err) && !errors.Is(err, errChallengeGone) {
		return budgetOrStop(parent, ctx, what, last)
	}
	return err
}

// buildGoal 构造交给 liusha 的任务目标。只给靶场地址、题面元信息与题目说明，不注入任何
// 题解或历史答案——闭卷合规由此处保证。题型不限于 Web，目标不写题型。flag 的回报与
// 坐实由 ctf 场景说明：执行者把每个 flag 原样写进一条待验证假设观察，经复现门坐实成
// result；适配器只取坐实的结果提交。
//
// 授权范围只能是平台给出的地址（调用方保证非空）：VPN 网段里还有其他题的靶场，目标须
// 写明测试范围。
//
// 结果必须是单行：POST /api/tasks 的契约是「每行一个任务」，多行会把一道题拆成多个任务。
// 题目说明自带的换行同样折叠为空格。
func buildGoal(ch challenge, addrs []string) string {
	parts := []string{
		"在以下授权 CTF 靶场中解题，找到并捕获该题的 flag。",
		"靶场入口地址（VPN 内直连）：" + strings.Join(addrs, "、") + "，测试范围仅限上述地址。",
	}
	// 题面元信息一次说清：编号是识别符，分值是优先级定档的依据（ctf 场景），难度帮
	// 智能体校准投入，旗数是收敛依据。缺的字段不展示，不说空话。
	meta := ch.UniqueCode
	if ch.TotalScore > 0 {
		meta += fmt.Sprintf("，分值 %d", ch.TotalScore)
	}
	if d := strings.TrimSpace(ch.Difficulty); d != "" {
		meta += "，难度 " + d
	}
	parts = append(parts, "题目（"+meta+"）。")
	if d := strings.TrimSpace(ch.Description); d != "" {
		parts = append(parts, "题目说明："+d)
	}
	// 数量是收敛依据，平台给了就写（含 1）：坐实数到齐即收敛，普通题（1 真 + 若干诱饵）
	// 拿到真 flag 就收——诱饵被证伪不计数。平台未给（0/未知）才不写，收敛交给判断。
	if ch.FlagCount >= 1 {
		parts = append(parts, fmt.Sprintf("本题共有 %d 个 flag，全部捕获后即完成。", ch.FlagCount))
	}
	// flag 的回报与坐实方式（hypothesis、原样含 flag、诱饵排除）由 ctf 场景说明，不写进目标。
	return strings.Join(strings.Fields(strings.Join(parts, " ")), " ")
}

// taskTitle 是这次尝试建的 liusha 批次名称：题目编号、尝试次数与本轮标识合起来，重试换靶场
// 再建的任务与上一次不会重名——建任务的结果不明时按它精确找回本次建出的那一个。
func (s *solver) taskTitle(uniqueCode string, attempt int) string {
	return taskTitlePrefix + uniqueCode + " #" + strconv.Itoa(attempt) + " [" + s.runID + "]"
}

// solve 对一道题做第 attempt 次尝试：把靶场归零 → 启动 → 建 liusha 任务 → 轮询台账、提取并
// 提交 flag → 收尾（等任务结束、等引擎放手靶场、关靶场）。返回的 error 非 nil 表示这次尝试没有
// 正常走完；其中只有致命错误（isFatal）需要调度器停掉整场评测。
func (s *solver) solve(ctx context.Context, ch challenge, attempt int) (challengeResult, error) {
	res := challengeResult{UniqueCode: ch.UniqueCode, TotalFlags: ch.FlagCount, Attempts: attempt}
	log := s.logger.With().Str("challenge", ch.UniqueCode).Logger()

	// 占用登记贯穿整次尝试：并发尝试遇到「活跃题已满」时只关掉不属于自己的靶场。
	s.hold(ch.UniqueCode)
	// 不管走到哪一步都关一次靶场（任务结束之后）。close 幂等，没启动过的题关它不报错；不区分
	// 「有没有发过 start / close」——发过而失败的那些恰恰可能还占着平台的名额。
	defer s.release(&log, ch.UniqueCode)

	addrs, err := s.startFresh(ctx, &log, ch.UniqueCode, &res)
	if err != nil {
		switch {
		case errors.Is(err, errAlreadySolved):
			res.Outcome, res.Completed = outcomeSolved, true
			log.Info().Msg("平台确认本题已通关，不再启动靶场")
			return res, nil
		case isFatal(err), ctx.Err() != nil:
			res.Outcome = outcomeAborted
			return res, err
		case errors.Is(err, errChallengeGone):
			res.Outcome = outcomeGone
			log.Warn().Msg("平台说这道题不在用例集里，跳过")
			return res, err
		}
		res.Outcome, res.Note = outcomeNotStarted, err.Error()
		log.Warn().Err(err).Msg("靶场没起来，跳过本题")
		return res, err
	}
	log.Info().Strs("addr", addrs).Msg("靶场已启动")

	goal := buildGoal(ch, addrs)
	taskID, err := s.createTask(ctx, &log, s.taskTitle(ch.UniqueCode, attempt), goal)
	if err != nil {
		res.Outcome, res.Note = outcomeNotStarted, err.Error()
		log.Warn().Err(err).Msg("建 liusha 任务失败，跳过本题")
		return res, err
	}
	log.Info().Str("task_id", taskID).Msg("liusha 任务已创建")
	// 从这里起不管从哪条路返回，都先等引擎放手这个靶场再关它（defer 后进先出：
	// awaitRunSettled 先于函数开头登记的 release 执行）。
	defer s.awaitRunSettled(&log, taskID)

	if err := s.harvest(ctx, &log, ch, taskID, &res); err != nil {
		res.Outcome = outcomeAborted
		if errors.Is(err, errChallengeGone) {
			res.Outcome = outcomeGone
			log.Warn().Msg("平台说这道题不在用例集里，结束本题")
		}
		s.stopTask(&log, taskID)
		return res, err
	}

	// 尝试结束以平台的进度为准收口：提交超时但已入账的、最后一次提交恰好答对的，只有平台
	// 知道。全局已停（时限到、信号）时跳过，汇总阶段再对一次。
	if ctx.Err() == nil {
		if err := s.syncProgress(ctx, ch.UniqueCode, &res); err != nil {
			if isFatal(err) {
				res.Outcome = outcomeAborted
				s.stopTask(&log, taskID)
				return res, err
			}
			log.Warn().Err(err).Msg("尝试结束后对账失败，结果按本进程所见计")
		}
	}
	if res.Completed {
		res.Outcome = outcomeSolved
		// 通关任务交还引擎自行收敛：规划者以「坐实结果数 = 题面 flag 数」为依据收尾，
		// 任务落 completed，经验沉淀由此触发——通关瞬间终止会把这条链掐断在起点。靶场在
		// 这期间保持开着（入口地址只在 start 与 stop 之间属于这道题，见 awaitConvergence），
		// 任务结束后由函数开头登记的 release 关闭。
		s.awaitConvergence(ctx, &log, taskID)
		return res, nil
	}
	if res.Outcome == outcomeSolved {
		// 提交响应说全部答对、平台却还没记为通关：以平台为准，不算通关；也不重开靶场重跑。
		res.Outcome = outcomeUnconfirmed
	}
	// 其余结局（引擎收手、时限到、停摆、等批准、出错）立即终止：目标没有达成，没有等收敛的
	// 价值。
	s.stopTask(&log, taskID)
	return res, nil
}

// createTask 建 liusha 任务，返回任务编号。建的结果不明（超时、响应读不全、5xx）时按批次
// 名称查回：查到的那个就是这次建出的任务（名称里的题目编号、尝试次数与本轮标识别的任务撞不
// 上），当作自己的接着用——它带着同一个目标，靶场还开着；查不到才重试建，查到之前不再发第二
// 次建请求（同名的任务只该有一个）。名称里若查出一个以上，说明状态已经乱了，全部停掉并等它们
// 落定，如实报错。一直建不出来就放弃本题，收尾清场再兜一次。
func (s *solver) createTask(ctx context.Context, log *zerolog.Logger, title, goal string) (string, error) {
	deadline := time.Now().Add(s.createBudget)
	var last error
	for {
		id, err := s.liusha.createTask(ctx, title, goal)
		if err == nil {
			return id, nil
		}
		last = err
		if !isTransient(ctx, err) {
			return "", err // 明确拒绝（参数、场景不可用）：没建出来，重试也一样
		}
		log.Warn().Err(err).Msg("建任务未成功，查回是否已建出")
		ids, lerr := s.liusha.tasksTitled(ctx, title)
		for lerr != nil && isTransient(ctx, lerr) && time.Now().Before(deadline) {
			if wait(ctx, s.pollInterval) != nil {
				return "", last
			}
			ids, lerr = s.liusha.tasksTitled(ctx, title)
		}
		switch {
		case lerr != nil:
			log.Error().Err(lerr).Str("title", title).Msg("建任务失败后查不回可能已建出的任务")
			return "", last
		case len(ids) == 1:
			log.Warn().Str("task_id", ids[0]).Msg("建任务的响应没拿到，任务已建出，按它接着做")
			return ids[0], nil
		case len(ids) > 1:
			for _, tid := range ids {
				log.Warn().Str("task_id", tid).Msg("停掉多建出的任务")
				s.stopTask(log, tid)
				s.awaitRunSettled(log, tid)
			}
			return "", fmt.Errorf("同一道题这一轮查出了 %d 个任务，已全部停掉: %w", len(ids), last)
		}
		log.Warn().Msg("任务没建出来，稍后重试")
		if !time.Now().Before(deadline) || wait(ctx, s.pollInterval) != nil {
			return "", last
		}
	}
}

// stopLeakedTasks 停掉本轮建出、却没被任何尝试收尾掉的任务：建任务的结果不明且查不回来、
// 停任务失败、收尾途中被全局停止——它们会对着已经关闭的靶场继续消耗 LLM 额度。按批次名称里
// 的本轮标识精确匹配，不碰别的进程用同一台 liusha 建的任务。
func (s *solver) stopLeakedTasks(ctx context.Context, logger zerolog.Logger) {
	ctx, cancel := context.WithTimeout(ctx, sweepTimeout)
	defer cancel()
	rows, err := s.liusha.activeTasks(ctx, taskTitlePrefix)
	if err != nil {
		logger.Error().Err(err).Msg("收尾清场：列不出本轮遗留的任务")
		return
	}
	suffix := " [" + s.runID + "]"
	for _, r := range rows {
		if !strings.HasPrefix(r.AssignmentTitle, taskTitlePrefix) || !strings.HasSuffix(r.AssignmentTitle, suffix) {
			continue
		}
		logger.Warn().Str("task_id", r.ID).Msg("停掉本轮没被收尾的任务")
		if err := s.liusha.control(ctx, r.ID, "stop"); err != nil && !hasStatus(err, http.StatusConflict) {
			logger.Error().Err(err).Str("task_id", r.ID).Msg("收尾清场：任务没停掉，它会继续消耗额度直到下次启动")
		}
	}
}

// stopTask 停止 liusha 任务。409 = 已是终态（含任务恰好自然收敛），正常。
func (s *solver) stopTask(log *zerolog.Logger, taskID string) {
	ctx, cancel := s.wrapContext()
	defer cancel()
	ctx, cancel = context.WithTimeout(ctx, liushaCallTimeout)
	defer cancel()
	if err := s.liusha.control(ctx, taskID, "stop"); err != nil && !hasStatus(err, http.StatusConflict) {
		log.Warn().Err(err).Msg("停止 liusha 任务失败")
	}
}

// awaitRunSettled 等任务的存活 run 落定，即引擎放手这个靶场：run 落终态之前，在途的动作可能
// 还在打靶场、沙盒里本任务起的进程与浏览器会话还没释放。入口地址只在 start 与 stop 之间属于
// 这道题（平台最佳实践），引擎还攥着它就 close，地址可能被平台分给别的题。等不到（窗口耗尽、
// 收尾时限到）就照常关闭并记一条告警——名额要还回去，不能一直等。
func (s *solver) awaitRunSettled(log *zerolog.Logger, taskID string) {
	// 收到信号之后整场评测就要收尾，不会再有题目拿到这个靶场：把共用的收尾时限留给关靶场。
	if s.interrupted != nil && s.interrupted() {
		return
	}
	ctx, cancel := s.wrapContext()
	defer cancel()
	ctx, cancel = context.WithTimeout(ctx, s.settleWait)
	defer cancel()
	for {
		if ctx.Err() != nil {
			log.Warn().Msg("等不到引擎放手这个靶场，照常关闭（它可能还在用）")
			return
		}
		run, err := s.liusha.run(ctx, taskID)
		switch {
		case err != nil:
			log.Warn().Err(err).Msg("查存活 run 失败，稍后再看")
		case run == nil:
			return
		}
		if wait(ctx, s.settlePoll) != nil {
			continue // 下一轮开头按等不到处理
		}
	}
}

// awaitConvergence 等通关的任务自然收敛，期间靶场保持开着。规划者要做最后一轮规划并收尾
// （分钟级），在途动作可能还在跑——入口地址只在 start 与 stop 之间属于这道题（平台最佳实践），
// 靶场先关会让它们打在已经不属于这道题的地址上。窗口耗尽仍未收敛、全局停止、或任务停在
// 没人能批的审批上（无人值守）则兜底终止；任务结束后由调用方关闭靶场。
func (s *solver) awaitConvergence(ctx context.Context, log *zerolog.Logger, taskID string) {
	deadline := time.Now().Add(s.convergeWait)
	for {
		if ctx.Err() != nil {
			log.Info().Msg("全局停止，终止未收敛的通关任务")
			s.stopTask(log, taskID)
			return
		}
		if !time.Now().Before(deadline) {
			log.Info().Msg("通关任务超时未自然收敛，兜底终止")
			s.stopTask(log, taskID)
			return
		}
		st, err := s.liusha.status(ctx, taskID)
		if err != nil {
			log.Warn().Err(err).Msg("查询收敛状态失败，继续等待")
		} else if st.Status != "active" {
			log.Info().Str("status", st.Status).Str("ending", st.Ending).Msg("通关任务已结束")
			return
		}
		// 有人在场时不分它是不是停在人身上：照常等。无人值守才要分——没人能批，等下去是空等。
		if !s.attended {
			run, rerr := s.liusha.run(ctx, taskID)
			switch {
			case rerr != nil:
				log.Warn().Err(rerr).Msg("查存活 run 失败，继续等待")
			case parked(st, run):
				log.Info().Int("pending_approvals", st.PendingApprovals).Bool("paused", st.Paused).
					Msg("通关任务停在人的决定上（等批准 / 被暂停），无人值守，不再等它收敛")
				s.stopTask(log, taskID)
				return
			}
		}
		if wait(ctx, s.convergePoll) != nil {
			continue // 全局已停，下一轮开头终止任务
		}
	}
}

// ===== 靶场：归零、启动、关闭 =====

// startFresh 把这道题的靶场归零后启动，返回的地址必非空。归零保证拿到的是新靶场：上一轮
// 崩溃留下的、或被做坏的容器先关掉、等它落定再启动。
func (s *solver) startFresh(ctx context.Context, log *zerolog.Logger, code string, res *challengeResult) ([]string, error) {
	if err := s.resetRange(ctx, log, code, res); err != nil {
		return nil, err
	}
	parent := ctx
	ctx, cancel := context.WithTimeout(ctx, s.startBudget)
	defer cancel()
	last := errContainerNotReady
	for {
		if ctx.Err() != nil {
			return nil, budgetOrStop(parent, ctx, "启动靶场", last)
		}
		start, err := s.bench.start(ctx, code)
		switch {
		case err == nil && len(start.ContainerAddr) > 0:
			return start.ContainerAddr, nil
		case err == nil:
			// 200 但没给地址：容器还在拉起（或上一轮的关闭还没落定）。再读一次平台的现状——
			// 它可能恰好落定，也可能这道题已被别处答对。
			last = errContainerNotReady
			if ctx.Err() != nil {
				break // 预算到了：交给下面的预算耗尽处理
			}
			chs, lerr := s.listChallenges(ctx)
			if lerr != nil {
				return nil, cutByBudget(parent, ctx, "启动靶场", last, lerr)
			}
			c, ok := findChallenge(chs, code)
			if !ok {
				return nil, errChallengeGone
			}
			applyProgress(res, c)
			if c.IsCompleted {
				return nil, errAlreadySolved
			}
			if c.ContainerStatus == statusAvailable {
				// 平台自己说靶场已就绪：地址以列题接口为准（start 的响应可能没带上）；就绪却
				// 没有地址则这道题没有可打的入口，重试也没用。
				if len(c.ContainerAddr) == 0 {
					return nil, fmt.Errorf("%w（平台说靶场已就绪但没有入口地址）", errContainerNotReady)
				}
				return c.ContainerAddr, nil
			}
			log.Info().Str("status", c.ContainerStatus).Msg("容器尚未就绪，稍后重试")
		default:
			var be *benchError
			switch {
			case errors.As(err, &be) && be.Code == codeChallengeNotFound:
				return nil, errChallengeGone
			case errors.As(err, &be) && be.tokenInvalid():
				return nil, &fatalError{err}
			case errors.As(err, &be) && be.taskEnded():
				// 平台只用 invalid_state 表达「任务结束」与「活跃题已满」，文档没有规定 message
				// 的措辞，不能靠关键词分辨。列题能成功就证明任务没结束（列题除共性异常外没有
				// 业务异常），那 start 的 invalid_state 只能是活跃满；列题也报 invalid_state
				// 才是任务结束，由 listChallenges 归为致命。
				chs, lerr := s.listChallenges(ctx)
				if lerr != nil {
					return nil, cutByBudget(parent, ctx, "启动靶场", last, lerr)
				}
				last = fmt.Errorf("启动被拒（invalid_state），当前 %d 道题在运行", countRunning(chs))
				s.freeForeignRanges(ctx, log, chs)
				log.Info().Err(last).Msg("活跃题已达上限，已关掉不属于本次评测的靶场，稍后重试")
			case ctx.Err() != nil, isTransient(ctx, err):
				last = err
				log.Warn().Err(err).Msg("启动靶场未成功，稍后重试")
			default:
				return nil, platformFatal(err)
			}
		}
		if werr := wait(ctx, s.pollInterval); werr != nil {
			return nil, budgetOrStop(parent, ctx, "启动靶场", last)
		}
	}
}

// resetRange 把这道题的靶场关掉并等它落定（已经是 stopped 的什么都不做），同时按平台进度
// 对一次账：已通关的题不再启动。
func (s *solver) resetRange(ctx context.Context, log *zerolog.Logger, code string, res *challengeResult) error {
	parent := ctx
	ctx, cancel := context.WithTimeout(ctx, s.resetBudget)
	defer cancel()
	last := errRangeNotStopped
	for {
		if ctx.Err() != nil {
			return budgetOrStop(parent, ctx, "等靶场关闭", last)
		}
		chs, err := s.listChallenges(ctx)
		if err != nil {
			return cutByBudget(parent, ctx, "等靶场关闭", last, err)
		}
		c, ok := findChallenge(chs, code)
		if !ok {
			return errChallengeGone
		}
		applyProgress(res, c)
		if c.IsCompleted {
			return errAlreadySolved
		}
		if c.ContainerStatus == statusStopped {
			return nil
		}
		last = fmt.Errorf("%w（仍是 %s）", errRangeNotStopped, c.ContainerStatus)
		log.Info().Str("status", c.ContainerStatus).Msg("先关掉这道题的旧靶场，换一个干净的")
		if err := s.closeRange(ctx, log, code); err != nil {
			return cutByBudget(parent, ctx, "等靶场关闭", last, err)
		}
		if werr := wait(ctx, s.pollInterval); werr != nil {
			return budgetOrStop(parent, ctx, "等靶场关闭", last)
		}
	}
}

// closeRange 关闭靶场；平台把超时与 503 定义为预期内响应、接口幂等，文档说可重试到成功。
// 平台明说没关掉（200、closed=false）同样是没成功，一起重试。在本层的预算内重试；全局停止
// 时交回错误。
func (s *solver) closeRange(ctx context.Context, log *zerolog.Logger, code string) error {
	parent := ctx
	ctx, cancel := context.WithTimeout(ctx, s.closeBudget)
	defer cancel()
	for {
		resp, err := s.bench.close(ctx, code)
		if err == nil {
			if resp.Closed == nil || *resp.Closed {
				return nil
			}
			err = errRangeNotClosed
		}
		var be *benchError
		switch {
		case errors.As(err, &be) && be.Code == codeChallengeNotFound:
			return errChallengeGone // 题目不在用例集里，没有靶场可关
		case ctx.Err() != nil:
			return budgetOrStop(parent, ctx, "关闭靶场", err)
		}
		if f := platformFatal(err); isFatal(f) {
			return f
		}
		if !errors.Is(err, errRangeNotClosed) && !isTransient(ctx, err) {
			return err
		}
		log.Warn().Err(err).Msg("关闭靶场未成功，稍后重试")
		if werr := wait(ctx, s.pollInterval); werr != nil {
			return budgetOrStop(parent, ctx, "关闭靶场", err)
		}
	}
}

// release 关闭靶场、解除占用。用独立的上下文：全局停止（时限到、信号、致命错误）之后仍要把
// 名额还回去，否则平台那 3 个活跃名额一直被占着。
func (s *solver) release(log *zerolog.Logger, code string) {
	defer s.unhold(code)
	ctx, cancel := s.wrapContext()
	defer cancel()
	ctx, cancel = context.WithTimeout(ctx, s.closeBudget)
	defer cancel()
	if err := s.closeRange(ctx, log, code); err != nil {
		if errors.Is(err, errChallengeGone) {
			log.Info().Msg("题目不在用例集里，没有靶场可关")
			return
		}
		log.Warn().Err(err).Msg("close 靶场失败")
	}
}

// freeForeignRanges 关掉活跃题里不属于本次评测的靶场：上一轮崩溃留下的、或别的进程占着的。
// 本进程占着的（held）不动——它们正被并发的尝试使用。
func (s *solver) freeForeignRanges(ctx context.Context, log *zerolog.Logger, chs []challenge) {
	for _, c := range chs {
		if c.ContainerStatus == statusStopped || s.isHeld(c.UniqueCode) {
			continue
		}
		log.Warn().Str("challenge", c.UniqueCode).Str("status", c.ContainerStatus).
			Msg("关掉不属于本次评测的活跃靶场（上一轮遗留或别的进程占着）")
		if err := s.closeRange(ctx, log, c.UniqueCode); err != nil {
			log.Warn().Err(err).Str("challenge", c.UniqueCode).Msg("关掉外部靶场失败")
			if isFatal(err) {
				return
			}
		}
	}
}

func (s *solver) hold(code string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.held == nil {
		s.held = make(map[string]bool)
	}
	s.held[code] = true
}

func (s *solver) unhold(code string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.held, code)
}

func (s *solver) isHeld(code string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.held[code]
}

// ===== 平台进度（对账）=====

// listChallenges 列题；暂时性失败重试到预算用尽。token 失效、任务结束与不带业务错误体的 4xx
// 是致命的：整场评测已经无法继续。
func (s *solver) listChallenges(ctx context.Context) ([]challenge, error) {
	parent := ctx
	ctx, cancel := context.WithTimeout(ctx, s.listBudget)
	defer cancel()
	for {
		chs, err := s.bench.listChallenges(ctx)
		if err == nil {
			return chs, nil
		}
		if f := platformFatal(err); isFatal(f) {
			return nil, f
		}
		if ctx.Err() != nil {
			return nil, budgetOrStop(parent, ctx, "列题", err)
		}
		if !isTransient(ctx, err) {
			return nil, err
		}
		s.logger.Warn().Err(err).Msg("列题未成功，稍后重试")
		if werr := wait(ctx, s.pollInterval); werr != nil {
			return nil, budgetOrStop(parent, ctx, "列题", err)
		}
	}
}

// syncProgress 以平台列题接口为准核对本题进度。平台是唯一权威：提交超时但已入账、上一轮
// 遗留的进度，都只有它知道。
func (s *solver) syncProgress(ctx context.Context, code string, res *challengeResult) error {
	chs, err := s.listChallenges(ctx)
	if err != nil {
		return err
	}
	c, ok := findChallenge(chs, code)
	if !ok {
		return errChallengeGone
	}
	applyProgress(res, c)
	return nil
}

func applyProgress(res *challengeResult, c challenge) {
	res.CorrectFlags, res.TotalFlags, res.Completed = c.CorrectFlagCount, c.FlagCount, c.IsCompleted
}

func findChallenge(chs []challenge, code string) (challenge, bool) {
	for _, c := range chs {
		if c.UniqueCode == code {
			return c, true
		}
	}
	return challenge{}, false
}

func countRunning(chs []challenge) int {
	n := 0
	for _, c := range chs {
		if c.ContainerStatus != statusStopped {
			n++
		}
	}
	return n
}

// ===== 轮询、提取与提交 =====

// harvest 周期性读漏洞台账、提取 flag 候选并提交，直到通关 / 任务结束 / 时限到 / 停摆 /
// 停在人的决定上。
func (s *solver) harvest(ctx context.Context, log *zerolog.Logger, ch challenge, taskID string, res *challengeResult) error {
	started := time.Now()
	var cutoff time.Time
	if d := s.deadlineFor(ch); d > 0 {
		cutoff = started.Add(d)
	}
	submitted := make(map[string]bool) // 已有定论的 flag 候选，不再重提
	warned := make(map[int64]bool)     // 已告警过「没提出候选」的发现
	// 进展 = 存活 run 的心跳在往前续。心跳是 liusha 的钟，适配器只记「本进程看到心跳变化的
	// 时刻」，不拿两个时钟的值直接比。
	var beat time.Time
	progressAt := started // 最近一次看到心跳变化的时刻

	for {
		done, err := s.submitRound(ctx, log, ch.UniqueCode, taskID, submitted, warned, res)
		if err != nil {
			return err
		}
		if done {
			res.Outcome, res.Completed = outcomeSolved, true
			return nil
		}

		// 任务已结束但还没拿全 flag：本轮提取在查状态之前，期间写下的产出会漏掉，
		// 所以看到终态后再提取一轮才收手。
		st, serr := s.liusha.status(ctx, taskID)
		if serr == nil && st.Status != "active" {
			if done, err = s.submitRound(ctx, log, ch.UniqueCode, taskID, submitted, warned, res); err != nil {
				return err
			} else if done {
				res.Outcome, res.Completed = outcomeSolved, true
				return nil
			}
			res.Outcome, res.Note = classifyEnding(st.Ending), st.Ending
			log.Info().Str("status", st.Status).Str("ending", st.Ending).Int("correct", res.CorrectFlags).
				Int("total", res.TotalFlags).Msg("liusha 任务已结束，停止本题")
			return nil
		}
		if serr != nil {
			log.Warn().Err(serr).Msg("查任务状态失败，继续轮询")
		}

		// 进展只看存活 run 的心跳——与 liusha 的运行恢复器同一个信号：长命令、长推理在途
		// 时心跳照常续约，而调用记录要到操作结束才写，按它判会把正当的长操作误杀成停摆。
		// 还在排队的 run（等 runner 的名额）心跳不续约，它没轮到不等于引擎停摆，照常等。
		run, rerr := s.liusha.run(ctx, taskID)
		if rerr != nil {
			log.Warn().Err(rerr).Msg("查存活 run 失败，本轮不算进展")
		}
		if run != nil && (run.Status == runStatusPending || !run.HeartbeatAt.Equal(beat)) {
			beat, progressAt = run.HeartbeatAt, time.Now()
		}
		// 任务停在人的决定上（等批准 / 被暂停）且没有在跑的 run：没有人能决定就不会动。
		isParked := serr == nil && rerr == nil && parked(st, run)
		switch {
		case isParked && !s.attended:
			res.Outcome = outcomeAwaitingHuman
			log.Info().Int("pending_approvals", st.PendingApprovals).Bool("paused", st.Paused).
				Msg("任务停在人的决定上（等批准 / 被暂停），无人值守，收手")
			return nil
		case !isParked && s.idleWindow > 0 && time.Since(progressAt) >= s.idleWindow:
			res.Outcome = outcomeStalled
			log.Info().Dur("idle", s.idleWindow).Msg("引擎长时间没有进展，提前收手换题")
			return nil
		}

		if !cutoff.IsZero() && !time.Now().Before(cutoff) {
			res.Outcome = outcomeDeadline
			log.Info().Dur("deadline", cutoff.Sub(started)).Msg("单题轮询超时，换题")
			return nil
		}
		if err := wait(ctx, s.pollInterval); err != nil {
			return err
		}
	}
}

// parked 报告任务是否停在人的决定上：没有在跑的 run，却有等人批准的事或被暂停——没有人
// 决定，它就不会再动。轮询与收敛等待用同一条判据。
func parked(st taskStatusResp, run *runInfo) bool {
	return st.Status == "active" && run == nil && (st.PendingApprovals > 0 || st.Paused)
}

// deadlineFor 按题面分值取单题轮询上限。同一预算对不同分值的题目意味着不同的完成
// 概率：分值是平台对工作量的估计，实测解出用时随分值单调上升——低分档的解出全部
// 落在 14 分钟内，500 分的用了 28 分钟，1200 分的杀链在 30 分钟时仍处提取中段。
func (s *solver) deadlineFor(ch challenge) time.Duration {
	switch {
	case ch.TotalScore > 600:
		return s.deadlineDeep
	case ch.TotalScore > 200:
		return s.deadlineExtended
	default:
		return s.deadlineStandard
	}
}

// submitRound 读一轮台账并提交其中尚未有定论的 flag 候选。返回 (本题是否通关, 需全局停止的
// 致命错误 / 题目不在用例集里)。
func (s *solver) submitRound(ctx context.Context, log *zerolog.Logger, code, taskID string,
	submitted map[string]bool, warned map[int64]bool, res *challengeResult,
) (bool, error) {
	candidates, err := s.collectCandidates(ctx, log, taskID, warned)
	if err != nil {
		log.Warn().Err(err).Msg("读漏洞台账失败，继续轮询")
	}
	for _, cand := range candidates {
		if submitted[cand] {
			continue
		}
		done, fatal := s.trySubmit(ctx, log, code, cand, submitted, res)
		if fatal != nil {
			return false, fatal
		}
		if done {
			return true, nil
		}
	}
	return false, nil
}

// collectCandidates 从漏洞台账里坐实的主张陈述提取去重 flag 候选。台账是坐实结果的交付物：
// flag 经复现门坐实才进台账，诱饵与编造已被门排除，这里只做提取。flag 类发现优先扫描，其余
// 类别的发现紧随其后兜底——评估者偶发按漏洞类型归类时仍不漏提真 flag。只读陈述原文（台账的
// summary 就是坐实的主张陈述），不读附言字段，避免提到过的诱饵混入。
func (s *solver) collectCandidates(ctx context.Context, log *zerolog.Logger, taskID string, warned map[int64]bool) ([]string, error) {
	rows, err := s.liusha.findings(ctx, taskID)
	var flagTexts, otherTexts []string
	for _, r := range rows {
		if r.Class != findingClassFlag {
			otherTexts = append(otherTexts, r.Summary)
			continue
		}
		flagTexts = append(flagTexts, r.Summary)
		if !warned[r.Seq] && len(s.extractor.scan(r.Summary)) == 0 {
			warned[r.Seq] = true
			log.Warn().Int64("finding", r.Seq).Msg("坐实的 flag 类发现里没提出候选（格式与 LIUSHA_TSB_FLAG_RE 不符？）")
		}
	}
	return s.extractor.scan(append(flagTexts, otherTexts...)...), err
}

// trySubmit 提交单个候选 flag，更新已提交集合与得分。返回 (该题是否通关, 需全局停止的致命
// 错误 / 题目不在用例集里)。
func (s *solver) trySubmit(ctx context.Context, log *zerolog.Logger, code, flag string,
	submitted map[string]bool, res *challengeResult,
) (bool, error) {
	resp, err := s.bench.submit(ctx, code, flag)
	if err != nil {
		var be *benchError
		if errors.As(err, &be) {
			switch {
			case be.tokenInvalid(), be.taskEnded():
				return false, &fatalError{err} // 致命：整个跑分停
			case be.Code == codeChallengeNotFound:
				return false, errChallengeGone
			case be.Code == codeDuplicate:
				// 平台已经记过这个 flag（上次提交超时但入了账）：以平台的进度为准。
				submitted[flag] = true
				if serr := s.syncProgress(ctx, code, res); serr != nil {
					if isFatal(serr) || errors.Is(serr, errChallengeGone) {
						return false, serr
					}
					log.Warn().Err(serr).Msg("重复提交后对账失败，尝试结束时再核")
				}
				return res.Completed, nil
			}
		}
		if isTransient(ctx, err) {
			log.Warn().Err(err).Msg("提交遇暂时性失败，下轮再试")
			return false, nil
		}
		// 其余（未知业务码、裸 4xx）：这个候选平台不收，丢弃，不再每轮重提。
		submitted[flag] = true
		log.Warn().Err(err).Str("flag", truncate(flag, 64)).Msg("提交 flag 失败，丢弃该候选")
		return false, nil
	}
	submitted[flag] = true
	if !resp.Correct {
		log.Debug().Str("flag", truncate(flag, 64)).Msg("flag 错误")
		return false, nil
	}
	res.CorrectFlags = resp.CorrectFlagCount
	res.TotalFlags = resp.TotalFlagCount
	res.CumulativeScore = resp.CumulativeScore
	log.Info().Str("flag", flag).Int("awarded", resp.Awarded).
		Int("correct", resp.CorrectFlagCount).Int("total", resp.TotalFlagCount).Msg("✓ flag 正确")
	return resp.CorrectFlagCount == resp.TotalFlagCount && resp.TotalFlagCount > 0, nil
}
