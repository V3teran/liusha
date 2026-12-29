//go:build integration

// DistillTask 走到知识库写锁的那一段（真写锁）：提炼期间任务被续接。
package distill

import (
	"bytes"
	"context"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/corpus"
	"github.com/V3teran/liusha/internal/dbtest"
	"github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/llmtest"
	"github.com/V3teran/liusha/internal/task"
)

// resumingTasks 第一次读是收敛结局（过了入口的核对），之后再读已被续接：提炼要调一次模型，
// 其间任务可能被重开。
type resumingTasks struct{ reads int }

func (r *resumingTasks) GetByID(_ context.Context, id string) (task.Task, error) {
	r.reads++
	status := task.StatusCompleted
	if r.reads > 1 {
		status = task.StatusActive
	}
	return task.Task{ID: id, Status: status}, nil
}

// 提炼期间任务被续接：拿到写锁时再核对一次，已不是收敛结局就不沉淀、不报错，也不记
// 「沉淀完成」——四个计数全是零的完成记录，会让事后查「为什么这个任务没沉淀出知识」的人
// 先排除「没跑」。假模型只备提炼的那一步：续接之后若还去整合，脚本用尽即报错。
func TestDistillTask_TaskResumedDuringDistillationIsNotRecordedAsDone(t *testing.T) {
	pool := dbtest.NewPgPool(t)
	t.Cleanup(pool.Close)
	cs := corpus.NewService(corpus.NewStore(pool), corpus.StaticModels(corpus.Models{}), nil, zerolog.Nop())
	m := llmtest.New()
	m.Reply(`{"lessons":[{"title":"经验","content":"内容","scoped":false,"evidence":["M1"]}]}`)
	tasks := &resumingTasks{}
	var logs bytes.Buffer
	s := &Service{router: m.Router(t), role: llm.CallDistill, graph: distillGraph(t), tasks: tasks, corpus: cs,
		logger: zerolog.New(&logs)}

	out, err := s.DistillTask(t.Context(), "t")
	require.NoError(t, err)
	assert.Zero(t, out.Total())
	assert.Equal(t, 2, tasks.reads, "拿到写锁时再核对了一次任务")
	assert.Contains(t, logs.String(), "不沉淀")
	assert.NotContains(t, logs.String(), "沉淀完成")

	page, err := cs.List(t.Context(), corpus.ListQuery{Limit: 50})
	require.NoError(t, err)
	assert.Empty(t, page.Items, "没有写入任何知识")
}
