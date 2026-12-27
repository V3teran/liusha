//go:build integration

package task

import (
	"context"
	"reflect"
	"testing"

	"github.com/V3teran/liusha/internal/assignment"
	"github.com/V3teran/liusha/internal/dbtest"
)

// task/assignment 是任务模块核心域：此前 -short 0%（真库语义只有 scheduler
// 集成测试间接覆盖）。本文件直测 store 的状态机与筛选口径——真库（testcontainers
// + 全量迁移）保证 SQL 与生产一致。

func newStores(t *testing.T) (*Store, *assignment.Store) {
	t.Helper()
	pool := dbtest.NewPgPool(t)
	return NewStore(pool), assignment.NewStore(pool)
}

// mkAssignment 建 1 个 assignment（batch 下发的固定前置）。
func mkAssignment(t *testing.T, s *assignment.Store, ctx context.Context) string {
	t.Helper()
	a, err := s.Create(ctx, assignment.NewParams{Source: assignment.SourceDirect, Title: "t"})
	if err != nil {
		t.Fatalf("create assignment: %v", err)
	}
	return a.ID
}

func TestCreateAndSummary(t *testing.T) {
	tasks, assignments := newStores(t)
	ctx := context.Background()

	asg := mkAssignment(t, assignments, ctx)
	for _, brief := range []string{"对 http://a.example.com 做存活探测", "对 http://b.example.com 做存活探测"} {
		if _, err := tasks.Create(ctx, NewParams{Sandbox: "main", AssignmentID: asg, Goal: brief}); err != nil {
			t.Fatalf("create task: %v", err)
		}
	}

	// 批内序号 1..N 与 total：GetSummary 的派生列（窗口函数曾在此回归）
	rows, err := tasks.ListFiltered(ctx, ListFilter{Limit: 10})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("应有 2 个 task, got %d", len(rows))
	}
	for _, r := range rows {
		if r.AssignmentID != asg {
			t.Errorf("assignment_id 派生列不符: %+v", r)
		}
		if r.AssignmentTotal != 2 {
			t.Errorf("assignment_total 应为 2: %+v", r)
		}
		if r.AssignmentIndex < 1 || r.AssignmentIndex > 2 {
			t.Errorf("assignment_index 应在 1..2: %+v", r)
		}
		if r.Source != "direct" {
			t.Errorf("source 派生应为 direct: %+v", r)
		}
	}

	// GetSummary 是详情板的数据源，列序与 scanSummary 17 目标一致——内联 SELECT
	// 曾漂移缺列（15 vs 17）打挂整个详情板，此断言钉住两查询同形状。
	first := rows[0]
	if _, err := tasks.MarkPaused(ctx, first.ID); err != nil {
		t.Fatalf("mark paused: %v", err)
	}
	got, err := tasks.GetSummary(ctx, first.ID)
	if err != nil {
		t.Fatalf("get summary: %v", err)
	}
	if !got.Paused {
		t.Errorf("paused 派生列应为 true: %+v", got)
	}
	if got.AssignmentTitle != "t" {
		t.Errorf("assignment_title 应取 assignment.title: %+v", got)
	}
	if got.AssignmentTotal != 2 || got.AssignmentIndex < 1 || got.AssignmentIndex > 2 {
		t.Errorf("批内序号/总数派生不符: %+v", got)
	}
	if got.ID != first.ID || got.Goal != first.Goal || got.Status != first.Status {
		t.Errorf("GetSummary 与 ListFiltered 本体字段不一致: %+v vs %+v", got, first)
	}
}

func TestStatusTransitions(t *testing.T) {
	tasks, assignments := newStores(t)
	ctx := context.Background()

	asg := mkAssignment(t, assignments, ctx)
	tk, err := tasks.Create(ctx, NewParams{Sandbox: "main", AssignmentID: asg, Goal: "对 http://c.example.com 做存活探测"})
	if err != nil {
		t.Fatal(err)
	}

	// active → completed
	if _, err := tasks.Finish(ctx, tk.ID, FinishParams{Ending: EndingBudget}); err != nil {
		t.Fatalf("complete: %v", err)
	}
	got, _ := tasks.GetByID(ctx, tk.ID)
	if got.Status != StatusCompleted {
		t.Fatalf("应 completed, got %s", got.Status)
	}

	// 终态护栏：completed 后 abort 应被拒（保持既有终态）
	if _, err := tasks.Abort(ctx, tk.ID, EndingStopped, "迟到的终止"); err == nil {
		t.Fatal("终态后 abort 应报错（CAS 守卫）")
	}
}

