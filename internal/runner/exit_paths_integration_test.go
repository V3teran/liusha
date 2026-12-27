//go:build integration

package runner

import (
	"context"
	"errors"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/hibiken/asynq"
	"github.com/redis/go-redis/v9"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/agentrun"
	"github.com/V3teran/liusha/internal/conversation"
	"github.com/V3teran/liusha/internal/convstream"
	"github.com/V3teran/liusha/internal/corpus"
	"github.com/V3teran/liusha/internal/dbtest"
	"github.com/V3teran/liusha/internal/finding"
	"github.com/V3teran/liusha/internal/llminvocation"
	"github.com/V3teran/liusha/internal/sandbox"
	"github.com/V3teran/liusha/internal/task"
	"github.com/V3teran/liusha/internal/toolinvocation"
	"github.com/V3teran/liusha/internal/traffic"
	"github.com/V3teran/liusha/internal/worker"
)

// erroringSandbox 按给定的错误应答盘点与释放。
type erroringSandbox struct {
	mu        sync.Mutex
	inventory func() (sandbox.Inventory, error)
	release   func() (sandbox.ReleaseResult, error)

	releases int
}

func (s *erroringSandbox) Inventory(context.Context) (sandbox.Inventory, error) {
	if s.inventory == nil {
		return sandbox.Inventory{ProtocolVersion: sandbox.ProtocolVersion}, nil
	}
	return s.inventory()
}

func (s *erroringSandbox) Exec(context.Context, sandbox.ExecRequest) (sandbox.ExecResult, error) {
	return sandbox.ExecResult{}, errors.New("not used")
}

func (s *erroringSandbox) Release(context.Context, string, sandbox.ReleaseRequest) (sandbox.ReleaseResult, error) {
	s.mu.Lock()
	s.releases++
	s.mu.Unlock()
	if s.release != nil {
		return s.release()
	}
	return sandbox.ReleaseResult{}, nil
}

func (s *erroringSandbox) Tunnel(context.Context, sandbox.Run, string) (net.Conn, error) {
	return nil, errors.New("not used")
}

func (s *erroringSandbox) releaseCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.releases
}

// openSandboxEnv 建一个进行中任务、pending run 与使用指定沙盒替身的 Handler。
func openSandboxEnv(t *testing.T, sb sandbox.Client, resolve SandboxResolver) (*Handler, task.Task, string) {
	t.Helper()
	ctx := t.Context()
	pool := dbtest.NewPgPool(t)
	tasks, runs := task.NewStore(pool), agentrun.NewStore(pool)
	tk, err := tasks.Create(ctx, task.NewParams{AssignmentID: dbtest.SeedAssignment(t, pool), Sandbox: "main", Goal: "扫描 http://a.test"})
	require.NoError(t, err)
	runID, err := runs.Create(ctx, agentrun.NewParams{TaskID: tk.ID})
	require.NoError(t, err)
	h := &Handler{AgentRuns: runs, Tasks: tasks, Sandboxes: resolve, Logger: zerolog.Nop(), Heartbeats: NewHeartbeats()}
	return h, tk, runID
}

// 任务钉住的那台不在配置里：任务以「不迁移」的明确原因结束（run error、task aborted），
// 不留一个会自行开跑的进行中任务。
func TestOpenSandbox_TaskDoesNotMigrate(t *testing.T) {
	ctx := t.Context()
	h, tk, runID := openSandboxEnv(t, nil, func(string) (sandbox.Client, error) {
		return nil, sandbox.ErrNotInPool
	})

	_, _, err := h.openSandbox(ctx, zerolog.Nop(), worker.Payload{AgentRunID: runID, TaskID: tk.ID}, tk)
	require.ErrorContains(t, err, "任务不迁移")

	runRow, err := h.AgentRuns.GetByID(ctx, runID)
	require.NoError(t, err)
	assert.Equal(t, agentrun.StatusError, runRow.Status)
	got, err := h.Tasks.GetByID(ctx, tk.ID)
	require.NoError(t, err)
	assert.Equal(t, task.StatusAborted, got.Status)
}

