//go:build integration

package runner

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/hibiken/asynq"
	"github.com/redis/go-redis/v9"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/agentrun"
	"github.com/V3teran/liusha/internal/assignment"
	"github.com/V3teran/liusha/internal/bus"
	"github.com/V3teran/liusha/internal/cachestore"
	"github.com/V3teran/liusha/internal/config"
	"github.com/V3teran/liusha/internal/configstore"
	"github.com/V3teran/liusha/internal/conversation"
	"github.com/V3teran/liusha/internal/convstream"
	"github.com/V3teran/liusha/internal/coordinator"
	"github.com/V3teran/liusha/internal/dbtest"
	"github.com/V3teran/liusha/internal/distill"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/finding"
	"github.com/V3teran/liusha/internal/llmtest"
	"github.com/V3teran/liusha/internal/sandbox"
	"github.com/V3teran/liusha/internal/settingstore"
	"github.com/V3teran/liusha/internal/skill"
	"github.com/V3teran/liusha/internal/task"
	"github.com/V3teran/liusha/internal/toolinvocation"
	"github.com/V3teran/liusha/internal/tools"
	"github.com/V3teran/liusha/internal/tools/manifest"
	"github.com/V3teran/liusha/internal/worker"
)

// runnerCfgWithTimeout 在出厂配置之上只改 run 的墙钟上限：其余旋钮（并发、监察间隔、
// 工具窗口）按出厂值来——监控循环对 0 值的容忍度不属本包的测试对象。
func runnerCfgWithTimeout(seconds int) config.RunnerConfig {
	cfg, err := config.Load(filepath.Join("..", "config", "config.yaml"))
	if err != nil {
		panic(err)
	}
	cfg.Runner.AgentRunTimeoutSeconds = seconds
	return cfg.Runner
}

// reviewPassReply 是监察者复核收尾放行的应答（objections 为空数组即都通过）。
const reviewPassReply = `{"reasoning": "任务目标没有可探索的面，收尾成立", "objections": []}`

// convergeReply 是规划者按输出契约收尾的应答：空图没有在办的动作与待验证的假设，直接收尾。
const convergeReply = `{"should_continue": false, "reasoning": "图上没有在办的动作与待验证的假设，任务没有可探索的面", "new_directions": [], "actions": [], "directions": [], "leads": [], "corrections": []}`

// cognitionEnv 装配一个能跑真实认知循环的 Handler：库、配置、假模型、假沙盒俱全。
type cognitionEnv struct {
	h      *Handler
	model  *llmtest.Model
	tasks  *task.Store
	runs   *agentrun.Store
	convs  *conversation.Store
	taskID string
	convID string
	runID  string
	sb     *recordingSandbox
}

