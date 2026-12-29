//go:build integration

package dispatch

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	"github.com/hibiken/asynq"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/agentrun"
	"github.com/V3teran/liusha/internal/audit"
	"github.com/V3teran/liusha/internal/conversation"
	"github.com/V3teran/liusha/internal/convstream"
	"github.com/V3teran/liusha/internal/dbtest"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/core"
	"github.com/V3teran/liusha/internal/task"
	"github.com/V3teran/liusha/internal/worker"
)

type steeringFixture struct {
	svc    *Service
	graph  *explorationgraph.Store
	taskID string
	convID string
}

// newSteeringFixture 建一个进行中的任务（带会话）与贴近生产装配的 Service。
func newSteeringFixture(t *testing.T) steeringFixture {
	t.Helper()
	pool := dbtest.NewPgPool(t)
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	tasks := task.NewStore(pool)
	conversations := conversation.NewStore(pool)
	ctx := t.Context()

	tk, err := tasks.Create(ctx, task.NewParams{AssignmentID: dbtest.SeedAssignment(t, pool), Sandbox: "main", Goal: "测试 http://a.test 的登录页"})
	require.NoError(t, err)
	conv, err := conversations.CreateConversation(ctx, "t", tk.ID)
	require.NoError(t, err)
	// 引导之后会唤醒没有在跑的任务（起新 run），入队依赖与生产同样装配
	enq := worker.NewClient(asynq.RedisClientOpt{Addr: mr.Addr()})
	t.Cleanup(func() { _ = enq.Close() })
	graph := explorationgraph.NewStore(pool)
	return steeringFixture{
		svc: &Service{DB: pool, Tasks: tasks, Conversations: conversations, Publisher: convstream.NewPublisher(rdb),
			AgentRuns: agentrun.NewStore(pool), Enq: enq, Approvals: graph, Audit: audit.NewStore(pool)},
		graph:  graph,
		taskID: tk.ID,
		convID: conv.ID,
	}
}

func (f steeringFixture) action(t *testing.T, state explorationgraph.State, source explorationgraph.SourceType) string {
	t.Helper()
	id, err := f.graph.CreateNode(t.Context(), explorationgraph.Node{
		ID: uuid.NewString(), TaskID: f.taskID, Kind: core.KindAction, State: &state, SourceType: source,
		Content: []byte(`{"instruction":"x"}`), CreatedAt: time.Now(),
	})
	require.NoError(t, err)
	return id
}

func (f steeringFixture) state(t *testing.T, id string) explorationgraph.State {
	t.Helper()
	n, err := f.graph.GetNode(t.Context(), id)
	require.NoError(t, err)
	return *n.State
}

// receipts 返回会话里的引导回执（op → 消息）。
func (f steeringFixture) receipts(t *testing.T) []conversation.Message {
	t.Helper()
	msgs, err := f.svc.Conversations.ListMessages(t.Context(), f.convID, 0, 100)
	require.NoError(t, err)
	var out []conversation.Message
	for _, m := range msgs {
		var md struct {
			Kind string `json:"kind"`
		}
		if json.Unmarshal(m.Metadata, &md) == nil && md.Kind == "steering" {
			out = append(out, m)
		}
	}
	return out
}

func metaOf(t *testing.T, m conversation.Message) map[string]any {
	t.Helper()
	var md map[string]any
	require.NoError(t, json.Unmarshal(m.Metadata, &md))
	return md
}

