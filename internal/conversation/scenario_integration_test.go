//go:build integration

package conversation_test

import (
	"testing"

	"github.com/V3teran/liusha/internal/conversation"
	"github.com/V3teran/liusha/internal/dbtest"
	"github.com/V3teran/liusha/internal/task"
)

// 场景跟着会话走：选过就记在会话上，空串（明确选了无场景）与 NULL（从没选过）分得开；同样的选择再记
// 一次不算改动，也不动会话的更新时间。绑定了任务的会话不接受改写——场景以任务建时的快照为准。
func TestSetScenario(t *testing.T) {
	ctx := t.Context()
	pool := dbtest.NewPgPool(t)
	s := conversation.NewStore(pool)
	c, err := s.CreateConversation(ctx, "", "")
	if err != nil {
		t.Fatal(err)
	}
	scenario := func(id string) *string {
		t.Helper()
		got, err := s.GetConversation(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return got.Scenario
	}
	if scenario(c.ID) != nil {
		t.Fatalf("新建的会话应是从没选过（NULL），实际 %q", *scenario(c.ID))
	}

	if _, err := pool.Exec(ctx, `UPDATE conversation SET updated_at = updated_at - interval '1 hour' WHERE id=$1`, c.ID); err != nil {
		t.Fatal(err)
	}
	var before string
	if err := pool.QueryRow(ctx, `SELECT updated_at::text FROM conversation WHERE id=$1`, c.ID).Scan(&before); err != nil {
		t.Fatal(err)
	}

	if changed, err := s.SetScenario(ctx, c.ID, ""); err != nil || !changed {
		t.Fatalf("第一次选无场景应记下: %v, %v", changed, err)
	}
	if got := scenario(c.ID); got == nil || *got != "" {
		t.Fatalf("明确选了无场景应存空串，与从没选过分得开，实际 %v", got)
	}
	if changed, err := s.SetScenario(ctx, c.ID, ""); err != nil || changed {
		t.Fatalf("同样的选择再记一次不算改动: %v, %v", changed, err)
	}
	if changed, err := s.SetScenario(ctx, c.ID, "ctf"); err != nil || !changed {
		t.Fatalf("换成别的场景应记下: %v, %v", changed, err)
	}
	if got := scenario(c.ID); got == nil || *got != "ctf" {
		t.Fatalf("应存场景 code，实际 %v", got)
	}
	var after string
	if err := pool.QueryRow(ctx, `SELECT updated_at::text FROM conversation WHERE id=$1`, c.ID).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("换场景不是新消息，不该动会话的更新时间：%s → %s", before, after)
	}

	tk, err := task.NewStore(pool).Create(ctx, task.NewParams{AssignmentID: dbtest.SeedAssignment(t, pool), Sandbox: "main", Goal: "测试目标"})
	if err != nil {
		t.Fatal(err)
	}
	bound, err := s.CreateConversation(ctx, "t", tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if changed, err := s.SetScenario(ctx, bound.ID, "ctf"); err != nil || changed {
		t.Fatalf("绑定了任务的会话不接受改写场景: %v, %v", changed, err)
	}
	if got := scenario(bound.ID); got != nil {
		t.Fatalf("绑定了任务的会话应仍是从没选过，实际 %q", *got)
	}
}