func TestListFilteredSearchAndSource(t *testing.T) {
	tasks, assignments := newStores(t)
	ctx := context.Background()

	asg := mkAssignment(t, assignments, ctx)
	if _, err := tasks.Create(ctx, NewParams{Sandbox: "main", AssignmentID: asg, Goal: "分析 10.0.0.1 的代理流量"}); err != nil {
		t.Fatal(err)
	}

	// search 命中目标
	rows, err := tasks.ListFiltered(ctx, ListFilter{Search: "10.0.0.1", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("search 应命中 1 条, got %d", len(rows))
	}

	// source 筛选（direct 批次）
	rows, err = tasks.ListFiltered(ctx, ListFilter{Source: "direct", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) == 0 {
		t.Fatal("direct 筛选不应为空")
	}

	// CountFiltered 与列表同口径
	n, err := tasks.CountFiltered(ctx, ListFilter{Search: "10.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("count 应为 1, got %d", n)
	}
}

// TestSummaryScheduleLink 验证：定时模板克隆的批次，任务摘要带回来源模板 id 与 cron
// （任务详情据此跳到模板管理）；列表与详情两条查询同口径。普通批次两列为空。
func TestSummaryScheduleLink(t *testing.T) {
	pool := dbtest.NewPgPool(t)
	tasks, assignments := NewStore(pool), assignment.NewStore(pool)
	ctx := context.Background()

	var scheduleID string
	if err := pool.QueryRow(ctx,
		`INSERT INTO cron_schedule (cron_expr, payload, title) VALUES ('0 4 * * *', '[]', 's') RETURNING id::text`,
	).Scan(&scheduleID); err != nil {
		t.Fatalf("建模板: %v", err)
	}
	asg, err := assignments.Create(ctx, assignment.NewParams{
		Source: assignment.SourceDirect, Title: "s", ScheduleID: &scheduleID,
	})
	if err != nil {
		t.Fatalf("建定时批次: %v", err)
	}
	scheduled, err := tasks.Create(ctx, NewParams{Sandbox: "main", AssignmentID: asg.ID, Goal: "b"})
	if err != nil {
		t.Fatalf("建任务: %v", err)
	}
	plain, err := tasks.Create(ctx, NewParams{Sandbox: "main", AssignmentID: mkAssignment(t, assignments, ctx), Goal: "p"})
	if err != nil {
		t.Fatalf("建普通任务: %v", err)
	}

	got, err := tasks.GetSummary(ctx, scheduled.ID)
	if err != nil {
		t.Fatalf("get summary: %v", err)
	}
	if got.ScheduleID != scheduleID || got.CronExpr != "0 4 * * *" {
		t.Fatalf("详情应带回模板 id 与 cron: %+v", got)
	}
	rows, err := tasks.ListFiltered(ctx, ListFilter{Limit: 10})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	for _, r := range rows {
		switch r.ID {
		case scheduled.ID:
			if r.ScheduleID != scheduleID {
				t.Errorf("列表应带回模板 id: %+v", r)
			}
		case plain.ID:
			if r.ScheduleID != "" || r.CronExpr != "" {
				t.Errorf("普通任务不应带模板信息: %+v", r)
			}
		}
	}
}

// 任务搜索匹配看得见的字段：目标或批次名（批次 ID 界面上不显示，不参与匹配）。
// 同一批次的任务显示同一个批次名（批次名写入时确定，不按行推导）。
func TestListFilteredSearchByBatchTitle(t *testing.T) {
	tasks, assignments := newStores(t)
	ctx := context.Background()
	asg, err := assignments.Create(ctx, assignment.NewParams{Source: assignment.SourceDirect, Title: "夜间复扫"})
	if err != nil {
		t.Fatal(err)
	}
	for _, goal := range []string{"扫描 http://a.test", "扫描 http://b.test"} {
		if _, err := tasks.Create(ctx, NewParams{Sandbox: "main", AssignmentID: asg.ID, Goal: goal}); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := tasks.ListFiltered(ctx, ListFilter{Search: "夜间", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("按批次名应命中该批次的 2 个任务，得 %d", len(rows))
	}
	for _, r := range rows {
		if r.AssignmentTitle != "夜间复扫" {
			t.Errorf("同一批次应显示同一个批次名，得 %q", r.AssignmentTitle)
		}
	}
	if n, err := tasks.CountFiltered(ctx, ListFilter{Search: asg.ID[:8]}); err != nil || n != 0 {
		t.Errorf("批次 ID 不参与匹配，得 %d（%v）", n, err)
	}
}

// 范围筛选（从其它页面跳来「只看这个任务 / 这个对话的任务」）：列表只剩这一个任务；批次内
// 序号与总数仍按整个批次计，不受筛选影响（筛掉兄弟任务后也不会显示成 [1/1]）。
func TestListFilteredScope(t *testing.T) {
	tasks, assignments := newStores(t)
	ctx := context.Background()
	asg := mkAssignment(t, assignments, ctx)
	first, err := tasks.Create(ctx, NewParams{Sandbox: "main", AssignmentID: asg, Goal: "扫描 http://a.test"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := tasks.Create(ctx, NewParams{Sandbox: "main", AssignmentID: asg, Goal: "扫描 http://b.test"})
	if err != nil {
		t.Fatal(err)
	}
	var conv string
	if err := tasks.pool.QueryRow(ctx, `INSERT INTO conversation (title, task_id) VALUES ('b', $1) RETURNING id`, second.ID).Scan(&conv); err != nil {
		t.Fatal(err)
	}
	if _, err := tasks.Finish(ctx, first.ID, FinishParams{Ending: EndingBudget}); err != nil {
		t.Fatal(err)
	}

	for _, c := range []struct {
		name   string
		filter ListFilter
		want   string
		index  int
	}{
		{"按任务", ListFilter{TaskID: second.ID}, second.ID, 2},
		{"按对话", ListFilter{ConversationID: conv}, second.ID, 2},
		{"按状态筛掉兄弟任务", ListFilter{Status: "completed"}, first.ID, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			rows, err := tasks.ListFiltered(ctx, c.filter)
			if err != nil {
				t.Fatal(err)
			}
			n, err := tasks.CountFiltered(ctx, c.filter)
			if err != nil {
				t.Fatal(err)
			}
			if len(rows) != 1 || n != 1 || rows[0].ID != c.want {
				t.Fatalf("应只剩任务 %s，得 %d 行（计数 %d）", c.want, len(rows), n)
			}
			if rows[0].AssignmentIndex != c.index || rows[0].AssignmentTotal != 2 {
				t.Errorf("批次序号应按整个批次计 [%d/2]，得 [%d/%d]", c.index, rows[0].AssignmentIndex, rows[0].AssignmentTotal)
			}
		})
	}
}

// 搜索词里的 % _ 按字面匹配：搜「user_id」不应命中「userXid」。
func TestListFilteredSearchIsLiteral(t *testing.T) {
	tasks, assignments := newStores(t)
	ctx := context.Background()
	asg := mkAssignment(t, assignments, ctx)
	for _, goal := range []string{"测试 user_id 参数", "测试 userXid 参数", "折扣 100% 的接口"} {
		if _, err := tasks.Create(ctx, NewParams{Sandbox: "main", AssignmentID: asg, Goal: goal}); err != nil {
			t.Fatal(err)
		}
	}
	for q, want := range map[string]int{"user_id": 1, "100%": 1, "测试": 2} {
		n, err := tasks.CountFiltered(ctx, ListFilter{Search: q})
		if err != nil {
			t.Fatal(err)
		}
		if n != want {
			t.Errorf("搜索 %q 命中 %d 条，期望 %d", q, n, want)
		}
	}
}

// 工作空间目录的显示名：批次取批次名，任务取目标；查不到的 ID 不出现。
func TestDirectoryLabels(t *testing.T) {
	tasks, assignments := newStores(t)
	ctx := context.Background()
	titled, err := assignments.Create(ctx, assignment.NewParams{Source: assignment.SourceDirect, Title: "夜间复扫"})
	if err != nil {
		t.Fatal(err)
	}
	first, err := tasks.Create(ctx, NewParams{Sandbox: "main", AssignmentID: titled.ID, Goal: "首个任务的目标"})
	if err != nil {
		t.Fatal(err)
	}
	const missing = "33333333-3333-4333-8333-333333333333"
	asgLabels, taskLabels, err := tasks.DirectoryLabels(ctx, []string{titled.ID, missing}, []string{first.ID, missing})
	if err != nil {
		t.Fatal(err)
	}
	if asgLabels[titled.ID] != "夜间复扫" {
		t.Errorf("批次显示名不符: %v", asgLabels)
	}
	if taskLabels[first.ID] != "首个任务的目标" {
		t.Errorf("任务显示名不符: %v", taskLabels)
	}
	if _, ok := asgLabels[missing]; ok {
		t.Error("查不到的 ID 不应出现")
	}
}

// 任务摘要的发现数按严重度分档（列表的发现列按档显示）；总数是各档之和，不另查一遍。
// 没有发现时是空表而不是 nil；列表行与详情板同一口径。
func TestSummaryFindingsBySeverity(t *testing.T) {
	pool := dbtest.NewPgPool(t)
	tasks, assignments := NewStore(pool), assignment.NewStore(pool)
	ctx := context.Background()
	asg := mkAssignment(t, assignments, ctx)
	withFindings, err := tasks.Create(ctx, NewParams{Sandbox: "main", AssignmentID: asg, Goal: "有发现的目标"})
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	bare, err := tasks.Create(ctx, NewParams{Sandbox: "main", AssignmentID: asg, Goal: "没有发现的目标"})
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	want := map[string]int{"critical": 1, "high": 2, "info": 3}
	for _, sev := range []string{"info", "critical", "high", "high", "info", "info"} {
		if _, err := pool.Exec(ctx, `INSERT INTO finding (task_id, severity, summary) VALUES ($1, $2, '测试发现')`, withFindings.ID, sev); err != nil {
			t.Fatalf("insert finding: %v", err)
		}
	}

	got, err := tasks.GetSummary(ctx, withFindings.ID)
	if err != nil {
		t.Fatalf("get summary: %v", err)
	}
	if !reflect.DeepEqual(got.FindingsBySeverity, want) {
		t.Errorf("发现按严重度分档不符：得 %v，期望 %v", got.FindingsBySeverity, want)
	}
	if got.FindingCount != 6 {
		t.Errorf("发现总数应是各档之和 6，得 %d", got.FindingCount)
	}

	none, err := tasks.GetSummary(ctx, bare.ID)
	if err != nil {
		t.Fatalf("get summary: %v", err)
	}
	if none.FindingsBySeverity == nil || len(none.FindingsBySeverity) != 0 {
		t.Errorf("没有发现时应为空表（不是 nil），得 %#v", none.FindingsBySeverity)
	}
	if none.FindingCount != 0 {
		t.Errorf("没有发现时总数应为 0，得 %d", none.FindingCount)
	}

	rows, err := tasks.ListFiltered(ctx, ListFilter{Limit: 10})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	seen := false
	for _, r := range rows {
		if r.ID != withFindings.ID {
			continue
		}
		seen = true
		if !reflect.DeepEqual(r.FindingsBySeverity, want) || r.FindingCount != 6 {
			t.Errorf("列表行与详情板的发现分档不一致：得 %v / %d", r.FindingsBySeverity, r.FindingCount)
		}
	}
	if !seen {
		t.Error("列表里应有带发现的那个任务")
	}
}