// 调整目标：任务行与根目标一同改写，未开始的规划动作撤回，用户指派与执行中的不动；
// 回执与变更同事务落库。内容不变什么都不做；已结束的任务拒绝。
func TestAdjustGoal(t *testing.T) {
	f := newSteeringFixture(t)
	ctx := t.Context()
	planned := f.action(t, explorationgraph.StateOpen, explorationgraph.SourcePlanner)
	assigned := f.action(t, explorationgraph.StateOpen, explorationgraph.SourceUser)
	running := f.action(t, explorationgraph.StateRunning, explorationgraph.SourcePlanner)

	adjusted, err := f.svc.AdjustGoal(ctx, f.taskID, "改测 http://b.test 的注册页")
	require.NoError(t, err)
	require.True(t, adjusted)
	tk, err := f.svc.Tasks.GetByID(ctx, f.taskID)
	require.NoError(t, err)
	assert.Equal(t, "改测 http://b.test 的注册页", tk.Goal)
	assert.Equal(t, "b.test", tk.TargetHost)
	root, _, err := f.graph.RootObjectiveOf(ctx, f.taskID)
	require.NoError(t, err)
	assert.Equal(t, tk.Goal, root.Goal())
	assert.Equal(t, explorationgraph.StateAborted, f.state(t, planned))
	assert.Equal(t, explorationgraph.StateOpen, f.state(t, assigned))
	assert.Equal(t, explorationgraph.StateRunning, f.state(t, running))

	receipts := f.receipts(t)
	require.Len(t, receipts, 1)
	assert.Equal(t, tk.Goal, receipts[0].Content)
	md := metaOf(t, receipts[0])
	assert.Equal(t, conversation.SteeringGoalAdjusted, md["op"])
	assert.EqualValues(t, 1, md["withdrawn"])

	adjusted, err = f.svc.AdjustGoal(ctx, f.taskID, tk.Goal)
	require.NoError(t, err)
	assert.False(t, adjusted, "内容不变：什么都没做")
	assert.Len(t, f.receipts(t), 1, "内容不变不写回执")

	_, err = f.svc.Tasks.Abort(ctx, f.taskID, task.EndingStopped, "停止")
	require.NoError(t, err)
	_, err = f.svc.AdjustGoal(ctx, f.taskID, "迟到的调整")
	require.ErrorIs(t, err, task.ErrNotActive)
	assert.Len(t, f.receipts(t), 1)
}

// 指派动作：根目标下新建 open 的用户动作，暂停中也可以（保持暂停）；回执带动作 ID。
func TestAssignAction(t *testing.T) {
	f := newSteeringFixture(t)
	ctx := t.Context()
	_, err := f.svc.Tasks.MarkPaused(ctx, f.taskID)
	require.NoError(t, err)

	id, err := f.svc.AssignAction(ctx, f.taskID, "复测登录接口的 SQL 注入")
	require.NoError(t, err)

	node, err := f.graph.GetNode(ctx, id)
	require.NoError(t, err)
	assert.Equal(t, explorationgraph.StateOpen, *node.State)
	assert.Equal(t, explorationgraph.SourceUser, node.SourceType)
	assert.Empty(t, node.Priority, "动作没有优先级")
	tk, err := f.svc.Tasks.GetByID(ctx, f.taskID)
	require.NoError(t, err)
	assert.True(t, tk.Paused, "暂停状态保持")
	receipts := f.receipts(t)
	require.Len(t, receipts, 1)
	assert.Equal(t, "复测登录接口的 SQL 注入", receipts[0].Content)
	assert.Equal(t, id, metaOf(t, receipts[0])["action_id"])

	_, err = f.svc.Tasks.Abort(ctx, f.taskID, task.EndingStopped, "停止")
	require.NoError(t, err)
	_, err = f.svc.AssignAction(ctx, f.taskID, "x")
	assert.ErrorIs(t, err, task.ErrNotActive)
}

