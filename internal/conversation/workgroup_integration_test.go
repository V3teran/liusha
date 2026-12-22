//go:build integration

package conversation_test

import (
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/V3teran/liusha/internal/audit"
	"github.com/V3teran/liusha/internal/conversation"
	"github.com/V3teran/liusha/internal/dbtest"
)

func TestWorkgroupOwnership(t *testing.T) {
	ctx := t.Context()
	pool := dbtest.NewPgPoolBefore(t, 301)
	oldTask := uuid.NewString()
	dbtest.SeedTask(t, pool, oldTask)
	var oldID string
	if err := pool.QueryRow(ctx, `INSERT INTO conversation (task_id) VALUES ($1) RETURNING id`, oldTask).Scan(&oldID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO account (id,username,password_hash) VALUES (10,'admin','unused'), (20,'alice','unused')`); err != nil {
		t.Fatal(err)
	}
	dbtest.MigrateTo(t, pool, 301)
	s := conversation.NewStore(pool)
	old, err := s.Workgroup(ctx, oldID, 10)
	if err != nil || old.Owner != nil || old.CanManage {
		t.Fatalf("历史会话被认领: %+v, %v", old, err)
	}
	text := "新公告"
	if _, _, err := s.ChangeAnnouncement(ctx, oldID, 10, 0, &text); !errors.Is(err, conversation.ErrNotOwner) {
		t.Fatalf("历史会话应拒绝写入: %v", err)
	}
	// 迁移 301 的结论已经拿到；后面建会话走存储层，它的 SQL 按最新结构写（如 0305 加的场景列）。
	dbtest.MigrateUp(t, pool)
	autoTask := uuid.NewString()
	dbtest.SeedTask(t, pool, autoTask)
	auto, err := s.CreateConversation(ctx, "自动创建", autoTask)
	if err != nil {
		t.Fatal(err)
	}
	group, err := s.Workgroup(ctx, auto.ID, 10)
	if err != nil || group.Owner == nil || *group.Owner != "admin" || !group.CanManage {
		t.Fatalf("自动会话管理主体: %+v, %v", group, err)
	}
	conv, err := s.CreateConversation(audit.WithActor(ctx, "user:alice"), "普通会话", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Workgroup(ctx, conv.ID, 20); !errors.Is(err, conversation.ErrNotWorkgroup) {
		t.Fatalf("普通会话不应有工作群: %v", err)
	}
	if _, err := s.AnnouncementHistory(ctx, conv.ID); !errors.Is(err, conversation.ErrNotWorkgroup) {
		t.Fatalf("普通会话不应有公告历史: %v", err)
	}
	if _, _, err := s.ChangeAnnouncement(ctx, conv.ID, 20, 0, &text); !errors.Is(err, conversation.ErrNotWorkgroup) {
		t.Fatalf("普通会话不允许发公告: %v", err)
	}
	taskID := uuid.NewString()
	dbtest.SeedTask(t, pool, taskID)
	if err := s.LinkTask(ctx, conv.ID, taskID); err != nil {
		t.Fatal(err)
	}
	group, err = s.Workgroup(ctx, conv.ID, 10)
	if err != nil || group.Owner == nil || *group.Owner != "alice" || group.CanManage {
		t.Fatalf("关联后应保留创建人: %+v, %v", group, err)
	}
	if _, _, err := s.ChangeAnnouncement(ctx, conv.ID, 10, 0, &text); !errors.Is(err, conversation.ErrNotOwner) {
		t.Fatalf("非群主写入: %v", err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM account WHERE id=20; INSERT INTO account (id,username,password_hash) VALUES (30,'alice','unused')`); err != nil {
		t.Fatal(err)
	}
	group, err = s.Workgroup(ctx, conv.ID, 30)
	if err != nil || group.Owner != nil || group.CanManage {
		t.Fatalf("同名新账号继承管理权: %+v, %v", group, err)
	}
	dbtest.MigrateTo(t, pool, 300)
}

