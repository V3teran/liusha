//go:build integration

package toolinvocation

import (
	"context"
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/V3teran/liusha/internal/dbtest"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/core"
)

// seedRun 落一个真实任务与一轮运行：tool_invocation 的两个 uuid 列都是外键。返回任务 ID 与 run ID。
func seedRun(t *testing.T, pool *pgxpool.Pool) (string, string) {
	t.Helper()
	ctx := context.Background()
	taskID := uuid.NewString()
	dbtest.SeedTask(t, pool, taskID)
	var runID string
	if err := pool.QueryRow(ctx, "INSERT INTO agent_run (task_id) VALUES ($1::uuid) RETURNING id", taskID).Scan(&runID); err != nil {
		t.Fatalf("seed agent_run: %v", err)
	}
	return taskID, runID
}

// seedAction 在任务的探索图上建一个动作（经探索图的正式写入），返回它的 ID。
func seedAction(t *testing.T, pool *pgxpool.Pool, taskID string) string {
	t.Helper()
	open := explorationgraph.StateOpen
	id := uuid.NewString()
	if _, err := explorationgraph.NewStore(pool).CreateNode(context.Background(), explorationgraph.Node{
		ID: id, TaskID: taskID, Kind: core.KindAction, State: &open, SourceType: explorationgraph.SourcePlanner,
		Content: []byte(`{"instruction":"读一页资料"}`), CreatedAt: time.Now(),
	}); err != nil {
		t.Fatalf("seed action: %v", err)
	}
	return id
}

// all 是一个任务里不限工具的读取范围。
func all(taskID string) Scope { return Scope{TaskID: taskID} }

// 完整输出一字不差地留下：超过旧预览上限（4 KB）的输出，按编号读回来就是全文——此前只存预览，
// 智能体没有办法读到别人已经取回的内容。
func TestAppendKeepsFullOutputPostgres(t *testing.T) {
	if testing.Short() {
		t.Skip("跳过集成测试")
	}
	ctx := context.Background()
	pool := dbtest.NewPgPool(t)
	defer pool.Close()
	store := NewStore(pool)
	taskID, runID := seedRun(t, pool)

	body := strings.Repeat("取回的网页正文。\n", 2000) // 约 56 KB
	id, err := store.Append(ctx, Invocation{AgentRunID: runID, TaskID: taskID, Role: "executor",
		ToolName: "web_fetch", Args: []byte(`{"url":"https://a.example/x"}`), OutputSize: len(body), Output: body})
	if err != nil {
		t.Fatalf("写入: %v", err)
	}

	got, err := store.Read(ctx, all(taskID), id, 0, 0)
	if err != nil {
		t.Fatalf("按编号读: %v", err)
	}
	if got.Text != body {
		t.Fatalf("应读回完整输出：得 %d 字节，期望 %d 字节", len(got.Text), len(body))
	}
	if got.Tool != "web_fetch" || got.ArgsBrief != "https://a.example/x" || got.Total != len([]rune(body)) || got.Truncated {
		t.Fatalf("读回的元数据不符： %+v", got)
	}

	var truncated int64
	var action *string
	if err := pool.QueryRow(ctx, "SELECT output_truncated_bytes, action_id::text FROM tool_invocation WHERE id=$1", id).Scan(&truncated, &action); err != nil {
		t.Fatal(err)
	}
	if truncated != 0 || action != nil {
		t.Fatalf("没超过留存上限的不该标截断、不在动作里的调用没有动作归属：truncated=%d action=%v", truncated, action)
	}
}

// 回应轮（工作成员被群里点名之后公开回应）不是一轮运行：调用记录不带运行也照样落库、照样读得到。
func TestAppendWithoutRunPostgres(t *testing.T) {
	if testing.Short() {
		t.Skip("跳过集成测试")
	}
	ctx := context.Background()
	pool := dbtest.NewPgPool(t)
	defer pool.Close()
	store := NewStore(pool)
	taskID := uuid.NewString()
	dbtest.SeedTask(t, pool, taskID)

	id, err := store.Append(ctx, Invocation{TaskID: taskID, Role: "planner",
		ToolName: "progress_evaluate", Args: []byte(`{}`), OutputSize: len("已完成 1/5"), Output: "已完成 1/5"})
	if err != nil {
		t.Fatalf("不带运行的调用写不进去: %v", err)
	}
	var runID *string
	if err := pool.QueryRow(ctx, "SELECT agent_run_id::text FROM tool_invocation WHERE id=$1", id).Scan(&runID); err != nil {
		t.Fatal(err)
	}
	if runID != nil {
		t.Fatalf("不带运行的调用不该挂上运行，得 %s", *runID)
	}
	got, err := store.Read(ctx, all(taskID), id, 0, 0)
	if err != nil || got.Text != "已完成 1/5" {
		t.Fatalf("不带运行的调用同样读得到： %+v %v", got, err)
	}
}