// 否决动作：待执行或执行中的动作落 rejected（否决方 user）；已结束 409、不存在 404。
func TestRejectAction(t *testing.T) {
	f := newSteeringFixture(t)
	ctx := t.Context()
	running := f.action(t, explorationgraph.StateRunning, explorationgraph.SourcePlanner)
	done := f.action(t, explorationgraph.StateCompleted, explorationgraph.SourcePlanner)

	require.NoError(t, f.svc.RejectAction(ctx, f.taskID, running, "超出授权范围"))
	node, err := f.graph.GetNode(ctx, running)
	require.NoError(t, err)
	assert.Equal(t, explorationgraph.StateRejected, *node.State)
	assert.Equal(t, explorationgraph.SourceUser, node.RejectedBy())
	receipts := f.receipts(t)
	require.Len(t, receipts, 1)
	assert.Equal(t, "超出授权范围", receipts[0].Content)

	require.ErrorIs(t, f.svc.RejectAction(ctx, f.taskID, done, "x"), explorationgraph.ErrActionSettled)
	require.ErrorIs(t, f.svc.RejectAction(ctx, f.taskID, uuid.NewString(), "x"), explorationgraph.ErrActionNotFound)
	assert.Len(t, f.receipts(t), 1, "被拒的操作不写回执")

	pending := f.action(t, explorationgraph.StateOpen, explorationgraph.SourcePlanner)
	_, err = f.svc.Tasks.Abort(ctx, f.taskID, task.EndingStopped, "停止")
	require.NoError(t, err)
	assert.ErrorIs(t, f.svc.RejectAction(ctx, f.taskID, pending, "x"), task.ErrNotActive)
}

func (f steeringFixture) liveRuns(t *testing.T) int {
	t.Helper()
	var n int
	require.NoError(t, f.svc.DB.QueryRow(t.Context(),
		`SELECT count(*) FROM agent_run WHERE task_id = $1 AND status IN ('pending', 'running')`, f.taskID).Scan(&n))
	return n
}

