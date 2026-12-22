//go:build integration

package conversation_test

import (
	"encoding/json"
	"math"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/conversation"
	"github.com/V3teran/liusha/internal/dbtest"
	"github.com/V3teran/liusha/internal/framework/workgroup"
)

func TestDiscussionLifecycle(t *testing.T) {
	pool := dbtest.NewPgPool(t)
	ctx := t.Context()
	store := conversation.NewStore(pool)
	account := func(name string) int64 {
		t.Helper()
		var id int64
		require.NoError(t, pool.QueryRow(ctx, `INSERT INTO account (username,password_hash) VALUES ($1,'') RETURNING id`, name).Scan(&id))
		return id
	}
	author, reader := account("alice"), account("bob")
	conv, err := store.CreateConversation(ctx, "讨论", "")
	require.NoError(t, err)
	const taskID = "546128f0-d2b5-4906-8e09-a3718acb8b32"
	dbtest.SeedTask(t, pool, taskID)
	linked, err := store.CreateConversation(ctx, "关联会话", taskID)
	require.NoError(t, err)
	ordinary, err := store.AppendMessage(ctx, conv.ID, conversation.RoleUser, conversation.KindMessage, "普通消息", nil)
	require.NoError(t, err)
	round, err := store.AppendMessage(ctx, linked.ID, conversation.RoleAssistant, conversation.KindEvent, "工作轮", json.RawMessage(`{"kind":"reasoning"}`))
	require.NoError(t, err)
	// 坐实的发现与系统节点：前者可以就地讨论，后者不作回复对象
	finding, err := store.AppendMessage(ctx, linked.ID, conversation.RoleAssistant, conversation.KindEvent, "", json.RawMessage(`{"kind":"finding","summary":"导出接口未校验权限"}`))
	require.NoError(t, err)
	_, err = store.AppendMessage(ctx, linked.ID, conversation.RoleAssistant, conversation.KindEvent, "任务已开始", json.RawMessage(`{"kind":"task_status","status":"started"}`))
	require.NoError(t, err)

	draft := workgroup.Discussion{Content: "  讨论原文  ", Mentions: []string{"assistant", "assistant"}, ReplyTo: &ordinary.Seq}
	msg, err := store.PostDiscussion(ctx, conv.ID, author, draft)
	require.NoError(t, err)
	require.Equal(t, conversation.RoleUser, msg.Role)
	require.Equal(t, conversation.KindEvent, msg.Kind)
	require.Equal(t, "讨论原文", msg.Content)
	var meta struct {
		Kind      string   `json:"kind"`
		Actor     string   `json:"actor"`
		Mentions  []string `json:"mentions"`
		ReplyTo   int64    `json:"reply_to"`
		Withdrawn bool     `json:"withdrawn"`
	}
	require.NoError(t, json.Unmarshal(msg.Metadata, &meta))
	require.Equal(t, "discussion", meta.Kind)
	require.Equal(t, "alice", meta.Actor)
	require.Equal(t, []string{"assistant"}, meta.Mentions)
	require.Equal(t, ordinary.Seq, meta.ReplyTo)
	require.False(t, meta.Withdrawn)

	_, err = store.PostDiscussion(ctx, linked.ID, author, draft)
	require.ErrorIs(t, err, workgroup.ErrInvalid, "不能跨会话回复")
	draft.ReplyTo, draft.Mentions = nil, []string{"all"}
	_, err = store.PostDiscussion(ctx, conv.ID, author, draft)
	require.ErrorIs(t, err, workgroup.ErrInvalid)
	draft.ReplyTo = &round.Seq
	_, err = store.PostDiscussion(ctx, linked.ID, author, draft)
	require.NoError(t, err)
	toFinding := finding.Seq
	if _, err := store.PostDiscussion(ctx, linked.ID, author, workgroup.Discussion{Content: "讨论这条发现", ReplyTo: &toFinding}); err != nil {
		t.Errorf("坐实的发现应可回复: %v", err)
	}
	toStatus := finding.Seq + 1
	_, err = store.PostDiscussion(ctx, linked.ID, author, workgroup.Discussion{Content: "回复系统节点", ReplyTo: &toStatus})
	require.ErrorIs(t, err, workgroup.ErrInvalid, "系统节点不作回复对象")
	draft = workgroup.Discussion{Content: "一条回复", ReplyTo: &msg.Seq}
	reply, err := store.PostDiscussion(ctx, conv.ID, reader, draft)
	require.NoError(t, err)
	require.NotContains(t, string(reply.Metadata), msg.Content)
	_, _, err = store.WithdrawDiscussion(ctx, conv.ID, reader, msg.Seq)
	require.ErrorIs(t, err, conversation.ErrNotDiscussionAuthor)
	_, _, err = store.WithdrawDiscussion(ctx, linked.ID, author, msg.Seq)
	require.ErrorIs(t, err, pgx.ErrNoRows)
	_, _, err = store.WithdrawDiscussion(ctx, conv.ID, author, ordinary.Seq)
	require.ErrorIs(t, err, pgx.ErrNoRows)

	// 两个窗口同时撤回，只有一条新通知，两个请求都返回清空后的同一条消息。
	type result struct {
		msg    conversation.Message
		notice *conversation.Message
		err    error
	}
	results := make(chan result, 2)
	for range 2 {
		go func() {
			m, n, e := store.WithdrawDiscussion(ctx, conv.ID, author, msg.Seq)
			results <- result{m, n, e}
		}()
	}
	var notice *conversation.Message
	for range 2 {
		r := <-results
		require.NoError(t, r.err)
		require.Equal(t, msg.Seq, r.msg.Seq)
		require.Empty(t, r.msg.Content)
		require.NoError(t, json.Unmarshal(r.msg.Metadata, &meta))
		require.True(t, meta.Withdrawn)
		if r.notice != nil {
			require.Nil(t, notice)
			notice = r.notice
		}
	}
	require.NotNil(t, notice)
	var withdrawal struct {
		Kind   string `json:"kind"`
		Target int64  `json:"target_seq"`
	}
	require.NoError(t, json.Unmarshal(notice.Metadata, &withdrawal))
	require.Equal(t, "withdrawal", withdrawal.Kind)
	require.Equal(t, msg.Seq, withdrawal.Target)
	require.Empty(t, notice.Content)
	draft.ReplyTo = &notice.Seq
	_, err = store.PostDiscussion(ctx, conv.ID, reader, draft)
	require.ErrorIs(t, err, workgroup.ErrInvalid)
	_, _, err = store.WithdrawDiscussion(ctx, conv.ID, author, notice.Seq)
	require.ErrorIs(t, err, pgx.ErrNoRows)

	history, err := store.ListMessages(ctx, conv.ID, 0, 100)
	require.NoError(t, err)
	require.Len(t, history, 4)
	require.Empty(t, history[1].Content)
	require.NotContains(t, string(history[1].Metadata), `"mentions"`)
	require.Contains(t, string(history[1].Metadata), `"reply_to"`)
	require.Contains(t, string(history[1].Metadata), `"withdrawn": true`)
	increment, err := store.ListMessages(ctx, conv.ID, reply.Seq, 100)
	require.NoError(t, err)
	require.Equal(t, []conversation.Message{*notice}, increment)
	memory, err := store.LatestMessages(ctx, conv.ID, math.MaxInt64, 100)
	require.NoError(t, err)
	require.Equal(t, []conversation.Message{ordinary}, memory)
	after, err := store.GetConversation(ctx, conv.ID)
	require.NoError(t, err)
	require.Empty(t, after.TaskID)

	_, err = pool.Exec(ctx, `DELETE FROM account WHERE id=$1`, reader)
	require.NoError(t, err)
	_, _, err = store.WithdrawDiscussion(ctx, conv.ID, account("bob"), reply.Seq)
	require.ErrorIs(t, err, conversation.ErrNotDiscussionAuthor, "同名账号不是原作者")
}

