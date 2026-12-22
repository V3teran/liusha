//go:build integration

package conversation_test

import (
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/audit"
	"github.com/V3teran/liusha/internal/conversation"
	"github.com/V3teran/liusha/internal/dbtest"
)

// 助手读的公开记录只收讨论、各智能体一轮的结论与任务状态节点：人的消息与助手的回答走对话上文，
// 内部思考与工具过程是工作过程而不是成员说过的话，撤回的讨论不再交给任何人。
func TestLatestPublicRecord(t *testing.T) {
	pool := dbtest.NewPgPool(t)
	ctx := t.Context()
	store := conversation.NewStore(pool)
	conv, err := store.CreateConversation(ctx, "记录", "")
	require.NoError(t, err)

	add := func(role conversation.Role, kind conversation.Kind, content string, meta string) int64 {
		t.Helper()
		var raw json.RawMessage
		if meta != "" {
			raw = json.RawMessage(meta)
		}
		m, err := store.AppendMessage(ctx, conv.ID, role, kind, content, raw)
		require.NoError(t, err)
		return m.Seq
	}
	add(conversation.RoleUser, conversation.KindMessage, "帮我核对订单", "")
	add(conversation.RoleAssistant, conversation.KindMessage, "好的。", "")
	add(conversation.RoleAssistant, conversation.KindEvent, "先看看", `{"kind":"step","agent_name":"planner"}`)
	add(conversation.RoleAssistant, conversation.KindEvent, "", `{"kind":"tool_call","agent_name":"planner","tool_name":"graph_read"}`)
	planning := add(conversation.RoleAssistant, conversation.KindEvent, "规划：先导出订单", `{"kind":"reasoning","agent_name":"planner"}`)
	alice := add(conversation.RoleUser, conversation.KindEvent, "导出时注意去掉作废单", `{"kind":"discussion","actor":"alice"}`)
	add(conversation.RoleUser, conversation.KindEvent, "", `{"kind":"discussion","actor":"alice","withdrawn":true}`)
	status := add(conversation.RoleAssistant, conversation.KindEvent, "任务已暂停（进度保留）", `{"kind":"task_status","status":"paused"}`)
	after := add(conversation.RoleAssistant, conversation.KindEvent, "之后的一轮", `{"kind":"reasoning","agent_name":"executor"}`)

	got, more, err := store.LatestPublicRecord(ctx, conv.ID, after, 10)
	require.NoError(t, err)
	require.False(t, more)
	require.Equal(t, []int64{planning, alice, status}, seqs(got), "只收结论、讨论与任务状态，按时间正序，截在当前消息之前")

	got, more, err = store.LatestPublicRecord(ctx, conv.ID, after, 2)
	require.NoError(t, err)
	require.True(t, more, "取不完时说明还有更早的")
	require.Equal(t, []int64{alice, status}, seqs(got))

	got, more, err = store.LatestPublicRecord(ctx, conv.ID, planning, 10)
	require.NoError(t, err)
	require.False(t, more)
	require.Empty(t, got, "第一条公开记录之前什么都没有")
}

func seqs(ms []conversation.Message) []int64 {
	out := make([]int64, 0, len(ms))
	for _, m := range ms {
		out = append(out, m.Seq)
	}
	return out
}

// 群成员的系统提示词每次组装时现取公告：没有、已删除都不是工作群时都当作没有公告。
func TestCurrentAnnouncement(t *testing.T) {
	pool := dbtest.NewPgPool(t)
	ctx := t.Context()
	store := conversation.NewStore(pool)
	var owner int64
	require.NoError(t, pool.QueryRow(ctx, `INSERT INTO account (username,password_hash) VALUES ('alice','') RETURNING id`).Scan(&owner))

	plain, err := store.CreateConversation(audit.WithActor(ctx, "user:alice"), "普通会话", "")
	require.NoError(t, err)
	content, ok, err := store.CurrentAnnouncement(ctx, plain.ID)
	require.NoError(t, err)
	require.False(t, ok)
	require.Empty(t, content)

	const taskID = "0f3a41b6-3a3b-4a9f-9a51-6a7f1c0d2e11"
	dbtest.SeedTask(t, pool, taskID)
	group, err := store.CreateConversation(audit.WithActor(ctx, "user:alice"), "工作群", taskID)
	require.NoError(t, err)
	require.NoError(t, store.LinkTask(ctx, group.ID, taskID))

	text := "所有公开报告使用中文。"
	_, _, err = store.ChangeAnnouncement(ctx, group.ID, owner, 0, &text)
	require.NoError(t, err)
	content, ok, err = store.CurrentAnnouncement(ctx, group.ID)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, text, content)

	_, _, err = store.ChangeAnnouncement(ctx, group.ID, owner, 1, nil)
	require.NoError(t, err)
	_, ok, err = store.CurrentAnnouncement(ctx, group.ID)
	require.NoError(t, err)
	require.False(t, ok, "删除之后不再有生效的公告")
}

// 「任务已开始」一个任务只落一次：时间线上有了就不再落；同时开跑的两轮也只落一条。
func TestAppendTaskStarted_OncePerTask(t *testing.T) {
	pool := dbtest.NewPgPool(t)
	ctx := t.Context()
	store := conversation.NewStore(pool)
	conv, err := store.CreateConversation(ctx, "开始", "")
	require.NoError(t, err)

	const workers = 8
	type result struct {
		appended bool
		err      error
	}
	results := make(chan result, workers)
	for range workers {
		go func() {
			_, appended, err := store.AppendTaskStarted(ctx, conv.ID)
			results <- result{appended, err}
		}()
	}
	appended := 0
	for range workers {
		r := <-results
		require.NoError(t, r.err)
		if r.appended {
			appended++
		}
	}
	require.Equal(t, 1, appended, "并发的几次里只有一次落下")

	msgs, err := store.ListMessages(ctx, conv.ID, 0, 10)
	require.NoError(t, err)
	require.Len(t, msgs, 1)
	require.Equal(t, conversation.TaskStartedSummary, msgs[0].Content)
	require.JSONEq(t, `{"kind":"task_status","status":"started"}`, string(msgs[0].Metadata))

	_, again, err := store.AppendTaskStarted(ctx, conv.ID)
	require.NoError(t, err)
	require.False(t, again, "已经有「任务已开始」的会话不再落")

	_, _, err = store.AppendTaskStarted(ctx, "00000000-0000-4000-8000-000000000000")
	require.ErrorIs(t, err, pgx.ErrNoRows, "会话不存在如实报错")
}