// 对话里要执行的消息追加到任务目标：进行中（含暂停中）原地追加、保持暂停、不另起 run；
// 已结束的任务在同一事务里重开并追加，再起新一轮 run（续接的指令不再丢失）；
// 人在消息之后才停止的任务不追加、不重开。
func TestAppendRequirement(t *testing.T) {
	ctx := t.Context()

	t.Run("进行中原地追加", func(t *testing.T) {
		f := newSteeringFixture(t)
		planned := f.action(t, explorationgraph.StateOpen, explorationgraph.SourcePlanner)
		_, err := f.svc.Tasks.MarkPaused(ctx, f.taskID)
		require.NoError(t, err)

		require.NoError(t, f.svc.appendRequirement(ctx, f.taskID, "再测一下注册页", nil, 0, time.Now()))

		tk, err := f.svc.Tasks.GetByID(ctx, f.taskID)
		require.NoError(t, err)
		assert.Equal(t, "测试 http://a.test 的登录页\n\n补充要求：再测一下注册页", tk.Goal)
		assert.True(t, tk.Paused, "暂停状态保持")
		assert.Equal(t, explorationgraph.StateAborted, f.state(t, planned), "按旧目标排出的规划撤回")
		assert.Zero(t, f.liveRuns(t), "进行中的任务不另起 run")
		receipts := f.receipts(t)
		require.Len(t, receipts, 1)
		assert.Equal(t, "补充要求：再测一下注册页", receipts[0].Content, "回执是实际写入的内容")
		assert.Equal(t, conversation.SteeringGoalAppended, metaOf(t, receipts[0])["op"])
	})

	// 人照着回执的写法自己写了「补充要求：」：系统不再叠一层同名前缀，目标与回执里都只有一层。
	t.Run("人自己写了前缀不叠一层", func(t *testing.T) {
		f := newSteeringFixture(t)

		require.NoError(t, f.svc.appendRequirement(ctx, f.taskID, "补充要求：再测一下注册页", nil, 0, time.Time{}))

		tk, err := f.svc.Tasks.GetByID(ctx, f.taskID)
		require.NoError(t, err)
		assert.Equal(t, "测试 http://a.test 的登录页\n\n补充要求：再测一下注册页", tk.Goal)
		receipts := f.receipts(t)
		require.Len(t, receipts, 1)
		assert.Equal(t, "补充要求：再测一下注册页", receipts[0].Content)
	})

	t.Run("已结束则重开并起新 run", func(t *testing.T) {
		f := newSteeringFixture(t)
		_, finishErr := f.svc.Tasks.Finish(ctx, f.taskID, task.FinishParams{Ending: task.EndingBudget})
		require.NoError(t, finishErr)
		ended, err := f.svc.Tasks.GetByID(ctx, f.taskID)
		require.NoError(t, err)
		// 消息发出时任务还在跑，判定完它已自然结束：不是人停的，照常续接
		require.NoError(t, f.svc.appendRequirement(ctx, f.taskID, "继续测越权", nil, 0, ended.EndedAt.Add(-time.Second)))

		tk, err := f.svc.Tasks.GetByID(ctx, f.taskID)
		require.NoError(t, err)
		assert.Equal(t, task.StatusActive, tk.Status)
		assert.Contains(t, tk.Goal, "补充要求：继续测越权")
		root, _, err := f.graph.RootObjectiveOf(ctx, f.taskID)
		require.NoError(t, err)
		assert.Equal(t, explorationgraph.StateOpen, *root.State)
		assert.Equal(t, tk.Goal, root.Goal())
		assert.Equal(t, 1, f.liveRuns(t), "重开后起新一轮 run")
	})

	// 人发出消息、几秒内又点了停止：判定是异步的，追加落在停止之后。停止是更晚的决定——
	// 不追加、不重开，也不写回执。实测里慢一拍的追加把刚停下的任务重新打开接着跑了。
	t.Run("消息之后人停止了任务则不追加不重开", func(t *testing.T) {
		f := newSteeringFixture(t)
		_, err := f.svc.Tasks.Abort(ctx, f.taskID, task.EndingStopped, "停止")
		require.NoError(t, err)
		stopped, err := f.svc.Tasks.GetByID(ctx, f.taskID)
		require.NoError(t, err)

		err = f.svc.appendRequirement(ctx, f.taskID, "继续测越权", nil, 0, stopped.EndedAt.Add(-time.Second))
		require.ErrorIs(t, err, errStoppedAfterMessage)

		tk, err := f.svc.Tasks.GetByID(ctx, f.taskID)
		require.NoError(t, err)
		assert.Equal(t, task.StatusAborted, tk.Status, "任务保持停止")
		assert.Equal(t, "测试 http://a.test 的登录页", tk.Goal, "目标没有被追加")
		assert.Zero(t, f.liveRuns(t), "没有起新 run")
		assert.Empty(t, f.receipts(t), "不写回执")
	})

	// 先停止、后在对话里发消息：这是人要续接，照常重开。
	t.Run("停止在消息之前的照常续接", func(t *testing.T) {
		f := newSteeringFixture(t)
		_, err := f.svc.Tasks.Abort(ctx, f.taskID, task.EndingStopped, "停止")
		require.NoError(t, err)
		stopped, err := f.svc.Tasks.GetByID(ctx, f.taskID)
		require.NoError(t, err)

		require.NoError(t, f.svc.appendRequirement(ctx, f.taskID, "继续测越权", nil, 0, stopped.EndedAt.Add(time.Second)))

		tk, err := f.svc.Tasks.GetByID(ctx, f.taskID)
		require.NoError(t, err)
		assert.Equal(t, task.StatusActive, tk.Status)
		assert.Contains(t, tk.Goal, "补充要求：继续测越权")
		assert.Equal(t, 1, f.liveRuns(t), "重开后起新一轮 run")
	})

	t.Run("超长被拒且什么都不改", func(t *testing.T) {
		f := newSteeringFixture(t)
		_, finishErr := f.svc.Tasks.Finish(ctx, f.taskID, task.FinishParams{Ending: task.EndingBudget})
		require.NoError(t, finishErr)
		err := f.svc.appendRequirement(ctx, f.taskID, strings.Repeat("测", task.MaxGoalRunes), nil, 0, time.Time{})
		require.ErrorIs(t, err, errGoalTooLong)
		tk, err := f.svc.Tasks.GetByID(ctx, f.taskID)
		require.NoError(t, err)
		assert.Equal(t, task.StatusCompleted, tk.Status)
		assert.Zero(t, f.liveRuns(t))
	})
}

