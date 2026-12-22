// Package runner 是 runner 组件：消费任务队列跑四 agent 认知循环（工具在任务所属的那台沙盒
// 里执行，见 config 的 sandboxes）、摄入代理流量、接收沙盒浏览器回灌的流量，并运行运行恢复器与
// 各类清扫器。
//
// 可以起多份：任务按 asynq 队列分给各份，一个任务的每一轮 run 只在一个进程里执行（agent_run
// 的部分唯一索引兜底）。认知循环的进程内状态（事件总线、浏览器会话）只在本进程内成立，因此
// 任务入队时已设 asynq.MaxRetry(0)，崩溃后不重投到别的进程，由运行恢复器续跑；运行恢复器这类单实例
// 的活由 leader 选出一个副本跑。
package runner

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/hibiken/asynq"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"github.com/rs/zerolog"

	"github.com/V3teran/liusha/internal/agentrun"
	"github.com/V3teran/liusha/internal/assignment"
	"github.com/V3teran/liusha/internal/audit"
	"github.com/V3teran/liusha/internal/bus"
	"github.com/V3teran/liusha/internal/cachestore"
	"github.com/V3teran/liusha/internal/config"
	"github.com/V3teran/liusha/internal/configstore"
	"github.com/V3teran/liusha/internal/conversation"
	"github.com/V3teran/liusha/internal/convstream"
	"github.com/V3teran/liusha/internal/corpus"
	"github.com/V3teran/liusha/internal/credential"
	"github.com/V3teran/liusha/internal/cryptx"
	"github.com/V3teran/liusha/internal/db"
	"github.com/V3teran/liusha/internal/distill"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/finding"
	"github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/ingestor"
	"github.com/V3teran/liusha/internal/leader"
	"github.com/V3teran/liusha/internal/llminvocation"
	"github.com/V3teran/liusha/internal/llmquota"
	"github.com/V3teran/liusha/internal/llmstore"
	"github.com/V3teran/liusha/internal/logx"
	"github.com/V3teran/liusha/internal/retrievalstatus"
	"github.com/V3teran/liusha/internal/runner"
	"github.com/V3teran/liusha/internal/sandbox"
	"github.com/V3teran/liusha/internal/search"
	"github.com/V3teran/liusha/internal/settingstore"
	"github.com/V3teran/liusha/internal/skill"
	"github.com/V3teran/liusha/internal/task"
	"github.com/V3teran/liusha/internal/taskwake"
	"github.com/V3teran/liusha/internal/toolinvocation"
	"github.com/V3teran/liusha/internal/tools/manifest"
	"github.com/V3teran/liusha/internal/traffic"
	"github.com/V3teran/liusha/internal/webfetch"
	"github.com/V3teran/liusha/internal/worker"
)

// stores 聚合全部持久层句柄。
type stores struct {
	tasks         *task.Store
	assignments   *assignment.Store
	conversations *conversation.Store
	agentRuns     *agentrun.Store
	findings      *finding.Store
	graph         *explorationgraph.Store
	toolCalls     *toolinvocation.Store
	proxyStore    *traffic.ProxyStore
	agentStore    *traffic.AgentStore
	corpus        *corpus.Store
	calls         *llminvocation.Store
}

func newStores(pool *pgxpool.Pool) *stores {
	return &stores{
		tasks:         task.NewStore(pool),
		assignments:   assignment.NewStore(pool),
		conversations: conversation.NewStore(pool),
		agentRuns:     agentrun.NewStore(pool),
		findings:      finding.NewStore(pool),
		graph:         explorationgraph.NewStore(pool),
		toolCalls:     toolinvocation.NewStore(pool),
		proxyStore:    traffic.NewProxyStore(pool), // 代理捕获流量（按 host）
		agentStore:    traffic.NewAgentStore(pool), // agent 自产流量（按 task）
		corpus:        corpus.NewStore(pool),       // 跨目标知识库（hybrid RAG）
		calls:         llminvocation.NewStore(pool),
	}
}

