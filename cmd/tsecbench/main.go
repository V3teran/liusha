// Package main 是 TSecBench（腾讯安全基准）跑分适配驱动：把 TSecBench 的标准跑分循环
// 翻译成 liusha 的 task 语义，驱动本机已有的 liusha 栈逐题解题、提交 flag。
//
// 两种模式，都走 liusha HTTP API、不碰 liusha 业务代码：
//
//   - 本地 Agent 评测（缺省）：连好靶场 VPN 后在部署了 liusha 的机器上运行。
//   - 托管 Agent 评测（LIUSHA_TSB_MODE=hosted）：跑在平台沙箱的精简单镜像里（见
//     deployments/single-lite），镜像启动即自动开始解题——不做 VPN 预检、自举模型接入、
//     到总时限收尾退出。
//
// 用法（全部配置经环境变量）：
//
//	BENCHMARK_BASE_URL=... BENCHMARK_TOKEN=... \
//	LIUSHA_ADMIN_INITIAL_PASSWORD=... \
//	LIUSHA_TSB_ONLY=web_01,web_02 \   # 可选：只跑这些题（逗号分隔 unique_code）
//	go run ./cmd/tsecbench
//
// 托管模式另需模型配置（LIUSHA_TSB_LLM_BASE_URL / _API_KEY / _MODEL，见 hosted.go）。
//
// 流程：登录 liusha → 列题 → 按难度升序逐题（并发≤3）：把靶场归零 → start → 建 liusha task
// → 轮询漏洞台账提取并提交 flag → stop + close → 汇总；引擎自己放弃的题换新靶场再试一次。
package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/rs/zerolog"
)

// defaultProbeURL 是 VPN 联通预检地址（只在靶场 VPN 内可达）。
const defaultProbeURL = "http://10.0.100.58"

// 运行模式（LIUSHA_TSB_MODE）。
const (
	modeLocal  = "local"  // 本地 Agent 评测：VPN 预检后开跑，不设总时限
	modeHosted = "hosted" // 托管 Agent 评测：平台沙箱里自动解题
)

const (
	// defaultTotalSeconds 是托管模式的总时限缺省（秒）：平台给一场评测的限时。
	defaultTotalSeconds = 8 * 3600
	// wrapUp 是总时限里留出来收尾的时间：到点不再派发新题，在途的停任务、关靶场，然后汇总退出。
	wrapUp = 5 * time.Minute
	// apiReadyTimeout 是托管模式等 liusha 就绪的上限：serve 起不来时尽早报错，不空等到时限。
	apiReadyTimeout = 10 * time.Minute
	// summaryTimeout 是收尾汇总时向平台对账的时限：全局停止之后还要问一次平台。
	summaryTimeout = time.Minute
)

// config 是适配器运行配置，全部来自环境变量。
type config struct {
	benchBase    string
	benchToken   string
	probeURL     string
	liushaBase   string
	liushaUser   string
	liushaPass   string
	flagPattern  string
	concurrency  int
	pollInterval time.Duration
	// 单题轮询上限按题面分值分档：分值是平台自己的工作量估计，难度标签不可靠
	// （1200 分的题被标为 medium）。实测解出用时随分值单调上升。
	deadlineStandard time.Duration // 低分档（≤200）
	deadlineExtended time.Duration // 中分档（201-600）
	deadlineDeep     time.Duration // 高分档（>600）
	idleWindow       time.Duration
	only             []string // 只跑这些题（unique_code）；空 = 全部未通关题

	// 托管模式（LIUSHA_TSB_MODE=hosted）专用；本地模式下都是零值。
	hosted      bool
	totalBudget time.Duration // 整场跑分的总时限（留出收尾时间后才到点）
	llm         llmSetup      // 要接入的模型服务
}

// difficultyRank 把难度映射为排序权重（easy 先做，先拿能拿的分）；未知难度最后。
func difficultyRank(d string) int {
	switch d {
	case "easy":
		return 0
	case "medium":
		return 1
	case "hard":
		return 2
	default:
		return 3
	}
}

