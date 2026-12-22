//go:build integration

package dispatch

import (
	"context"
	"testing"

	"github.com/V3teran/liusha/internal/conversation"
	fwllm "github.com/V3teran/liusha/internal/framework/llm"
)

// 对话上文按序号截在当前消息之前，不按正文排除：带可内联附件时交给回答的是拼接后的文本，
// 与落库正文不同，按正文匹配排除不掉，当前消息会在上文与本轮各出现一次；同一对话接连发出
// 两条正文相同的消息时，按正文匹配会把后一条当成前一条的「当前消息」剔掉；异步回答读上文
// 时，本轮之后到达的消息也不该混进来。
func TestHistory_CutsAtCurrentMessageSeq(t *testing.T) {
	r, _ := newTestScheduler(t)
	s := r.Dispatcher
	ctx := context.Background()
	c, err := s.Conversations.CreateConversation(ctx, "t", "")
	if err != nil {
		t.Fatal(err)
	}
	add := func(role conversation.Role, content string) int64 {
		t.Helper()
		m, err := s.Conversations.AppendMessage(ctx, c.ID, role, conversation.KindMessage, content, nil)
		if err != nil {
			t.Fatal(err)
		}
		return m.Seq
	}
	add(conversation.RoleUser, "你好")
	add(conversation.RoleAssistant, "你好，有什么可以帮你")
	first := add(conversation.RoleUser, "同一句话")
	second := add(conversation.RoleUser, "同一句话")
	add(conversation.RoleUser, "本轮之后才到的消息")

	contents := func(msgs []fwllm.Message) []string {
		out := make([]string, len(msgs))
		for i, m := range msgs {
			out[i] = m.Content
		}
		return out
	}

	got, err := s.History(ctx, c.ID, second)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"你好", "你好，有什么可以帮你", "同一句话"}
	if g := contents(got); len(g) != len(want) || g[0] != want[0] || g[1] != want[1] || g[2] != want[2] {
		t.Fatalf("第二条的上文应含第一条同文消息、不含自己与之后的消息，得 %q", g)
	}

	got, err = s.History(ctx, c.ID, first)
	if err != nil {
		t.Fatal(err)
	}
	if g := contents(got); len(g) != 2 {
		t.Fatalf("第一条的上文只有它之前的两条，得 %q", g)
	}
}

// 失败提示用自己的时限落库：异步分支耗尽了预算才失败（分类或回答超时），提示若沿用那个已经
// 到期的 ctx 就写不进去——用户只看到自己发出的消息，不知道该重试。它是系统的事件，不是助手的回答。
func TestPublishNotice_SurvivesExpiredContext(t *testing.T) {
	r, _ := newTestScheduler(t)
	s := r.Dispatcher
	c, err := s.Conversations.CreateConversation(context.Background(), "t", "")
	if err != nil {
		t.Fatal(err)
	}
	expired, cancel := context.WithCancel(context.Background())
	cancel()
	s.publishNotice(expired, c.ID, "（回答生成失败，请重试）")

	msgs, err := s.Conversations.ListMessages(context.Background(), c.ID, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || msgs[0].Content != "（回答生成失败，请重试）" {
		t.Fatalf("失败提示应已落库，得 %+v", msgs)
	}
	if msgs[0].Kind != conversation.KindEvent || metaOf(t, msgs[0])["kind"] != conversation.KindNotice {
		t.Fatalf("提示应是系统的事件，不挂在助手名下: %+v", msgs[0])
	}
}