func TestWorkgroupAnnouncement(t *testing.T) {
	ctx := t.Context()
	pool := dbtest.NewPgPool(t)
	taskID := uuid.NewString()
	dbtest.SeedTask(t, pool, taskID)
	if _, err := pool.Exec(ctx, `INSERT INTO account (id,username,password_hash) VALUES (20,'alice','unused')`); err != nil {
		t.Fatal(err)
	}
	s := conversation.NewStore(pool)
	c, err := s.CreateConversation(audit.WithActor(ctx, "user:alice"), "", taskID)
	if err != nil {
		t.Fatal(err)
	}
	group, err := s.Workgroup(ctx, c.ID, 20)
	if err != nil || !group.CanManage || group.Announcement != nil || group.Version != 0 {
		t.Fatalf("初始群信息: %+v, %v", group, err)
	}
	const secret = "仅在公告中可见"
	text := secret
	results := make(chan error, 2)
	for range 2 {
		go func() {
			_, _, e := s.ChangeAnnouncement(ctx, c.ID, 20, 0, &text)
			results <- e
		}()
	}
	first, second := <-results, <-results
	if first != nil {
		first, second = second, first
	}
	if first != nil || !errors.Is(second, conversation.ErrAnnouncementConflict) {
		t.Fatalf("同版本并发写入必须只有一次成功: %v, %v", first, second)
	}
	if version, event, err := s.ChangeAnnouncement(ctx, c.ID, 20, 1, &text); err != nil || event != nil || version != 1 {
		t.Fatalf("未变化应无事件: %d, %v, %v", version, event, err)
	}
	text += "（修订）"
	if v, event, err := s.ChangeAnnouncement(ctx, c.ID, 20, 1, &text); err != nil || v != 2 || event == nil {
		t.Fatalf("修改: %d, %v, %v", v, event, err)
	}
	group, err = s.Workgroup(ctx, c.ID, 20)
	if err != nil || group.Announcement == nil || group.Announcement.Content != text || group.Version != 2 {
		t.Fatalf("修改后的公告: %+v, %v", group, err)
	}
	if _, _, err := s.ChangeAnnouncement(ctx, c.ID, 20, 1, nil); !errors.Is(err, conversation.ErrAnnouncementConflict) {
		t.Fatalf("不能用旧版本删除: %v", err)
	}
	if v, event, err := s.ChangeAnnouncement(ctx, c.ID, 20, 2, nil); err != nil || v != 3 || event == nil {
		t.Fatalf("删除: %d, %v, %v", v, event, err)
	}
	group, err = s.Workgroup(ctx, c.ID, 20)
	if err != nil || group.Version != 3 || group.Announcement != nil {
		t.Fatalf("删除后应保留版本: %+v, %v", group, err)
	}
	if _, _, err := s.ChangeAnnouncement(ctx, c.ID, 20, 0, &text); !errors.Is(err, conversation.ErrAnnouncementConflict) {
		t.Fatalf("删除后旧版本不能复活: %v", err)
	}
	history, err := s.AnnouncementHistory(ctx, c.ID)
	if err != nil || len(history) != 3 || !history[0].Deleted || history[0].Content != "" || history[1].Content != text || history[2].Content != secret {
		t.Fatalf("历史: %+v, %v", history, err)
	}
	messages, err := s.ListMessages(ctx, c.ID, 0, 10)
	if err != nil || len(messages) != 3 {
		t.Fatalf("时间线: %+v, %v", messages, err)
	}
	// 发布、更新、删除各是一句：时间线上的系统通知说的是实际发生的那一件
	notices := []string{"群公告已发布", "群公告已更新", "群公告已删除"}
	for i, msg := range messages {
		a := history[2-i]
		var meta map[string]any
		if a.Actor != "alice" || a.CreatedAt.IsZero() || a.Version != int64(i+1) || msg.Kind != conversation.KindEvent ||
			msg.Role != conversation.RoleAssistant || strings.Contains(msg.Content, secret) || json.Unmarshal(msg.Metadata, &meta) != nil ||
			len(meta) != 2 || meta["kind"] != "announcement" || meta["version"] != float64(a.Version) ||
			msg.Content != notices[i] {
			t.Fatalf("历史与事件不符: %+v, %+v", a, msg)
		}
	}
	if msgs, err := s.LatestMessages(ctx, c.ID, math.MaxInt64, 10); err != nil || len(msgs) != 0 {
		t.Fatalf("公告不得进入助手的会话记忆: %+v, %v", msgs, err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM conversation WHERE id=$1`, c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AnnouncementHistory(ctx, c.ID); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("会话已删除: %v", err)
	}
}

// 公告是分条的约定：一条一行落库，空行不算条、每条首尾的空白去掉。群主看到的、五个成员读到的与
// 历史版本里存的是同一份；只差空行与首尾空白的写法就是同一份公告，不产生新版本。
func TestAnnouncementItems(t *testing.T) {
	ctx := t.Context()
	pool := dbtest.NewPgPool(t)
	taskID := uuid.NewString()
	dbtest.SeedTask(t, pool, taskID)
	if _, err := pool.Exec(ctx, `INSERT INTO account (id,username,password_hash) VALUES (20,'alice','unused')`); err != nil {
		t.Fatal(err)
	}
	s := conversation.NewStore(pool)
	c, err := s.CreateConversation(audit.WithActor(ctx, "user:alice"), "", taskID)
	if err != nil {
		t.Fatal(err)
	}
	draft := "  所有公开报告使用中文。  \n\n\n不确定的内容明确标注。\r\n公开消息中不得出现敏感信息。\t\n"
	const want = "所有公开报告使用中文。\n不确定的内容明确标注。\n公开消息中不得出现敏感信息。"
	version, event, err := s.ChangeAnnouncement(ctx, c.ID, 20, 0, &draft)
	if err != nil || version != 1 || event == nil || event.Content != "群公告已发布" {
		t.Fatalf("发布分条公告: %d, %+v, %v", version, event, err)
	}
	group, err := s.Workgroup(ctx, c.ID, 20)
	if err != nil || group.Announcement == nil || group.Announcement.Content != want {
		t.Fatalf("落库的公告应是一条一行: %+v, %v", group.Announcement, err)
	}
	if current, ok, err := s.CurrentAnnouncement(ctx, c.ID); err != nil || !ok || current != want {
		t.Fatalf("成员读到的公告: %q, %v, %v", current, ok, err)
	}
	if v, event, err := s.ChangeAnnouncement(ctx, c.ID, 20, 1, &draft); err != nil || v != 1 || event != nil {
		t.Fatalf("只差空行与空白的公告是同一份，不应有新版本: %d, %v, %v", v, event, err)
	}
	history, err := s.AnnouncementHistory(ctx, c.ID)
	if err != nil || len(history) != 1 || history[0].Content != want {
		t.Fatalf("历史版本: %+v, %v", history, err)
	}
	owner, err := s.OwnerName(ctx, c.ID)
	if err != nil || owner != "alice" {
		t.Fatalf("群主的账号名: %q, %v", owner, err)
	}
	plain, err := s.CreateConversation(audit.WithActor(ctx, "user:alice"), "普通会话", "")
	if err != nil {
		t.Fatal(err)
	}
	if owner, err := s.OwnerName(ctx, plain.ID); err != nil || owner != "" {
		t.Fatalf("普通会话没有群主: %q, %v", owner, err)
	}
}
