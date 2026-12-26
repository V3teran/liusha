//go:build integration

package dbtest

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const migration0239 uint = 239

// 迁移 0239 的知识库改造：场景按来源任务回填、来源任务并入印证表、空标题按正文回填、
// 标签与命中计数删除、词元生成列按标题+正文生成（中文按相邻两字）。
func TestMigration0239_CorpusRework(t *testing.T) {
	ctx := t.Context()
	pool := NewPgPoolBefore(t, migration0239)

	// 来源任务带场景快照：它的知识归这个场景。
	asg := SeedAssignment(t, pool)
	var taskID string
	require.NoError(t, pool.QueryRow(ctx, `INSERT INTO task
		(assignment_id, goal, target_host, scenario, scenario_name, scenario_body)
		VALUES ($1, '对 10.0.0.9 的测试', '10.0.0.9', 'ctf', 'CTF', '夺旗场景正文') RETURNING id`, asg).Scan(&taskID))

	seed := func(title, content, source, sourceTask string) string {
		t.Helper()
		var id string
		st := interface{}(nil)
		if sourceTask != "" {
			st = sourceTask
		}
		require.NoError(t, pool.QueryRow(ctx, `INSERT INTO corpus
			(title, content, tags, source, source_task_id, content_hash)
			VALUES ($1, $2, '{}', $3, $4, $5) RETURNING id`,
			title, content, source, st, content).Scan(&id))
		return id
	}
	fromTask := seed("", "任务里沉淀的一条方法论", "agent", taskID) // 空标题 + 来源任务
	expert := seed("专家知识", "专家编写的通用知识正文", "expert", "")  // 无来源任务

	MigrateTo(t, pool, migration0239)

	// 场景归属与空标题回填。
	var scenario, title string
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT coalesce(scenario,''), title FROM corpus WHERE id=$1`, fromTask).Scan(&scenario, &title))
	assert.Equal(t, "ctf", scenario, "场景按来源任务的快照回填")
	assert.Equal(t, "任务里沉淀的一条方法论"[:30], title[:30], "空标题按正文回填")

	var expertScenario string
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT coalesce(scenario,'') FROM corpus WHERE id=$1`, expert).Scan(&expertScenario))
	assert.Empty(t, expertScenario, "无来源任务的知识是通用知识")

	// 来源任务并入印证表；无来源任务的不入。
	var n int
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM corpus_confirmation WHERE entry_id=$1`, fromTask).Scan(&n))
	assert.Equal(t, 1, n, "来源任务即第一条印证")
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM corpus_confirmation WHERE entry_id=$1`, expert).Scan(&n))
	assert.Zero(t, n)

	// 旧列删除、词元生成列就位（中文按相邻两字切分）。
	var terms []string
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT terms FROM corpus WHERE id=$1`, expert).Scan(&terms))
	assert.NotEmpty(t, terms, "词元由数据库函数生成")
	assert.Contains(t, terms, "专家", "中文按相邻两字切分")
}
