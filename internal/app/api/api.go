// Package api 是 api 组件：HTTP API 与控制台前端、鉴权、定时调度器。
//
// 启动顺序：pg + redis → stores → 启动引导（技能转换、工具目录、初始管理员）→
// 调度器 → http server。ctx 取消后在 shutdown_timeout 内优雅关闭 http server。
package api

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"github.com/rs/zerolog"

	"github.com/V3teran/liusha/internal/agentrun"
	"github.com/V3teran/liusha/internal/approval"
	"github.com/V3teran/liusha/internal/assignment"
	"github.com/V3teran/liusha/internal/attachment"
	"github.com/V3teran/liusha/internal/audit"
	"github.com/V3teran/liusha/internal/auth"
	"github.com/V3teran/liusha/internal/cachestore"
	"github.com/V3teran/liusha/internal/config"
	"github.com/V3teran/liusha/internal/configstore"
	"github.com/V3teran/liusha/internal/conversation"
	"github.com/V3teran/liusha/internal/convstream"
	"github.com/V3teran/liusha/internal/corpus"
	"github.com/V3teran/liusha/internal/credential"
	"github.com/V3teran/liusha/internal/cronschedule"
	"github.com/V3teran/liusha/internal/cryptx"
	"github.com/V3teran/liusha/internal/db"
	"github.com/V3teran/liusha/internal/dispatch"
	"github.com/V3teran/liusha/internal/embedding"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/finding"
	fwllm "github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/httpapi"
	"github.com/V3teran/liusha/internal/leader"
	"github.com/V3teran/liusha/internal/llmconfig"
	"github.com/V3teran/liusha/internal/llminvocation"
	"github.com/V3teran/liusha/internal/llmprobe"
	"github.com/V3teran/liusha/internal/llmquota"
	"github.com/V3teran/liusha/internal/llmstore"
	"github.com/V3teran/liusha/internal/logx"
	"github.com/V3teran/liusha/internal/overview"
	"github.com/V3teran/liusha/internal/proxystatus"
	"github.com/V3teran/liusha/internal/retrievalstatus"
	"github.com/V3teran/liusha/internal/sandbox"
	"github.com/V3teran/liusha/internal/search"
	"github.com/V3teran/liusha/internal/settingstore"
	"github.com/V3teran/liusha/internal/task"
	"github.com/V3teran/liusha/internal/taskfiles"
	"github.com/V3teran/liusha/internal/taskwake"
	"github.com/V3teran/liusha/internal/toolinvocation"
	actingtools "github.com/V3teran/liusha/internal/tools"
	"github.com/V3teran/liusha/internal/tools/manifest"
	"github.com/V3teran/liusha/internal/toolstore"
	"github.com/V3teran/liusha/internal/traffic"
	"github.com/V3teran/liusha/internal/worker"
	"github.com/V3teran/liusha/internal/workspace"
	"github.com/V3teran/liusha/web"
)