// Run 运行 runner 组件直到 ctx 取消。启动失败返回错误。
func Run(ctx context.Context, cfg config.AppConfig) error {
	logger := logx.New("runner")
	runnerCfg := cfg.Runner

	pool, err := db.NewPgPool(ctx, cfg.Postgres, logger)
	if err != nil {
		return fmt.Errorf("连接 PostgreSQL: %w", err)
	}
	defer pool.Close()

	redisOpts, err := db.RedisOptions(cfg.Redis)
	if err != nil {
		return err
	}
	rdb, err := db.NewRedis(ctx, cfg.Redis)
	if err != nil {
		return fmt.Errorf("连接 Redis: %w", err)
	}
	defer func() { _ = rdb.Close() }()

	if cfg.Sandbox.Token == "" {
		return errors.New("sandbox.token 未配置（环境变量 LIUSHA_SANDBOX_TOKEN）：runner 调用沙盒与接收其流量回灌都需要它")
	}
	// runner 是解密密钥、真正拿明文打 LLM 请求的一端，缺密钥直接拒启动。
	keyCipher, err := cryptx.NewFromHex(cfg.LLM.EncryptionKey)
	if err != nil {
		return fmt.Errorf("llm.encryption_key（LIUSHA_LLM_ENCRYPTION_KEY）未配置或不合法: %w", err)
	}

	st := newStores(pool)
	defer func() { _ = st.calls.Close() }()

	toolManifest := manifest.Default()

	redisOpt := worker.RedisOpt(redisOpts)
	wc := worker.NewClient(redisOpt)
	defer func() { _ = wc.Close() }()

	// 共享多级缓存内核（L1 内存 + L2 redis + 跨进程失效总线）：一条 Subscribe 循环覆盖全部配置资源。
	schemaVersion, err := db.SchemaVersion(ctx, pool)
	if err != nil {
		return err
	}
	cache := cachestore.New(rdb, schemaVersion)
	go func() {
		if err := cache.Subscribe(ctx); err != nil && !errors.Is(err, context.Canceled) {
			logger.Error().Err(err).Msg("cachestore 失效订阅退出——配置跨进程失效不可用")
		}
	}()

	// agent、技能与场景配置经三级缓存读取；api 改配置后广播失效，下个任务即用新配置。
	cfgStore := configstore.New(pool, cache, configstore.ToolCatalogFrom(toolManifest))
	llmStore := llmstore.New(pool, cache)
	sysSettings := settingstore.New(pool, cache, settingstore.DefaultsFrom(cfg))

	// 知识库：检索模型密钥运行期现取（「模型」页热改、失效广播即时生效），未配置退字面检索。
	kb := newCorpus(st.corpus, llmStore, keyCipher, rdb, logger)

	router := llm.NewRouterWithOpts(llmStore.AsRouterStore(keyCipher), llmstore.RetryOptions(cfg.LLM.Retry))
	// 账户在途名额按 Redis 跨进程计数：多个 runner 副本（以及 api 的对话调用）共用同一个账号的
	// 名额——上游限流看的是账号，不是进程。Redis 不可用时退回本进程计数。
	router.SetQuota(llmquota.New(rdb, llmquota.NewLocal(), logger))
	// 模型配置在页面上的变更立即生效：丢掉按旧配置构造的 Provider，下一次调用按新配置构造。
	cache.OnInvalidate(llmstore.OnRoutingChange(router.InvalidateAll))
	// 并发相关的生效值启动时落一行日志：部署方据此确认配置生效，排障时也不必回翻配置文件。
	logger.Info().
		Int("runner.concurrency", runnerCfg.Concurrency).
		Int("runner.action_parallelism", runnerCfg.ActionParallelism).
		Int("runner.verification_parallelism", runnerCfg.VerificationParallelism).
		Int("runner.monitor_interval_seconds", runnerCfg.MonitorIntervalSeconds).
		Int("runner.respond_concurrency", runnerCfg.RespondConcurrency).
		Msg("并发配置")
	// LLM 调用装配：单步看门狗（挂死的调用会阻塞 agent 事件循环）+ llm_invocation 审计（含失败）。
	// 看门狗每次调用现读热配置 runtime.step_llm_timeout_seconds，读失败回落部署值。
	stepLLMTimeout := time.Duration(cfg.Runtime.StepLLMTimeoutSeconds) * time.Second
	heartbeats := runner.NewHeartbeats()
	router.SetProviderWrapper(func(p llm.Provider) llm.Provider {
		return runner.ModelCallChain(p, heartbeats, llminvocation.UsageSink{Store: st.calls}, stepLLMTimeout,
			func(ctx context.Context) time.Duration {
				rt, err := sysSettings.Runtime(ctx)
				if err != nil {
					return 0
				}
				return time.Duration(rt.StepLLMTimeoutSeconds) * time.Second
			})
	})

	creds := credential.NewRedis(rdb)
	// 操作审计：任务收尾时回收会话身份（runner）、代理捕获流量自动建任务（ingestor）写同一个出口
	opAudit := audit.NewStore(pool)
	// 沙盒池：任务钉在其中一台，开跑时按任务所属的那台取客户端
	sandboxPool := sandbox.NewPool(cfg.Sandboxes, cfg.Sandbox.Token)
	h := &runner.Handler{
		AgentRuns:   st.agentRuns,
		Heartbeats:  heartbeats,
		Tasks:       st.tasks,
		Assignments: assignment.NewStore(pool),
		Findings:    st.findings,
		Sandboxes:   runner.PoolResolver(sandboxPool),
		Corpus:      kb,
		// 公开检索：搜索服务在「工具」页接入，每轮运行开始时按当下配置装配（没接入检索某种对象的
		// 服务时对应的工具不注册，装配了它的智能体只是调不到）；读网页只读公开网络、恒可用。
		Search:         search.NewSource(search.NewStore(pool), keyCipher),
		WebFetch:       webfetch.New(),
		ProxyStore:     st.proxyStore,
		AgentStore:     st.agentStore,
		Calls:          st.calls,
		Settings:       sysSettings,
		RunnerCfg:      runnerCfg,
		Logger:         logger,
		Router:         router,
		Creds:          creds,
		Audit:          opAudit,
		ToolCalls:      st.toolCalls,
		Skills:         skill.NewStoreReader(cfgStore),
		ToolsManifest:  toolManifest,
		CfgStore:       cfgStore,
		Conversations:  st.conversations,
		EventPublisher: convstream.NewPublisher(rdb),
		Graph:          st.graph,
		EventBus:       bus.New(ctx),
		Lessons:        distill.New(router, st.graph, st.tasks, kb, logger),
		DistillQueue:   wc,
		RunQueue:       wc,
		// 工作群：成员的回应排进队列由本进程消费；接口层改了任务，在跑的这一轮经 Redis 上的唤醒频道立刻知道
		RespondQueue: wc,
		Wakes:        taskwake.NewSource(rdb),
	}

	mux := worker.NewMux()
	mux.Register(worker.RoleAgent, h.Handle)
	mux.HandleDistill(h.HandleDistill)
	mux.HandleRespond(h.HandleRespond)

	// 后台循环共用一个 ctx：停机第一步取消它，停止接收新流量与各类巡检。
	bgCtx, stopBackground := context.WithCancel(ctx)
	defer stopBackground()

	trafficIngestor, err := ingestor.NewTraffic(bgCtx, ingestor.Deps{
		Redis:         rdb,
		Cfg:           cfg.Ingestor,
		Assignments:   st.assignments,
		Tasks:         st.tasks,
		Sandboxes:     sandboxPool.Names(),
		ProxyStore:    st.proxyStore,
		AgentStore:    st.agentStore,
		AgentRuns:     st.agentRuns,
		Conversations: st.conversations,
		Publisher:     convstream.NewPublisher(rdb),
		Scenarios:     cfgStore,
		Enqueuer:      wc,
		Audit:         opAudit,
		Logger:        logger,
	})
	if err != nil {
		return fmt.Errorf("构造流量摄入器: %w", err)
	}
	go func() {
		if err := trafficIngestor.Run(bgCtx); err != nil && !errors.Is(err, context.Canceled) {
			logger.Error().Err(err).Msg("ingestor.traffic exited")
		}
	}()

	startBackgroundLoops(bgCtx, cfg, pool, wc, st, kb, creds, rdb, logger)

	ts := newTaskServer(redisOpt, runnerCfg, logger)
	if err := ts.Start(mux.AsynqMux()); err != nil {
		return fmt.Errorf("启动任务消费者: %w", err)
	}
	// 回应有自己的消费者：只从回应队列取任务、有自己的并发——任务运行动辄几十分钟，占满 concurrency
	// 的处理位之后，群主点名触发的回应会一直排不上。
	rs := newRespondServer(redisOpt, runnerCfg, logger)
	if err := rs.Start(mux.AsynqMux()); err != nil {
		ts.Shutdown()
		return fmt.Errorf("启动回应消费者: %w", err)
	}

	hs := newHealthGateway(cfg, trafficIngestor, logger)
	gatewayErr := make(chan error, 1)
	go func() {
		logger.Info().Str("addr", hs.Addr).Msg("runner listening")
		if err := hs.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			gatewayErr <- fmt.Errorf("runner 监听 %s: %w", hs.Addr, err)
		}
	}()

	var runErr error
	select {
	case <-ctx.Done():
	case runErr = <-gatewayErr:
	}
	shutdown(logger, runnerCfg, ts, rs, hs, stopBackground)
	return runErr
}

