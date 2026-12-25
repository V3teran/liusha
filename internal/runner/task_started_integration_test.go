//go:build integration

package runner

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/agentrun"
	"github.com/V3teran/liusha/internal/conversation"
	"github.com/V3teran/liusha/internal/coordinator"
	"github.com/V3teran/liusha/internal/dbtest"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/task"
	"github.com/V3teran/liusha/internal/worker"
)

// 「任务已下发」只说明入了队，真正开始执行时才落「任务已开始」：第一次开跑那一刻写下，之后的
// run（续跑、恢复重投）不重复——时间线上一个任务只有一个开始。判断不依赖运行的序号：序号是全库
// 自增的，库里早有别的任务时这一次运行的序号远大于 1（实测时因此漏写）。
func TestHandler_WritesStartedNodeWhenFirstRunBegins(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.NewPgPool(t)
	tasks := task.NewStore(pool)
	runs := agentrun.NewStore(pool)
	conversations := conversation.NewStore(pool)
	earlier, err := tasks.Create(ctx, task.NewParams{AssignmentID: dbtest.SeedAssignment(t, pool), Sandbox: "main", Goal: "更早的另一个任务"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runs.Create(ctx, agentrun.NewParams{TaskID: earlier.ID}); err != nil {
		t.Fatal(err)
	}
	tk, err := tasks.Create(ctx, task.NewParams{AssignmentID: dbtest.SeedAssignment(t, pool), Sandbox: "main", Goal: "核对 http://a.test 的订单导出"})
	if err != nil {
		t.Fatal(err)
	}
	conv, err := conversations.CreateConversation(ctx, "核对订单导出", tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	runID, err := runs.Create(ctx, agentrun.NewParams{TaskID: tk.ID})
	if err != nil {
		t.Fatal(err)
	}
	run, err := runs.GetByID(ctx, runID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Seq <= 1 {
		t.Fatalf("这次运行的序号应大于 1（库里已有别的运行），得 %d", run.Seq)
	}
	// 沙盒拒绝请求：run 开跑后立刻按出错收尾（借这条最短的收尾路径，只看开跑时落了什么）。
	hb := NewHeartbeats()
	h := &Handler{AgentRuns: runs, Tasks: tasks, Conversations: conversations, Heartbeats: hb,
		Sandboxes: fixedSandbox(&rejectingSandbox{heartbeats: hb, runID: runID}), Logger: zerolog.Nop()}
	started := func() int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM message WHERE conversation_id=$1 AND metadata->>'status'=$2`, conv.ID, conversation.TaskStatusStarted).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if started() != 0 {
		t.Fatal("开跑之前不应有「任务已开始」")
	}
	_ = h.Handle(ctx, worker.Payload{AgentRunID: runID, TaskID: tk.ID, ConversationID: conv.ID, TaskRole: worker.RoleAgent})
	if started() != 1 {
		t.Fatalf("首轮开跑应落一条「任务已开始」，得 %d 条", started())
	}
	msgs, err := conversations.ListMessages(ctx, conv.ID, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	var meta struct {
		Status string `json:"status"`
	}
	if len(msgs) == 0 || msgs[0].Content != conversation.TaskStartedSummary || json.Unmarshal(msgs[0].Metadata, &meta) != nil || meta.Status != conversation.TaskStatusStarted {
		t.Fatalf("时间线上第一条应是「任务已开始」节点，得 %+v", msgs)
	}
	require.Len(t, msgs, 2)
	assertEndingMessage(t, tasks, tk.ID, msgs[1], task.EndingFailed)
}

func assertEndingMessage(t *testing.T, tasks *task.Store, taskID string, msg conversation.Message, want task.Ending) {
	t.Helper()
	items, err := tasks.ListEndings(t.Context(), taskID)
	require.NoError(t, err)
	require.Len(t, items, 1)
	r := items[0]
	require.Equal(t, want, r.Ending)
	var m map[string]any
	require.NoError(t, json.Unmarshal(msg.Metadata, &m))
	require.Equal(t, r.ID, m["ending_id"])
	require.Equal(t, taskID, m["task_id"])
	require.Equal(t, string(want), m["ending"])
	require.Equal(t, float64(0), m["outstanding"])
	require.Equal(t, float64(0), m["disputed_count"])
	if r.WrapUpObjection != nil {
		require.Equal(t, *r.WrapUpObjection, m["wrap_up_objection"])
	} else {
		require.NotContains(t, m, "wrap_up_objection")
	}
}

func TestHandler_EndingMessages(t *testing.T) {
	pool := dbtest.NewPgPool(t)
	h := &Handler{Tasks: task.NewStore(pool), Conversations: conversation.NewStore(pool)}
	approved, objection := "", "未覆盖全部事项"
	for _, tc := range []struct {
		name      string
		ending    task.Ending
		objection *string
	}{
		{"预算", task.EndingBudget, nil}, {"超时", task.EndingTimeout, nil},
		{"未复核", task.EndingConverged, nil}, {"明确同意", task.EndingConverged, &approved}, {"整体异议", task.EndingConverged, &objection},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			tk, err := h.Tasks.Create(ctx, task.NewParams{AssignmentID: dbtest.SeedAssignment(t, pool), Sandbox: "main", Goal: "核对记录"})
			require.NoError(t, err)
			conv, err := h.Conversations.CreateConversation(ctx, "核对记录", tk.ID)
			require.NoError(t, err)
			p := worker.Payload{TaskID: tk.ID, ConversationID: conv.ID}
			report := coordinator.Ruling{RulingKind: coordinator.RulingActionBudget}
			if tc.ending == task.EndingConverged {
				report.RulingKind = coordinator.RulingConverged
				report.GoalBasis, err = explorationgraph.NewStore(pool).GoalBasis(ctx, tk.ID)
				require.NoError(t, err)
				report.Note, report.WrapUpObjection = "已核对", tc.objection
			}
			for range 2 {
				if tc.ending == task.EndingTimeout {
					h.finishTimedOutTask(ctx, zerolog.Nop(), p, tk.ID)
				} else {
					h.finishConvergedTask(ctx, zerolog.Nop(), p, tk.ID, report)
				}
			}
			messages, err := h.Conversations.ListMessages(ctx, conv.ID, 0, 20)
			require.NoError(t, err)
			require.Len(t, messages, 1)
			assertEndingMessage(t, h.Tasks, tk.ID, messages[0], tc.ending)
			items, err := h.Tasks.ListEndings(ctx, tk.ID)
			require.NoError(t, err)
			require.Equal(t, tc.objection, items[0].WrapUpObjection)
		})
	}
}