// Run 运行 api 组件直到 ctx 取消。启动失败返回错误。
// version 是程序版本（入口接构建注入的值）：经 GET /version 交给控制台显示。
func Run(ctx context.Context, cfg config.AppConfig, version string) error {
	logger := logx.New("api")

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

	// provider 密钥的加密密钥：缺失或长度不对直接拒启动——前端「模型」页写密钥、
	// LLM 调用读密钥都靠它，静默跳过会让密钥以明文落库或运行期解密报错。
	llmKeyCipher, err := cryptx.NewFromHex(cfg.LLM.EncryptionKey)
	if err != nil {
		return fmt.Errorf("llm.encryption_key（LIUSHA_LLM_ENCRYPTION_KEY）未配置或不合法: %w", err)
	}

	credAPI := credential.NewRedis(rdb)
	taskStore := task.NewStore(pool)
	assignmentStore := assignment.NewStore(pool)
	cronStore := cronschedule.NewStore(pool)
	findStore := finding.NewStore(pool)
	proxyTrafficStore := traffic.NewProxyStore(pool)
	invocationStore := llminvocation.NewStore(pool)
	defer func() { _ = invocationStore.Close() }()
	agentRunStore := agentrun.NewStore(pool)
	auditStore := audit.NewStore(pool)
	conversationStore := conversation.NewStore(pool)
	toolStore := toolinvocation.NewStore(pool)
	explorationGraphStore := explorationgraph.NewStore(pool)
	authStore := auth.NewStore(pool)

	enq := worker.NewClient(worker.RedisOpt(redisOpts))
	defer func() { _ = enq.Close() }()

	// 共享多级缓存内核（L1 内存 + L2 redis + 跨进程失效总线）：所有配置资源（agent 与技能、
	// LLM、系统设置）复用同一实例，一条 Subscribe 循环覆盖全部资源。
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

	tools := manifest.Default()
	// agent、技能与场景配置经三级缓存读写（agent 为出厂值叠加用户层，技能与场景为整表）；
	// 写后广播失效，runner 被动清缓存，下个任务即用新配置。
	// 审批规则只能写会作用到外部的工具与它们操作的参数：校验与规则页的选项都取这份目录
	toolSet := configstore.ToolCatalogFrom(tools)
	toolSet.Operations = actingtools.OperationCatalog()
	cfgStore := configstore.New(pool, cache, toolSet)
	llmStore := llmstore.New(pool, cache)
	// 系统设置：出厂默认 = 代码 + 部署配置，用户层经三级缓存读写；写后广播失效。
	settingStore := settingstore.New(pool, cache, settingstore.DefaultsFrom(cfg))
	toolCatalog := toolstore.New(pool)

	bootstrap(ctx, logger, pool, cfgStore, toolCatalog, tools)
	if err := ensureInitialAdmin(ctx, authStore, cfg.Admin.InitialPassword, logger); err != nil {
		return err
	}

	// 会话 / 问答 / 意图分类的 LLM 路由：与 runner 同一埋点口径——单步看门狗（现读热配置
	// runtime.step_llm_timeout_seconds）+ llm_invocation 审计。这些调用没有外层重认领循环，
	// 额度窗口内、名额排满时都不在调用内等待：立即交还，用户当场看到原因，而不是等到连接超时。
	stepLLMTimeout := time.Duration(cfg.Runtime.StepLLMTimeoutSeconds) * time.Second
	llmRouter := fwllm.NewRouterWithOpts(llmStore.AsRouterStore(llmKeyCipher), llmstore.RetryOptions(cfg.LLM.Retry))
	// 账户在途名额按 Redis 跨进程计数：api 的对话调用与 runner 的智能体调用共用同一个账号的
	// 名额（上游限流看的是账号，不是进程）。Redis 不可用时退回本进程计数。
	llmRouter.SetQuota(llmquota.New(rdb, llmquota.NewLocal(), logger))
	llmRouter.FailFast()
	// 与 runner 同一口径：模型配置在页面上的变更立即生效（对话、意图分类立即用上新模型）。
	cache.OnInvalidate(llmstore.OnRoutingChange(llmRouter.InvalidateAll))
	llmRouter.SetProviderWrapper(func(p fwllm.Provider) fwllm.Provider {
		return fwllm.InstrumentProvider(fwllm.WithDynamicCallTimeout(p,
			stepLLMTimeout,
			func(ctx context.Context) time.Duration {
				rt, err := settingStore.Runtime(ctx)
				if err != nil {
					return 0
				}
				return time.Duration(rt.StepLLMTimeoutSeconds) * time.Second
			}), llminvocation.UsageSink{Store: invocationStore})
	})

	// 沙盒池：任务文件在任务所属沙盒的盘上，api 经沙盒的文件接口读写，不直接碰盘。
	sandboxPool := sandbox.NewPool(cfg.Sandboxes, cfg.Sandbox.Token)
	// 附件暂存在 api 本机：任务建立之前的上传不属于任何一台沙盒，任务建好后搬进它所属的那台。
	stagingStore, err := workspace.NewStore(cfg.StagingDir())
	if err != nil {
		return fmt.Errorf("打开附件暂存目录 %s: %w", cfg.StagingDir(), err)
	}
	defer func() { _ = stagingStore.Close() }()
	attachmentStore := attachment.NewStore(stagingStore, sandboxPool)
	taskFiles := taskfiles.New(sandboxPool, taskSandboxOf(taskStore), stagingStore)

	publisher := convstream.NewPublisher(rdb)
	dispatchService := &dispatch.Service{
		DB:            pool,
		LLM:           llmReadiness{llmRouter},
		Assignments:   assignmentStore,
		Tasks:         taskStore,
		AgentRuns:     agentRunStore,
		Enq:           enq,
		Audit:         auditStore,
		Conversations: conversationStore,
		Schedules:     cronStore,
		Router:        &dispatch.RoleRouter{Router: llmRouter},
		Models:        llmStore,
		Findings:      findStore,
		Publisher:     publisher,
		Attachments:   attachmentStore,
		Sandboxes:     sandboxPool.Names(),
		Scenarios:     cfgStore,
		Approvals:     explorationGraphStore,
		Graph:         explorationGraphStore,
		ActionStates:  explorationGraphStore,
		AgentNames:    cfgStore,
		Wakes:         taskwake.NewPublisher(rdb),
	}

	// 定时调度器：轮询到点模板 → 克隆 assignment → 展开 task。随 ctx 取消立即退出，无在途状态要收尾。
	scheduler := &dispatch.Scheduler{
		Schedules:     cronStore,
		Assignments:   assignmentStore,
		Tasks:         taskStore,
		AgentRuns:     agentRunStore,
		Enq:           enq,
		Dispatcher:    dispatchService,
		Conversations: conversationStore,
		Logger:        logger,
	}
	// 定时下发是单实例的活：多副本各跑一份会把同一个到点模板触发两次（MarkFired 的乐观锁让
	// 「同一时刻两次触发」只有一次生效，但两个副本轮流抢到的时刻不同，仍然会漏与重交错）。
	// 由 leader 选出一个 api 副本跑它。
	leader.Run(ctx, pool, leader.APIScheduler, logger, func(ctx context.Context) {
		go scheduler.Run(ctx)
	})

	kb := newCorpus(pool, llmStore, llmKeyCipher, rdb, logger)

	deps := httpapi.Deps{
		Auth:                authStore,
		AuthAudit:           auditStore,
		OpAudit:             auditStore,
		CookieSecure:        cfg.API.CookieSecure,
		TrustedProxies:      cfg.API.TrustedProxies,
		Version:             version,
		Workspaces:          taskFiles,
		WorkspaceLabels:     taskStore,
		Credentials:         credAPI,
		CredentialAudit:     auditStore,
		TaskStatus:          dispatch.TaskStatusAdapter{Tasks: taskStore},
		Findings:            findStore,
		ModelCalls:          invocationStore,
		AuditReader:         auditStore,
		ConversationStarter: dispatchService,
		FollowUp:            dispatchService,
		WorkItems:           explorationGraphStore,
		Deleter:             dispatchService,
		Attachments:         attachmentStore,
		AttachmentContext:   attachmentContext{conversationStore, taskStore},
		AttachmentMaxBytes:  cfg.Conversation.AttachmentMaxBytes,
		Renamer:             conversationStore,
		AssistantModels:     dispatchService,
		ConfigStore:         cfgStore,
		SkillStore:          cfgStore,
		ScenarioStore:       cfgStore,
		Constraints:         cfgStore,
		ApprovalRules:       cfgStore,
		Approvals:           approval.NewStore(pool),
		Governance:          dispatchService,
		Corpus:              kb,
		ToolCatalog:         toolCatalog,
		SandboxInventory:    sandboxPool,
		SearchServices:      search.NewStore(pool),
		KeyDecrypter:        llmKeyCipher,
		Models:              llmStore,
		KeyEncrypter:        llmKeyCipher,
		AccountPeers:        llmStore.Accounts(llmKeyCipher),
		ProviderProber:      llmprobe.New(llmStore, llmKeyCipher),
		RetrievalDiagnoser:  retrievalDiagnoser{models: llmStore, cipher: llmKeyCipher},
		RetrievalModelIndex: retrievalIndex{kb: kb, logger: logger},
		RetrievalHealth:     retrievalstatus.New(rdb),
		Settings:            settingStore,
		Traffic:             proxyTrafficStore,
		Overview:            overview.NewStore(pool),
		ProxyTraffic:        proxyTrafficStore,
		Runners:             enq,
		DataStores:          db.DataStores{Pool: pool, Redis: rdb},
		Conversations:       conversationStore,
		Workgroups:          conversationStore,
		EventStream:         dispatch.EventStreamAdapter{Rdb: rdb},
		UsageLLM:            invocationStore,
		UsageTools:          toolStore,
		ExplorationGraph:    explorationGraphStore,
		TaskReader:          taskStore,
		Tasks:               taskStore,
		TaskDispatch:        dispatchService,
		Schedules:           cronStore,
		TaskControl:         dispatchService,
		TaskSteering:        dispatchService,
		LiveRuns:            agentRunStore,
		Logs:                logx.NewReader(cfg.LogDir()),
		Proxy:               proxystatus.New(rdb),
		WebUI:               web.Assets(),

		ConversationPublisher: publisher,
	}
	// 生产必配的依赖缺了不会编译失败、也不会启动报错：装配漂移之后系统照常运行，只是审计从此
	// 不落。启动前核一遍，缺了就拒绝启动。
	if missing := deps.MissingRequired(); len(missing) > 0 {
		return fmt.Errorf("api 装配不完整，缺 %s", strings.Join(missing, "、"))
	}

	srv := &http.Server{
		Addr:              cfg.API.ListenAddr,
		Handler:           httpapi.NewServer(deps),
		ReadTimeout:       time.Duration(cfg.API.ReadTimeoutSeconds) * time.Second,
		WriteTimeout:      time.Duration(cfg.API.WriteTimeoutSeconds) * time.Second,
		ReadHeaderTimeout: time.Duration(cfg.API.ReadHeaderTimeoutSeconds) * time.Second,
	}

	if cfg.Sandbox.Token == "" {
		logger.Warn().Msg("sandbox.token 未配置（LIUSHA_SANDBOX_TOKEN）：工具页无法查询沙盒安装状态")
	}
	if !web.Embedded {
		logger.Warn().Msg("本程序未编入控制台前端（构建时未带 webdist 标签），访问首页只有占位说明；开发时前端走 vite dev server")
	}

	serveErr := make(chan error, 1)
	go func() {
		logger.Info().Str("addr", srv.Addr).Msg("api listening")
		serveErr <- srv.ListenAndServe()
	}()

	select {
	case err := <-serveErr:
		return fmt.Errorf("api 监听 %s: %w", srv.Addr, err)
	case <-ctx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Duration(cfg.API.ShutdownTimeoutSeconds)*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		logger.Error().Err(err).Msg("api shutdown")
	}
	logger.Info().Msg("api stopped")
	return nil
}