// appendAudit 是「追加要求」这条审计的详情。
type appendAudit struct {
	RequirementPreview string `json:"requirement_preview"`
	Reopened           bool   `json:"reopened"`
}

// taskAudits 返回这个任务上的操作审计（新的在前）。
func (f steeringFixture) taskAudits(t *testing.T) []audit.Event {
	t.Helper()
	page, err := f.svc.Audit.List(t.Context(), audit.Filter{TargetKind: "task", TargetID: f.taskID})
	require.NoError(t, err)
	return page.Items
}

func appendAuditOf(t *testing.T, e audit.Event) appendAudit {
	t.Helper()
	require.Equal(t, audit.ActionTaskGoalAppend, e.Action, "动作应是追加要求")
	var meta appendAudit
	require.NoError(t, json.Unmarshal(e.Metadata, &meta))
	return meta
}

// 对话里追加要求落操作审计：谁追加、追加了什么（预览）、有没有把已结束的任务重新打开。
// 操作者取自上下文（对话消息的异步分发把它带进来），没有操作者记 system。没追加成的不落。
func TestAppendRequirement_Audited(t *testing.T) {
	f := newSteeringFixture(t)
	ctx := audit.WithActor(t.Context(), "user:admin")

	require.NoError(t, f.svc.appendRequirement(ctx, f.taskID, "再测一下注册页", nil, 0, time.Now()))
	rows := f.taskAudits(t)
	require.Len(t, rows, 1)
	assert.Equal(t, "user:admin", rows[0].Actor)
	assert.Equal(t, appendAudit{RequirementPreview: "再测一下注册页"}, appendAuditOf(t, rows[0]))

	// 人自己写了「补充要求：」前缀：审计与目标一样只留一层；长要求只记预览
	require.NoError(t, f.svc.appendRequirement(ctx, f.taskID, "补充要求：再测一下登录页", nil, 0, time.Now()))
	long := strings.Repeat("测", audit.PreviewRunes+50)
	require.NoError(t, f.svc.appendRequirement(ctx, f.taskID, long, nil, 0, time.Now()))
	rows = f.taskAudits(t)
	require.Len(t, rows, 3)
	assert.Equal(t, appendAudit{RequirementPreview: audit.Preview(long)}, appendAuditOf(t, rows[0]))
	assert.Equal(t, appendAudit{RequirementPreview: "再测一下登录页"}, appendAuditOf(t, rows[1]))

	// 超出长度上限：没追加成，不落
	err := f.svc.appendRequirement(ctx, f.taskID, strings.Repeat("测", task.MaxGoalRunes), nil, 0, time.Now())
	require.ErrorIs(t, err, errGoalTooLong)
	assert.Len(t, f.taskAudits(t), 3)

	// 已结束的任务被这条要求重新打开：审计里记下 reopened；上下文里没有操作者记 system
	_, finishErr := f.svc.Tasks.Finish(ctx, f.taskID, task.FinishParams{Ending: task.EndingBudget})
	require.NoError(t, finishErr)
	ended, err := f.svc.Tasks.GetByID(ctx, f.taskID)
	require.NoError(t, err)
	require.NoError(t, f.svc.appendRequirement(t.Context(), f.taskID, "继续测越权", nil, 0, ended.EndedAt.Add(-time.Second)))
	rows = f.taskAudits(t)
	require.Len(t, rows, 4)
	assert.Equal(t, audit.ActorSystem, rows[0].Actor)
	assert.Equal(t, appendAudit{RequirementPreview: "继续测越权", Reopened: true}, appendAuditOf(t, rows[0]))

	// 人在消息之后停止了任务：这条要求没有追加，也就不落审计
	_, err = f.svc.Tasks.Abort(ctx, f.taskID, task.EndingStopped, "停止")
	require.NoError(t, err)
	stopped, err := f.svc.Tasks.GetByID(ctx, f.taskID)
	require.NoError(t, err)
	err = f.svc.appendRequirement(ctx, f.taskID, "继续测越权", nil, 0, stopped.EndedAt.Add(-time.Second))
	require.ErrorIs(t, err, errStoppedAfterMessage)
	assert.Len(t, f.taskAudits(t), 4)
}

