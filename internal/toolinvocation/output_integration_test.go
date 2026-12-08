//go:build integration

package toolinvocation

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/V3teran/liusha/internal/dbtest"
)

// countOutputs 数 tool_output 里有几份内容。
func countOutputs(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), "SELECT count(*) FROM tool_output").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// 同样的输出只存一份：一个长网页读了几段，每次调用留下的整页是同一份内容；别的任务取回同一页也指向
// 它。每次调用照旧读得到完整输出，清单里的字数照旧。
func TestAppendStoresIdenticalOutputOncePostgres(t *testing.T) {
	if testing.Short() {
		t.Skip("跳过集成测试")
	}
	ctx := context.Background()
	pool := dbtest.NewPgPool(t)
	defer pool.Close()
	store := NewStore(pool)
	taskID, runID := seedRun(t, pool)
	otherTask, otherRun := seedRun(t, pool)

	page := strings.Repeat("同一个网页的正文。\n", 3000)
	var ids []int64
	for _, inv := range []Invocation{
		{AgentRunID: runID, TaskID: taskID, Role: "executor", ToolName: "web_fetch", Args: []byte(`{"url":"https://a.example/x","query":"affected"}`), Output: page},
		{AgentRunID: runID, TaskID: taskID, Role: "executor", ToolName: "web_fetch", Args: []byte(`{"url":"https://a.example/x","offset":100}`), Output: page},
		{AgentRunID: runID, TaskID: taskID, Role: "evaluator", ToolName: "web_fetch", Args: []byte(`{"url":"https://a.example/x","offset":900}`), Output: page},
		{AgentRunID: otherRun, TaskID: otherTask, Role: "executor", ToolName: "web_fetch", Args: []byte(`{"url":"https://a.example/x"}`), Output: page},
		{AgentRunID: runID, TaskID: taskID, Role: "executor", ToolName: "command_run", Output: "另一份输出"},
	} {
		id, err := store.Append(ctx, inv)
		if err != nil {
			t.Fatalf("写入: %v", err)
		}
		ids = append(ids, id)
	}

	if n := countOutputs(t, pool); n != 2 {
		t.Fatalf("5 次调用只有 2 份不同的输出，应存 2 份，得 %d", n)
	}
	for _, id := range ids[:3] {
		got, err := store.Read(ctx, all(taskID), id, 0, 0)
		if err != nil || got.Text != page || got.Total != len([]rune(page)) {
			t.Fatalf("调用 %d 应读回完整的整页：%d 字 err=%v", id, got.Total, err)
		}
	}
	if got, err := store.Read(ctx, all(otherTask), ids[3], 0, 0); err != nil || got.Text != page {
		t.Fatalf("别的任务的调用照样读得到自己的那一份： err=%v", err)
	}
	listed, err := store.List(ctx, all(taskID), ListFilter{Tool: "web_fetch"}, 0)
	if err != nil || len(listed) != 3 {
		t.Fatalf("清单： %+v err=%v", listed, err)
	}
	for _, s := range listed {
		if s.OutputChars != len([]rune(page)) {
			t.Fatalf("清单里的字数应是整页的字数： %+v", s)
		}
	}
	if found, err := store.Search(ctx, all(taskID), ids[1], "网页", 1, 10); err != nil || len(found.Hits) != 1 || !found.More {
		t.Fatalf("在共享的那一份里找词： %+v err=%v", found, err)
	}
}