// bootstrap 执行启动期的幂等引导。各步失败都不阻止启动（下次启动重试，或可在前端补齐），只记日志。
func bootstrap(ctx context.Context, logger zerolog.Logger, pool *pgxpool.Pool,
	cfgStore *configstore.Store, toolCatalog *toolstore.Store, tools *manifest.ToolManifest,
) {
	// 零 provider 不拒启：LLM 在前端「模型」页接入，未接入时下发边界会拒绝并给出指引。
	if provs, err := llmconfig.NewStore(pool).ListProviders(ctx, false); err != nil {
		logger.Warn().Err(err).Msg("读取 LLM provider 失败（任务下发前请检查模型配置）")
	} else if len(provs) == 0 {
		logger.Warn().Msg("LLM 未配置：尚无任何 provider——服务可启动，任务下发会被拒绝；请在「模型」页接入 provider")
	}

	// 工具目录同步：内置函数工具 + 工具清单幂等同步进 tool 表，供工具页与智能体配置页选用。
	if up, pr, err := toolstore.Reconcile(ctx, toolCatalog, tools); err != nil {
		logger.Warn().Err(err).Msg("工具目录同步失败（工具页可能展示陈旧目录）")
	} else {
		logger.Info().Int("upserted", up).Int("pruned", pr).Msg("工具目录已同步")
	}
}