// newCognitionEnv 建任务、会话、pending run 与整装 Handler（不替换 runLoop：走真实的 runCognition）。
func newCognitionEnv(t *testing.T, runnerCfg config.RunnerConfig) *cognitionEnv {
	t.Helper()
	ctx := t.Context()
	pool := dbtest.NewPgPool(t)
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	cfg, err := config.Load(filepath.Join("..", "config", "config.yaml"))
	require.NoError(t, err)
	cfg.Runner = runnerCfg

	cache := cachestore.New(rdb, 0)
	catalog := configstore.ToolCatalogFrom(nil)
	catalog.Operations = tools.OperationCatalog()
	tasks, convs, runs := task.NewStore(pool), conversation.NewStore(pool), agentrun.NewStore(pool)
	sc := &task.Scenario{Code: "pentest", Name: "渗透测试", Body: "只测授权目标"}
	tk, err := tasks.Create(ctx, task.NewParams{AssignmentID: dbtest.SeedAssignment(t, pool), Sandbox: "main", Goal: "摸清 http://a.test 的底", Scenario: sc})
	require.NoError(t, err)
	conv, err := convs.CreateConversation(ctx, "摸清 http://a.test 的底", tk.ID)
	require.NoError(t, err)
	runID, err := runs.Create(ctx, agentrun.NewParams{TaskID: tk.ID})
	require.NoError(t, err)

	model := llmtest.New()
	require.NoError(t, model.LoadScriptForRole("planner", []llmtest.StepSpec{{Kind: llmtest.StepReply, Content: convergeReply}}))
	// 收尾要先过监察者的复核：没有异议即放行。
	require.NoError(t, model.LoadScriptForRole("monitor", []llmtest.StepSpec{{Kind: llmtest.StepReply, Content: reviewPassReply}}))

	// 沙盒报告的监听段不合法：本轮不提供对外监听（告警分支），任务照常进行。
	sb := &recordingSandbox{inv: sandbox.Inventory{
		ProtocolVersion: sandbox.ProtocolVersion,
		Listener:        sandbox.Listener{Ports: "not-numeric"},
	}}
	h := &Handler{
		AgentRuns: runs, Tasks: tasks, Assignments: assignment.NewStore(pool),
		Findings:  finding.NewStore(pool),
		CfgStore:  configstore.New(pool, cache, catalog),
		Settings:  settingstore.New(pool, cache, settingstore.DefaultsFrom(cfg)),
		RunnerCfg: cfg.Runner, Heartbeats: NewHeartbeats(),
		Sandboxes: fixedSandbox(sb), Router: model.Router(t), Logger: zerolog.Nop(),
		ToolCalls:     toolinvocation.NewStore(pool),
		Skills:        skill.NewStoreReader(configstore.New(pool, cache, catalog)),
		ToolsManifest: manifest.Default(),
		Conversations: convs, EventPublisher: convstream.NewPublisher(rdb),
		Graph:    explorationgraph.NewStore(pool),
		EventBus: bus.New(ctx),
	}
	return &cognitionEnv{h: h, model: model, tasks: tasks, runs: runs, convs: convs,
		taskID: tk.ID, convID: conv.ID, runID: runID, sb: sb}
}

// statusNodeCount 数一个会话里某个状态的任务节点条数。
func statusNodeCount(t *testing.T, convs *conversation.Store, convID, status string) int {
	t.Helper()
	msgs, err := convs.ListMessages(t.Context(), convID, 0, 100)
	require.NoError(t, err)
	n := 0
	for _, m := range msgs {
		var meta struct {
			Kind   string `json:"kind"`
			Status string `json:"status"`
		}
		if json.Unmarshal(m.Metadata, &meta) == nil && meta.Kind == "task_status" && meta.Status == status {
			n++
		}
	}
	return n
}

// 真实认知循环端到端：Handle 不替换 runLoop，runCognition 装配全部工具与来源、规划者对空图
// 按输出契约收尾 → run 落 completed、任务落 completed（ending=converged）、时间线落
// 「任务已开始」与「任务完成」节点、沙盒资源以本 run 的名义释放。
func TestRunCognition_ConvergesEmptyGraph(t *testing.T) {
	ctx := t.Context()
	e := newCognitionEnv(t, runnerCfgWithTimeout(600))

	require.NoError(t, e.h.Handle(ctx, worker.Payload{
		AgentRunID: e.runID, TaskID: e.taskID, ConversationID: e.convID, TaskRole: worker.RoleAgent,
	}))

	row, err := e.runs.GetByID(ctx, e.runID)
	require.NoError(t, err)
	assert.Equal(t, agentrun.StatusCompleted, row.Status)

	got, err := e.tasks.GetByID(ctx, e.taskID)
	require.NoError(t, err)
	assert.Equal(t, task.StatusCompleted, got.Status)
	assert.Equal(t, task.EndingConverged, got.Ending)

	assert.Positive(t, statusNodeCount(t, e.convs, e.convID, conversation.TaskStatusStarted), "「任务已开始」节点要落")
	assert.Positive(t, statusNodeCount(t, e.convs, e.convID, conversation.TaskStatusCompleted), "「任务完成」节点要落")
	assert.Equal(t, 1, e.sb.releaseCount(), "run 结束释放沙盒任务资源")
	require.Len(t, e.sb.releasedAs, 1)
	assert.Equal(t, e.runID, e.sb.releasedAs[0].AgentRunID)
}