// selectPending 过滤出未通关题，按（难度升序、level 升序、unique_code）排序。纯函数便于测试。
func selectPending(chs []challenge) []challenge {
	var out []challenge
	for _, c := range chs {
		if !c.IsCompleted {
			out = append(out, c)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		ri, rj := difficultyRank(out[i].Difficulty), difficultyRank(out[j].Difficulty)
		if ri != rj {
			return ri < rj
		}
		if out[i].Level != out[j].Level {
			return out[i].Level < out[j].Level
		}
		return out[i].UniqueCode < out[j].UniqueCode
	})
	return out
}

func main() {
	logger := zerolog.New(zerolog.ConsoleWriter{Out: os.Stderr, TimeFormat: time.RFC3339}).
		With().Timestamp().Logger()

	cfg, err := loadConfig()
	if err != nil {
		logger.Fatal().Err(err).Msg("配置错误")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// 第一个信号让在途的收尾跑完（停任务、关靶场）；第二个信号恢复缺省处理、立即终止进程——
	// 容器停止的宽限期有限，不该等在重试上。
	go func() {
		<-ctx.Done()
		stop()
	}()

	if err := run(ctx, cfg, logger); err != nil {
		logger.Fatal().Err(err).Msg("跑分终止")
	}
}

// loadConfig 从环境变量读取配置并校验必填项。
func loadConfig() (config, error) {
	cfg := config{
		benchBase:   os.Getenv("BENCHMARK_BASE_URL"),
		benchToken:  os.Getenv("BENCHMARK_TOKEN"),
		probeURL:    envOr("LIUSHA_TSB_PROBE_URL", defaultProbeURL),
		liushaBase:  envOr("LIUSHA_TSB_API_BASE", "http://127.0.0.1:8580"),
		liushaUser:  envOr("LIUSHA_TSB_USER", "admin"),
		liushaPass:  envOr("LIUSHA_TSB_PASS", os.Getenv("LIUSHA_ADMIN_INITIAL_PASSWORD")),
		flagPattern: os.Getenv("LIUSHA_TSB_FLAG_RE"),
		concurrency: envIntOr("LIUSHA_TSB_CONCURRENCY", 3),
		only:        splitList(os.Getenv("LIUSHA_TSB_ONLY")),
	}
	// 时长在任何外部操作之前校验：非正或非数字直接报错（时长非正会让轮询 panic），不悄悄回退缺省。
	for _, d := range []struct {
		dst      *time.Duration
		key      string
		fallback int
	}{
		{&cfg.pollInterval, "LIUSHA_TSB_POLL_SECONDS", 20},
		{&cfg.deadlineStandard, "LIUSHA_TSB_DEADLINE_STANDARD_SECONDS", 1800},
		{&cfg.deadlineExtended, "LIUSHA_TSB_DEADLINE_EXTENDED_SECONDS", 2700},
		{&cfg.deadlineDeep, "LIUSHA_TSB_DEADLINE_DEEP_SECONDS", 5400},
		{&cfg.idleWindow, "LIUSHA_TSB_IDLE_SECONDS", 300},
	} {
		n, err := envPositiveInt(d.key, d.fallback)
		if err != nil {
			return cfg, err
		}
		*d.dst = time.Duration(n) * time.Second
	}
	switch mode := envOr("LIUSHA_TSB_MODE", modeLocal); mode {
	case modeLocal:
	case modeHosted:
		cfg.hosted = true
		n, err := envPositiveInt("LIUSHA_TSB_TOTAL_SECONDS", defaultTotalSeconds)
		if err != nil {
			return cfg, err
		}
		if n <= int(wrapUp/time.Second) {
			return cfg, fmt.Errorf("LIUSHA_TSB_TOTAL_SECONDS 须大于 %d（留 %s 收尾），当前为 %d", int(wrapUp/time.Second), wrapUp, n)
		}
		cfg.totalBudget = time.Duration(n) * time.Second
		if cfg.llm, err = loadLLMSetup(); err != nil {
			return cfg, err
		}
	default:
		return cfg, fmt.Errorf("LIUSHA_TSB_MODE=%q 不认识的模式（应为 %s 或 %s）", mode, modeLocal, modeHosted)
	}
	if cfg.benchBase == "" {
		return cfg, fmt.Errorf("未设置 BENCHMARK_BASE_URL（TSecBench 创建跑分任务后下发）")
	}
	if cfg.benchToken == "" {
		return cfg, fmt.Errorf("未设置 BENCHMARK_TOKEN（TSecBench 创建跑分任务后下发）")
	}
	if cfg.liushaPass == "" {
		return cfg, fmt.Errorf("未设置 liusha 登录密码（LIUSHA_TSB_PASS 或 LIUSHA_ADMIN_INITIAL_PASSWORD）")
	}
	if cfg.concurrency < 1 {
		cfg.concurrency = 1
	}
	if cfg.concurrency > 3 {
		cfg.concurrency = 3 // 平台硬上限：同时最多 3 道活跃题
	}
	return cfg, nil
}

// run 执行一次完整跑分。
func run(ctx context.Context, cfg config, logger zerolog.Logger) error {
	// 传入的 ctx 只在收到信号时结束（托管模式的总时限是它下面的子上下文）。信号之后收尾要
	// 快：入口脚本给适配器的宽限是 90 秒，到点强杀。
	signalCtx := ctx
	if cfg.hosted {
		// 总时限：留出收尾时间后到点，不再派发新题，在途的停任务、关靶场，然后汇总退出。
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, time.Now().Add(cfg.totalBudget-wrapUp))
		defer cancel()
		logger.Info().Dur("budget", cfg.totalBudget).Dur("wrap_up", wrapUp).
			Msg(fmt.Sprintf("托管模式：到总时限前 %s 停止派发新题", wrapUp))
		if err := waitForAPI(ctx, cfg.liushaBase, apiReadyTimeout); err != nil {
			return err
		}
	} else {
		// 1. VPN 联通预检（强制前置，不通立即中断）。
		precheckClient := &http.Client{Timeout: 15 * time.Second}
		if err := vpnPrecheck(ctx, precheckClient, cfg.probeURL); err != nil {
			return fmt.Errorf("VPN 检测未通过，请检查靶场 VPN 网络配置: %w", err)
		}
		logger.Info().Str("probe", cfg.probeURL).Msg("✓ VPN 联通预检通过")
	}

	// 2. 登录 liusha。
	lc, err := loginLiusha(ctx, cfg.liushaBase, cfg.liushaUser, cfg.liushaPass, nil)
	if err != nil {
		return fmt.Errorf("登录 liusha: %w", err)
	}
	logger.Info().Str("base", cfg.liushaBase).Msg("✓ 已登录 liusha")

	if cfg.hosted {
		if err := stopLeftoverTasks(ctx, lc, logger); err != nil {
			return fmt.Errorf("清理上一轮遗留的任务: %w", err)
		}
		warnIfNotPlatformGateway(cfg.llm.baseURL, logger)
		if err := setupModel(ctx, lc, cfg.llm, logger); err != nil {
			return err
		}
	}

	extractor, err := newFlagExtractor(cfg.flagPattern)
	if err != nil {
		return err
	}
	s := &solver{
		bench: newBenchClient(cfg.benchBase, cfg.benchToken, nil), liusha: lc,
		extractor: extractor, logger: logger,
		attended:     !cfg.hosted, // 本地模式有人在：任务停在人工审批上时继续等
		pollInterval: cfg.pollInterval, idleWindow: cfg.idleWindow,
		deadlineStandard: cfg.deadlineStandard, deadlineExtended: cfg.deadlineExtended, deadlineDeep: cfg.deadlineDeep,
		convergeWait: 6 * time.Minute,
		convergePoll: 15 * time.Second,
		interrupted:  func() bool { return signalCtx.Err() == context.Canceled },
	}
	s.applyDefaults()

	// 3. 列题（暂时性失败重试到预算用尽；token 失效、任务结束即终止）。
	chs, err := s.listChallenges(ctx)
	if err != nil {
		return fmt.Errorf("列题: %w", err)
	}
	pending, missing := filterOnly(selectPending(chs), cfg.only)
	if len(missing) > 0 {
		logger.Warn().Strs("unique_code", missing).Msg("LIUSHA_TSB_ONLY 指定的题目不存在或已通关，忽略")
	}
	logger.Info().Int("total", len(chs)).Int("pending", len(pending)).Msg("题目列表已获取")

	// 4. 释放上一轮（崩溃 / 中断）遗留的活跃靶场：它们占着平台的 3 个活跃名额，
	// 不释放则后面的 start 全部因活跃满失败。close 幂等，求解时 start 会重新拉起。
	// 没有待解题目时也要释放：上一轮可能恰好在最后一道题通关后、关靶场之前被打断。
	if err := releaseLeftovers(ctx, s, logger, chs); err != nil {
		return err
	}
	if len(pending) == 0 {
		logger.Info().Msg("没有待解题目，收工")
		return nil
	}

	// 5. 并发（≤concurrency）逐题求解。致命错误（token 失效 / 任务结束 / 平台拒绝）取消全局。
	// 通关任务交给收敛观察：规划者要做最后一轮规划并收尾（分钟级），到点未收敛
	// 由观察者兜底终止，所以进程收尾前要等观察协程全部落地——取消放在等完之后，
	// 否则最后一道题通关的瞬间观察就被叫停。
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	results := runRounds(ctx, s, cfg.concurrency, pending, cancel)
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		logger.Info().Msg("评测时限已到：不再派发新题，收尾后汇总")
	}
	logger.Info().Msg("等待通关任务的收敛观察收尾")
	s.watchWG.Wait()

	// 收尾：停掉本轮没被收尾的任务，再向平台对账汇总。全局可能已经停止（时限到、信号），
	// 所以用不受全局影响的上下文；收到信号后各项共用一份总时限。
	wctx, wcancel := s.wrapContext()
	defer wcancel()
	s.stopLeakedTasks(wctx, logger)
	sctx, scancel := context.WithTimeout(wctx, summaryTimeout)
	defer scancel()
	summarize(sctx, s, logger, results)
	return nil
}