// 等沙盒期间 run 自身到期：与超时同一收尾（run 与任务都落 aborted），不当成停机重投。
func TestOpenSandbox_DeadlineDuringWait(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	sb := &erroringSandbox{inventory: func() (sandbox.Inventory, error) {
		return sandbox.Inventory{}, errors.New("dial tcp: connect refused")
	}}
	h, tk, runID := openSandboxEnv(t, sb, fixedSandbox(sb))

	_, _, err := h.openSandbox(ctx, zerolog.Nop(), worker.Payload{AgentRunID: runID, TaskID: tk.ID}, tk)
	require.NoError(t, err, "到期的 run 按超时收尾，不算错误")

	runRow, err := h.AgentRuns.GetByID(context.WithoutCancel(ctx), runID)
	require.NoError(t, err)
	assert.Equal(t, agentrun.StatusAborted, runRow.Status)
	got, err := h.Tasks.GetByID(context.WithoutCancel(ctx), tk.ID)
	require.NoError(t, err)
	assert.Equal(t, task.StatusAborted, got.Status)
	assert.Equal(t, task.EndingTimeout, got.Ending)
}

// 等待期间进程停机（ctx 取消）：run 落 aborted、任务保持进行中，由运行恢复器续跑。
func TestOpenSandbox_ShutdownDuringWait(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	sb := &erroringSandbox{inventory: func() (sandbox.Inventory, error) {
		return sandbox.Inventory{}, errors.New("dial tcp: connect refused")
	}}
	h, tk, runID := openSandboxEnv(t, sb, fixedSandbox(sb))
	cancel()

	_, _, err := h.openSandbox(ctx, zerolog.Nop(), worker.Payload{AgentRunID: runID, TaskID: tk.ID}, tk)
	require.NoError(t, err)

	alive := context.WithoutCancel(t.Context())
	runRow, err := h.AgentRuns.GetByID(alive, runID)
	require.NoError(t, err)
	assert.Equal(t, agentrun.StatusAborted, runRow.Status)
	got, err := h.Tasks.GetByID(alive, tk.ID)
	require.NoError(t, err)
	assert.Equal(t, task.StatusActive, got.Status)
}

// 沙盒拒绝请求（配置问题不会自愈）：任务以错误结束并说明原因，不重试。
func TestOpenSandbox_RejectionFailsTask(t *testing.T) {
	ctx := t.Context()
	sb := &erroringSandbox{inventory: func() (sandbox.Inventory, error) {
		return sandbox.Inventory{}, &sandbox.StatusError{Code: 401, Body: "bad token"}
	}}
	h, tk, runID := openSandboxEnv(t, sb, fixedSandbox(sb))

	_, _, err := h.openSandbox(ctx, zerolog.Nop(), worker.Payload{AgentRunID: runID, TaskID: tk.ID}, tk)
	require.ErrorContains(t, err, "拒绝请求")

	got, err := h.Tasks.GetByID(ctx, tk.ID)
	require.NoError(t, err)
	assert.Equal(t, task.StatusAborted, got.Status)
	assert.Equal(t, task.EndingFailed, got.Ending)
}

// 释放沙盒失败只告警：遗留进程不影响任务结局，下次释放同一任务时一并清理。
func TestReleaseSandbox_FailureIsLoggedNotFatal(t *testing.T) {
	sb := &erroringSandbox{release: func() (sandbox.ReleaseResult, error) {
		return sandbox.ReleaseResult{}, errors.New("沙盒失联")
	}}
	releaseSandbox(sb, zerolog.Nop(), "task-1", sandbox.ReleaseRequest{AgentRunID: "run-1"})
	assert.Positive(t, sb.releaseCount(), "释放请求发出了（失败只记日志）")
}

// 沙盒报告任务已由后继 run 接手：本 run 不结束任何东西（run 栅栏的判定在沙盒侧）。
func TestReleaseSandbox_HandedOverReportIsLogged(t *testing.T) {
	sb := &erroringSandbox{release: func() (sandbox.ReleaseResult, error) {
		return sandbox.ReleaseResult{HandedOverTo: "run-2"}, nil
	}}
	releaseSandbox(sb, zerolog.Nop(), "task-1", sandbox.ReleaseRequest{AgentRunID: "run-1", RunSeq: 1})
	assert.Equal(t, 1, sb.releaseCount())
}