// attachmentContext 组合 conversation / task 两个 store 满足 httpapi.AttachmentContext
// （会话 → 任务 → 批次解析链，供附件落位定 inbox 目录）。
type attachmentContext struct {
	Conversations *conversation.Store
	Tasks         *task.Store
}

func (a attachmentContext) GetConversation(ctx context.Context, id string) (conversation.Conversation, error) {
	return a.Conversations.GetConversation(ctx, id)
}

func (a attachmentContext) GetByID(ctx context.Context, id string) (task.Task, error) {
	return a.Tasks.GetByID(ctx, id)
}

// llmReadiness 把 LLM Router 适配为下发边界的就绪校验：每个调用者角色都能选到成员才算就绪
// （没配自己池的角色落在缺省池上，所以填了缺省池即全部可用）。只看参数、不构造 provider——
// 停用与缺密钥在这里就判得出来。
type llmReadiness struct{ r *fwllm.Router }

func (a llmReadiness) Ready(ctx context.Context) error {
	return a.r.Ready(ctx)
}

// newCorpus 装配知识库服务（页面的录入、修改要生成向量，检索测试要用重排）。
// 检索模型密钥是运行期可变的（「模型」页热改、跨进程失效），来源每次操作现取：
// 未配置退字面检索、不阻塞；配置后下一次操作即语义检索。
func newCorpus(pool *pgxpool.Pool, models *llmstore.Store, cipher *cryptx.Cipher, rdb *redis.Client, logger zerolog.Logger) *corpus.Service {
	return corpus.NewService(corpus.NewStore(pool), models.RetrievalModels(cipher),
		retrievalstatus.NewSink(rdb, logger), logger)
}