// 排队期间任务已终态（被停止/判死）：迟到领取不开跑，run 直落 aborted。
func TestHandle_SkipsTerminalTask(t *testing.T) {
	ctx := t.Context()
	e := newCognitionEnv(t, runnerCfgWithTimeout(600))
	_, err := e.tasks.Abort(ctx, e.taskID, task.EndingStopped, "先停了")
	require.NoError(t, err)

	require.ErrorIs(t, e.h.Handle(ctx, worker.Payload{AgentRunID: e.runID, TaskID: e.taskID, TaskRole: worker.RoleAgent}), asynq.SkipRetry)

	row, err := e.runs.GetByID(ctx, e.runID)
	require.NoError(t, err)
	assert.Equal(t, agentrun.StatusAborted, row.Status)
	assert.Zero(t, e.sb.releaseCount(), "没有开跑就不释放（沙盒里没有本任务的资源）")
	assert.Zero(t, e.model.Calls(), "不开跑也不调模型")
}

// 任务行读不到（库中已删）：run 落 error，任务保持进行中由运行恢复器按出错续跑。
func TestHandle_TaskGoneIsRunError(t *testing.T) {
	ctx := t.Context()
	e := newCognitionEnv(t, runnerCfgWithTimeout(600))

	require.NoError(t, e.h.Handle(ctx, worker.Payload{AgentRunID: e.runID, TaskID: "00000000-0000-0000-0000-000000000000", TaskRole: worker.RoleAgent}))

	row, err := e.runs.GetByID(ctx, e.runID)
	require.NoError(t, err)
	assert.Equal(t, agentrun.StatusError, row.Status)
	assert.Zero(t, e.model.Calls())
}

// run 已不在 pending（重复消费 / 被回收后迟到投递）：幂等跳过，不重试。
func TestHandle_AlreadyStartedRunIsSkipped(t *testing.T) {
	ctx := t.Context()
	e := newCognitionEnv(t, runnerCfgWithTimeout(600))
	require.NoError(t, e.runs.SetRunning(ctx, e.runID, "runner-test"))

	err := e.h.Handle(ctx, worker.Payload{AgentRunID: e.runID, TaskID: e.taskID, TaskRole: worker.RoleAgent})
	require.ErrorIs(t, err, asynq.SkipRetry)
	assert.Zero(t, e.model.Calls())
}

// 收尾经验沉淀在任务没有任何可整合的结论时安静完成：不是失败，也不写知识。
func TestHandleDistill_EmptyTaskIsQuietSuccess(t *testing.T) {
	ctx := t.Context()
	pool := dbtest.NewPgPool(t)
	graph := explorationgraph.NewStore(pool)
	lessons := distill.New(nil, graph, task.NewStore(pool), nil, zerolog.Nop())
	h := &Handler{Lessons: lessons, Logger: zerolog.Nop()}

	tk, err := task.NewStore(pool).Create(ctx, task.NewParams{AssignmentID: dbtest.SeedAssignment(t, pool), Sandbox: "main", Goal: "没有产出的任务"})
	require.NoError(t, err)
	require.NoError(t, h.HandleDistill(ctx, tk.ID), "没有可整合的结论不是失败")
}

// 中断（进程停机 / asynq 租约丢失）：run 落 aborted、任务保持 active，由运行恢复器续跑。
func TestExecuteTask_InterruptedRunKeepsTaskActive(t *testing.T) {
	ctx := t.Context()
	e := newCognitionEnv(t, runnerCfgWithTimeout(600))
	runCtx, cancel := context.WithCancel(ctx)
	e.h.runLoop = func(ctx context.Context, _ zerolog.Logger, _ task.Task, _ string, _ int64, _, _ string, _ sandbox.Client, _ sandbox.Inventory) (coordinator.Ruling, error) {
		cancel() // 循环被中断：ctx 取消
		return coordinator.Ruling{}, ctx.Err()
	}
	tk, err := e.tasks.GetByID(ctx, e.taskID)
	require.NoError(t, err)
	require.NoError(t, e.runs.SetRunning(ctx, e.runID, "runner-test"))

	require.NoError(t, e.h.executeTask(runCtx, worker.Payload{AgentRunID: e.runID, TaskID: e.taskID, ConversationID: e.convID}, tk, 1, zerolog.Nop()))

	row, err := e.runs.GetByID(ctx, e.runID)
	require.NoError(t, err)
	assert.Equal(t, agentrun.StatusAborted, row.Status)
	got, err := e.tasks.GetByID(ctx, e.taskID)
	require.NoError(t, err)
	assert.Equal(t, task.StatusActive, got.Status, "任务保持进行中，等运行恢复器续跑")
}