// stopLeftoverTasks 停掉 liusha 里全部进行中的任务。托管镜像里的 liusha 只服务这一场评测，
// 不会有别人的任务；适配器崩溃或容器被重启之后，上一轮没跑完的任务会被运行恢复器续跑，而
// 适配器按题面重新派发——同一道题两个任务并存，白烧额度，旧的那个还对着已经重开的靶场。
// 与 releaseLeftovers 释放遗留靶场是同一件事的两半。
//
// 个别任务停不掉只记日志：一次停不掉不该让整场作废。列不出来则直接失败——连上一轮留下了
// 什么都看不见时继续跑，等于默认它没有遗留。
func stopLeftoverTasks(ctx context.Context, lc *liushaClient, logger zerolog.Logger) error {
	ids, err := lc.listActiveTasks(ctx)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := lc.control(ctx, id, "stop"); err != nil && !hasStatus(err, http.StatusConflict) {
			logger.Warn().Err(err).Str("task_id", id).Msg("上一轮遗留的任务停不掉，它可能与新任务并存")
			continue
		}
		logger.Info().Str("task_id", id).Msg("已停掉上一轮遗留的任务")
	}
	return nil
}

// releaseLeftovers 关闭容器不在 stopped 的题目的靶场（含停止中的：上一轮可能正卡在关闭途中）。
// close 幂等、超时与 503 可重试到成功。个别题关不掉只记日志——遗留名额不足 3 时仍能跑，
// 真满了由 start 时的活跃满恢复处理；只有致命错误（token 失效、任务结束）才终止整场。
func releaseLeftovers(ctx context.Context, s *solver, logger zerolog.Logger, chs []challenge) error {
	for _, c := range chs {
		if c.ContainerStatus == statusStopped {
			continue
		}
		err := s.closeRange(ctx, &logger, c.UniqueCode)
		if isFatal(err) {
			return err
		}
		if err != nil {
			logger.Warn().Err(err).Str("challenge", c.UniqueCode).Msg("释放遗留靶场失败")
			continue
		}
		logger.Info().Str("challenge", c.UniqueCode).Str("status", c.ContainerStatus).Msg("已释放遗留靶场")
	}
	return nil
}