// 按编号读一段：offset 与 limit 按字符计；越界、不存在、别的任务的调用都读不到内容。
func TestReadSlicePostgres(t *testing.T) {
	if testing.Short() {
		t.Skip("跳过集成测试")
	}
	ctx := context.Background()
	pool := dbtest.NewPgPool(t)
	defer pool.Close()
	store := NewStore(pool)
	taskID, runID := seedRun(t, pool)
	otherTask, otherRun := seedRun(t, pool)

	text := "零一二三四五六七八九" // 10 个字符、30 字节：offset 按字符算，不按字节
	id, err := store.Append(ctx, Invocation{AgentRunID: runID, TaskID: taskID, Role: "executor", ToolName: "echo", Output: text})
	if err != nil {
		t.Fatal(err)
	}
	otherID, err := store.Append(ctx, Invocation{AgentRunID: otherRun, TaskID: otherTask, Role: "executor", ToolName: "echo", Output: "别的任务"})
	if err != nil {
		t.Fatal(err)
	}

	got, err := store.Read(ctx, all(taskID), id, 3, 4)
	if err != nil {
		t.Fatal(err)
	}
	if got.Text != "三四五六" || got.Offset != 3 || got.End != 7 || got.Total != 10 {
		t.Fatalf("读第 3–7 个字符不符： %+v", got)
	}

	got, err = store.Read(ctx, all(taskID), id, 8, 100)
	if err != nil || got.Text != "八九" || got.End != 10 {
		t.Fatalf("读到末尾不符： %+v err=%v", got, err)
	}
	got, err = store.Read(ctx, all(taskID), id, 10, 0)
	if err != nil || got.Text != "" || got.End != 10 {
		t.Fatalf("从末尾读应为空： %+v err=%v", got, err)
	}
	if _, err := store.Read(ctx, all(taskID), id, 999, 0); err != nil {
		t.Fatalf("越界的 offset 收到末尾，不该出错： %v", err)
	}
	// 位置与长度在 SQL 里是 int4：给得再大也不因为参数放不下而报错，读回来是空的
	for _, offset := range []int{1 << 40, math.MaxInt} {
		got, err := store.Read(ctx, all(taskID), id, offset, math.MaxInt)
		if err != nil || got.Text != "" || got.End != got.Offset || got.Total != 10 {
			t.Fatalf("offset=%d：应读回空的一段，得 %+v err=%v", offset, got, err)
		}
	}

	for name, tc := range map[string]struct {
		task string
		id   int64
	}{
		"不存在":  {taskID, 1 << 40},
		"别的任务": {taskID, otherID},
	} {
		if _, err := store.Read(ctx, all(tc.task), tc.id, 0, 0); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s的调用应读不到，得 err=%v", name, err)
		}
	}
	// 自己的任务里读得到自己那一条，确认上面的「读不到」不是因为库不可用
	if _, err := store.Read(ctx, all(otherTask), otherID, 0, 0); err != nil {
		t.Fatalf("本任务应读得到自己的调用： %v", err)
	}
}

// 读得到哪些调用随范围里的工具走：读的一方没有的工具，别人调用时交回的内容它读不到、搜不到、
// 清单里也不出现。
func TestScopeLimitsToolsPostgres(t *testing.T) {
	if testing.Short() {
		t.Skip("跳过集成测试")
	}
	ctx := context.Background()
	pool := dbtest.NewPgPool(t)
	defer pool.Close()
	store := NewStore(pool)
	taskID, runID := seedRun(t, pool)

	page, err := store.Append(ctx, Invocation{AgentRunID: runID, TaskID: taskID, Role: "executor", ToolName: "web_fetch", Output: "公开资料"})
	if err != nil {
		t.Fatal(err)
	}
	secret, err := store.Append(ctx, Invocation{AgentRunID: runID, TaskID: taskID, Role: "executor", ToolName: "credential_read", Output: "token=abc"})
	if err != nil {
		t.Fatal(err)
	}
	scope := Scope{TaskID: taskID, Tools: []string{"web_fetch", "command_run"}}

	if got, err := store.Read(ctx, scope, page, 0, 0); err != nil || got.Text != "公开资料" {
		t.Fatalf("名单里的工具应读得到： %+v err=%v", got, err)
	}
	if _, err := store.Read(ctx, scope, secret, 0, 0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("名单外的工具应读不到，得 err=%v", err)
	}
	if _, err := store.Search(ctx, scope, secret, "token", 20, 80); !errors.Is(err, ErrNotFound) {
		t.Fatalf("名单外的工具应搜不到，得 err=%v", err)
	}
	listed, err := store.List(ctx, scope, ListFilter{}, 0)
	if err != nil || len(listed) != 1 || listed[0].ID != page {
		t.Fatalf("清单只列名单里的工具： %+v err=%v", listed, err)
	}
	// 不限工具时两条都在
	if listed, err := store.List(ctx, all(taskID), ListFilter{}, 0); err != nil || len(listed) != 2 {
		t.Fatalf("不限工具时应列出 2 条： %+v err=%v", listed, err)
	}
}