// 讨论消息引用的工作项随消息落下（编号、类别与标题，由接口层对着任务核对后交来）；不带引用的
// 消息没有这个键；撤回时引用与提及一并去掉。
func TestDiscussionRefsStored(t *testing.T) {
	pool := dbtest.NewPgPool(t)
	ctx := t.Context()
	store := conversation.NewStore(pool)
	var author int64
	require.NoError(t, pool.QueryRow(ctx, `INSERT INTO account (username,password_hash) VALUES ('alice','') RETURNING id`).Scan(&author))
	const taskID = "546128f0-d2b5-4906-8e09-a3718acb8b32"
	dbtest.SeedTask(t, pool, taskID)
	linked, err := store.CreateConversation(ctx, "工作群", taskID)
	require.NoError(t, err)

	refs := []workgroup.Ref{
		{ID: "11111111-1111-4111-8111-111111111111", Kind: "action", Title: "导出订单"},
		{ID: "22222222-2222-4222-8222-222222222222", Kind: "result", Title: "导出接口未校验权限"},
	}
	msg, err := store.PostDiscussion(ctx, linked.ID, author, workgroup.Discussion{Content: "这一步的结论是怎么得到的", Refs: refs})
	require.NoError(t, err)
	var meta struct {
		Refs []workgroup.Ref `json:"refs"`
	}
	require.NoError(t, json.Unmarshal(msg.Metadata, &meta))
	require.Equal(t, refs, meta.Refs)

	plain, err := store.PostDiscussion(ctx, linked.ID, author, workgroup.Discussion{Content: "不带引用"})
	require.NoError(t, err)
	require.NotContains(t, string(plain.Metadata), `"refs"`)

	withdrawn, _, err := store.WithdrawDiscussion(ctx, linked.ID, author, msg.Seq)
	require.NoError(t, err)
	require.NotContains(t, string(withdrawn.Metadata), `"refs"`)
	require.NotContains(t, string(withdrawn.Metadata), "导出订单")
}
