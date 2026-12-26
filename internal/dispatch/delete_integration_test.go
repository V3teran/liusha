//go:build integration

package dispatch

import (
	"errors"
	"strings"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/V3teran/liusha/internal/conversation"
	"github.com/V3teran/liusha/internal/convstream"
	"github.com/V3teran/liusha/internal/dbtest"
	"github.com/V3teran/liusha/internal/httpapi"
	"github.com/V3teran/liusha/internal/task"
)

// 删会话的服务端把关：关联任务还在跑（active）拒删——防「删了会话、任务脱缰后台跑、
// UI 再停不掉」的孤儿；任务已结束才删得掉，返回被删的对话（行已经不在了，审计靠它
// 说清删的是哪一个）。
func TestDeleteConversation(t *testing.T) {
	ctx := t.Context()
	pool := dbtest.NewPgPool(t)
	tasks := task.NewStore(pool)
	conversations := conversation.NewStore(pool)
	svc := &Service{Tasks: tasks, Conversations: conversations}

	tk, err := tasks.Create(ctx, task.NewParams{AssignmentID: dbtest.SeedAssignment(t, pool), Sandbox: "main", Goal: "在跑的任务"})
	if err != nil {
		t.Fatal(err)
	}
	conv, err := conversations.CreateConversation(ctx, "在跑的任务", tk.ID)
	if err != nil {
		t.Fatal(err)
	}

	// 关联任务 active：拒删（handler 映射 409）。
	_, err = svc.DeleteConversation(ctx, conv.ID)
	if !errors.Is(err, httpapi.ErrConversationTaskActive) {
		t.Fatalf("任务在跑应拒删，得 %v", err)
	}

	// 任务结束：删得掉，返回被删的对话。
	if _, err := tasks.Abort(ctx, tk.ID, task.EndingStopped, "测试"); err != nil {
		t.Fatal(err)
	}
	deleted, err := svc.DeleteConversation(ctx, conv.ID)
	if err != nil {
		t.Fatalf("任务已结束应删得掉: %v", err)
	}
	if deleted.ID != conv.ID || deleted.Title != "在跑的任务" {
		t.Fatalf("应返回被删的对话，得 %+v", deleted)
	}
	if _, err := conversations.GetConversation(ctx, conv.ID); err == nil {
		t.Fatal("会话应已删除")
	}

	// 不存在的会话：原样报错（不落审计的口径由接口层守，这里只看转发）。
	if _, err := svc.DeleteConversation(ctx, "00000000-0000-0000-0000-000000000000"); err == nil {
		t.Fatal("不存在的会话应报错")
	}
}

// TaskStatusAdapter：行存在返回状态，行不存在（已级联删除）返回不存在。
func TestTaskStatusAdapter(t *testing.T) {
	ctx := t.Context()
	pool := dbtest.NewPgPool(t)
	tasks := task.NewStore(pool)
	a := TaskStatusAdapter{Tasks: tasks}

	tk, err := tasks.Create(ctx, task.NewParams{AssignmentID: dbtest.SeedAssignment(t, pool), Sandbox: "main", Goal: "状态查询"})
	if err != nil {
		t.Fatal(err)
	}
	status, ok := a.TaskStatus(ctx, tk.ID)
	if !ok || status != string(task.StatusActive) {
		t.Fatalf("应返回 active，得 (%q, %v)", status, ok)
	}

	if status, ok := a.TaskStatus(ctx, "00000000-0000-0000-0000-000000000000"); ok {
		t.Fatalf("行不存在应返回不存在，得 (%q, true)", status)
	}
}

// requirementFailed：要执行的消息没能写入任务时往时间线落提示，文案按失败原因分流——
// 停止让位（人的先后决定，不是故障）、目标超上限（指引精简）、其余原样交代原因。
func TestRequirementFailed(t *testing.T) {
	ctx := t.Context()
	pool := dbtest.NewPgPool(t)
	mr := miniredis.RunT(t)
	conversations := conversation.NewStore(pool)
	svc := &Service{Conversations: conversations,
		Publisher: convstream.NewPublisher(redis.NewClient(&redis.Options{Addr: mr.Addr()}))}
	conv, err := conversations.CreateConversation(ctx, "要求落空", "")
	if err != nil {
		t.Fatal(err)
	}

	svc.requirementFailed(ctx, conv.ID, errStoppedAfterMessage)
	svc.requirementFailed(ctx, conv.ID, errGoalTooLong)
	svc.requirementFailed(ctx, conv.ID, errors.New("别的原因"))

	msgs, err := conversations.ListMessages(ctx, conv.ID, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range msgs {
		if m.Content != "" {
			got = append(got, m.Content)
		}
	}
	if len(got) != 3 {
		t.Fatalf("应落三条提示，得 %v", got)
	}
	if !strings.Contains(got[0], "被停止") || !strings.Contains(got[0], "重新发送") {
		t.Fatalf("停止让位的提示应说明后果与出路，得 %q", got[0])
	}
	if !strings.Contains(got[1], "上限") || !strings.Contains(got[1], "精简") {
		t.Fatalf("超上限的提示应指引精简，得 %q", got[1])
	}
	if !strings.Contains(got[2], "别的原因") {
		t.Fatalf("其余失败应交代原因，得 %q", got[2])
	}
}
