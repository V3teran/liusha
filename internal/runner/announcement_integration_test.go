//go:build integration

package runner

import (
	"testing"

	"github.com/google/uuid"

	"github.com/V3teran/liusha/internal/audit"
	"github.com/V3teran/liusha/internal/conversation"
	"github.com/V3teran/liusha/internal/dbtest"
)

// 公告来源每次现取：群主改了公告，下一次组装系统提示词拿到的就是新的；公告删了、会话根本没有公告
// （甚至不存在）时给空串——四个智能体的系统提示词里也就没有这一块。
func TestAnnouncementSource_FollowsLatestAnnouncement(t *testing.T) {
	pool := dbtest.NewPgPool(t)
	ctx := t.Context()
	conversations := conversation.NewStore(pool)
	var owner int64
	if err := pool.QueryRow(ctx, `INSERT INTO account (username,password_hash) VALUES ('alice','') RETURNING id`).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	const taskID = "6c2f5d1e-9a3e-4c0a-9f57-2d1b6f4f8a13"
	dbtest.SeedTask(t, pool, taskID)
	group, err := conversations.CreateConversation(audit.WithActor(ctx, "user:alice"), "工作群", taskID)
	if err != nil {
		t.Fatal(err)
	}
	if err := conversations.LinkTask(ctx, group.ID, taskID); err != nil {
		t.Fatal(err)
	}

	h := &Handler{Conversations: conversations}
	current := func() string {
		t.Helper()
		got, err := h.announcementSource(group.ID)(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if current() != "" {
		t.Fatalf("还没发公告时不应有内容，得 %q", current())
	}
	first, second := "所有报告使用中文。", "所有报告使用英文。"
	for i, text := range []string{first, second} {
		if _, _, err := conversations.ChangeAnnouncement(ctx, group.ID, owner, int64(i), &text); err != nil {
			t.Fatal(err)
		}
		if got := current(); got != text {
			t.Fatalf("改完公告应立刻读到新的，得 %q", got)
		}
	}
	if _, _, err := conversations.ChangeAnnouncement(ctx, group.ID, owner, 2, nil); err != nil {
		t.Fatal(err)
	}
	if got := current(); got != "" {
		t.Fatalf("公告删除后不应再有内容，得 %q", got)
	}
	if got, err := h.announcementSource(uuid.NewString())(ctx); err != nil || got != "" {
		t.Fatalf("没有公告的会话给空串、不报错，得 %q %v", got, err)
	}
}
