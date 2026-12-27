//go:build integration

package runner

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/agentrun"
	"github.com/V3teran/liusha/internal/coordinator"
	"github.com/V3teran/liusha/internal/corpus"
	"github.com/V3teran/liusha/internal/dbtest"
	"github.com/V3teran/liusha/internal/distill"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/core"
	"github.com/V3teran/liusha/internal/sandbox"
	"github.com/V3teran/liusha/internal/task"
	"github.com/V3teran/liusha/internal/worker"
)

// 每一轮 run 的收尾都落定采用回执：照着知识做完且留下了观察的动作，这次采用落成「做成」——
// 这一轮怎样结束都一样（这里以停驻收尾：任务还在进行，run 落 aborted）。
func TestRunEnd_SettlesAdoptionReceipts(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.NewPgPool(t)
	tasks := task.NewStore(pool)
	runs := agentrun.NewStore(pool)
	graph := explorationgraph.NewStore(pool)
	kb := corpus.NewService(corpus.NewStore(pool), corpus.StaticModels(corpus.Models{}), nil, zerolog.Nop())
	h := &Handler{
		AgentRuns: runs, Tasks: tasks, Sandboxes: fixedSandbox(&recordingSandbox{}), Creds: &reclaimRecorder{}, Logger: zerolog.Nop(),
		Lessons: distill.New(nil, graph, nil, kb, zerolog.Nop()),
	}
	h.runLoop = func(context.Context, zerolog.Logger, task.Task, string, int64, string, string, sandbox.Client, sandbox.Inventory) (coordinator.Ruling, error) {
		return coordinator.Ruling{RulingKind: coordinator.RulingAwaitingApproval}, nil
	}

	tk, err := tasks.Create(ctx, task.NewParams{AssignmentID: dbtest.SeedAssignment(t, pool), Sandbox: "main", Goal: "找出登录入口"})
	require.NoError(t, err)
	runID, err := runs.Create(ctx, agentrun.NewParams{TaskID: tk.ID})
	require.NoError(t, err)
	require.NoError(t, runs.SetRunning(ctx, runID, "runner-test"))

	e, err := kb.Create(ctx, corpus.Draft{Title: "先看页面源码里的注释", Content: "登录入口常写在注释掉的链接里。", Source: corpus.SourceExpert})
	require.NoError(t, err)
	completed := explorationgraph.StateCompleted
	require.NoError(t, graph.CreateNodeWithEdges(ctx,
		explorationgraph.Node{ID: "aaaaaaaa-0000-4000-8000-000000000001", TaskID: tk.ID, Kind: core.KindAction, State: &completed,
			SourceType: explorationgraph.SourcePlanner, Content: json.RawMessage(`{"instruction":"读首页源码找登录入口"}`)}, nil))
	require.NoError(t, graph.CreateNodeWithEdges(ctx,
		explorationgraph.Node{ID: "aaaaaaaa-0000-4000-8000-000000000002", TaskID: tk.ID, Kind: core.KindObservation,
			SourceType: explorationgraph.SourceExecutor, Content: json.RawMessage(`{"category":"access","statement":"登录入口在 /admin/login"}`)},
		[]explorationgraph.Edge{{TaskID: tk.ID, SrcID: "aaaaaaaa-0000-4000-8000-000000000001",
			Rel: explorationgraph.RelGenerates, DstID: "aaaaaaaa-0000-4000-8000-000000000002"}}))
	require.NoError(t, kb.Adopt(ctx, tk.ID, "aaaaaaaa-0000-4000-8000-000000000001", e.Code(), nil))

	require.NoError(t, h.executeTask(ctx, worker.Payload{AgentRunID: runID, TaskID: tk.ID}, tk, 1, zerolog.Nop()))

	row, err := tasks.GetByID(ctx, tk.ID)
	require.NoError(t, err)
	assert.Equal(t, task.StatusActive, row.Status, "停驻的 run 不结束任务")

	adoptions, err := kb.Adoptions(ctx, e.ID)
	require.NoError(t, err)
	require.Len(t, adoptions, 1)
	assert.Equal(t, corpus.AdoptionSucceeded, adoptions[0].Outcome, "照着它做完且留下了观察：做成")
	assert.NotNil(t, adoptions[0].SettledAt)
	assert.Equal(t, e.Code(), adoptions[0].EntryCode())
	assert.Equal(t, "读首页源码找登录入口", adoptions[0].Instruction)
	assert.Equal(t, "active", adoptions[0].TaskStatus)
	assert.Equal(t, "completed", adoptions[0].ActionStatus)

	got, _, err := kb.Get(ctx, e.ID)
	require.NoError(t, err)
	assert.Equal(t, corpus.AdoptionStats{Succeeded: 1}, got.Adoptions)
}