// startBackgroundLoops 启动各类后台循环（随 ctx 取消退出）。
//
// 分两类：
//   - 运行恢复器与各类清扫器是**单实例**的活（留存批删、知识库向量补齐、会话身份清扫、补交付、
//     僵尸 run 回收）：多副本各跑一份只会重复删同一批行、重复向量化同一批条目、两个判定方
//     互相抢着处置同一个任务。它们由 leader 选出一个进程来跑（PG 会话锁，连接断了自动让位）。
//   - 流量摄入是每个副本都要跑的（Redis Stream 的消费组本来就是多消费者语义）。
func startBackgroundLoops(ctx context.Context, cfg config.AppConfig, pool *pgxpool.Pool, wc *worker.Client,
	st *stores, kb *corpus.Service, creds *credential.RedisProvider, rdb *redis.Client, logger zerolog.Logger,
) {
	leader.Run(ctx, pool, leader.RunnerLoops, logger, func(ctx context.Context) {
		singletonLoops(ctx, cfg, pool, wc, st, kb, creds, rdb, logger)
	})
}

// singletonLoops 是拿到领导权之后启动的单实例循环（见 startBackgroundLoops）。
func singletonLoops(ctx context.Context, cfg config.AppConfig, pool *pgxpool.Pool, wc *worker.Client,
	st *stores, kb *corpus.Service, creds *credential.RedisProvider, rdb *redis.Client, logger zerolog.Logger,
) {
	runnerCfg := cfg.Runner
	// 僵尸 run 回收与搁浅任务重投。
	runner.StartRunRecovery(ctx, pool, wc, st.agentRuns, st.tasks, st.graph, st.conversations, convstream.NewPublisher(rdb), logger,
		time.Duration(runnerCfg.RunRecoveryIntervalSeconds)*time.Second,
		time.Duration(runnerCfg.RunRecoveryTimeoutSeconds)*time.Second,
		runnerCfg.RunRecoveryMaxAttempts)

	// 坐实了却没进台账的结果补交付：启动跑一次，此后周期巡检——交付在验证侧尽力而
	// 为（失败只告警），台账缺口由这里按结果节点幂等收账，不等下次重启。
	go func() {
		if err := runner.RedeliverUndeliveredFindings(ctx, st.findings, st.graph, st.tasks, logger); err != nil {
			logger.Warn().Err(err).Msg("坐实结果补交付未全部完成（下轮巡检重试）")
		}
		ticker := time.NewTicker(runner.RedeliverInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := runner.RedeliverUndeliveredFindings(ctx, st.findings, st.graph, st.tasks, logger); err != nil {
					logger.Warn().Err(err).Msg("坐实结果补交付未全部完成（下轮巡检重试）")
				}
			}
		}
	}()

	// 知识库向量补齐：写入时向量化失败、或在配置密钥之前写入的条目。
	runner.StartCorpusIndexLoop(ctx, kb, logger)

	// 会话身份终态清扫：任务终态回收（handler 内）的崩溃兜底，按任务状态回收、不依赖过期时间。
	credential.StartSweepLoop(ctx, creds, func(ctx context.Context, taskID string) (string, bool, error) {
		t, err := st.tasks.GetByID(ctx, taskID)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", false, nil
		}
		if err != nil {
			return "", false, err
		}
		return string(t.Status), true, nil
	}, logger)

	// 记录表留存清理：各表到期行每日批删（对应天数配置 0 = 永久留存）。
	runner.StartRetentionSweep(ctx, st.calls, st.toolCalls, st.proxyStore, st.agentStore,
		cfg.LLM.InvocationRetentionDays, cfg.Tools.InvocationRetentionDays, cfg.Traffic.RetentionDays, logger)
}