// 中断达上限的僵尸 run：不重投，任务落 aborted（与搁浅任务同一口径，这里从僵尸路径走到）。
func TestRunRecovery_ZombieBeyondRetryLimitAbortsTask(t *testing.T) {
	ctx := t.Context()
	pool := dbtest.NewPgPool(t)
	tasks, runs := task.NewStore(pool), agentrun.NewStore(pool)
	convs := conversation.NewStore(pool)

	tk, err := tasks.Create(ctx, task.NewParams{AssignmentID: dbtest.SeedAssignment(t, pool), Sandbox: "main", Goal: "扫描 http://a.test"})
	require.NoError(t, err)
	conv, err := convs.CreateConversation(ctx, "t", tk.ID)
	require.NoError(t, err)
	for i := 0; i < 2; i++ {
		id, err := runs.Create(ctx, agentrun.NewParams{TaskID: tk.ID})
		require.NoError(t, err)
		require.NoError(t, runs.SetError(ctx, id))
	}
	zombie, err := runs.Create(ctx, agentrun.NewParams{TaskID: tk.ID})
	require.NoError(t, err)
	require.NoError(t, runs.SetRunning(ctx, zombie, "runner-test"))
	_, err = pool.Exec(ctx, `UPDATE agent_run SET heartbeat_at = now() - interval '1 hour' WHERE id=$1`, zombie)
	require.NoError(t, err)

	m := &RunRecovery{
		pool: pool, agentRuns: runs, tasks: tasks, conversations: convs,
		logger: zerolog.Nop(), timeout: 60, maxAttempts: 2,
	}
	require.NoError(t, m.recoverOnce(ctx))

	got, err := tasks.GetByID(ctx, tk.ID)
	require.NoError(t, err)
	assert.Equal(t, task.StatusAborted, got.Status, "中断达上限不再重投")
	assert.Equal(t, task.EndingRetries, got.Ending)
	assert.Positive(t, statusNodeCount(t, convs, conv.ID, conversation.TaskStatusAborted))
}

// 重投失败（队列不可用）：建的 run 行被撤销为 aborted，下一轮巡检重试——不留一个永远
// 没有人消费的 pending run。
func TestRunRecovery_RedispatchFailureRevokesRun(t *testing.T) {
	ctx := t.Context()
	pool := dbtest.NewPgPool(t)
	tasks, runs := task.NewStore(pool), agentrun.NewStore(pool)

	tk, err := tasks.Create(ctx, task.NewParams{AssignmentID: dbtest.SeedAssignment(t, pool), Sandbox: "main", Goal: "扫描 http://a.test"})
	require.NoError(t, err)
	mr := miniredis.RunT(t)
	wc := newWorkerClientOn(t, mr)
	mr.Close() // 队列不可用

	m := &RunRecovery{
		pool: pool, wc: wc, agentRuns: runs, tasks: tasks,
		logger: zerolog.Nop(), timeout: 60, maxAttempts: 4,
	}
	require.NoError(t, m.recoverOnce(ctx))

	latest, err := runs.LatestByTask(ctx, tk.ID)
	require.NoError(t, err, "重投建出的 run 行还在")
	assert.Equal(t, agentrun.StatusAborted, latest.Status, "未入队的 run 被撤销，运行恢复器下一轮重投")
	got, err := tasks.GetByID(ctx, tk.ID)
	require.NoError(t, err)
	assert.Equal(t, task.StatusActive, got.Status)
}

// 知识库向量补齐循环：启动即跑一轮，没有待补条目时安静空转，ctx 取消即退出。
func TestStartCorpusIndexLoop_RunsAndExits(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	pool := dbtest.NewPgPool(t)
	kb := corpus.NewService(corpus.NewStore(pool), corpus.StaticModels(corpus.Models{}), nil, zerolog.Nop())
	StartCorpusIndexLoop(ctx, kb, zerolog.Nop())
	time.Sleep(200 * time.Millisecond) // 让启动即扫跑完
	cancel()
}

// 留存清理带着已取消的上下文启动：flush 与删除的失败各记日志留待下轮，循环照常退出不炸。
func TestStartRetentionSweep_CanceledContextIsContained(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel() // 已取消：启动即扫的每一步都失败，只记日志
	pool := dbtest.NewPgPool(t)
	llm := llminvocation.NewStore(pool)
	tools := toolinvocation.NewStore(pool)
	proxy := traffic.NewProxyStore(pool)
	agent := traffic.NewAgentStore(pool)
	t.Cleanup(func() { _ = llm.Close() })

	StartRetentionSweep(ctx, llm, tools, proxy, agent, 30, 1, 0, zerolog.Nop())
	time.Sleep(300 * time.Millisecond) // 启动即扫在取消的 ctx 上失败并被记下
}

