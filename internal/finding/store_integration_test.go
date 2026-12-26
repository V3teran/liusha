//go:build integration

package finding_test

import (
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/dbtest"
	"github.com/V3teran/liusha/internal/finding"
)

// finding 存储是交付物的唯一落点（仅坐实漏洞入库）——本套件锁定其核心契约：
// 一个坐实结果一条漏洞、交付按结果节点幂等、处置流转、按 task/host 读取。

func TestFinding_SaveIdempotentPerResult(t *testing.T) {
	ctx := context.Background() //nolint:usetesting // Cleanup 跑在 t.Context() 取消之后，这里必须是独立的 Background
	pool := dbtest.NewPgPool(t)
	store := finding.NewStore(pool)
	const taskID = "11111111-2222-3333-4444-555555555555"
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM finding WHERE task_id=$1`, taskID)
		_, _ = pool.Exec(ctx, `DELETE FROM task WHERE id=$1`, taskID)
		_, _ = pool.Exec(ctx, `DELETE FROM assignment WHERE id=$1`, taskID)
	})

	// finding.task_id → task → assignment 外键链：先建父行
	_, err := pool.Exec(ctx, `INSERT INTO assignment (id, source, title) VALUES ($1, 'direct', 'itest')`, taskID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx,
		`INSERT INTO task (id, assignment_id, goal, target_host, sandbox) VALUES ($1, $1, 'itest', 'target.local', 'main')`, taskID)
	require.NoError(t, err)

	// Save：必填校验（坐实结果节点是交付幂等键、摘要是发现的正文）
	_, err = store.Save(ctx, finding.Finding{TaskID: taskID, Host: "target.local", Summary: "s"})
	require.ErrorContains(t, err, "ResultNodeID 必填")
	result := seedResult(t, pool, taskID)
	_, err = store.Save(ctx, finding.Finding{TaskID: taskID, ResultNodeID: result, Host: "target.local"})
	require.ErrorContains(t, err, "Summary 必填")

	// Save：正常写入，默认 severity=medium，分配 ID/Seq/Status
	saved, err := store.Save(ctx, finding.Finding{
		TaskID:       taskID,
		ResultNodeID: result,
		Host:         "target.local",
		Summary:      "SQL 注入可枚举 users 表",
		Repro:        json.RawMessage(`{"kind":"http","recipe":{},"assert":{}}`),
	})
	require.NoError(t, err)
	assert.NotEmpty(t, saved.ID)
	assert.NotZero(t, saved.Seq)
	assert.Equal(t, "medium", saved.Severity)
	assert.Equal(t, "open", saved.Status)

	// 同一坐实结果重放交付（交付失败后重试、同一主张再次确认）→ 返回既有记录，不新增、不改写
	again, err := store.Save(ctx, finding.Finding{
		TaskID:       taskID,
		ResultNodeID: result,
		Host:         "target.local",
		Summary:      "重放时的摘要",
		Repro:        json.RawMessage(`{"kind":"http","recipe":{},"assert":{}}`),
	})
	require.NoError(t, err)
	assert.Equal(t, saved.ID, again.ID, "同一结果节点应返回既有记录")
	assert.Equal(t, "SQL 注入可枚举 users 表", again.Summary, "重放交付不改写既有记录")
	assert.Equal(t, result, again.ResultNodeID)

	// ListAll + Host 过滤：按 host 筛（与台账页同口径）
	_, err = store.Save(ctx, finding.Finding{TaskID: taskID, ResultNodeID: seedResult(t, pool, taskID), Host: "other.local", Summary: "另一台主机的漏洞"})
	require.NoError(t, err)
	byHost, err := store.ListAll(ctx, finding.LedgerFilter{Host: "target.local"})
	require.NoError(t, err)
	assert.Len(t, byHost, 1)
	all, err := store.ListByTask(ctx, taskID)
	require.NoError(t, err)
	assert.Len(t, all, 2)

	// UpdateTriage：处置态流转
	trianed, err := store.UpdateTriage(ctx, saved.ID, "confirmed", "critical", "复现坐实，人工复核通过")
	require.NoError(t, err)
	assert.Equal(t, "confirmed", trianed.Status)
	assert.Equal(t, "critical", trianed.Severity)

	// 严重度大小写与空白从宽，取值只能是五档之一；状态同理只能是五态之一
	trianed, err = store.UpdateTriage(ctx, saved.ID, "open", " High ", "")
	require.NoError(t, err)
	assert.Equal(t, "high", trianed.Severity)
	for _, tc := range [][2]string{{"open", "apocalyptic"}, {"bogus", "high"}} {
		_, err = store.UpdateTriage(ctx, saved.ID, tc[0], tc[1], "")
		require.ErrorIs(t, err, finding.ErrInvalidTriage, "%v", tc)
	}
	// 不存在的发现：可识别为 pgx.ErrNoRows（接口据此回 404）
	_, err = store.UpdateTriage(ctx, "00000000-0000-4000-8000-000000000000", "open", "", "")
	require.ErrorIs(t, err, pgx.ErrNoRows)
}

// TestListAll_CountAll 锁定全局台账的列表 / 计数 / 过滤路径（SQL 引用不存在的列时
// GET /findings 会 100% 运行时报错）。
func TestListAll_CountAll(t *testing.T) {
	ctx := context.Background() //nolint:usetesting // Cleanup 跑在 t.Context() 取消之后，这里必须是独立的 Background
	pool := dbtest.NewPgPool(t)
	store := finding.NewStore(pool)
	assignmentID := dbtest.SeedAssignment(t, pool)

	taskID := seedTask(t, pool, assignmentID)
	for _, tc := range []struct{ host, summary, severity string }{
		{"ledger.local", "SQL 注入", "critical"},
		{"ledger.local", "XSS", "low"},
		{"other.local", "SSRF", "medium"},
	} {
		_, err := store.Save(ctx, finding.Finding{
			TaskID: taskID, ResultNodeID: seedResult(t, pool, taskID), Host: tc.host, Summary: tc.summary, Severity: tc.severity,
		})
		require.NoError(t, err)
	}

	rows, err := store.ListAll(ctx, finding.LedgerFilter{})
	require.NoError(t, err)
	assert.Len(t, rows, 3)
	for _, r := range rows {
		assert.Equal(t, "direct", r.Source, "台账行应带 assignment.source")
	}

	n, err := store.CountAll(ctx, finding.LedgerFilter{})
	require.NoError(t, err)
	assert.Equal(t, 3, n)

	byHost, err := store.ListAll(ctx, finding.LedgerFilter{Host: "other.local"})
	require.NoError(t, err)
	assert.Len(t, byHost, 1)
	assert.Equal(t, "SSRF", byHost[0].Summary)

	bySeverity, err := store.CountAll(ctx, finding.LedgerFilter{Severity: "critical"})
	require.NoError(t, err)
	assert.Equal(t, 1, bySeverity)

	// distinct host 集合：从全量台账行派生
	rows, err = store.ListAll(ctx, finding.LedgerFilter{})
	require.NoError(t, err)
	hosts := make(map[string]bool)
	for _, r := range rows {
		hosts[r.Host] = true
	}
	assert.ElementsMatch(t, []string{"ledger.local", "other.local"}, mapKeys(hosts))
}

// mapKeys 提取集合键（去序）。
func mapKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// seedTask 建最小 task 行返回 id（台账 JOIN task/assignment 用）。
func seedTask(t *testing.T, pool *pgxpool.Pool, assignmentID string) string {
	t.Helper()
	var id string
	err := pool.QueryRow(t.Context(),
		`INSERT INTO task (assignment_id, goal, sandbox) VALUES ($1, 'test', 'main') RETURNING id`,
		assignmentID).Scan(&id)
	require.NoError(t, err)
	return id
}

// 按任务筛选：任务详情与对话跳到「这个任务的漏洞」，列表、计数、统计同一口径。
func TestLedger_FilterByTask(t *testing.T) {
	ctx := context.Background() //nolint:usetesting // Cleanup 跑在 t.Context() 取消之后，这里必须是独立的 Background
	pool := dbtest.NewPgPool(t)
	store := finding.NewStore(pool)
	assignmentID := dbtest.SeedAssignment(t, pool)
	mine, other := seedTask(t, pool, assignmentID), seedTask(t, pool, assignmentID)
	for _, tc := range []struct{ task, summary string }{{mine, "XSS"}, {mine, "SQL 注入"}, {other, "SSRF"}} {
		_, err := store.Save(ctx, finding.Finding{TaskID: tc.task, ResultNodeID: seedResult(t, pool, tc.task), Host: "t.local", Summary: tc.summary, Severity: "high"})
		require.NoError(t, err)
	}

	f := finding.LedgerFilter{TaskID: mine}
	rows, err := store.ListAll(ctx, f)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	for _, r := range rows {
		assert.Equal(t, mine, r.TaskID)
	}
	n, err := store.CountAll(ctx, f)
	require.NoError(t, err)
	assert.Equal(t, 2, n)
	st, err := store.StatFiltered(ctx, f)
	require.NoError(t, err)
	assert.Equal(t, 2, st.Total)
}

// 按对话筛选：从对话跳到「这个对话的漏洞」——服务端直接按对话过滤（一个任务至多一个对话），
// 列表、计数、统计同一口径；任务分面不受它限制（选别的任务时仍可选）。
func TestLedger_FilterByConversation(t *testing.T) {
	ctx := context.Background() //nolint:usetesting // Cleanup 跑在 t.Context() 取消之后，这里必须是独立的 Background
	pool := dbtest.NewPgPool(t)
	store := finding.NewStore(pool)
	assignmentID := dbtest.SeedAssignment(t, pool)
	mine, other := seedTask(t, pool, assignmentID), seedTask(t, pool, assignmentID)
	var conv string
	require.NoError(t, pool.QueryRow(ctx, `INSERT INTO conversation (title, task_id) VALUES ('c', $1) RETURNING id`, mine).Scan(&conv))
	for _, tc := range []struct{ task, summary string }{{mine, "XSS"}, {mine, "SQL 注入"}, {other, "SSRF"}} {
		_, err := store.Save(ctx, finding.Finding{TaskID: tc.task, ResultNodeID: seedResult(t, pool, tc.task), Host: "t.local", Summary: tc.summary, Severity: "high"})
		require.NoError(t, err)
	}

	f := finding.LedgerFilter{ConversationID: conv}
	rows, err := store.ListAll(ctx, f)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	for _, r := range rows {
		assert.Equal(t, conv, r.ConversationID)
	}
	n, err := store.CountAll(ctx, f)
	require.NoError(t, err)
	assert.Equal(t, 2, n)
	st, err := store.StatFiltered(ctx, f)
	require.NoError(t, err)
	assert.Equal(t, 2, st.Total)
	facets, _, err := store.TaskFacets(ctx, f, "", 10)
	require.NoError(t, err)
	assert.Len(t, facets, 2, "任务分面不受范围限制")
}

// 单条台账行：漏洞详情按 ID 打开（不在当前页、刷新、后退回来时用），与列表行同形状；
// 不存在包裹 pgx.ErrNoRows。
func TestLedger_GetRow(t *testing.T) {
	ctx := context.Background() //nolint:usetesting // Cleanup 跑在 t.Context() 取消之后，这里必须是独立的 Background
	pool := dbtest.NewPgPool(t)
	store := finding.NewStore(pool)
	taskID := seedTask(t, pool, dbtest.SeedAssignment(t, pool))
	var conv string
	require.NoError(t, pool.QueryRow(ctx, `INSERT INTO conversation (title, task_id) VALUES ('c', $1) RETURNING id`, taskID).Scan(&conv))
	saved, err := store.Save(ctx, finding.Finding{TaskID: taskID, ResultNodeID: seedResult(t, pool, taskID), Host: "t.local", Summary: "XSS", Severity: "high"})
	require.NoError(t, err)

	row, err := store.GetLedgerRow(ctx, saved.ID)
	require.NoError(t, err)
	assert.Equal(t, saved.ID, row.ID)
	assert.Equal(t, "direct", row.Source)
	assert.Equal(t, conv, row.ConversationID)

	_, err = store.GetLedgerRow(ctx, "88888888-8888-4888-8888-888888888888")
	assert.ErrorIs(t, err, pgx.ErrNoRows)
}

// 任务分面：只列有漏洞的任务（带目标与漏洞数），按最近一次发现倒序；其它筛选照常生效，
// 任务筛选不作用于自身（选中一个任务时仍能看到其余可选任务）。
func TestLedger_TaskFacets(t *testing.T) {
	ctx := context.Background() //nolint:usetesting // Cleanup 跑在 t.Context() 取消之后，这里必须是独立的 Background
	pool := dbtest.NewPgPool(t)
	store := finding.NewStore(pool)
	assignmentID := dbtest.SeedAssignment(t, pool)
	older, newer := seedTask(t, pool, assignmentID), seedTask(t, pool, assignmentID)
	_ = seedTask(t, pool, assignmentID) // 没有漏洞的任务不出现
	for _, tc := range []struct{ task, summary, severity string }{
		{older, "XSS", "high"}, {older, "SQL 注入", "critical"}, {newer, "SSRF", "high"},
	} {
		_, err := store.Save(ctx, finding.Finding{TaskID: tc.task, ResultNodeID: seedResult(t, pool, tc.task), Host: "t.local", Summary: tc.summary, Severity: tc.severity})
		require.NoError(t, err)
	}

	facets, more, err := store.TaskFacets(ctx, finding.LedgerFilter{TaskID: older}, "", 10)
	require.NoError(t, err)
	require.Len(t, facets, 2, "任务筛选不作用于任务分面自身")
	assert.False(t, more)
	assert.Equal(t, newer, facets[0].TaskID, "最近有发现的任务在前")
	assert.Equal(t, 1, facets[0].Count)
	assert.Equal(t, older, facets[1].TaskID)
	assert.Equal(t, 2, facets[1].Count)
	assert.Equal(t, "test", facets[1].Goal)
	assert.False(t, facets[1].CreatedAt.IsZero(), "目标相同的任务靠创建时间区分")

	critical, _, err := store.TaskFacets(ctx, finding.LedgerFilter{Severity: "critical"}, "", 10)
	require.NoError(t, err)
	require.Len(t, critical, 1, "其它筛选照常生效")
	assert.Equal(t, older, critical[0].TaskID)
	assert.Equal(t, 1, critical[0].Count)
}

// 台账关键词搜索在后端执行，覆盖全部页：匹配漏洞摘要、主机、路径与所属任务的目标；
// 搜索词按字面匹配。任务选项可按目标搜索并限量，超出时报告还有更多。
func TestLedger_SearchAndFacetSearch(t *testing.T) {
	ctx := context.Background() //nolint:usetesting // Cleanup 跑在 t.Context() 取消之后，这里必须是独立的 Background
	pool := dbtest.NewPgPool(t)
	store := finding.NewStore(pool)
	assignmentID := dbtest.SeedAssignment(t, pool)
	var shop, blog string
	require.NoError(t, pool.QueryRow(ctx, `INSERT INTO task (assignment_id, goal, sandbox) VALUES ($1, '测试商城 shop.local', 'main') RETURNING id`, assignmentID).Scan(&shop))
	require.NoError(t, pool.QueryRow(ctx, `INSERT INTO task (assignment_id, goal, sandbox) VALUES ($1, '测试博客 blog.local', 'main') RETURNING id`, assignmentID).Scan(&blog))
	for _, f := range []finding.Finding{
		{TaskID: shop, Host: "shop.local", Summary: "订单接口 user_id 越权", Severity: "high", Target: []byte(`{"path":"/api/order"}`)},
		{TaskID: shop, Host: "shop.local", Summary: "反射型 XSS", Severity: "medium", Target: []byte(`{"path":"/search"}`)},
		{TaskID: blog, Host: "blog.local", Summary: "评论区存储型 XSS", Severity: "high", Target: []byte(`{"path":"/comment"}`)},
	} {
		f.ResultNodeID = seedResult(t, pool, f.TaskID)
		_, err := store.Save(ctx, f)
		require.NoError(t, err)
	}
	count := func(q string) int {
		n, err := store.CountAll(ctx, finding.LedgerFilter{Search: q})
		require.NoError(t, err)
		return n
	}
	assert.Equal(t, 2, count("xss"), "摘要，大小写不敏感")
	assert.Equal(t, 1, count("/api/order"), "路径")
	assert.Equal(t, 1, count("blog.local"), "主机")
	assert.Equal(t, 2, count("商城"), "所属任务的目标")
	assert.Equal(t, 1, count("user_id"), "下划线按字面")
	assert.Equal(t, 0, count("userXid"))
	st, err := store.StatFiltered(ctx, finding.LedgerFilter{Search: "xss"})
	require.NoError(t, err)
	assert.Equal(t, 2, st.Total, "统计与列表同一口径")

	facets, more, err := store.TaskFacets(ctx, finding.LedgerFilter{}, "博客", 10)
	require.NoError(t, err)
	require.Len(t, facets, 1)
	assert.Equal(t, blog, facets[0].TaskID)
	assert.False(t, more)
	facets, more, err = store.TaskFacets(ctx, finding.LedgerFilter{}, "", 1)
	require.NoError(t, err)
	assert.Len(t, facets, 1)
	assert.True(t, more, "超出上限时报告还有更多")
}

// 同一接口上坐实的不同主张各是一条漏洞：此前去重键退化成「主机 + 路径 + 方法」，先交付的
// 低危主张（缺少 CSP 响应头）吞掉了之后坐实的高危主张（反射型 XSS），后者从台账里消失。
func TestFinding_DistinctResultsOnSameEndpointAreKept(t *testing.T) {
	ctx := context.Background() //nolint:usetesting // Cleanup 跑在 t.Context() 取消之后，这里必须是独立的 Background
	pool := dbtest.NewPgPool(t)
	store := finding.NewStore(pool)
	taskID := seedTask(t, pool, dbtest.SeedAssignment(t, pool))
	target := json.RawMessage(`{"url":"http://t.local/search","path":"/search","method":"GET"}`)
	for _, f := range []finding.Finding{
		{Severity: "low", Summary: "/search 响应缺少 Content-Security-Policy"},
		{Severity: "high", Summary: "/search 的 q 参数存在反射型 XSS"},
	} {
		f.TaskID, f.ResultNodeID, f.Host, f.Target = taskID, seedResult(t, pool, taskID), "t.local", target
		_, err := store.Save(ctx, f)
		require.NoError(t, err)
	}
	rows, err := store.ListByTask(ctx, taskID)
	require.NoError(t, err)
	require.Len(t, rows, 2, "同一接口上的两个坐实结果应各落一条")
}

// seedResult 建一个坐实结果节点返回 id（漏洞关联它，交付按它幂等）。
func seedResult(t *testing.T, pool *pgxpool.Pool, taskID string) string {
	t.Helper()
	var id string
	err := pool.QueryRow(t.Context(),
		`INSERT INTO exploration_node (id, task_id, kind, content) VALUES (gen_random_uuid(), $1, 'result', '{}') RETURNING id::text`,
		taskID).Scan(&id)
	require.NoError(t, err)
	return id
}

// 库里的严重度与类型约束和代码词表一一对应：改词表须同时用迁移改约束，反之亦然。
func TestFinding_CheckConstraintsMatchVocabulary(t *testing.T) {
	pool := dbtest.NewPgPool(t)
	listed := func(name string) []string {
		var def string
		require.NoError(t, pool.QueryRow(t.Context(),
			`SELECT pg_get_constraintdef(oid) FROM pg_constraint WHERE conname = $1`, name).Scan(&def))
		var out []string
		for _, m := range regexp.MustCompile(`'([a-z_]+)'`).FindAllStringSubmatch(def, -1) {
			out = append(out, m[1])
		}
		slices.Sort(out)
		return out
	}
	var classes []string
	for _, c := range finding.Classes() {
		classes = append(classes, c.Code)
	}
	slices.Sort(classes)
	assert.Equal(t, classes, listed("finding_class_check"))
	severities := slices.Clone(finding.Severities)
	slices.Sort(severities)
	assert.Equal(t, severities, listed("finding_severity_check"))
}

// 坐实了的主张必须存得下：主机定位不到时如实留空，陈述不限长度与换行、一字不差地读回。
// 此前「不超过 500 字」「主机必填」让这样的坐实结果永远交付不进台账。
func TestFinding_HostOptionalAndSummaryVerbatim(t *testing.T) {
	ctx := context.Background() //nolint:usetesting // Cleanup 跑在 t.Context() 取消之后，这里必须是独立的 Background
	pool := dbtest.NewPgPool(t)
	store := finding.NewStore(pool)
	const taskID = "22222222-2222-3333-4444-555555555555"
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM finding WHERE task_id=$1`, taskID)
		_, _ = pool.Exec(ctx, `DELETE FROM task WHERE id=$1`, taskID)
		_, _ = pool.Exec(ctx, `DELETE FROM assignment WHERE id=$1`, taskID)
	})
	_, err := pool.Exec(ctx, `INSERT INTO assignment (id, source, title) VALUES ($1, 'direct', 'itest')`, taskID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx,
		`INSERT INTO task (id, assignment_id, goal, target_host, sandbox) VALUES ($1, $1, 'itest', '', 'main')`, taskID)
	require.NoError(t, err)
	result := seedResult(t, pool, taskID)

	summary := strings.Repeat("参数 id 未经过滤直接拼进 SQL；", 40) + "\n复现步骤：\n1. 提交 id=1 UNION SELECT …\n2. 返回了 users 表的全部行"
	saved, err := store.Save(ctx, finding.Finding{
		TaskID: taskID, ResultNodeID: result, Host: "", Summary: summary, Class: "sql_injection",
	})
	require.NoError(t, err)
	assert.Empty(t, saved.Host, "定位不到主机时如实留空")
	assert.Equal(t, summary, saved.Summary, "陈述一字不差")

	// 台账查询读回同一份；按关键词照样搜得到。
	rows, err := store.ListAll(ctx, finding.LedgerFilter{TaskID: taskID, Search: "复现步骤"})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, summary, rows[0].Summary)

	// 摘要列上不再有能拒绝合法主张的约束。
	var lingering int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM pg_constraint
		WHERE conrelid = 'finding'::regclass AND conname IN ('finding_summary_max_500', 'finding_summary_one_line')`).Scan(&lingering))
	assert.Zero(t, lingering)
}

// 台账统计按严重度词表的五档计数，各档之和等于同筛选口径的总数——漏掉「信息」档时，列表里有
// 信息档的记录，页首的分档统计却是零。
func TestLedger_StatCoversEverySeverity(t *testing.T) {
	ctx := context.Background() //nolint:usetesting // Cleanup 跑在 t.Context() 取消之后，这里必须是独立的 Background
	pool := dbtest.NewPgPool(t)
	store := finding.NewStore(pool)
	tk := seedTask(t, pool, dbtest.SeedAssignment(t, pool))
	for _, sev := range finding.Severities {
		_, err := store.Save(ctx, finding.Finding{TaskID: tk, ResultNodeID: seedResult(t, pool, tk), Host: "t.local", Summary: sev, Severity: sev})
		require.NoError(t, err)
	}

	st, err := store.StatFiltered(ctx, finding.LedgerFilter{TaskID: tk})
	require.NoError(t, err)
	sum := 0
	for _, sev := range finding.Severities {
		assert.Equal(t, 1, st.BySeverity[sev], "档 %s", sev)
		sum += st.BySeverity[sev]
	}
	assert.Equal(t, st.Total, sum)
}