// 动作做过的调用记在动作名下：按动作列得出来；不在动作里的调用不混进来；动作节点被删除时只清掉
// 归属，记录本身照留。
func TestListByActionPostgres(t *testing.T) {
	if testing.Short() {
		t.Skip("跳过集成测试")
	}
	ctx := context.Background()
	pool := dbtest.NewPgPool(t)
	defer pool.Close()
	store := NewStore(pool)
	taskID, runID := seedRun(t, pool)
	action := seedAction(t, pool, taskID)
	other := seedAction(t, pool, taskID)

	add := func(actionID, tool string) int64 {
		t.Helper()
		id, err := store.Append(ctx, Invocation{AgentRunID: runID, TaskID: taskID, Role: "executor", ActionID: actionID, ToolName: tool, Output: "x"})
		if err != nil {
			t.Fatalf("写入: %v", err)
		}
		return id
	}
	fetch := add(action, "web_fetch")
	scan := add(action, "command_run")
	add(other, "web_fetch")
	add("", "web_fetch") // 评估者、规划者的调用：没有动作归属

	got, err := store.List(ctx, all(taskID), ListFilter{ActionID: action}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != scan || got[1].ID != fetch {
		t.Fatalf("应只列这个动作做过的 2 次调用、最近的在前： %+v", got)
	}
	got, err = store.List(ctx, all(taskID), ListFilter{ActionID: action, Tool: "web_fetch"}, 0)
	if err != nil || len(got) != 1 || got[0].ID != fetch {
		t.Fatalf("按动作与工具一起筛： %+v err=%v", got, err)
	}
	// 动作开始执行时数它名下已记几次：重做的动作据此知道此前留下了输出
	for _, tc := range []struct {
		task, action string
		want         int
	}{{taskID, action, 2}, {taskID, other, 1}, {taskID, seedAction(t, pool, taskID), 0}, {uuid.NewString(), action, 0}} {
		if n, err := store.CountByAction(ctx, tc.task, tc.action); err != nil || n != tc.want {
			t.Errorf("任务 %s 动作 %s：应数出 %d 次，得 %d err=%v", tc.task, tc.action, tc.want, n, err)
		}
	}

	// 动作节点没了：记录还在，只是不再记在谁名下
	if _, err := pool.Exec(ctx, "DELETE FROM exploration_node WHERE id=$1::uuid", action); err != nil {
		t.Fatal(err)
	}
	if got, err := store.Read(ctx, all(taskID), fetch, 0, 0); err != nil || got.Text != "x" {
		t.Fatalf("节点删除后记录应照留： %+v err=%v", got, err)
	}
	var owner *string
	if err := pool.QueryRow(ctx, "SELECT action_id::text FROM tool_invocation WHERE id=$1", fetch).Scan(&owner); err != nil || owner != nil {
		t.Fatalf("节点删除后归属应清空：%v err=%v", owner, err)
	}
}

// 在一次调用的完整输出里找一个词：不分大小写；位置按字符计，与 Read 的 offset 同一口径——照着位置读
// 就读得到命中的原文；前后文各留若干字；命中处多了只列前面几处；别的任务的调用一样搜不到。
func TestSearchPostgres(t *testing.T) {
	if testing.Short() {
		t.Skip("跳过集成测试")
	}
	ctx := context.Background()
	pool := dbtest.NewPgPool(t)
	defer pool.Close()
	store := NewStore(pool)
	taskID, runID := seedRun(t, pool)
	otherTask, _ := seedRun(t, pool)
	const around = 80

	text := "开头。\nAffected: 2.5.0 – 2.5.30\n" + strings.Repeat("中间内容。", 30) + "结尾 AFFECTED."
	id, err := store.Append(ctx, Invocation{AgentRunID: runID, TaskID: taskID, Role: "executor",
		ToolName: "web_fetch", Args: []byte(`{"url":"https://a.example/x"}`), Output: text})
	if err != nil {
		t.Fatal(err)
	}
	runes := []rune(text)

	// 期望的位置另算一遍：按小写逐处找，字节位置换成字符位置。
	var wantStarts []int
	for i := 0; ; {
		j := strings.Index(strings.ToLower(text[i:]), "affected")
		if j < 0 {
			break
		}
		wantStarts = append(wantStarts, utf8.RuneCountInString(text[:i+j]))
		i += j + len("affected")
	}
	if len(wantStarts) != 2 {
		t.Fatalf("前置：测试文本里应有 2 处，得 %d", len(wantStarts))
	}

	found, err := store.Search(ctx, all(taskID), id, "affected", 20, around)
	if err != nil {
		t.Fatal(err)
	}
	if found.Tool != "web_fetch" || found.ArgsBrief != "https://a.example/x" || found.Total != len(runes) || found.Truncated || found.More {
		t.Fatalf("搜索结果的元数据不符： %+v", found)
	}
	if len(found.Hits) != 2 {
		t.Fatalf("应找到 2 处，得 %d： %+v", len(found.Hits), found.Hits)
	}
	for i, hit := range found.Hits {
		start := wantStarts[i]
		if hit.Offset != start || hit.Match != string(runes[start:start+8]) {
			t.Errorf("第 %d 处：得 offset=%d match=%q，期望 offset=%d", i, hit.Offset, hit.Match, start)
		}
		// 照着位置读，读到的就是命中的原文
		slice, err := store.Read(ctx, all(taskID), id, hit.Offset, 8)
		if err != nil || slice.Text != hit.Match {
			t.Errorf("第 %d 处：按位置读回应是命中的原文，得 %q err=%v", i, slice.Text, err)
		}
		from := max(start-around, 0)
		if want := string(runes[from:start]); hit.Before != want || hit.MoreBefore != (from > 0) {
			t.Errorf("第 %d 处：前文得 %q more=%v，期望 %q more=%v", i, hit.Before, hit.MoreBefore, want, from > 0)
		}
		to := min(start+8+around, len(runes))
		if want := string(runes[start+8 : to]); hit.After != want || hit.MoreAfter != (to < len(runes)) {
			t.Errorf("第 %d 处：后文得 %q more=%v，期望 %q more=%v", i, hit.After, hit.MoreAfter, want, to < len(runes))
		}
	}

	limited, err := store.Search(ctx, all(taskID), id, "affected", 1, around)
	if err != nil || len(limited.Hits) != 1 || !limited.More || limited.Total != len(runes) {
		t.Errorf("上限 1 时应只列 1 处并标明还有： %+v err=%v", limited, err)
	}
	none, err := store.Search(ctx, all(taskID), id, "没有的词", 20, around)
	if err != nil || len(none.Hits) != 0 || none.Total != len(runes) {
		t.Errorf("找不到时应没有命中处： %+v err=%v", none, err)
	}
	if _, err := store.Search(ctx, all(otherTask), id, "affected", 20, around); !errors.Is(err, ErrNotFound) {
		t.Errorf("别的任务应搜不到这次调用，得 err=%v", err)
	}
}

// 清单：只列本任务的调用、最近的在前、可按工具名筛；每行带着参数的值与留下内容的字数。
func TestListPostgres(t *testing.T) {
	if testing.Short() {
		t.Skip("跳过集成测试")
	}
	ctx := context.Background()
	pool := dbtest.NewPgPool(t)
	defer pool.Close()
	store := NewStore(pool)
	taskID, runID := seedRun(t, pool)
	otherTask, otherRun := seedRun(t, pool)

	add := func(task, run, tool, role, args, output string) int64 {
		t.Helper()
		id, err := store.Append(ctx, Invocation{AgentRunID: run, TaskID: task, Role: role, ToolName: tool,
			Args: []byte(args), Output: output})
		if err != nil {
			t.Fatalf("写入: %v", err)
		}
		return id
	}
	first := add(taskID, runID, "web_fetch", "executor", `{"url":"https://a.example/x"}`, strings.Repeat("甲", 30000))
	second := add(taskID, runID, "web_fetch", "evaluator", `{"url":"https://a.example/x","offset":20000}`, "续读")
	scan := add(taskID, runID, "command_run", "executor", `{"command":"echo target"}`, "scan output")
	add(otherTask, otherRun, "web_fetch", "executor", `{"url":"https://b.example/"}`, "别的任务")

	listed, err := store.List(ctx, all(taskID), ListFilter{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != 3 || listed[0].ID != scan || listed[1].ID != second || listed[2].ID != first {
		t.Fatalf("应只列本任务的 3 条、最近的在前： %+v", listed)
	}
	if listed[2].OutputChars != 30000 || listed[2].ArgsBrief != "https://a.example/x" {
		t.Fatalf("首条不符： %+v", listed[2])
	}

	fetches, err := store.List(ctx, all(taskID), ListFilter{Tool: "web_fetch"}, 0)
	if err != nil || len(fetches) != 2 || fetches[0].ID != second || fetches[1].ID != first {
		t.Fatalf("按工具名筛同样最近的在前： %+v err=%v", fetches, err)
	}
	// 续读的那次 offset 不进摘要：清单里两次调用的参数长得一样，看得出是同一页
	if fetches[0].ArgsBrief != fetches[1].ArgsBrief || fetches[0].Role != "evaluator" {
		t.Fatalf("续读的分页参数不该进摘要、清单应带调用方： %+v", fetches)
	}
}

// 迁移：旧版的预览列变成完整输出列。原本完整的行不变；带省略说明的行（4 KB 之外的原文已取不回来）
// 把标称省略的字节数记进 output_truncated_bytes，不冒充完整。
func TestMigrationKeepsPreviewAsOutputPostgres(t *testing.T) {
	if testing.Short() {
		t.Skip("跳过集成测试")
	}
	ctx := context.Background()
	pool := dbtest.NewPgPoolBefore(t, 280)
	taskID := uuid.NewString()
	dbtest.SeedTask(t, pool, taskID)
	var runID string
	if err := pool.QueryRow(ctx, "INSERT INTO agent_run (task_id) VALUES ($1::uuid) RETURNING id", taskID).Scan(&runID); err != nil {
		t.Fatalf("seed agent_run: %v", err)
	}
	const (
		whole   = "没有省略的完整输出"
		preview = "开头…（中间省略 1234 字节）…结尾"
	)
	if _, err := pool.Exec(ctx, `INSERT INTO tool_invocation (agent_run_id, task_id, tool_name, output_size, output_preview)
		VALUES ($1::uuid, $2::uuid, 'echo', 20, $3), ($1::uuid, $2::uuid, 'echo', 4300, $4)`, runID, taskID, whole, preview); err != nil {
		t.Fatalf("seed 旧版预览: %v", err)
	}

	dbtest.MigrateUp(t, pool)
	store := NewStore(pool)

	// 同一条语句里的两行编号先后不保证：按内容核对。
	listed, err := store.List(ctx, all(taskID), ListFilter{}, 0)
	if err != nil || len(listed) != 2 {
		t.Fatalf("清单应得 2 条： %v %+v", err, listed)
	}
	for _, c := range listed {
		slice, err := store.Read(ctx, all(taskID), c.ID, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		switch slice.Text {
		case whole:
			if slice.Truncated {
				t.Errorf("原本完整的行不该标截断")
			}
		case preview:
			if !slice.Truncated {
				t.Errorf("带省略说明的行应标为不完整")
			}
		default:
			t.Errorf("迁移改写了内容： %q", slice.Text)
		}
	}
}

// TestDeleteOlderThanPostgres 锁定留存批删语义：只删 cutoff 之前的行、循环批删到删完、
// cutoff 之后的行为零值（无行可删）。
func TestDeleteOlderThanPostgres(t *testing.T) {
	if testing.Short() {
		t.Skip("跳过集成测试")
	}
	ctx := context.Background()
	pool := dbtest.NewPgPool(t)
	defer pool.Close()
	store := NewStore(pool)
	if _, err := pool.Exec(ctx, "DELETE FROM tool_invocation"); err != nil {
		t.Fatalf("清理: %v", err)
	}
	taskID, runID := seedRun(t, pool)

	base := time.Now().Add(-24 * time.Hour).Truncate(time.Second)
	appendAt := func(at time.Time) {
		id, err := store.Append(ctx, Invocation{AgentRunID: runID,
			TaskID: taskID, ToolName: "command_run", DurationMs: 10})
		if err != nil {
			t.Fatalf("写入: %v", err)
		}
		if _, err := pool.Exec(ctx, "UPDATE tool_invocation SET created_at=$1 WHERE id=$2", at, id); err != nil {
			t.Fatalf("回写时间: %v", err)
		}
	}
	for i := 0; i < 3; i++ {
		appendAt(base.Add(time.Duration(i) * time.Minute))
	}
	appendAt(time.Now()) // 留一行在窗口之外

	var deleted int64
	for {
		n, err := store.DeleteOlderThan(ctx, base.Add(5*time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		deleted += n
		if n == 0 {
			break
		}
	}
	if deleted != 3 {
		t.Fatalf("应删除 3 行, got %d", deleted)
	}

	var remain int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM tool_invocation").Scan(&remain); err != nil {
		t.Fatal(err)
	}
	if remain != 1 {
		t.Fatalf("窗口之外的行应保留, remain=%d", remain)
	}

	// 再跑一轮：无到期行，返回 0
	n, err := store.DeleteOlderThan(ctx, base.Add(5*time.Minute))
	if err != nil || n != 0 {
		t.Fatalf("应无行可删: n=%d err=%v", n, err)
	}
}

// 工具超时或被取消时，调用方传进来的 ctx 已经结束；这条记录——「这次工具调用为什么
// 失败」——恰恰要在这种时候留下（此前库里带超时字样的工具记录为 0 条）。
func TestAppendSurvivesEndedContextPostgres(t *testing.T) {
	if testing.Short() {
		t.Skip("跳过集成测试")
	}
	ctx := context.Background()
	pool := dbtest.NewPgPool(t)
	defer pool.Close()
	store := NewStore(pool)
	taskID, runID := seedRun(t, pool)

	ended, cancel := context.WithTimeout(ctx, -time.Second)
	defer cancel()
	const timeoutMsg = "工具 command_run 执行超时（30s）"
	id, err := store.Append(ended, Invocation{AgentRunID: runID, TaskID: taskID,
		ToolName: "command_run", DurationMs: 30000, ErrorMessage: timeoutMsg})
	if err != nil {
		t.Fatalf("ctx 已结束时记录仍应写下: %v", err)
	}
	var got string
	if err := pool.QueryRow(ctx, "SELECT error_message FROM tool_invocation WHERE id=$1", id).Scan(&got); err != nil {
		t.Fatalf("读回记录: %v", err)
	}
	if got != timeoutMsg {
		t.Fatalf("失败原因应原样留存，实际 %q", got)
	}
}

// 按调用方角色分组的工具用量（任务详情的「智能体调用情况」）：调用多的排前，各分组之和等于全量
// 合计；没有调用时是空表。
func TestAggregateByTaskRolePostgres(t *testing.T) {
	if testing.Short() {
		t.Skip("跳过集成测试")
	}
	ctx := context.Background()
	pool := dbtest.NewPgPool(t)
	defer pool.Close()
	store := NewStore(pool)
	taskID, runID := seedRun(t, pool)

	got, err := store.AggregateByTaskRole(ctx, taskID)
	if err != nil {
		t.Fatalf("aggregate by role on empty: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("没有调用时应为空表，得 %+v", got)
	}

	add := func(role string, ms int) {
		t.Helper()
		if _, err := store.Append(ctx, Invocation{AgentRunID: runID, TaskID: taskID, Role: role, ToolName: "command_run", DurationMs: ms}); err != nil {
			t.Fatalf("写入: %v", err)
		}
	}
	add("planner", 10)
	add("executor", 100)
	add("executor", 200)

	got, err = store.AggregateByTaskRole(ctx, taskID)
	if err != nil {
		t.Fatalf("aggregate by role: %v", err)
	}
	want := []RoleAggregate{
		{Role: "executor", Aggregate: Aggregate{Calls: 2, DurationMs: 300}},
		{Role: "planner", Aggregate: Aggregate{Calls: 1, DurationMs: 10}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("按调用方分组不符：\n得   %+v\n期望 %+v", got, want)
	}

	// 各分组之和等于全量合计：同一批记录的两种切法
	total, err := store.AggregateByTask(ctx, taskID)
	if err != nil {
		t.Fatal(err)
	}
	var sum Aggregate
	for _, r := range got {
		sum.Calls += r.Calls
		sum.DurationMs += r.DurationMs
	}
	if sum != total {
		t.Errorf("各分组之和 %+v 应等于全量合计 %+v", sum, total)
	}
}