// newWorkerClientOn 起一个指向给定 Redis 的队列客户端。
func newWorkerClientOn(t *testing.T, mr *miniredis.Miniredis) *worker.Client {
	t.Helper()
	wc := worker.NewClient(asynq.RedisClientOpt{Addr: mr.Addr()})
	t.Cleanup(func() { _ = wc.Close() })
	return wc
}

// 回应放弃后时间线写不进（会话已删）：只记日志，不 panic——交代已经尽力了。
func TestRespondNotice_MissingConversationIsLogged(t *testing.T) {
	pool := dbtest.NewPgPool(t)
	h := &Handler{Conversations: conversation.NewStore(pool), Logger: zerolog.Nop()}
	h.respondNotice(t.Context(), zerolog.Nop(), worker.RespondRequest{
		ConversationID: "00000000-0000-0000-0000-000000000000", Member: "planner",
	}, errors.New("模型配置错误"))
}

// 发现计数失败（调用方取消）：计数记 -1 缺省隐藏，不影响终态节点本身。
func TestFindingsCount_ErrorHidesCount(t *testing.T) {
	pool := dbtest.NewPgPool(t)
	h := &Handler{Findings: finding.NewStore(pool), Logger: zerolog.Nop()}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	assert.Equal(t, -1, h.findingsCount(ctx, "00000000-0000-0000-0000-000000000000"))
}

// 广播失败的回执不影响落库：状态节点已经写进时间线，推送失败只是实时流缺一帧。
func TestAppendTaskStatus_PublishFailureIsNotFatal(t *testing.T) {
	ctx := t.Context()
	pool := dbtest.NewPgPool(t)
	convs := conversation.NewStore(pool)
	tk, err := task.NewStore(pool).Create(ctx, task.NewParams{AssignmentID: dbtest.SeedAssignment(t, pool), Sandbox: "main", Goal: "扫描 http://a.test"})
	require.NoError(t, err)
	conv, err := convs.CreateConversation(ctx, "t", tk.ID)
	require.NoError(t, err)

	appendTaskStatus(ctx, convs, &failingPublisher{}, zerolog.Nop(), conv.ID,
		conversation.TaskStatusPaused, "任务已暂停", nil)

	assert.Positive(t, statusNodeCount(t, convs, conv.ID, conversation.TaskStatusPaused), "节点已落库")
}

// failingPublisher 是广播必失败的发布器替身。
type failingPublisher struct{}

func (f *failingPublisher) PublishMessage(context.Context, string, any) error {
	return errors.New("广播炸了")
}

// 「任务已开始」只落一次：第二次开跑同一任务不再落节点（广播失败照旧不影响落库判定）。
func TestAppendTaskStarted_RunsOncePerTask(t *testing.T) {
	ctx := t.Context()
	pool := dbtest.NewPgPool(t)
	convs := conversation.NewStore(pool)
	tk, err := task.NewStore(pool).Create(ctx, task.NewParams{AssignmentID: dbtest.SeedAssignment(t, pool), Sandbox: "main", Goal: "扫描 http://a.test"})
	require.NoError(t, err)
	conv, err := convs.CreateConversation(ctx, "t", tk.ID)
	require.NoError(t, err)

	// 发布器指向已关闭的 Redis：广播失败只记日志，节点照常落库。
	mr := miniredis.RunT(t)
	dead := convstream.NewPublisher(redis.NewClient(&redis.Options{Addr: mr.Addr()}))
	mr.Close()
	h := &Handler{Conversations: convs, EventPublisher: dead, Logger: zerolog.Nop()}
	h.appendTaskStarted(ctx, zerolog.Nop(), conv.ID)
	h.appendTaskStarted(ctx, zerolog.Nop(), conv.ID)

	assert.Equal(t, 1, statusNodeCount(t, convs, conv.ID, conversation.TaskStatusStarted), "一个任务只落一次「任务已开始」")
}