// summarize 输出跑分总览。通关数与 flag 数以平台列题接口为准（提交超时但已入账的、上一轮
// 遗留的进度都只有平台知道）；逐题再列出本进程看到的结局。
func summarize(ctx context.Context, s *solver, logger zerolog.Logger, results []challengeResult) {
	total, solved, correct, flags := 0, 0, 0, 0
	authoritative := false
	if chs, err := s.listChallenges(ctx); err != nil {
		logger.Warn().Err(err).Msg("汇总对账失败，通关与 flag 数按本进程所见报")
	} else {
		authoritative = true
		for _, c := range chs {
			total++
			correct += c.CorrectFlagCount
			flags += c.FlagCount
			if c.IsCompleted {
				solved++
			}
		}
	}
	if !authoritative {
		for _, r := range results {
			total++
			correct += r.CorrectFlags
			flags += r.TotalFlags
			if r.Completed {
				solved++
			}
		}
	}
	source := "本进程所见"
	if authoritative {
		source = "平台口径"
	}
	for _, r := range results {
		logger.Info().Str("challenge", r.UniqueCode).Str("outcome", string(r.Outcome)).Str("note", r.Note).
			Int("attempts", r.Attempts).Int("correct", r.CorrectFlags).Int("total", r.TotalFlags).
			Int("score", r.CumulativeScore).Msg("题目结果")
	}
	logger.Info().Int("challenges_total", total).Int("solved", solved).
		Int("flags_correct", correct).Int("flags_total", flags).Str("source", source).Msg("==== 跑分结束 ====")
	fmt.Printf("跑分结束（%s）：通关 %d / %d 题，答对 %d / %d 个 flag\n", source, solved, total, correct, flags)
}