// newCorpus 装配知识库服务：检索模型密钥每次操作现取（「模型」页热改、跨进程失效），
// 未配置时知识库只做字面检索，不阻塞对话与任务。
func newCorpus(store *corpus.Store, models *llmstore.Store, cipher *cryptx.Cipher, rdb *redis.Client, logger zerolog.Logger) *corpus.Service {
	return corpus.NewService(store, models.RetrievalModels(cipher), retrievalstatus.NewSink(rdb, logger), logger)
}

// newHealthGateway 构造 runner 的 HTTP 服务：healthz 与沙盒流量回灌端点（沙盒浏览器（CDP）抓的
// 流量 POST 到这里，直接入摄入器的进程内队列落 agent_traffic）。
func newHealthGateway(cfg config.AppConfig, trafficIngestor *ingestor.Traffic, logger zerolog.Logger) *http.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	mux.HandleFunc(sandbox.TrafficIngestPath, runner.NewIngestHandler(trafficIngestor, cfg.Sandbox.Token, logger))
	return &http.Server{
		Addr:              cfg.Runner.ListenAddr,
		Handler:           mux,
		ReadHeaderTimeout: time.Duration(cfg.Runner.ReadHeaderTimeoutSeconds) * time.Second,
	}
}

// newRespondServer 构造只消费回应队列的消费者（同一个 taskServer 类型：停机时同样中断在途回应）。
// 回应是只读的短任务，被中断后留在队列里重试即可，没有需要收尾的状态。
func newRespondServer(redisOpt asynq.RedisConnOpt, runnerCfg config.RunnerConfig, logger zerolog.Logger) *taskServer {
	runs, interrupt := context.WithCancel(context.Background())
	return &taskServer{
		srv: asynq.NewServer(redisOpt, asynq.Config{
			Concurrency:     runnerCfg.RespondConcurrency,
			Queues:          map[string]int{worker.QueueRespond: 1},
			ShutdownTimeout: time.Duration(runnerCfg.ShutdownTimeoutSeconds) * time.Second,
			Logger:          asynqLogAdapter{logger},
		}),
		runs:      runs,
		interrupt: interrupt,
	}
}