// 重复停止（连点、或与运行恢复器判死竞争）幂等，时间线只落一个「已停止」节点。
func TestStopTask_RecordsStopOnce(t *testing.T) {
	f := newSteeringFixture(t)
	ctx := t.Context()
	endingID, err := f.svc.StopTask(ctx, f.taskID)
	require.NoError(t, err)
	require.NotEmpty(t, endingID)
	duplicate, err := f.svc.StopTask(ctx, f.taskID)
	require.NoError(t, err)
	require.Empty(t, duplicate)
	history, err := f.svc.Tasks.ListEndings(ctx, f.taskID)
	require.NoError(t, err)
	require.Len(t, history, 1)
	assert.Equal(t, endingID, history[0].ID)

	msgs, err := f.svc.Conversations.ListMessages(ctx, f.convID, 0, 100)
	require.NoError(t, err)
	stops := 0
	for _, m := range msgs {
		var md struct {
			Kind   string `json:"kind"`
			Status string `json:"status"`
		}
		if json.Unmarshal(m.Metadata, &md) == nil && md.Kind == "task_status" && md.Status == conversation.TaskStatusAborted {
			var fields map[string]any
			require.NoError(t, json.Unmarshal(m.Metadata, &fields))
			assert.Equal(t, endingID, fields["ending_id"])
			assert.Equal(t, f.taskID, fields["task_id"])
			assert.Equal(t, "stopped", fields["ending"])
			assert.EqualValues(t, 0, fields["outstanding"])
			assert.EqualValues(t, 0, fields["disputed_count"])
			assert.NotContains(t, fields, "wrap_up_objection")
			stops++
		}
	}
	assert.Equal(t, 1, stops)
}

// 引导与删除会话必须同序加锁。删除会话先锁会话行、再以共享锁读任务行；引导在同一事务里先改任务行、
// 末了往会话里写回执。引导若先锁任务行，停掉任务之后紧接着删会话、又补发一条指令时，两边各持
// 一把锁互等，由数据库判死锁回滚一方。这里让另一个事务按删除的方式持有会话行，核对引导在等会话
// 期间没有先去锁任务。
func TestSteer_LocksConversationBeforeTask(t *testing.T) {
	ctx := t.Context()
	f := newSteeringFixture(t)
	_, err := f.svc.Tasks.Finish(ctx, f.taskID, task.FinishParams{Ending: task.EndingBudget}) // 已结束：追加会重开任务
	require.NoError(t, err)

	holder, err := f.svc.DB.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = holder.Rollback(ctx) })
	_, err = holder.Exec(ctx, `SELECT id FROM conversation WHERE id=$1 FOR UPDATE`, f.convID)
	require.NoError(t, err)

	done := make(chan error, 1)
	go func() { done <- f.svc.appendRequirement(ctx, f.taskID, "再测一下注册页", nil, 0, time.Now()) }()

	// 引导被会话锁挡住期间，任务行必须一直锁得上：它若先锁了任务行，NOWAIT 会报锁不可用。
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		probe, err := f.svc.DB.Begin(ctx)
		require.NoError(t, err)
		_, lockErr := probe.Exec(ctx, `SELECT id FROM task WHERE id=$1 FOR UPDATE NOWAIT`, f.taskID)
		_ = probe.Rollback(ctx)
		require.NoError(t, lockErr, "引导在等会话锁时不该已经持有任务行锁")
		select {
		case err := <-done:
			t.Fatalf("会话锁还持有，引导不该完成: %v", err)
		default:
		}
		time.Sleep(20 * time.Millisecond)
	}

	require.NoError(t, holder.Rollback(ctx))
	select {
	case err := <-done:
		require.NoError(t, err, "会话锁释放后引导照常完成")
	case <-time.After(5 * time.Second):
		t.Fatal("会话锁释放后引导没有完成")
	}
}