// retrievalDiagnoser 实现 httpapi.RetrievalDiagnoser：一次向量 + 一次重排的实测。
// 规格的空字段按已存值或出厂默认解析（与运行期同一套解析）。上游任何失败都进 Steps
// （不返回 error）——向量一步含维度校验，换模型的人靠它确认兼容；只有密钥拿不到
// （未配置 / 解不开 / 换了地址、已存的那把不能带过去）无法发起才返回 error。
type retrievalDiagnoser struct {
	models *llmstore.Store
	cipher *cryptx.Cipher
}

func (d retrievalDiagnoser) DiagnoseRetrieval(ctx context.Context, spec httpapi.RetrievalProbeSpec) (httpapi.RetrievalDiagnosis, error) {
	apiKey := spec.APIKey
	if apiKey == "" {
		row, err := d.models.RetrievalModel(ctx)
		if err != nil {
			return httpapi.RetrievalDiagnosis{}, err
		}
		if apiKey, err = retrievalStoredKey(spec.BaseURL, row, d.cipher); err != nil {
			return httpapi.RetrievalDiagnosis{}, err
		}
	}
	client, err := embedding.NewClient(embedding.Config{
		APIKey: apiKey, BaseURL: spec.BaseURL,
		EmbeddingModel: spec.EmbeddingModel, RerankModel: spec.RerankModel,
	})
	if err != nil {
		return httpapi.RetrievalDiagnosis{}, err
	}

	var diag httpapi.RetrievalDiagnosis
	step := func(key, request string, fn func(ctx context.Context) error) {
		start := time.Now()
		err := fn(ctx)
		st := httpapi.StepOK
		detail := "成功"
		if err != nil {
			st, detail = httpapi.StepFail, err.Error()
		}
		diag.Steps = append(diag.Steps, httpapi.DiagnosisStep{
			Key: key, Status: st, Detail: detail, Request: request,
			LatencyMS: time.Since(start).Milliseconds(),
		})
	}
	step(httpapi.StepEmbedding, "POST "+client.EmbedURL(), func(ctx context.Context) error {
		_, err := client.EmbedQuery(ctx, "测试连接")
		return err
	})
	step(httpapi.StepRerank, "POST "+client.RerankURL(), func(ctx context.Context) error {
		_, err := client.Rerank(ctx, "测试连接", []string{"测试连接文档"}, 1)
		return err
	})
	diag.OK = diag.Steps[0].Status == httpapi.StepOK && diag.Steps[1].Status == httpapi.StepOK
	return diag, nil
}