// taskServer 是任务消费者：asynq.Server 加上停机时中断在途 run 的能力。
//
// asynq 停机不通知在途 handler：它等宽限期耗尽，再把消息推回队列、取消 handler ctx 并立即
// 返回——进程随即退出，handler 来不及收尾，run 残留 running，只能等僵尸回收并被计作一次出错。
// 若改为取消 asynq 交给 handler 的 ctx，asynq 同样立即放弃 handler、不等它返回。
//
// 一次 run 动辄几十分钟，等它自然结束没有意义；停机中断的语义是「run 落 aborted、任务保持
// 进行中、由运行恢复器以新 run 续跑」。所以中断信号走 asynq 之外的 ctx：handler 看到取消、按
// 中断收尾（终态回写、释放沙盒）后返回，asynq 的 Shutdown 等到它返回为止，至多宽限期。
type taskServer struct {
	srv       *asynq.Server
	runs      context.Context
	interrupt context.CancelFunc
}

func newTaskServer(redisOpt asynq.RedisConnOpt, runnerCfg config.RunnerConfig, logger zerolog.Logger) *taskServer {
	runs, interrupt := context.WithCancel(context.Background())
	return &taskServer{
		srv: asynq.NewServer(redisOpt, asynq.Config{
			Concurrency: runnerCfg.Concurrency,
			// 经验沉淀是收尾的后台工作，权重低于 agent run：积压时不挤占任务执行。
			Queues:          map[string]int{worker.QueueAgent: 6, worker.QueueDistill: 1},
			ShutdownTimeout: time.Duration(runnerCfg.DrainTimeoutSeconds) * time.Second,
			// asynq 内部日志（投递重试 / 处理错误）事关任务是否丢失，接进 logx。
			Logger: asynqLogAdapter{logger},
		}),
		runs:      runs,
		interrupt: interrupt,
	}
}