// 清理只删没人引用的输出：调用记录到期删掉之后，只属于它们的输出跟着清掉；还被别的调用引用的留着、
// 照样读得到。
func TestDeleteOrphanOutputsPostgres(t *testing.T) {
	if testing.Short() {
		t.Skip("跳过集成测试")
	}
	ctx := context.Background()
	pool := dbtest.NewPgPool(t)
	defer pool.Close()
	store := NewStore(pool)
	taskID, runID := seedRun(t, pool)

	appendAt := func(output string, at time.Time) int64 {
		t.Helper()
		id, err := store.Append(ctx, Invocation{AgentRunID: runID, TaskID: taskID, ToolName: "web_fetch", Output: output})
		if err != nil {
			t.Fatalf("写入: %v", err)
		}
		if _, err := pool.Exec(ctx, "UPDATE tool_invocation SET created_at=$1 WHERE id=$2", at, id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	old := time.Now().Add(-48 * time.Hour)
	appendAt("只有旧调用引用的", old)
	appendAt("新旧都引用的", old)
	kept := appendAt("新旧都引用的", time.Now())

	if n, err := store.DeleteOrphanOutputs(ctx); err != nil || n != 0 {
		t.Fatalf("都有人引用时不该删： n=%d err=%v", n, err)
	}
	if n, err := store.DeleteOlderThan(ctx, time.Now().Add(-24*time.Hour)); err != nil || n != 2 {
		t.Fatalf("应删掉 2 条到期调用： n=%d err=%v", n, err)
	}
	if n, err := store.DeleteOrphanOutputs(ctx); err != nil || n != 1 {
		t.Fatalf("应只删 1 份没人引用的输出： n=%d err=%v", n, err)
	}
	if n := countOutputs(t, pool); n != 1 {
		t.Fatalf("应剩 1 份，得 %d", n)
	}
	if got, err := store.Read(ctx, all(taskID), kept, 0, 0); err != nil || got.Text != "新旧都引用的" {
		t.Fatalf("还被引用的输出应照样读得到： %+v err=%v", got, err)
	}

	// 任务被删除时调用记录级联删除，它们的输出同样由清理收掉
	if _, err := pool.Exec(ctx, "DELETE FROM task WHERE id=$1::uuid", taskID); err != nil {
		t.Fatal(err)
	}
	if n, err := store.DeleteOrphanOutputs(ctx); err != nil || n != 1 || countOutputs(t, pool) != 0 {
		t.Fatalf("任务删除后它的输出应被清掉： n=%d err=%v", n, err)
	}
}

// 写入与清理并发：一份没人引用的输出，清理正要删它时恰好有一次调用要引用同样的内容。谁先谁后都
// 不能让写入失败，写进来的调用都读得到完整输出，清理也不出错。
func TestAppendRacesOrphanCleanupPostgres(t *testing.T) {
	if testing.Short() {
		t.Skip("跳过集成测试")
	}
	ctx := context.Background()
	pool := dbtest.NewPgPool(t)
	defer pool.Close()
	store := NewStore(pool)
	taskID, runID := seedRun(t, pool)

	for round := range 40 {
		content := "第 " + uuid.NewString() + " 份"
		// 先留下一份没人引用的输出
		id, err := store.Append(ctx, Invocation{AgentRunID: runID, TaskID: taskID, ToolName: "web_fetch", Output: content})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, "DELETE FROM tool_invocation WHERE id=$1", id); err != nil {
			t.Fatal(err)
		}

		var (
			wg       sync.WaitGroup
			appended = make([]int64, 4)
			appErr   = make([]error, 4)
			gcErr    error
		)
		wg.Add(len(appended) + 1)
		go func() {
			defer wg.Done()
			_, gcErr = store.DeleteOrphanOutputs(ctx)
		}()
		for i := range appended {
			go func() {
				defer wg.Done()
				appended[i], appErr[i] = store.Append(ctx, Invocation{AgentRunID: runID, TaskID: taskID, ToolName: "web_fetch", Output: content})
			}()
		}
		wg.Wait()

		if gcErr != nil {
			t.Fatalf("第 %d 轮：清理不该出错： %v", round, gcErr)
		}
		for i, id := range appended {
			if appErr[i] != nil {
				t.Fatalf("第 %d 轮：写入不该失败： %v", round, appErr[i])
			}
			if got, err := store.Read(ctx, all(taskID), id, 0, 0); err != nil || got.Text != content {
				t.Fatalf("第 %d 轮：写进来的调用应读得到完整输出： %+v err=%v", round, got, err)
			}
		}
	}
}

// 迁移：已有的输出搬进 tool_output，同样的内容合成一份；每条调用读回的仍是它自己的输出，截断标记与
// 字数照旧。
func TestMigrationMovesOutputsIntoToolOutputPostgres(t *testing.T) {
	if testing.Short() {
		t.Skip("跳过集成测试")
	}
	ctx := context.Background()
	pool := dbtest.NewPgPoolBefore(t, 282)
	taskID := uuid.NewString()
	dbtest.SeedTask(t, pool, taskID)
	var runID string
	if err := pool.QueryRow(ctx, "INSERT INTO agent_run (task_id) VALUES ($1::uuid) RETURNING id", taskID).Scan(&runID); err != nil {
		t.Fatalf("seed agent_run: %v", err)
	}
	page := strings.Repeat("整页正文", 500)
	if _, err := pool.Exec(ctx, `INSERT INTO tool_invocation (agent_run_id, task_id, tool_name, output_size, output, output_truncated_bytes)
		VALUES ($1::uuid, $2::uuid, 'web_fetch', 6000, $3, 0), ($1::uuid, $2::uuid, 'web_fetch', 6000, $3, 0),
		       ($1::uuid, $2::uuid, 'command_run', 9000, '被截断的开头', 8000), ($1::uuid, $2::uuid, 'command_run', 0, '', 0)`,
		runID, taskID, page); err != nil {
		t.Fatalf("seed 旧版输出: %v", err)
	}

	dbtest.MigrateTo(t, pool, 282)
	store := NewStore(pool)

	if n := countOutputs(t, pool); n != 3 {
		t.Fatalf("4 条调用 3 份不同的输出，应合成 3 份，得 %d", n)
	}
	listed, err := store.List(ctx, all(taskID), ListFilter{}, 0)
	if err != nil || len(listed) != 4 {
		t.Fatalf("清单应得 4 条： %+v err=%v", listed, err)
	}
	pages := 0
	for _, s := range listed {
		got, err := store.Read(ctx, all(taskID), s.ID, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		if s.OutputChars != got.Total {
			t.Errorf("清单的字数与读回的不符： %+v %+v", s, got)
		}
		switch got.Text {
		case page:
			pages++
		case "被截断的开头":
			if !got.Truncated {
				t.Errorf("截断标记应随调用留着")
			}
		case "":
		default:
			t.Errorf("迁移改写了内容： %q", got.Text)
		}
	}
	if pages != 2 {
		t.Fatalf("两次取页都应读回整页，得 %d", pages)
	}
	// 迁移之后写入的同一页指向已有的那一份
	if _, err := store.Append(ctx, Invocation{AgentRunID: runID, TaskID: taskID, ToolName: "web_fetch", Output: page}); err != nil {
		t.Fatal(err)
	}
	if n := countOutputs(t, pool); n != 3 {
		t.Fatalf("迁移后写入同样的内容不该多存一份，得 %d", n)
	}
}