// retrievalStoredKey 取已存的密钥给实测用。已存的密钥只属于它原来那家服务：表单的地址须与已存的
// 地址同源（空地址按出厂默认比），否则回 llmconfig.StoredKeyError（接口层收敛为 400），换了地址
// 要重新填写密钥再测。
func retrievalStoredKey(probeBase string, row llmconfig.RetrievalModel, dec llmconfig.KeyDecrypter) (string, error) {
	if !row.HasKey() {
		return "", errors.New("检索模型密钥未配置，请先填写或保存")
	}
	storedBase := row.BaseURL
	if storedBase == "" {
		storedBase = embedding.DefaultBaseURL
	}
	if probeBase == "" {
		probeBase = embedding.DefaultBaseURL
	}
	if err := llmconfig.StoredKeyError(storedBase, probeBase); err != nil {
		return "", err
	}
	key, err := dec.Decrypt(row.EncryptedAPIKey)
	if err != nil {
		return "", errors.New("检索模型密钥无法解密，请重新填写")
	}
	return key, nil
}

// retrievalIndex 实现 httpapi.RetrievalModelIndex：保存检索模型后即时补齐向量（不必等 runner
// 的周期巡检）。换了向量模型时旧模型的向量即按待补齐处理，补齐按新模型重嵌。与 runner 共用同一份
// IndexPending（它在知识库写锁下进行，两个进程不重复向量化同一批条目）。补齐失败不重试——runner
// 周期巡检兜底（≤10 分钟）。
type retrievalIndex struct {
	kb     *corpus.Service
	logger zerolog.Logger
}

func (i retrievalIndex) KickVectorBackfill() {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		_, err := i.kb.IndexPending(ctx)
		if err != nil && ctx.Err() == nil {
			i.logger.Warn().Err(err).Msg("检索模型已保存，向量补齐未完成（runner 周期巡检将兜底）")
			return
		}
		i.logger.Info().Msg("检索模型已保存，无向量条目已补齐")
	}()
}

// taskSandboxOf 查任务所属的沙盒（任务文件面按它路由）。任务不存在报成文件不存在：路径里的任务
// 目录指向一个不存在的任务，就是那里没有文件。
func taskSandboxOf(tasks *task.Store) taskfiles.TaskSandbox {
	return func(ctx context.Context, taskID string) (string, error) {
		tk, err := tasks.GetByID(ctx, taskID)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", fmt.Errorf("%w: 任务 %s 不存在", fs.ErrNotExist, taskID)
		}
		if err != nil {
			return "", err
		}
		return tk.Sandbox, nil
	}
}