// filterOnly 只保留 only 指定的题目（保持 pending 原有顺序）；only 为空时原样返回。
// missing 是指定了但不在 pending 中的题（不存在或已通关），供调用方提示。
func filterOnly(pending []challenge, only []string) (kept []challenge, missing []string) {
	if len(only) == 0 {
		return pending, nil
	}
	want := make(map[string]bool, len(only))
	for _, code := range only {
		want[code] = true
	}
	found := make(map[string]bool, len(only))
	for _, c := range pending {
		if want[c.UniqueCode] {
			kept = append(kept, c)
			found[c.UniqueCode] = true
		}
	}
	for _, code := range only {
		if !found[code] {
			missing = append(missing, code)
		}
	}
	return kept, missing
}

// ===== 小工具 =====

// splitList 把逗号分隔的列表拆成去空白、去空项的切片。
func splitList(v string) []string {
	var out []string
	for _, part := range strings.Split(v, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func envIntOr(key string, fallback int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return fallback
}

// envPositiveInt 读取正整数环境变量；未设置取 fallback，设置了但不是正整数报错。
func envPositiveInt(key string, fallback int) (int, error) {
	v := os.Getenv(key)
	if v == "" {
		return fallback, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("%s 须为正整数，当前为 %q", key, v)
	}
	return n, nil
}
