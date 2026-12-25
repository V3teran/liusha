//go:build integration

package task

import (
	"context"
	"testing"

	"github.com/V3teran/liusha/internal/dbtest"
)

// 新任务钉到负载最轻的那台沙盒：按沙盒数进行中的任务，最少的那台胜出，相同时按名字。
// 已结束的任务不占负载（任务的文件与进程随任务结束释放，只有进行中的任务真在用沙盒）。
func TestPickSandbox_LeastLoaded(t *testing.T) {
	s := NewStore(dbtest.NewPgPool(t))
	ctx := context.Background()
	asg := dbtest.SeedAssignment(t, s.pool)
	pool := []string{"a", "b", "c"}

	pick := func() string {
		t.Helper()
		name, err := s.PickSandbox(ctx, pool)
		if err != nil {
			t.Fatal(err)
		}
		return name
	}
	create := func(sandbox, goal string) Task {
		t.Helper()
		tk, err := s.Create(ctx, NewParams{AssignmentID: asg, Sandbox: sandbox, Goal: goal})
		if err != nil {
			t.Fatal(err)
		}
		return tk
	}

	// 三台都空时按名字取第一台
	if got := pick(); got != "a" {
		t.Fatalf("都空时应取名字最小的 a，得 %s", got)
	}

	// a 上有两个进行中的任务、b 上一个：取 c
	create("a", "扫描 http://a1.test")
	create("a", "扫描 http://a2.test")
	create("b", "扫描 http://b1.test")
	if got := pick(); got != "c" {
		t.Fatalf("负载最轻的是空的 c，得 %s", got)
	}

	// c 上也放一个：a(2) / b(1) / c(1) → 在 b、c 之间按名字取 b
	create("c", "扫描 http://c1.test")
	if got := pick(); got != "b" {
		t.Fatalf("b、c 同样轻时按名字取 b，得 %s", got)
	}

	// 结束的任务不占负载：把 a 上的两个收掉，最轻的就是 a
	rows, err := s.pool.Query(ctx, `SELECT id FROM task WHERE sandbox='a' AND status='active'`)
	if err != nil {
		t.Fatal(err)
	}
	var done []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		done = append(done, id)
	}
	rows.Close()
	if len(done) != 2 {
		t.Fatalf("a 上应有两个进行中的任务，得 %d", len(done))
	}
	for _, id := range done {
		if _, err := s.Finish(ctx, id, FinishParams{Ending: EndingBudget}); err != nil {
			t.Fatal(err)
		}
	}
	if got := pick(); got != "a" {
		t.Fatalf("结束的任务不占负载，a 现在是空的，得 %s", got)
	}

	// 池为空（配置里一台都没有）时明确报错，不建出一个不属于任何沙盒的任务
	if _, err := s.PickSandbox(ctx, nil); err == nil {
		t.Fatal("池为空应报错")
	}
}

// 任务行的 sandbox 建立时写入、此后不变；库约束只收配置里那种形态的名字（小写、数字、连字符，
// 至多 32 字符）——名字会被拼进路径与日志，不能带任意字符。
func TestTaskSandbox_StoredAndConstrained(t *testing.T) {
	s := NewStore(dbtest.NewPgPool(t))
	ctx := context.Background()
	asg := dbtest.SeedAssignment(t, s.pool)

	tk, err := s.Create(ctx, NewParams{AssignmentID: asg, Sandbox: "edge-2", Goal: "扫描 http://a.test"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.GetByID(ctx, tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Sandbox != "edge-2" {
		t.Fatalf("任务行应记下所属沙盒，得 %q", got.Sandbox)
	}

	if _, err := s.Create(ctx, NewParams{AssignmentID: asg, Sandbox: "BAD NAME", Goal: "扫描 http://b.test"}); err == nil {
		t.Fatal("非法沙盒名应被库约束拒绝")
	}
	if _, err := s.Create(ctx, NewParams{AssignmentID: asg, Goal: "扫描 http://c.test"}); err == nil {
		t.Fatal("缺沙盒应拒绝（任务必须钉在某一台上）")
	}
}
