//go:build integration

package conversation_test

import (
	"encoding/json"
	"math"
	"testing"

	"github.com/V3teran/liusha/internal/audit"
	"github.com/V3teran/liusha/internal/conversation"
	"github.com/V3teran/liusha/internal/dbtest"
	"github.com/V3teran/liusha/internal/framework/workgroup"
)

// 系统提示是事件，不是谁的发言：它不进助手的对话上文（不是助手说的话），进公开记录（群里的交代，
// 助手解释工作记录时要看得到），也不作回复对象。
func TestAppendNotice(t *testing.T) {
	ctx := t.Context()
	s := conversation.NewStore(dbtest.NewPgPool(t))
	c, err := s.CreateConversation(audit.WithActor(ctx, "user:alice"), "", "")
	if err != nil {
		t.Fatal(err)
	}
	const text = "（回答生成失败，请重试）"
	notice, err := s.AppendNotice(ctx, c.ID, text)
	if err != nil {
		t.Fatal(err)
	}
	var meta struct {
		Kind string `json:"kind"`
	}
	if notice.Kind != conversation.KindEvent || notice.Role != conversation.RoleAssistant ||
		json.Unmarshal(notice.Metadata, &meta) != nil || meta.Kind != conversation.KindNotice || notice.Content != text {
		t.Fatalf("系统提示: %+v, %+v", notice, meta)
	}
	if msgs, err := s.LatestMessages(ctx, c.ID, math.MaxInt64, 10); err != nil || len(msgs) != 0 {
		t.Fatalf("系统提示不是助手的发言，不进对话上文: %+v, %v", msgs, err)
	}
	record, more, err := s.LatestPublicRecord(ctx, c.ID, math.MaxInt64, 10)
	if err != nil || more || len(record) != 1 || record[0].Seq != notice.Seq || record[0].Content != text {
		t.Fatalf("系统提示应进公开记录: %+v, %v, %v", record, more, err)
	}
	seq := notice.Seq
	if _, err := s.PostDiscussion(ctx, c.ID, 10, workgroup.Discussion{Content: "回复这条提示", Mentions: []string{}, ReplyTo: &seq}); err == nil {
		t.Fatal("系统提示不作回复对象")
	}
}
