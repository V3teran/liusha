//go:build integration

package conversation_test

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/conversation"
	"github.com/V3teran/liusha/internal/dbtest"
	"github.com/V3teran/liusha/internal/framework/workgroup"
)

// 成员的公开发言与人的讨论消息同一种（kind=discussion），作者由调用方给出；求答多带一个等回应的
// 状态，回应是对它的回复。
func TestSpeechAndAsks(t *testing.T) {
	pool := dbtest.NewPgPool(t)
	ctx := t.Context()
	store := conversation.NewStore(pool)
	conv, err := store.CreateConversation(ctx, "工作群", "")
	require.NoError(t, err)

	speech, err := store.PostSpeech(ctx, conv.ID, conversation.Speech{
		AgentName: "executor", Content: "登录页有验证码，字典跑不动。", Mentions: []string{"planner"},
	})
	require.NoError(t, err)
	assert.Equal(t, conversation.RoleAssistant, speech.Role)
	assert.Equal(t, conversation.KindEvent, speech.Kind)
	var meta map[string]any
	require.NoError(t, json.Unmarshal(speech.Metadata, &meta))
	assert.Equal(t, map[string]any{"kind": "discussion", "agent_name": "executor", "mentions": []any{"planner"}}, meta)

	quiet, err := store.PostSpeech(ctx, conv.ID, conversation.Speech{AgentName: "monitor", Content: "没有点名"})
	require.NoError(t, err)
	meta = nil
	require.NoError(t, json.Unmarshal(quiet.Metadata, &meta))
	assert.Equal(t, map[string]any{"kind": "discussion", "agent_name": "monitor"}, meta, "没有点名就不出现这个键")

	_, err = store.PostSpeech(ctx, conv.ID, conversation.Speech{AgentName: "executor"})
	assert.ErrorContains(t, err, "作者与正文不能为空")
	_, err = store.PostSpeech(ctx, conv.ID, conversation.Speech{Content: "没有作者"})
	assert.ErrorContains(t, err, "作者与正文不能为空")

	// 求答：落下时在等回应
	ask, err := store.PostSpeech(ctx, conv.ID, conversation.Speech{
		AgentName: "executor", Content: "换不换入口？", Mentions: []string{"planner"}, Ask: true,
	})
	require.NoError(t, err)
	meta = nil
	require.NoError(t, json.Unmarshal(ask.Metadata, &meta))
	assert.Equal(t, map[string]any{"state": conversation.AskWaiting}, meta["ask"])

	waiting := func(seq int64) bool {
		t.Helper()
		got, err := store.AskWaiting(ctx, conv.ID, seq)
		require.NoError(t, err)
		return got
	}
	assert.True(t, waiting(ask.Seq))
	assert.False(t, waiting(speech.Seq), "普通发言不是求答")
	assert.False(t, waiting(ask.Seq+100), "不存在的消息")

	// 回应：群主的讨论回复（撤回的不算）与工作成员的回应轮，按先后；别人的话题不算
	var author int64
	require.NoError(t, pool.QueryRow(ctx, `INSERT INTO account (username,password_hash) VALUES ('owner','') RETURNING id`).Scan(&author))
	ownerReply, err := store.PostDiscussion(ctx, conv.ID, author, workgroup.Discussion{Content: "先跳过验证码", ReplyTo: &ask.Seq})
	require.NoError(t, err)
	round := func(replyTo int64, member, text string) conversation.Message {
		t.Helper()
		raw, err := json.Marshal(map[string]any{"kind": "reasoning", "agent_name": member, "reply_to": replyTo, "text": text})
		require.NoError(t, err)
		m, err := store.AppendMessage(ctx, conv.ID, conversation.RoleAssistant, conversation.KindEvent, text, raw)
		require.NoError(t, err)
		return m
	}
	planner := round(ask.Seq, "planner", "同意，先看找回密码页")
	evaluator := round(speech.Seq, "evaluator", "这是对另一条的回应")
	other, err := store.PostDiscussion(ctx, conv.ID, author, workgroup.Discussion{Content: "这是对另一条的回复", ReplyTo: &speech.Seq})
	require.NoError(t, err)
	_, err = store.AppendMessage(ctx, conv.ID, conversation.RoleAssistant, conversation.KindMessage, "助手的回答",
		json.RawMessage(`{"reply_to":7}`))
	require.NoError(t, err)
	withdrawn, err := store.PostDiscussion(ctx, conv.ID, author, workgroup.Discussion{Content: "要撤回的回复", ReplyTo: &ask.Seq})
	require.NoError(t, err)
	_, _, err = store.WithdrawDiscussion(ctx, conv.ID, author, withdrawn.Seq)
	require.NoError(t, err)

	replies, err := store.Replies(ctx, conv.ID, ask.Seq)
	require.NoError(t, err)
	require.Len(t, replies, 2)
	assert.Equal(t, ownerReply.Seq, replies[0].Seq)
	assert.Equal(t, "先跳过验证码", replies[0].Content)
	assert.Equal(t, planner.Seq, replies[1].Seq)
	replies, err = store.Replies(ctx, conv.ID, speech.Seq)
	require.NoError(t, err)
	require.Len(t, replies, 2, "评估者的回应轮与群主的回复，按先后；助手的回答不算对成员发言的回应")
	assert.Equal(t, []int64{evaluator.Seq, other.Seq}, []int64{replies[0].Seq, replies[1].Seq})

	// 结束求答：只有还在等的能被结束，结束一次之后不再改
	closed, ok, err := store.CloseAsk(ctx, conv.ID, ask.Seq, conversation.AskAnswered)
	require.NoError(t, err)
	require.True(t, ok)
	meta = nil
	require.NoError(t, json.Unmarshal(closed.Metadata, &meta))
	askMeta := meta["ask"].(map[string]any)
	assert.Equal(t, conversation.AskClosed, askMeta["state"])
	assert.Equal(t, conversation.AskAnswered, askMeta["outcome"])
	assert.NotEmpty(t, askMeta["closed_at"])
	assert.Equal(t, "executor", meta["agent_name"], "结束求答不动发言本身")
	assert.False(t, waiting(ask.Seq))
	_, ok, err = store.CloseAsk(ctx, conv.ID, ask.Seq, conversation.AskUnanswered)
	require.NoError(t, err)
	assert.False(t, ok)
	_, ok, err = store.CloseAsk(ctx, conv.ID, speech.Seq, conversation.AskAnswered)
	require.NoError(t, err)
	assert.False(t, ok, "普通发言没有求答可结束")

	// 按序号取一条消息
	got, err := store.GetMessage(ctx, conv.ID, ask.Seq)
	require.NoError(t, err)
	assert.Equal(t, closed.Metadata, got.Metadata)
	_, err = store.GetMessage(ctx, conv.ID, ask.Seq+100)
	assert.True(t, errors.Is(err, pgx.ErrNoRows))
}