// Start 开始消费；每个 handler 的 ctx 在停机时取消（context.Canceled，即停机中断）。
func (s *taskServer) Start(h asynq.Handler) error {
	return s.srv.Start(asynq.HandlerFunc(func(ctx context.Context, t *asynq.Task) error {
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		defer context.AfterFunc(s.runs, cancel)()
		return h.ProcessTask(ctx, t)
	}))
}

// Shutdown 停止取新任务 → 中断在途 run → 等它们收尾（至多宽限期）。
func (s *taskServer) Shutdown() {
	s.srv.Stop()
	s.interrupt()
	s.srv.Shutdown()
}

// shutdown 优雅关停：停止流量入口与后台循环 → 中断在途回应（留在队列里，下次启动接着回应）→
// 中断在途 run 并等其收尾 → HTTP 服务。
//
// 沙盒是独立组件，不随 runner 停止；同进程运行（serve）时由编排保证沙盒在 runner 之后才停，
// 收尾中的释放请求仍能送达。
func shutdown(logger zerolog.Logger, runnerCfg config.RunnerConfig, ts, rs *taskServer, hs *http.Server, stopBackground context.CancelFunc) {
	stopBackground()
	rs.Shutdown()
	ts.Shutdown()
	logger.Info().Msg("在途 run 已按停机中断收尾，任务由运行恢复器续跑；中断的经验沉淀留在队列里重试")

	hsCtx, hsCancel := context.WithTimeout(context.Background(), time.Duration(runnerCfg.ShutdownTimeoutSeconds)*time.Second)
	defer hsCancel()
	if err := hs.Shutdown(hsCtx); err != nil {
		logger.Error().Err(err).Msg("runner HTTP 服务停机")
	}
	logger.Info().Msg("runner stopped")
}

// asynqLogAdapter 把 asynq 内部日志桥接到 logx（asynq.Logger 接口适配）。
type asynqLogAdapter struct{ log zerolog.Logger }

func (a asynqLogAdapter) Debug(args ...any) { a.log.Debug().Msg(fmt.Sprint(args...)) }
func (a asynqLogAdapter) Info(args ...any)  { a.log.Info().Msg(fmt.Sprint(args...)) }
func (a asynqLogAdapter) Warn(args ...any)  { a.log.Warn().Msg(fmt.Sprint(args...)) }
func (a asynqLogAdapter) Error(args ...any) { a.log.Error().Msg(fmt.Sprint(args...)) }
func (a asynqLogAdapter) Fatal(args ...any) { a.log.Fatal().Msg(fmt.Sprint(args...)) }
